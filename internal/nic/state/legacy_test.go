// SPDX-License-Identifier: Apache-2.0
// SPDX-FileCopyrightText: Copyright 2026 NVIDIA CORPORATION

package state

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// TestLegacyShowsTheFirstDevicesLinkLayer checks the compatibility view: a
// GB300 tray's four InfiniBand ConnectX-8 devices, without the BlueField-3's
// two Ethernet ones; a VR NVL72 tray's twelve RoCE devices; nothing for EFA,
// which the legacy renderer can't show.
func TestLegacyShowsTheFirstDevicesLinkLayer(t *testing.T) {
	t.Parallel()

	l, ok := resolve(t, input(t, "gb300-nvl72", FileNode("node-a"))).Legacy()
	require.True(t, ok)
	require.Equal(t, LegacyIB{Count: 4, HCAType: "MT4131", FirmwareVersion: "40.47.3576", HWRev: "0",
		BoardID: "MT_0000001513", LinkLayer: "InfiniBand", RateGbps: 800}, l)

	l, ok = resolve(t, input(t, "vr-nvl72", FileNode("node-a"))).Legacy()
	require.True(t, ok)
	require.Equal(t, 12, l.Count)
	require.Equal(t, "Ethernet", l.LinkLayer)
	require.Equal(t, 200, l.RateGbps)

	_, ok = resolve(t, input(t, "aws-c5n", FileNode("node-a"))).Legacy()
	require.False(t, ok)
	_, ok = (&NICs{}).Legacy()
	require.False(t, ok)
}
