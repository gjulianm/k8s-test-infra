// SPDX-License-Identifier: Apache-2.0
// SPDX-FileCopyrightText: Copyright 2026 NVIDIA CORPORATION

package state

import (
	"cmp"

	"github.com/NVIDIA/k8s-test-infra/api/v1alpha1"
	"github.com/NVIDIA/k8s-test-infra/internal/nic/declaration"
)

// LegacyIB is what the ib simulator's renderer for the legacy infiniband
// block can show of a Node's RDMA devices: a number of devices of one link
// layer and one model. Platforms that declare NIC slots keep that rendering
// through it until the ib simulator renders the NIC state itself (#1355);
// then it goes.
type LegacyIB struct {
	Count           int
	HCAType         string
	FirmwareVersion string
	HWRev           string
	BoardID         string
	// LinkLayer is "InfiniBand" or "Ethernet".
	LinkLayer string
	RateGbps  int
}

// Legacy describes the Node's RDMA devices whose first port has the
// technology of the lowest-addressed device's, by that device. It reports
// false when the Node has no RDMA device the legacy renderer can show.
func (n *NICs) Legacy() (LegacyIB, bool) {
	if len(n.Devices) == 0 || len(n.Devices[0].Ports) == 0 {
		return LegacyIB{}, false
	}
	first := n.Devices[0]
	port := first.Ports[0]
	var linkLayer string
	switch port.Technology {
	case v1alpha1.NICTechnologyIB:
		linkLayer = "InfiniBand"
	case v1alpha1.NICTechnologyRoCE:
		linkLayer = "Ethernet"
	case v1alpha1.NICTechnologyEFA:
		return LegacyIB{}, false
	}
	count := 0
	for _, d := range n.Devices {
		if len(d.Ports) > 0 && d.Ports[0].Technology == port.Technology {
			count++
		}
	}
	gbps, _ := declaration.LaneGbps(port.LaneSpeed)
	return LegacyIB{
		Count:           count,
		HCAType:         first.Attributes["hca_type"],
		FirmwareVersion: first.FirmwareVersion,
		HWRev:           cmp.Or(first.Attributes["hw_rev"], first.HWRev),
		BoardID:         first.BoardID,
		LinkLayer:       linkLayer,
		RateGbps:        int(float64(port.Width) * gbps),
	}, true
}
