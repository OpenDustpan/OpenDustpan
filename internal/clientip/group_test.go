package clientip_test

import (
	"net/netip"
	"testing"

	"opendustpan.org/opendustpan/internal/clientip"
)

// TestClientAndNetwork checks the groups of hostile and usual addresses. A
// mapped IPv4 address goes to the groups of its IPv4 address, so that the
// mapped clients do not share one group.
func TestClientAndNetwork(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name, client, network string
		addr                  netip.Addr
	}{
		{"IPv4", "192.0.2.9", "192.0.2.0/24", netip.MustParseAddr("192.0.2.9")},
		{"IPv6", "2001:db8:1:2::/64", "2001:db8:1::/48", netip.MustParseAddr("2001:db8:1:2:3:4:5:6")},
		{"mapped", "192.0.2.9", "192.0.2.0/24", netip.MustParseAddr("::ffff:192.0.2.9")},
		{"zone", "fe80::/64", "fe80::/48", netip.MustParseAddr("fe80::1%eth0")},
		{"not valid", "", "", netip.Addr{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if got := clientip.Client(tc.addr); got != tc.client {
				t.Errorf("Client = %q, want %q", got, tc.client)
			}

			if got := clientip.Network(tc.addr); got != tc.network {
				t.Errorf("Network = %q, want %q", got, tc.network)
			}
		})
	}
}
