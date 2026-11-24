// SPDX-License-Identifier: Apache-2.0
// SPDX-FileCopyrightText: Copyright 2026 NVIDIA CORPORATION

package declaration

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"

	"sigs.k8s.io/yaml"

	"github.com/NVIDIA/k8s-test-infra/api/v1alpha1"
)

// Document is the NIC part of a file-mode Node's config document: the GPU
// profile's software.rdma and nics block, and the nic_profiles and
// nic_overrides the chart appends. The rest of the document is the NVML
// engine's, including where the GPUs sit.
type Document struct {
	RDMA *v1alpha1.RDMASoftware
	// RootPorts are the Node's PCIe root ports.
	RootPorts []v1alpha1.RootPort
	// GPUParents are the parents of the GPUs in the PCIe tree, by GPU index.
	GPUParents map[int32]string
	Slots      []v1alpha1.NICSlot
	Overrides  []v1alpha1.NICOverride
	Profiles   Profiles
}

// GPUSlots sets the parent of each GPU slot from nics.gpuParents. A parent for
// a GPU the profile doesn't declare is an error.
func (d *Document) GPUSlots(slots []v1alpha1.GPUSlot) ([]v1alpha1.GPUSlot, error) {
	out := slices.Clone(slots)
	var errs []error
	for _, index := range slices.Sorted(maps.Keys(d.GPUParents)) {
		i := slices.IndexFunc(out, func(g v1alpha1.GPUSlot) bool { return g.Index == index })
		if i < 0 {
			errs = append(errs, fmt.Errorf("nics.gpuParents names GPU %d, which the profile doesn't declare", index))
			continue
		}
		out[i].Parent = d.GPUParents[index]
	}
	return out, errors.Join(errs...)
}

// Declares reports whether the document declares any NICs.
func (d *Document) Declares() bool {
	return len(d.Slots) > 0 || len(d.Overrides) > 0 || len(d.Profiles) > 0
}

// DecodeDocument reads the NIC part of a config document. It decodes that
// part strictly, so a misspelled field is an error rather than a value
// silently dropped, and validates each NIC profile. The slots need the
// Node's GPU slots to validate, which ValidateNode does.
func DecodeDocument(data []byte) (*Document, error) {
	j, err := yaml.YAMLToJSON(data)
	if err != nil {
		return nil, fmt.Errorf("parse config document: %w", err)
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(j, &top); err != nil {
		return nil, fmt.Errorf("parse config document: %w", err)
	}

	out := &Document{Profiles: Profiles{}}
	var software map[string]json.RawMessage
	var nics struct {
		RootPorts  []v1alpha1.RootPort `json:"rootPorts"`
		GPUParents map[int32]string    `json:"gpuParents"`
		Slots      []v1alpha1.NICSlot  `json:"slots"`
	}
	var profiles []json.RawMessage
	errs := []error{
		decodeKey(top, "software", "software", &software),
		decodeKey(top, "nics", "nics", &nics),
		decodeKey(top, "nic_overrides", "nic_overrides", &out.Overrides),
		decodeKey(top, "nic_profiles", "nic_profiles", &profiles),
	}
	// software may come to describe more of the image than RDMA, so only its
	// rdma key is held to the NIC schema.
	errs = append(errs, decodeKey(software, "rdma", "software.rdma", &out.RDMA))
	out.RootPorts, out.GPUParents, out.Slots = nics.RootPorts, nics.GPUParents, nics.Slots
	for _, raw := range profiles {
		p, err := DecodeProfile(raw)
		if err != nil {
			errs = append(errs, fmt.Errorf("nic_profiles: %w", err))
			continue
		}
		if _, dup := out.Profiles[p.Name]; dup {
			errs = append(errs, fmt.Errorf("nic_profiles: %s is listed twice", p.Name))
		}
		out.Profiles[p.Name] = p
	}
	return out, errors.Join(errs...)
}

// decodeKey strictly decodes key of top, if present, naming it field in an
// error.
func decodeKey(top map[string]json.RawMessage, key, field string, into any) error {
	raw, ok := top[key]
	if !ok {
		return nil
	}
	if err := yaml.UnmarshalStrict(raw, into); err != nil {
		return fmt.Errorf("%s: %w", field, err)
	}
	return nil
}
