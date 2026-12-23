package access

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/identity"
)

// TestReachKindIsChecked proves that a compare refuses the wrong kind of
// reach. The reach of a target counts disabled principals, so as the reach of a
// caller it would give the caller too much. The reach of a caller leaves them
// out, so as the target it would hide what a change gives.
//
// Each reach is empty, so without the check of the kind each compare passes.
func TestReachKindIsChecked(t *testing.T) {
	t.Parallel()

	// The test needs no reads.
	var cfg ReachConfig

	caller := emptyReach(cfg)
	target := targetOf(caller)
	ctx := t.Context()

	// A failed read returns the zero value.
	var zero Reach

	read := identity.ActionServerReadPrincipals
	server := identity.ServerObject()

	covers := func(holder, target Reach) error {
		_, err := holder.Covers(ctx, target)

		return err
	}
	misses := func(holder, target Reach) error {
		_, err := holder.Missing(ctx, target)

		return err
	}
	_, targetHas := target.Has(ctx, read, server)
	_, targetActions := target.ActionsOn(ctx, server)
	_, callerGives := caller.Gives(ctx, read, server)
	_, callerProtected := caller.ProtectedBy(ctx, nil)
	_, targetProtected := target.ProtectedBy(ctx, nil)

	for name, tc := range map[string]struct {
		err  error
		want error
	}{
		"caller covers target": {covers(caller, target), nil},
		"caller covers caller": {covers(caller, caller), errReachKind},
		"target covers target": {covers(target, target), errReachKind},
		"caller covers zero":   {covers(caller, zero), errReachKind},
		"caller misses zero":   {misses(caller, zero), errReachKind},
		"caller misses target": {misses(caller, target), nil},
		"caller misses caller": {misses(caller, caller), errReachKind},
		"target misses target": {misses(target, target), errReachKind},
		"target has":           {targetHas, errReachKind},
		"target actions":       {targetActions, errReachKind},
		"caller gives":         {callerGives, errReachKind},
		"caller protected":     {callerProtected, errReachKind},
		"target protected":     {targetProtected, nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			if !errors.Is(tc.err, tc.want) {
				t.Fatalf("err = %v, want %v", tc.err, tc.want)
			}
		})
	}
}
