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

// errSwitchDown is the error of a switch that cannot be read.
var errSwitchDown = errors.New("switch down")

// downSwitch is a switch whose read fails.
func downSwitch(context.Context) (bool, error) { return false, errSwitchDown }

// switchGate returns a gate over a list that holds the address of the test,
// whose switch cannot be read, with a recorder of the read errors.
func switchGate(t *testing.T) (ipallow.Gate, *fakeRules, *[]error) {
	t.Helper()

	rules := &fakeRules{
		calls: 0,
		lists: map[namespace.Name]ipallow.List{"acme": mustList(t, []string{"198.51.100.0/24"})},
		errs:  map[namespace.Name]error{},
	}

	var recorded []error

	gate, err := ipallow.NewGate(&fakeNext{calls: 0, err: nil}, rules, downSwitch,
		func(_ context.Context, err error) { recorded = append(recorded, err) })
	if err != nil {
		t.Fatalf("new gate: %v", err)
	}

	return gate, rules, &recorded
}

// TestGateDeniesWhenSwitchUnreadable proves that a switch that cannot be read
// denies at each entry of the gate, also for an address inside the list and for
// the bootstrap administrator, reads no list, and reports the cause to the
// recorder. It fails when the gate opens on a read error.
func TestGateDeniesWhenSwitchUnreadable(t *testing.T) {
	t.Parallel()

	inside := ctxWithAddr(netip.MustParseAddr("198.51.100.7"))
	obj := identity.NamespaceObject("acme")

	for _, tc := range []struct {
		name string
		call func(g ipallow.Gate) error
	}{
		{"Authorize of a user", func(g ipallow.Gate) error {
			return g.Authorize(inside, userPrincipal("alice"), identity.ActionNamespaceRead, obj)
		}},
		{"Authorize of the bootstrap administrator", func(g ipallow.Gate) error {
			return g.Authorize(inside, adminPrincipal("admin"), identity.ActionNamespaceRead, obj)
		}},
		{"ListObjects", func(g ipallow.Gate) error {
			_, err := g.ListObjects(inside, adminPrincipal("admin"), identity.ActionNamespaceRead)

			return err
		}},
		{"CheckAddress", func(g ipallow.Gate) error { return g.CheckAddress(inside, "acme") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			gate, rules, recorded := switchGate(t)

			err := tc.call(gate)
			if err == nil {
				t.Fatal("the call with an unreadable switch = nil, want a denial")
			}

			if rules.calls != 0 {
				t.Fatalf("the gate read %d lists with an unreadable switch, want none", rules.calls)
			}

			if len(*recorded) != 1 || !errors.Is((*recorded)[0], errSwitchDown) {
				t.Fatalf("recorded errors = %v, want one that wraps the cause", *recorded)
			}
		})
	}
}

// TestGateAuthorizeUnreadableSwitchIsNotAnAddressRefusal checks the error
// class of the denial of Authorize: the client address was not the cause, so
// the error matches neither ErrAddressNotAllowed nor identity.ErrDenied. It
// wraps the cause. It fails when the gate reports a failed switch read as a
// refusal of the address.
func TestGateAuthorizeUnreadableSwitchIsNotAnAddressRefusal(t *testing.T) {
	t.Parallel()

	gate, _, _ := switchGate(t)
	inside := ctxWithAddr(netip.MustParseAddr("198.51.100.7"))

	err := gate.Authorize(
		inside,
		userPrincipal("alice"),
		identity.ActionNamespaceRead,
		identity.NamespaceObject("acme"),
	)
	if err == nil {
		t.Fatal("Authorize with an unreadable switch = nil, want an error")
	}

	if errors.Is(err, ipallow.ErrAddressNotAllowed) || errors.Is(err, identity.ErrDenied) {
		t.Fatalf("Authorize with an unreadable switch = %v, want an error that is not an address refusal", err)
	}

	if !errors.Is(err, errSwitchDown) {
		t.Fatalf("Authorize with an unreadable switch = %v, want an error that wraps the cause", err)
	}
}

// TestGateDeniesWithNoRecorder proves that a gate with no recorder of read
// errors still denies.
func TestGateDeniesWithNoRecorder(t *testing.T) {
	t.Parallel()

	gate, err := ipallow.NewGate(&fakeNext{calls: 0, err: nil}, &fakeRules{
		calls: 0, lists: map[namespace.Name]ipallow.List{}, errs: map[namespace.Name]error{},
	}, downSwitch, nil)
	if err != nil {
		t.Fatalf("new gate: %v", err)
	}

	if err := gate.CheckAddress(ctxWithAddr(netip.MustParseAddr("198.51.100.7")), "acme"); err == nil {
		t.Fatal("CheckAddress with an unreadable switch and no recorder = nil, want a denial")
	}
}

// TestNewGateRefusesNoSwitch proves that a gate with no switch cannot be built,
// so no gate opens for lack of a switch.
func TestNewGateRefusesNoSwitch(t *testing.T) {
	t.Parallel()

	rules := &fakeRules{calls: 0, lists: map[namespace.Name]ipallow.List{}, errs: map[namespace.Name]error{}}

	if _, err := ipallow.NewGate(&fakeNext{calls: 0, err: nil}, rules, nil, nil); err == nil {
		t.Fatal("NewGate with no switch = nil error, want a refusal")
	}
}
