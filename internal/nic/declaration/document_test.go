// SPDX-License-Identifier: Apache-2.0
// SPDX-FileCopyrightText: Copyright 2026 NVIDIA CORPORATION

package declaration

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"sigs.k8s.io/yaml"
)

func TestDecodeDocument(t *testing.T) {
	t.Parallel()

	doc, err := DecodeDocument([]byte("version: \"1.0\"\nsystem: {driver_version: x}\nsoftware: {other: true}\n"))
	require.NoError(t, err, "the NVML engine's keys, and software keys other than rdma, are not the NIC schema's")
	require.False(t, doc.Declares())

	data, err := os.ReadFile(filepath.Join(chartNICs, "cx9-vr.yaml"))
	require.NoError(t, err)
	profile, err := yaml.YAMLToJSON(data)
	require.NoError(t, err)
	doc, err = DecodeDocument([]byte(`software: {rdma: {umad: true}}
nics:
  slots:
    - {slot: nic0, profile: cx9-vr, devices: {network: {rootComplex: pci0001:00, address: "0001:01:00", numaNode: 0}}}
nic_overrides: [{slots: [nic0], firmwareVersion: "1"}]
nic_profiles:
  - ` + string(profile) + "\n"))
	require.NoError(t, err)
	require.True(t, doc.Declares())
	require.True(t, doc.RDMA.UMAD)
	require.Len(t, doc.Slots, 1)
	require.Equal(t, "1", doc.Overrides[0].FirmwareVersion)
	require.Contains(t, doc.Profiles, "cx9-vr")

	for _, tc := range []struct{ doc, want string }{
		{"software: {rdma: {umadMod: \"666\"}}\n", `software.rdma: error unmarshaling JSON: while decoding JSON: json: unknown field "umadMod"`},
		{"nics: {slot: []}\n", `nics: error unmarshaling JSON: while decoding JSON: json: unknown field "slot"`},
		{"nic_profiles:\n  - " + string(profile) + "\n  - " + string(profile) + "\n", "nic_profiles: cx9-vr is listed twice"},
		{"nic_profiles:\n  - {kind: SNICProfile}\n", `nic_profiles: apiVersion "" and kind "SNICProfile"`},
	} {
		_, err := DecodeDocument([]byte(tc.doc))
		require.ErrorContains(t, err, tc.want)
	}
}
