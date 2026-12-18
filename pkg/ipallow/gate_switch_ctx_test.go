package ipallow_test

import (
	"context"
	"errors"
	"net/netip"
	"testing"

	"opendustpan.org/opendustpan/internal/allowlistswitch"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/ipallow"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// countingSwitch returns a switch that counts its reads and answers on.
func countingSwitch(reads *int, on bool) func(context.Context) (bool, error) {
	return func(context.Context) (bool, error) {
		*reads++

		return on, nil
	}
}

func switchCtxGate(t *testing.T, enabled func(context.Context) (bool, error)) ipallow.Gate {
	t.Helper()

	rules := &fakeRules{
		calls: 0,
		lists: map[namespace.Name]ipallow.List{"acme": mustList(t, []string{"198.51.100.0/24"})},
		errs:  map[namespace.Name]error{},
	}

	gate, err := ipallow.NewGate(&fakeNext{calls: 0, err: nil}, rules, enabled, false, nil)
	if err != nil {
		t.Fatalf("new gate: %v", err)
	}

	return gate
}

// TestGateUsesSwitchOfContext proves that a switch value in the context saves
// the read of the switch, and that a value of "on" still checks the list. It
// fails when the gate reads the switch again, or when it skips the list.
func TestGateUsesSwitchOfContext(t *testing.T) {
	t.Parallel()

	outside := ctxWithAddr(netip.MustParseAddr("203.0.113.9"))
	inside := ctxWithAddr(netip.MustParseAddr("198.51.100.7"))
	obj := identity.NamespaceObject("acme")
	user := userPrincipal("alice")

	t.Run("on refuses an address outside the list with no read", func(t *testing.T) {
		t.Parallel()

		var reads int

		gate := switchCtxGate(t, countingSwitch(&reads, false))
		ctx := allowlistswitch.With(outside, true)

		err := gate.Authorize(ctx, user, identity.ActionNamespaceRead, obj)
		if !errors.Is(err, ipallow.ErrAddressNotAllowed) {
			t.Fatalf("Authorize = %v, want ErrAddressNotAllowed", err)
		}

		if err := gate.CheckAddress(ctx, "acme"); !errors.Is(err, ipallow.ErrAddressNotAllowed) {
			t.Fatalf("CheckAddress = %v, want ErrAddressNotAllowed", err)
		}

		if reads != 0 {
			t.Fatalf("the gate read the switch %d times, want 0", reads)
		}
	})

	t.Run("on lets an address inside the list in", func(t *testing.T) {
		t.Parallel()

		var reads int

		gate := switchCtxGate(t, countingSwitch(&reads, false))
		ctx := allowlistswitch.With(inside, true)

		if err := gate.Authorize(ctx, user, identity.ActionNamespaceRead, obj); err != nil {
			t.Fatalf("Authorize = %v, want nil", err)
		}

		if reads != 0 {
			t.Fatalf("the gate read the switch %d times, want 0", reads)
		}
	})

	t.Run("off lets an address outside the list in with no read", func(t *testing.T) {
		t.Parallel()

		var reads int

		gate := switchCtxGate(t, countingSwitch(&reads, true))
		ctx := allowlistswitch.With(outside, false)

		if err := gate.Authorize(ctx, user, identity.ActionNamespaceRead, obj); err != nil {
			t.Fatalf("Authorize = %v, want nil", err)
		}

		if reads != 0 {
			t.Fatalf("the gate read the switch %d times, want 0", reads)
		}
	})
}

// TestGateReadsSwitchWhenContextHoldsNone proves that a context with no value
// makes the gate read the switch, and that an unreadable switch denies. It
// fails when the gate treats a missing value as "off".
func TestGateReadsSwitchWhenContextHoldsNone(t *testing.T) {
	t.Parallel()

	gate, rules, _ := switchGate(t, false)
	outside := ctxWithAddr(netip.MustParseAddr("203.0.113.9"))

	obj := identity.NamespaceObject("acme")

	err := gate.Authorize(outside, userPrincipal("alice"), identity.ActionNamespaceRead, obj)
	if !errors.Is(err, errSwitchDown) {
		t.Fatalf("Authorize = %v, want the switch read error", err)
	}

	if rules.calls != 0 {
		t.Fatalf("the gate read %d lists, want none", rules.calls)
	}
}
