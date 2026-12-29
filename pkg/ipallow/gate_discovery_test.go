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

	id      string
	nameErr error
}

func (n namingNext) DiscoveryGrantID(context.Context, identity.Principal, namespace.Name) (string, error) {
	return n.id, n.nameErr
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
				namingNext{fakeNext: &fakeNext{calls: 0, err: nil}, id: tc.id, nameErr: nil},
				rules, enabledFunc(tc.enabled), nil,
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

func (n namingNext) GrantID(
	context.Context, identity.Principal, identity.Action, identity.Object,
) (string, error) {
	return n.id, n.nameErr
}

// liveJob answers the unit of each job.
type liveJob struct{ unit identity.JobUnit }

func (j liveJob) UnitOfJob(context.Context, string) (identity.JobUnit, error) { return j.unit, nil }

// TestStartupReadKeepsTheRefusalOfTheAddress asks the rule of job tokens over a
// real gate. The starter may read the namespace, or holds only a grant inside it.
// In both cases an address outside the list gets the refusal of the address, and
// an address inside gets the name of the grant.
func TestStartupReadKeepsTheRefusalOfTheAddress(t *testing.T) {
	t.Parallel()

	obj, err := identity.UnitObject("opentofu", "acme", "web")
	if err != nil {
		t.Fatalf("unit: %v", err)
	}

	unit, err := identity.NewJobUnit(obj.WithUnitID("ws-1"), false)
	if err != nil {
		t.Fatalf("unit of the job: %v", err)
	}

	p := userPrincipal("alice")
	p.JobID, p.Credential = "job-1", identity.CredentialJobToken

	for name, readErr := range map[string]error{
		"a grant on the namespace": nil, "a grant inside the namespace": identity.ErrDenied,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			rules := &fakeRules{
				calls: 0, lists: map[namespace.Name]ipallow.List{"acme": mustList(t, []string{"10.0.0.0/8"})},
				errs: map[namespace.Name]error{},
			}

			gate, err := ipallow.NewGate(
				namingNext{fakeNext: &fakeNext{calls: 0, err: readErr}, id: "grt-1", nameErr: nil},
				rules, enabledFunc(true), nil,
			)
			if err != nil {
				t.Fatalf("new gate: %v", err)
			}

			rule := identity.JobTokenRule{Next: gate, Units: liveJob{unit: unit}, UnitIDs: nil}

			outside := ctxWithAddr(netip.MustParseAddr("192.0.2.1"))
			id, err := rule.AuthorizeStartupRead(outside, p, "acme")
			if id != "" || !errors.Is(err, ipallow.ErrAddressNotAllowed) {
				t.Errorf("outside the list = %q, %v; want the refusal of the address", id, err)
			}

			inside := ctxWithAddr(netip.MustParseAddr("10.0.0.1"))
			if id, err := rule.AuthorizeStartupRead(inside, p, "acme"); id != "grt-1" || err != nil {
				t.Errorf("inside the list = %q, %v; want grt-1", id, err)
			}
		})
	}
}
