package refusal

import "testing"

// TestClientNetwork sends hostile and mapped addresses straight to
// clientNetwork, as if clientip.Of had not cleaned them. A mapped IPv4 address
// gives its /24. An address with a zone gives the network of its address. Text
// that is no address gives one fixed network, so request text makes no network.
func TestClientNetwork(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct{ name, addr, want string }{
		{"ipv4", "198.51.100.7", "198.51.100.0/24"},
		{"mapped ipv4", "::ffff:198.51.100.7", "198.51.100.0/24"},
		{"another host of the network", "198.51.100.200", "198.51.100.0/24"},
		{"mapped ipv4 with a zone", "::ffff:1.2.3.4%z", "1.2.3.0/24"},
		{"ipv6", "2001:db8:1:2:3::abcd", "2001:db8:1::/48"},
		{"ipv6 with a zone", "fe80::1%eth0", "fe80::/48"},
		{"not an address", "not an address", unparsedNetwork},
		{"empty", "", unparsedNetwork},
		{"long text", string(make([]byte, 5000)), unparsedNetwork},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if got := clientNetwork(tc.addr); got != tc.want {
				t.Fatalf("clientNetwork(%q) = %q, want %q", tc.addr, got, tc.want)
			}
		})
	}

	if clientNetwork("::ffff:198.51.100.7") == clientNetwork("::ffff:203.0.113.9") {
		t.Fatal("two mapped IPv4 clients of two networks share one network")
	}
}
