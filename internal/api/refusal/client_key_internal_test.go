package refusal

import "testing"

// TestClientKey sends hostile and mapped addresses straight to clientKey, as if
// clientip.Of had not cleaned them. An IPv4-mapped address must give its IPv4
// address, so that two mapped clients keep two keys. An address with a zone
// must give the key of its address, with no zone.
func TestClientKey(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct{ name, addr, want string }{
		{"ipv4", "198.51.100.7", "198.51.100.7"},
		{"mapped ipv4", "::ffff:198.51.100.7", "198.51.100.7"},
		{"another mapped ipv4", "::ffff:203.0.113.9", "203.0.113.9"},
		{"mapped ipv4 with a zone", "::ffff:1.2.3.4%z", "1.2.3.4"},
		{"ipv6 with a zone", "fe80::1%eth0", "fe80::/64"},
		{"ipv6", "2001:db8:1::abcd", "2001:db8:1::/64"},
		{"not an address", "not an address", "not an address"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if got := clientKey(tc.addr); got != tc.want {
				t.Fatalf("clientKey(%q) = %q, want %q", tc.addr, got, tc.want)
			}
		})
	}

	if clientKey("::ffff:198.51.100.7") == clientKey("::ffff:203.0.113.9") {
		t.Fatal("two mapped IPv4 clients share one key")
	}
}
