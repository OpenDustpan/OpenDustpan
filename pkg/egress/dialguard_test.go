package egress_test

import (
	"errors"
	"net/netip"
	"testing"

	"opendustpan.org/opendustpan/pkg/egress"
)

// allow returns an allowlist with the CIDR entries and no host name.
func allow(cidrs ...egress.CIDRRule) egress.Allowlist {
	return egress.Allowlist{Hosts: nil, CIDRs: cidrs}
}

// rule returns a CIDR entry with plain http allowed.
func rule(cidr string, port int) egress.CIDRRule {
	return egress.CIDRRule{CIDR: netip.MustParsePrefix(cidr), Port: port, HTTP: true}
}

func TestCheckDialAddr_Table(t *testing.T) {
	t.Parallel()

	loop := allow(rule("127.0.0.0/8", 8080), rule("169.254.0.0/16", 80))

	cases := []struct {
		name       string
		allow      egress.Allowlist
		publicOnly egress.PublicOnly
		network    string
		addr       string
		wantErr    bool
	}{
		{"public", allow(), false, "tcp", "93.184.216.34:443", false},
		{"loopback no rule", allow(), false, "tcp", "127.0.0.1:8080", true},
		{"loopback with rule", loop, false, "tcp", "127.0.0.1:8080", false},
		{"loopback wrong port", loop, false, "tcp", "127.0.0.1:9090", true},
		{"loopback public only", loop, true, "tcp", "127.0.0.1:8080", true},
		{"metadata no rule", allow(), false, "tcp", "169.254.169.254:80", true},
		{"metadata with rule", loop, false, "tcp", "169.254.169.254:80", true},
		{"mapped metadata", loop, false, "tcp6", "[::ffff:169.254.169.254]:80", true},
		{"ipv6 loopback no rule", allow(), false, "tcp6", "[::1]:8080", true},
		{"zone", loop, false, "tcp6", "[fe80::1%eth0]:80", true},
		{"public with zone", allow(), false, "tcp6", "[2606:4700::1111%eth0]:443", true},
		{"mapped private no rule", allow(), false, "tcp6", "[::ffff:10.0.0.1]:443", true},
		{"mapped loopback with rule", loop, false, "tcp6", "[::ffff:127.0.0.1]:8080", false},
		{"mapped loopback public only", loop, true, "tcp6", "[::ffff:127.0.0.1]:8080", true},
		{"udp", allow(), false, "udp", "93.184.216.34:443", true},
		{"no port", allow(), false, "tcp", "93.184.216.34", true},
		{"garbage", allow(), false, "tcp", "not an address", true},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()

			err := egress.CheckDialAddr(c.allow, c.publicOnly, c.network, c.addr)
			if (err != nil) != c.wantErr {
				t.Fatalf("Control(%q) = %v, wantErr %v", c.addr, err, c.wantErr)
			}

			if err != nil && !errors.Is(err, egress.ErrRefused) {
				t.Fatalf("Control(%q) = %v, want ErrRefused", c.addr, err)
			}
		})
	}
}

// TestDialGuard_Rebinding: a name that resolved to a public address at the
// URL check resolves to loopback at the dial. The guard sees only the
// address of the dial and refuses it.
func TestCheckDialAddr_Rebinding(t *testing.T) {
	t.Parallel()

	a := egress.Allowlist{Hosts: []string{"model.example.com"}, CIDRs: nil}

	if err := egress.CheckDialAddr(a, false, "tcp", "93.184.216.34:443"); err != nil {
		t.Fatalf("first address: %v", err)
	}

	if err := egress.CheckDialAddr(a, false, "tcp", "127.0.0.1:443"); err == nil {
		t.Fatal("rebound loopback address passed")
	}
}
