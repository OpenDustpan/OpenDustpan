package limittest_test

import (
	"context"
	"errors"
	"testing"

	"opendustpan.org/opendustpan/internal/limittest"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
)

// everything is an authorizer whose grants allow each call.
type everything struct{}

func (everything) Authorize(context.Context, identity.Principal, identity.Action, identity.Object) error {
	return nil
}

func (everything) ListObjects(context.Context, identity.Principal, identity.Action) (identity.Scope, error) {
	return identity.Every(), nil
}

// TestAuthorizer proves that the authorizer hides a unit of the hidden collection, fails
// for the broken unit and allows every other one.
func TestAuthorizer(t *testing.T) {
	t.Parallel()

	authz := limittest.New(t, everything{}, limittest.Limit{
		InHidden: func(unit identity.Object) bool { return unit.UnitName() == "a" },
		Policy: limittest.HideCollection(
			"unit:read",
		),
		Broken:  "opentofu:acme/b",
		Purged:  "",
		Actions: []string{"unit:read"},
	}).Authorizer

	for name, want := range map[string]error{"a": identity.ErrDenied, "b": limittest.ErrBroken, "c": nil} {
		unit, err := identity.UnitObject("opentofu", "acme", name)
		if err != nil {
			t.Fatalf("unit %s: %v", name, err)
		}

		var caller identity.Principal

		if err = gate.ProbeLimits(t.Context(), authz, caller, identity.ActionUnitRead, unit); !errors.Is(err, want) {
			t.Errorf("unit %s: %v, want %v", name, err, want)
		}
	}
}
