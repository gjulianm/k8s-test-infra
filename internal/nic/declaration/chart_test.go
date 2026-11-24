// SPDX-License-Identifier: Apache-2.0
// SPDX-FileCopyrightText: Copyright 2026 NVIDIA CORPORATION

package declaration

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"sigs.k8s.io/yaml"

	"github.com/NVIDIA/k8s-test-infra/api/v1alpha1"
)

const chartProfiles = "../../../deployments/nvml-mock/helm/nvml-mock/profiles"

// gpuProfileNICs is the NIC part of a chart GPU profile, which file mode
// reads in place of a rack profile.
type gpuProfileNICs struct {
	Software struct {
		RDMA *v1alpha1.RDMASoftware `json:"rdma"`
	} `json:"software"`
	NICs struct {
		Slots []v1alpha1.NICSlot `json:"slots"`
	} `json:"nics"`
}

// loadGPUProfileNICs decodes a GPU profile's software and nics keys strictly;
// the rest of the profile is the NVML engine's.
func loadGPUProfileNICs(t *testing.T, name string) gpuProfileNICs {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(chartProfiles, name+".yaml"))
	require.NoError(t, err)
	var doc map[string]any
	require.NoError(t, yaml.Unmarshal(data, &doc))
	part, err := yaml.Marshal(map[string]any{"software": doc["software"], "nics": doc["nics"]})
	require.NoError(t, err)
	var out gpuProfileNICs
	require.NoError(t, yaml.UnmarshalStrict(part, &out), name)
	return out
}

// TestGPUProfileSlotsEqualRackFixtures keeps the two copies of a platform's NIC
// slots equal until built-in rack profiles exist: file mode reads them from the
// chart's GPU profile, the rack fixtures stand for the control plane's rack
// profile.
func TestGPUProfileSlotsEqualRackFixtures(t *testing.T) {
	t.Parallel()
	for gpuProfile, rack := range map[string]string{"gb300": "gb300-nvl72", "vrnvl72": "vr-nvl72"} {
		t.Run(gpuProfile, func(t *testing.T) {
			t.Parallel()
			got := loadGPUProfileNICs(t, gpuProfile)
			data, err := os.ReadFile(filepath.Join(rackFixtures, rack+".yaml"))
			require.NoError(t, err)
			want, err := DecodeRackProfile(data)
			require.NoError(t, err)
			require.NotEmpty(t, got.NICs.Slots)
			require.Equal(t, want.Spec.Node.Topology.NICs, got.NICs.Slots)
			require.Equal(t, want.Spec.Software.RDMA, got.Software.RDMA)
		})
	}
}
