package job_test

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/identity"
)

// remainingPurpose is one of the purposes whose services live outside the job
// package: the token sweep, the expiry of temporary administrators and the
// rotation of issuer keys. Each service asks the authorizer for action on obj
// as its housekeeping principal, and its own tests prove that a denial stops
// the run. This table proves that the stored grants decide that answer.
type remainingPurpose struct {
	purpose string
	role    string
	action  identity.Action
	obj     identity.Object
}

func remainingPurposes() []remainingPurpose {
	return []remainingPurpose{
		{
			purpose: "token-sweep", role: access.RoleHousekeepingTokenSweep,
			action: identity.ActionServerManageTokenPolicy, obj: identity.ServerObject(),
		},
		{
			purpose: "temp-admin-expiry", role: access.RoleHousekeepingTempAdminExpiry,
			action: identity.ActionServerExpireTemporaryAdministrators, obj: identity.ServerObject(),
		},
		{
			purpose: "issuer-rotation", role: access.RoleHousekeepingIssuerRotation,
			action: identity.ActionNamespaceManageIssuer, obj: identity.NamespaceObject("acme"),
		},
	}
}

// TestRevokeStopsOnlyItsRemainingPurpose revokes the stored grant of one of the
// remaining purposes and checks that the authorizer then denies its action, and
// still allows the action of each other purpose.
func TestRevokeStopsOnlyItsRemainingPurpose(t *testing.T) {
	t.Parallel()

	for _, revoked := range remainingPurposes() {
		t.Run(revoked.purpose, func(t *testing.T) {
			t.Parallel()

			w := newHousekeepingWorld(t, nil, "acme")

			for _, p := range remainingPurposes() {
				if err := w.authz.Authorize(t.Context(), purposeOf(t, p.purpose), p.action, p.obj); err != nil {
					t.Fatalf("before the revoke: %s may not %s: %v", p.purpose, p.action, err)
				}
			}

			w.revoke(t, revoked.obj, revoked.role)
			checkOnlyRevokedDenied(t, w, revoked.purpose)
		})
	}
}

// checkOnlyRevokedDenied checks that the authorizer of w denies the action of
// the purpose revoked and allows the action of each other remaining purpose.
func checkOnlyRevokedDenied(t *testing.T, w *housekeepingWorld, revoked string) {
	t.Helper()

	purposes := remainingPurposes()
	for i := range purposes {
		p := &purposes[i]
		err := w.authz.Authorize(t.Context(), purposeOf(t, p.purpose), p.action, p.obj)

		if p.purpose == revoked && !errors.Is(err, identity.ErrDenied) {
			t.Errorf("%s after its revoke: %v, want ErrDenied", p.purpose, err)
		}

		if p.purpose != revoked && err != nil {
			t.Errorf("%s after the revoke of %s: %v, want an allow", p.purpose, revoked, err)
		}
	}
}

// TestRemainingPurposeHoldsNoOtherAction checks that the principal of each
// remaining purpose is denied the action of each other remaining purpose: no
// role of one purpose holds the action of another.
func TestRemainingPurposeHoldsNoOtherAction(t *testing.T) {
	t.Parallel()

	w := newHousekeepingWorld(t, nil, "acme")

	for _, holder := range remainingPurposes() {
		for _, p := range remainingPurposes() {
			if p.purpose == holder.purpose {
				continue
			}

			err := w.authz.Authorize(t.Context(), purposeOf(t, holder.purpose), p.action, p.obj)
			if !errors.Is(err, identity.ErrDenied) {
				t.Errorf("%s may %s: %v, want ErrDenied", holder.purpose, p.action, err)
			}
		}
	}
}
