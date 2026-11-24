// SPDX-License-Identifier: Apache-2.0
// SPDX-FileCopyrightText: Copyright 2026 NVIDIA CORPORATION

package source

import (
	"errors"
	"fmt"
	"strings"

	"go.uber.org/zap"

	"github.com/NVIDIA/k8s-test-infra/api/v1alpha1"
	"github.com/NVIDIA/k8s-test-infra/internal/agent"
	ibconfig "github.com/NVIDIA/k8s-test-infra/internal/ib/config"
	"github.com/NVIDIA/k8s-test-infra/internal/nic/declaration"
	nicstate "github.com/NVIDIA/k8s-test-infra/internal/nic/state"
	"github.com/NVIDIA/k8s-test-infra/pkg/gpu/mocknvml/engine"
)

// compileNetworking fills the node's NIC state and the ib simulator's network
// shape. A profile that declares NIC slots (MEP-0016) gets both from its
// slots; one that doesn't keeps its legacy infiniband block.
//
// A NIC declaration that doesn't resolve fails open: the node keeps its GPUs
// and goes without NICs, and the state says why, rather than the whole update
// failing and the node staying on its last state.
func compileNetworking(data []byte, cfg *engine.YAMLConfig, state *agent.State, numDevices int) error {
	nics, declared, err := compileNICs(data, cfg, nodeName(state))
	if err != nil {
		state.NICError = err.Error()
	}
	state.NICs = nics
	if !declared {
		network, err := compileNetwork(data, numDevices)
		if err != nil {
			return err
		}
		state.NodeShape.Network = network
		return nil
	}

	if legacy, err := compileNetwork(data, numDevices); err == nil && legacy.IBEnabled {
		zap.L().Warn("the profile declares NIC slots; its infiniband block is ignored")
	}
	state.NodeShape.Network = legacyNetwork(&state.NICs)
	return nil
}

// compileNICs resolves the profile document's NIC declaration for this node.
// declared is false for a document that declares no NICs.
func compileNICs(data []byte, cfg *engine.YAMLConfig, node string) (nicstate.NICs, bool, error) {
	doc, err := declaration.DecodeDocument(data)
	if err != nil {
		return nicstate.NICs{}, true, err
	}
	if !doc.Declares() {
		return nicstate.NICs{}, false, nil
	}
	gpus, err := doc.GPUSlots(nicGPUSlots(cfg))
	if err != nil {
		return nicstate.NICs{}, true, err
	}
	nics, err := nicstate.Resolve(nicstate.Input{
		Node:      nicstate.FileNode(node),
		Topology:  &v1alpha1.SGPUTopology{RootPorts: doc.RootPorts, GPUSlots: gpus, NICs: doc.Slots},
		Overrides: doc.Overrides,
		RDMA:      doc.RDMA,
		Profiles:  doc.Profiles,
	})
	if err != nil {
		return nicstate.NICs{}, true, err
	}
	if err := checkUniqueAddresses(cfg, nics); err != nil {
		return nicstate.NICs{}, true, err
	}
	return *nics, true, nil
}

// checkUniqueAddresses rejects a PCI address two of the node's functions
// claim, across its GPUs, its NVSwitches and its NIC tree: root ports, NIC
// switch ports and NIC functions. The NVML engine compares GPUs with
// NVSwitches and the NIC rules compare GPUs with the NIC tree; only the node
// agent has all three. Switches count whether or not they are on the PCIe
// bus, as they do in the engine's check.
func checkUniqueAddresses(cfg *engine.YAMLConfig, nics *nicstate.NICs) error {
	owners := map[string]string{}
	var errs []error
	claim := func(addr, owner string) {
		addr = strings.ToLower(strings.TrimSpace(addr))
		if addr == "" {
			return
		}
		if prev, dup := owners[addr]; dup {
			errs = append(errs, fmt.Errorf("PCI address %s is both %s and %s", addr, prev, owner))
			return
		}
		owners[addr] = owner
	}
	for i := range declaredDeviceCount(*cfg) {
		claim(buildDeviceSpec(i, cfg.DeviceDefaults, cfg.Devices).PCIBusID, fmt.Sprintf("GPU %d", i))
	}
	if cfg.NVLink != nil {
		for i, sw := range cfg.NVLink.Switches {
			claim(sw.BDF, fmt.Sprintf("NVSwitch %d", i))
		}
	}
	for _, rp := range nics.RootPorts {
		claim(rp.Address, "a root port")
	}
	for _, b := range nics.Bridges {
		claim(b.Address, "a switch port of NIC slot "+b.Slot)
	}
	for _, f := range nics.Functions {
		claim(f.Address, "a function of NIC slot "+f.Slot)
	}
	return errors.Join(errs...)
}

// nodeName is the coordinate a file-mode node's NIC identifiers come from.
// Every node of a release reads the same document, so without its name every
// node would show the same GUIDs and MACs.
func nodeName(state *agent.State) string {
	if state.Node.NodeName != "" {
		return state.Node.NodeName
	}
	zap.L().Warn("NODE_NAME is unset; NIC identifiers come from the host name, which may repeat across nodes",
		zap.String("hostname", state.Node.Hostname))
	return state.Node.Hostname
}

// nicGPUSlots places the profile's GPUs as NIC slots refer to them: by index,
// at the address and under the root complex the profile declares. Every GPU
// the profile declares counts, so trimming GPUs with GPU_COUNT never makes a
// NIC slot that serves one invalid.
func nicGPUSlots(cfg *engine.YAMLConfig) []v1alpha1.GPUSlot {
	roots := map[string]engine.RootComplexConfig{}
	if cfg.PCIeTopology != nil {
		for _, rc := range cfg.PCIeTopology.RootComplexes {
			for _, bdf := range rc.Devices {
				roots[strings.ToLower(bdf)] = rc
			}
		}
	}
	var slots []v1alpha1.GPUSlot
	for i := range declaredDeviceCount(*cfg) {
		bdf := strings.ToLower(buildDeviceSpec(i, cfg.DeviceDefaults, cfg.Devices).PCIBusID)
		if !agent.ValidBDF(bdf) {
			continue
		}
		slot := v1alpha1.GPUSlot{Index: int32(i), PCIAddress: bdf, RootComplex: "pci" + bdf[:7], NumaNode: -1}
		if rc, ok := roots[bdf]; ok {
			slot.RootComplex, slot.NumaNode = rc.ID, int32(rc.NUMANode)
		}
		slots = append(slots, slot)
	}
	return slots
}

// legacyNetwork shows the node's RDMA devices through the ib simulator's
// renderer for the legacy infiniband block, until the ib simulator renders
// the NIC state itself (#1355).
func legacyNetwork(nics *nicstate.NICs) agent.NetworkShape {
	l, ok := nics.Legacy()
	if !ok {
		return agent.NetworkShape{}
	}
	ib := ibconfig.Infiniband{
		Enabled:   true,
		HCAType:   l.HCAType,
		FWVersion: l.FirmwareVersion,
		HWRev:     l.HWRev,
		BoardID:   l.BoardID,
		LinkLayer: l.LinkLayer,
		RateGbps:  l.RateGbps,
	}.Defaults()
	return networkShape(ib, l.Count)
}
