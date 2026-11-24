// SPDX-License-Identifier: Apache-2.0
// SPDX-FileCopyrightText: Copyright 2026 NVIDIA CORPORATION

package source

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"sigs.k8s.io/yaml"

	"github.com/NVIDIA/k8s-test-infra/internal/agent"
	"github.com/NVIDIA/k8s-test-infra/internal/nic/declaration"
	nicstate "github.com/NVIDIA/k8s-test-infra/internal/nic/state"
)

const (
	chartDir     = "../../../deployments/nvml-mock/helm/nvml-mock"
	rackFixtures = "../../nic/testdata/rackprofiles"
)

// assembledDocument is a chart GPU profile as the chart renders it into the
// node agent's ConfigMap: the profile, the overrides, and the NIC profiles its
// slots name. overrides is a YAML flow sequence.
func assembledDocument(t *testing.T, profile, overrides string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(chartDir, "profiles", profile+".yaml"))
	require.NoError(t, err)
	doc, err := declaration.DecodeDocument(data)
	require.NoError(t, err)
	names := make([]string, 0, len(doc.Slots))
	for _, s := range doc.Slots {
		names = append(names, s.Profile)
	}
	slices.Sort(names)

	var b bytes.Buffer
	b.Write(data)
	fmt.Fprintf(&b, "\nnic_overrides: %s\nnic_profiles:\n", overrides)
	for _, name := range slices.Compact(names) {
		p, err := os.ReadFile(filepath.Join(chartDir, "nics", name+".yaml"))
		require.NoError(t, err)
		j, err := yaml.YAMLToJSON(p)
		require.NoError(t, err)
		fmt.Fprintf(&b, "- %s\n", j)
	}
	return b.Bytes()
}

// helmDocument is the config document `helm template` renders for the chart.
func helmDocument(t *testing.T, args ...string) []byte {
	t.Helper()
	if _, err := exec.LookPath("helm"); err != nil {
		t.Skip("helm is not installed; the assembled document covers the same ground")
	}
	cmd := exec.CommandContext(t.Context(), "helm", append([]string{"template", "t", chartDir,
		"--show-only", "templates/configmap.yaml"}, args...)...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	require.NoError(t, err, stderr.String())
	var cm struct {
		Data map[string]string `json:"data"`
	}
	require.NoError(t, yaml.Unmarshal(out, &cm))
	return []byte(cm.Data["config.yaml"])
}

// resolvedFixture is what the resolver gives the rack fixture's Node, with
// the chart's NIC profiles, for a file-mode node named name.
func resolvedFixture(t *testing.T, rack, name string, overrides string) *nicstate.NICs {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(rackFixtures, rack+".yaml"))
	require.NoError(t, err)
	r, err := declaration.DecodeRackProfile(data)
	require.NoError(t, err)
	paths, err := filepath.Glob(filepath.Join(chartDir, "nics", "*.yaml"))
	require.NoError(t, err)
	profiles := declaration.Profiles{}
	for _, path := range paths {
		data, err := os.ReadFile(path)
		require.NoError(t, err)
		p, err := declaration.DecodeProfile(data)
		require.NoError(t, err)
		profiles[p.Name] = p
	}
	doc, err := declaration.DecodeDocument([]byte("nic_overrides: " + overrides))
	require.NoError(t, err)
	nics, err := nicstate.Resolve(nicstate.Input{
		Node: nicstate.FileNode(name), Topology: r.Spec.Node.Topology, Overrides: doc.Overrides,
		RDMA: r.Spec.Software.RDMA, Profiles: profiles,
	})
	require.NoError(t, err)
	return nics
}

// documents are both ways a test gets a GPU profile's config document.
func documents(t *testing.T, profile, overrides string, helmArgs ...string) map[string]func() []byte {
	return map[string]func() []byte{
		"assembled": func() []byte { return assembledDocument(t, profile, overrides) },
		"helm": func() []byte {
			return helmDocument(t, append([]string{"--set", "gpu.profile=" + profile}, helmArgs...)...)
		},
	}
}

// TestFileModeNICsMatchTheResolver checks that a file-mode node of a GPU
// profile with NIC slots carries exactly the state the resolver gives the
// matching rack fixture for the node's name, and keeps today's ib rendering
// through the legacy shape.
func TestFileModeNICsMatchTheResolver(t *testing.T) {
	t.Setenv("NODE_NAME", "node-a")
	for _, c := range []struct {
		profile, rack string
		legacy        agent.NetworkShape
	}{
		{"gb300", "gb300-nvl72", agent.NetworkShape{HCACount: 4, HCAType: "MT4131", LinkLayer: "InfiniBand", RateGbps: 800}},
		{"vrnvl72", "vr-nvl72", agent.NetworkShape{HCACount: 12, HCAType: "MT4133", LinkLayer: "Ethernet", RateGbps: 200}},
	} {
		want := resolvedFixture(t, c.rack, "node-a", "[]")
		for source, doc := range documents(t, c.profile, "[]") {
			t.Run(c.profile+"/"+source, func(t *testing.T) {
				state, err := compileState(doc(), filepath.Join(chartDir, "profiles", c.profile+".yaml"))
				require.NoError(t, err)
				require.Empty(t, state.NICError)
				require.Equal(t, *want, state.NICs)

				net := state.NodeShape.Network
				require.True(t, net.IBEnabled)
				shown := agent.NetworkShape{
					HCACount: net.HCACount, HCAType: net.HCAType, LinkLayer: net.LinkLayer, RateGbps: net.RateGbps,
				}
				require.Equal(t, c.legacy, shown)
				require.True(t, state.RDMAStack())
			})
		}
	}
}

// TestFileModeConfigurationSwitch checks that selecting another configuration
// through the overrides gives the NIC new functions at the same placement.
func TestFileModeConfigurationSwitch(t *testing.T) {
	t.Setenv("NODE_NAME", "node-a")
	before := resolvedFixture(t, "gb300-nvl72", "node-a", "[]")
	const overrides = "[{slots: [nic0], configuration: eth-multiplane}]"
	for source, doc := range documents(t, "gb300", overrides,
		"--set", "nics.overrides[0].slots[0]=nic0", "--set", "nics.overrides[0].configuration=eth-multiplane") {
		t.Run(source, func(t *testing.T) {
			state, err := compileState(doc(), filepath.Join(chartDir, "profiles", "gb300.yaml"))
			require.NoError(t, err)
			require.Empty(t, state.NICError)
			require.Equal(t, *resolvedFixture(t, "gb300-nvl72", "node-a", overrides), state.NICs)

			pf0 := function(t, before, "0000:03:00.0")
			for fn := range 4 {
				f := function(t, &state.NICs, fmt.Sprintf("0000:03:00.%d", fn))
				require.Equal(t, "0x020000", f.Class)
				require.Equal(t, pf0.Upstream, f.Upstream)
				require.Equal(t, pf0.Parent, f.Parent)
			}
			require.Equal(t, function(t, before, "0009:03:00.0"), function(t, &state.NICs, "0009:03:00.0"),
				"the Data Direct function stays where it was")
		})
	}
}

func function(t *testing.T, n *nicstate.NICs, addr string) nicstate.Function {
	t.Helper()
	i := slices.IndexFunc(n.Functions, func(f nicstate.Function) bool { return f.Address == addr })
	require.GreaterOrEqual(t, i, 0, "no function at %s", addr)
	return n.Functions[i]
}

// TestInvalidNICDeclarationFailsOpen checks that a NIC declaration that
// doesn't resolve leaves the node's GPUs simulated and says why, and that
// fixing it recovers on the next reload, with no restart.
func TestInvalidNICDeclarationFailsOpen(t *testing.T) {
	t.Setenv("NODE_NAME", "node-a")
	configPath := filepath.Join(t.TempDir(), "config.yaml")
	f := NewFileSource(configPath, "", 0, zap.NewNop())
	var hash [32]byte
	load := func(overrides string) *agent.State {
		t.Helper()
		require.NoError(t, os.WriteFile(configPath, assembledDocument(t, "gb300", overrides), 0o600))
		u := reloadOnce(t, f, &hash)
		require.NotNil(t, u)
		require.NoError(t, u.Err, "a bad NIC declaration must not fail the update")
		require.Len(t, u.State.Devices, 4, "the GPUs are still simulated")
		return u.State
	}
	const bad, badReason = "[{slots: [nic0], configuration: eth}]",
		`slot nic0 (with NIC overrides): profile cx8-c8280z has no configuration "eth"`

	// A node that never resolved its NICs starts without them.
	s := load(bad)
	require.True(t, s.NICs.Empty())
	require.False(t, s.NICsKept)
	require.Contains(t, s.NICError, badReason)
	require.False(t, s.NodeShape.Network.IBEnabled)

	// Fixing the declaration applies without a restart.
	s = load("[{slots: [nic0], configuration: eth-multiplane}]")
	require.Empty(t, s.NICError)
	require.Len(t, s.NICs.Instances, 5)
	resolved, network := s.NICs, s.NodeShape.Network

	// A node that resolved its NICs keeps them through a bad edit.
	s = load(bad)
	require.Contains(t, s.NICError, badReason)
	require.True(t, s.NICsKept)
	require.Equal(t, resolved, s.NICs)
	require.Equal(t, network, s.NodeShape.Network)
	require.True(t, strings.HasPrefix(s.NICStatus(), "NIC declaration ignored, keeping the NICs last resolved: "))

	// The next declaration that resolves replaces them.
	s = load("[]")
	require.Empty(t, s.NICError)
	require.False(t, s.NICsKept)
	require.Equal(t, *resolvedFixture(t, "gb300-nvl72", "node-a", "[]"), s.NICs)
}

// TestNICDocumentIsStrict checks that a misspelled NIC field is reported, not
// silently dropped.
func TestNICDocumentIsStrict(t *testing.T) {
	t.Setenv("NODE_NAME", "node-a")
	doc := bytes.Replace(assembledDocument(t, "gb300", "[]"), []byte("systemImageGUID: distinct"), []byte("systemImage: distinct"), 1)
	state, err := compileState(doc, filepath.Join(chartDir, "profiles", "gb300.yaml"))
	require.NoError(t, err)
	require.Contains(t, state.NICError, `unknown field "systemImage"`)
}

// TestProfilesWithoutSlotsKeepTheirInfinibandBlock checks that the legacy
// block still drives the network shape where a profile declares no NICs.
func TestProfilesWithoutSlotsKeepTheirInfinibandBlock(t *testing.T) {
	t.Setenv("NODE_NAME", "node-a")
	path := filepath.Join(chartDir, "profiles", "gb200.yaml")
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	state, err := compileState(data, path)
	require.NoError(t, err)
	require.True(t, state.NICs.Empty())
	require.Empty(t, state.NICError)
	require.True(t, state.NodeShape.Network.IBEnabled)
	require.True(t, state.RDMAStack())
}

// Every shipped GPU profile that declares NIC slots must name NIC profiles the
// chart ships, or its nodes would come up without NICs.
func TestShippedSlotsNameShippedProfiles(t *testing.T) {
	profiles, err := filepath.Glob(filepath.Join(chartDir, "profiles", "*.yaml"))
	require.NoError(t, err)
	for _, path := range profiles {
		data, err := os.ReadFile(path)
		require.NoError(t, err)
		doc, err := declaration.DecodeDocument(data)
		require.NoError(t, err, path)
		for _, s := range doc.Slots {
			_, err := os.Stat(filepath.Join(chartDir, "nics", s.Profile+".yaml"))
			require.NoError(t, err, "%s: slot %s", path, s.Slot)
		}
	}
}

// TestFileModeCustomNICProfile checks that a NIC profile from values, such as
// an OEM variant of a shipped card with its own part number and board ID, is
// selected for a slot and resolves like a shipped one.
func TestFileModeCustomNICProfile(t *testing.T) {
	t.Setenv("NODE_NAME", "node-a")
	data, err := os.ReadFile(filepath.Join(chartDir, "nics", "bf3-b3240.yaml"))
	require.NoError(t, err)
	var custom map[string]any
	require.NoError(t, yaml.Unmarshal(data, &custom))
	custom["metadata"] = map[string]any{"name": "bf3-oem"}
	identity := custom["spec"].(map[string]any)["identity"].(map[string]any)
	identity["partNumber"], identity["boardID"] = "OEM-9D3B6-0001", "OEM_0000000001"
	customJSON, err := json.Marshal(custom)
	require.NoError(t, err)

	const overrides = "[{slots: [frontend0], profile: bf3-oem}]"
	values, err := yaml.Marshal(map[string]any{"nics": map[string]any{
		"customProfiles": []any{custom},
		"overrides":      []any{map[string]any{"slots": []string{"frontend0"}, "profile": "bf3-oem"}},
	}})
	require.NoError(t, err)
	valuesPath := filepath.Join(t.TempDir(), "values.yaml")
	require.NoError(t, os.WriteFile(valuesPath, values, 0o600))

	builtIn := resolvedFixture(t, "gb300-nvl72", "node-a", "[]")
	for source, doc := range map[string]func() []byte{
		"assembled": func() []byte {
			return append(assembledDocument(t, "gb300", overrides), fmt.Sprintf("- %s\n", customJSON)...)
		},
		"helm": func() []byte { return helmDocument(t, "--set", "gpu.profile=gb300", "--values", valuesPath) },
	} {
		t.Run(source, func(t *testing.T) {
			state, err := compileState(doc(), filepath.Join(chartDir, "profiles", "gb300.yaml"))
			require.NoError(t, err)
			require.Empty(t, state.NICError)

			i := slices.IndexFunc(state.NICs.Instances, func(in nicstate.Instance) bool { return in.Slot == "frontend0" })
			require.GreaterOrEqual(t, i, 0)
			require.Equal(t, "bf3-oem", state.NICs.Instances[i].Profile)
			require.Equal(t, "OEM_0000000001", state.NICs.Instances[i].BoardID)

			require.Len(t, state.NICs.Functions, len(builtIn.Functions))
			for i, f := range state.NICs.Functions {
				want := builtIn.Functions[i]
				if f.Slot == "frontend0" {
					require.Equal(t, "OEM-9D3B6-0001", f.VPD["PN"], f.Address)
					want.VPD = maps.Clone(want.VPD)
					want.VPD["PN"] = f.VPD["PN"]
				}
				require.Equal(t, want, f, "only the part number differs from the shipped card")
			}
			require.Len(t, state.NICs.Devices, len(builtIn.Devices))
			for i, d := range state.NICs.Devices {
				want := builtIn.Devices[i]
				if d.Slot == "frontend0" {
					require.Equal(t, "OEM_0000000001", d.BoardID)
					require.Equal(t, "OEM_0000000001", d.Attributes["board_id"])
					want.Attributes = maps.Clone(want.Attributes)
					want.BoardID, want.Attributes["board_id"] = d.BoardID, d.Attributes["board_id"]
				}
				require.Equal(t, want, d, "identifiers follow the slot, not the profile's name")
			}
		})
	}
}

// TestAddressesAreUniqueAcrossGPUsSwitchesAndNICs checks the one check that
// sees every PCI address of a node: an NVSwitch on a NIC function's or a NIC
// switch port's address ignores the NIC declaration, which the engine's check
// of GPUs and switches and the NIC rules' check of GPUs and NICs both miss.
func TestAddressesAreUniqueAcrossGPUsSwitchesAndNICs(t *testing.T) {
	t.Setenv("NODE_NAME", "node-a")
	for _, c := range []struct{ from, to, want string }{
		{`bdf: "0000:c3:00.0"`, `bdf: "0000:03:00.0"`, "PCI address 0000:03:00.0 is both NVSwitch 2 and a function of NIC slot nic0"},
		{`bdf: "0000:c1:00.0"`, `bdf: "0000:01:00.0"`, "PCI address 0000:01:00.0 is both NVSwitch 0 and a switch port of NIC slot nic0"},
	} {
		doc := bytes.Replace(assembledDocument(t, "gb300", "[]"), []byte(c.from), []byte(c.to), 1)
		state, err := compileState(doc, filepath.Join(chartDir, "profiles", "gb300.yaml"))
		require.NoError(t, err, "the engine's own check passes: no GPU shares the address")
		require.Contains(t, state.NICError, c.want)
		require.True(t, state.NICs.Empty())
	}
}

// TestShippedProfilesHaveUniqueAddresses compiles every shipped GPU profile
// and finds no PCI address claimed twice by a GPU, an NVSwitch or a NIC.
func TestShippedProfilesHaveUniqueAddresses(t *testing.T) {
	t.Setenv("NODE_NAME", "node-a")
	paths, err := filepath.Glob(filepath.Join(chartDir, "profiles", "*.yaml"))
	require.NoError(t, err)
	require.NotEmpty(t, paths)
	for _, path := range paths {
		name := strings.TrimSuffix(filepath.Base(path), ".yaml")
		state, err := compileState(assembledDocument(t, name, "[]"), path)
		require.NoError(t, err, name)
		require.Empty(t, state.NICError, name)
	}
}
