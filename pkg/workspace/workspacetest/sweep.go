package workspacetest

import (
	"testing"

	"opendustpan.org/opendustpan/pkg/housekeepingtest"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// BlobSweepPurpose is the name of the housekeeping purpose of the sweep of
// unreferenced state blobs.
const BlobSweepPurpose = "blob-sweep"

// BlobSweepPrincipal returns the principal of the blob sweep.
func BlobSweepPrincipal(tb testing.TB) identity.Principal {
	tb.Helper()

	purpose, ok := principal.HousekeepingPurposeNamed(BlobSweepPurpose)
	if !ok {
		tb.Fatalf("no housekeeping purpose named %q", BlobSweepPurpose)
	}

	return principal.Housekeeping(purpose)
}

// BlobSweep returns the access of a blob sweep that holds its grant: the
// principal of the purpose, an authorizer that holds the grant of the sweep
// action on the installation, and an empty audit log. A test that does not test
// the grants of the sweep uses it.
func BlobSweep(tb testing.TB) workspace.SweepAccess {
	tb.Helper()

	p := BlobSweepPrincipal(tb)

	return workspace.SweepAccess{
		Principal:  p,
		Authorizer: housekeepingtest.Allowing(p.Subject, identity.ActionServerSweepBlobs),
		Audit:      housekeepingtest.NewAuditLog(),
	}
}
