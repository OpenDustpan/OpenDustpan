package stacktest

import (
	"testing"

	"opendustpan.org/opendustpan/pkg/housekeepingtest"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/stack"
)

// CheckpointSweepPurpose is the name of the housekeeping purpose of the sweep
// of superseded checkpoint blobs.
const CheckpointSweepPurpose = "checkpoint-sweep"

// CheckpointSweepPrincipal returns the principal of the checkpoint sweep.
func CheckpointSweepPrincipal(tb testing.TB) identity.Principal {
	tb.Helper()

	purpose, ok := principal.HousekeepingPurposeNamed(CheckpointSweepPurpose)
	if !ok {
		tb.Fatalf("no housekeeping purpose named %q", CheckpointSweepPurpose)
	}

	return principal.Housekeeping(purpose)
}

// CheckpointSweep returns the access of a checkpoint sweep that holds its
// grant: the principal of the purpose, an authorizer that holds the grant of
// the sweep action on the installation, and an empty audit log. A test that
// does not test the grants of the sweep uses it.
func CheckpointSweep(tb testing.TB) stack.SweepAccess {
	tb.Helper()

	p := CheckpointSweepPrincipal(tb)

	return stack.SweepAccess{
		Principal:  p,
		Authorizer: housekeepingtest.Allowing(p.Subject, identity.ActionServerSweepCheckpoints),
		Audit:      housekeepingtest.NewAuditLog(),
	}
}
