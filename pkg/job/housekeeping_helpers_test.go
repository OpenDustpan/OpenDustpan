package job_test

import (
	"context"
	"testing"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/principal"
)

// allowAll is an identity.Authorizer that allows every action on every object.
// A case that tests the sweep or the reconcile, not the grants of its
// principal, uses it. The cases of the grants use a stored-grant authorizer.
type allowAll struct{}

// Authorize implements identity.Authorizer.
func (allowAll) Authorize(context.Context, identity.Principal, identity.Action, identity.Object) error {
	return nil
}

// ListObjects implements identity.Authorizer.
func (allowAll) ListObjects(context.Context, identity.Principal, identity.Action) (identity.Scope, error) {
	return identity.Every(), nil
}

// purposeNamed returns the housekeeping purpose name. A name that the closed
// list lacks gives the zero purpose, whose principal has no subject, so a
// constructor refuses it.
func purposeNamed(name string) principal.HousekeepingPurpose {
	purpose, _ := principal.HousekeepingPurposeNamed(name)

	return purpose
}

// reconcilePurpose returns the purpose of the reconcile of jobs.
func reconcilePurpose() principal.HousekeepingPurpose { return purposeNamed("job-reconcile") }

// artifactSweepPurpose returns the purpose of the sweep of artifact blobs.
func artifactSweepPurpose() principal.HousekeepingPurpose { return purposeNamed("artifact-sweep") }

// reconcilePrincipalOf returns the principal of the reconcile of jobs.
func reconcilePrincipalOf(t *testing.T) identity.Principal {
	t.Helper()

	p := principal.Housekeeping(reconcilePurpose())
	if p.Subject == "" {
		t.Fatal("no housekeeping purpose job-reconcile")
	}

	return p
}
