package ipallow_test

import (
	"context"
	"errors"
	"net/netip"
	"testing"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/ipallow"
	"opendustpan.org/opendustpan/pkg/namespace"
)

var errListRead = errors.New("the list read failed")

// namingNext is an authorizer that names a discovery grant.
type namingNext struct {
	*fakeNext

	id string
}

func (n namingNext) DiscoveryGrantID(context.Context, identity.Principal, namespace.Name) (string, error) {
	return n.id, nil
}

// TestGateDiscoveryGrantChecksTheAddress proves that a grant does not open the
// discovery of a namespace to a client address outside its list.
func TestGateDiscoveryGrantChecksTheAddress(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name    string
		addr    string
		enabled bool
		id      string
		listErr error
		wantID  string
		want    error
	}{
		{"an address inside", "10.0.0.1", true, "grt-1", nil, "grt-1", nil},
		{"an address outside", "192.0.2.1", true, "grt-1", nil, "", ipallow.ErrAddressNotAllowed},
		{"an address outside with the lists off", "192.0.2.1", false, "grt-1", nil, "grt-1", nil},
		{"no grant", "192.0.2.1", true, "", nil, "", nil},
		{"the list read failed", "10.0.0.1", true, "grt-1", errListRead, "", errListRead},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			rules := &fakeRules{
				calls: 0, lists: map[namespace.Name]ipallow.List{"acme": mustList(t, []string{"10.0.0.0/8"})},
				errs: map[namespace.Name]error{},
			}
			if tc.listErr != nil {
				rules.errs["acme"] = tc.listErr
			}

			gate, err := ipallow.NewGate(
				namingNext{fakeNext: &fakeNext{calls: 0, err: nil}, id: tc.id}, rules, enabledFunc(tc.enabled), nil,
			)
			if err != nil {
				t.Fatalf("new gate: %v", err)
			}

			ctx := ctxWithAddr(netip.MustParseAddr(tc.addr))

			id, err := gate.DiscoveryGrantID(ctx, userPrincipal("alice"), "acme")
			if id != tc.wantID || !errors.Is(err, tc.want) {
				t.Fatalf("DiscoveryGrantID = %q, %v; want %q, %v", id, err, tc.wantID, tc.want)
			}
		})
	}
}
