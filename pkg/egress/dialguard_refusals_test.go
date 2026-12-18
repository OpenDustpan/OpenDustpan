package egress_test

import (
	"errors"
	"net/netip"
	"testing"

	"opendustpan.org/opendustpan/pkg/egress"
)

func TestDialGuardRefusals(t *testing.T) {
	t.Parallel()

	const raw = "https://model.example.com:8443"

	// Each range has a different port. A match must use one rule for both.
	list := egress.Allowlist{
		Hosts: []string{"model.example.com"},
		CIDRs: []egress.CIDRRule{rule("10.1.0.0/16", 8443), rule("10.2.0.0/16", 443)},
	}
	first := netip.MustParseAddr("10.1.0.1")
	second := netip.MustParseAddr("10.2.0.1")

	if err := egress.CheckModelAddrs(raw, []netip.Addr{first}, list, false); err != nil {
		t.Fatalf("first answer: %v", err)
	}

	if err := egress.CheckModelAddrs("https://model.example.com", []netip.Addr{second}, list, false); err != nil {
		t.Fatalf("second range on the default port: %v", err)
	}

	t.Run("unlisted name with a permitted address and port", func(t *testing.T) {
		t.Parallel()

		const other = "https://other.example.com:8443"

		if err := egress.CheckModelURL(other, list, false); !errors.Is(err, egress.ErrRefused) {
			t.Errorf("CheckModelURL = %v, want ErrRefused", err)
		}

		err := egress.CheckModelAddrs(other, []netip.Addr{first}, list, false)
		if !errors.Is(err, egress.ErrRefused) {
			t.Fatalf("CheckModelAddrs = %v, want ErrRefused", err)
		}
	})

	t.Run("second answer needs a different port", func(t *testing.T) {
		t.Parallel()

		err := egress.CheckModelAddrs(raw, []netip.Addr{first, second}, list, false)
		if !errors.Is(err, egress.ErrRefused) {
			t.Fatalf("CheckModelAddrs = %v, want ErrRefused", err)
		}
	})

	// The first answer passed. Check the actual dial even if DNS changed.
	for _, tc := range []struct {
		name    string
		address string
		refuse  bool
	}{
		{"first answer", "10.1.0.1:8443", false},
		{"second range on its own port", "10.2.0.1:443", false},
		{"rebound to the second range", "10.2.0.1:8443", true},
		{"first range on the second port", "10.1.0.1:443", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			err := egress.CheckDialAddr(list, false, "tcp4", tc.address)
			checkDialResult(t, tc.refuse, err)
		})
	}
}

func checkDialResult(t *testing.T, refuse bool, err error) {
	t.Helper()

	if refuse {
		if !errors.Is(err, egress.ErrRefused) {
			t.Fatalf("CheckDialAddr = %v, want ErrRefused", err)
		}
	} else if err != nil {
		t.Fatalf("CheckDialAddr = %v, want nil", err)
	}
}
