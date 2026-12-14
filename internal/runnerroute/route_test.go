package runnerroute_test

import (
	"errors"
	"net/netip"
	"testing"

	"opendustpan.org/opendustpan/internal/runnerroute"
)

// TestRouteHasDrop checks the route value: the only constructor builds it
// from the name of the network namespace and the address of the job proxy,
// the drop of the other packets is part of the value, and a call with no
// proxy address fails.
func TestRouteHasDrop(t *testing.T) {
	t.Parallel()

	proxy := netip.MustParseAddrPort("10.200.0.1:3128")

	r, err := runnerroute.New("sb-claim-a", proxy)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	if !r.DropOther() {
		t.Error("the route does not drop the other packets")
	}

	if r.Proxy() != proxy {
		t.Errorf("Proxy = %v, want %v", r.Proxy(), proxy)
	}

	if r.Namespace() != "sb-claim-a" {
		t.Errorf("Namespace = %q, want %q", r.Namespace(), "sb-claim-a")
	}

	// A caller cannot make a route with no drop rule: the type has no way to
	// build one without the constructor, and the constructor always sets the
	// drop. A second route from the same parts holds the same drop.
	r2, err := runnerroute.New("sb-claim-a", proxy)
	if err != nil || !r2.DropOther() {
		t.Errorf("New again = %v, %v; want a route that drops", r2, err)
	}
}

// TestRouteWithoutProxyAddress checks that the constructor refuses a route
// with no address of the job proxy: a route to nowhere would leave the
// sandbox without an exit and without a drop that names a target.
func TestRouteWithoutProxyAddress(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name  string
		ns    string
		proxy netip.AddrPort
	}{
		{name: "no address", ns: "sb-claim-a", proxy: netip.AddrPort{}},
		{name: "unspecified address", ns: "sb-claim-a", proxy: netip.MustParseAddrPort("0.0.0.0:3128")},
		{name: "no namespace", ns: "", proxy: netip.MustParseAddrPort("10.200.0.1:3128")},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			_, err := runnerroute.New(tc.ns, tc.proxy)
			if !errors.Is(err, runnerroute.ErrNoProxyAddress) {
				t.Errorf("New = %v, want ErrNoProxyAddress", err)
			}
		})
	}
}
