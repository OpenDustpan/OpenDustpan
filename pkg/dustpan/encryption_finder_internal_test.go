package dustpan

import (
	"context"
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// TestEncryptionFinderRefusesAnotherTool proves that the finder never looks for the ID of
// a unit of another tool among the workspaces.
func TestEncryptionFinderRefusesAnotherTool(t *testing.T) {
	t.Parallel()

	stack, err := identity.UnitObject("pulumi", "acme", "net/prod")
	if err != nil {
		t.Fatalf("UnitObject = %v", err)
	}

	for _, unit := range []identity.Object{stack.WithUnitID("ws-1"), identity.NamespaceObject("acme")} {
		err = encryptionFinder(nil)(t.Context(), unit, namespace.Fence{Namespace: "acme", FailoverVersion: 1})
		if !errors.Is(err, job.ErrStateEncryptionUnknown) {
			t.Fatalf("find for %s = %v, want ErrStateEncryptionUnknown", unit, err)
		}
	}
}

// failingEncryptionReader is a read of the stored state that returns err.
type failingEncryptionReader struct{ err error }

// FindClientEncryption implements clientEncryptionReader.
func (r failingEncryptionReader) FindClientEncryption(context.Context, workspace.ID, namespace.Fence) error {
	return r.err
}

// TestEncryptionFinderNamesALastingError proves that only a state that cannot give the
// answer is the error that ends the job.
func TestEncryptionFinderNamesALastingError(t *testing.T) {
	t.Parallel()

	unit, err := identity.UnitObject(opentofuTool, "acme", "network")
	if err != nil {
		t.Fatalf("UnitObject = %v", err)
	}

	for cause, lasting := range map[error]bool{
		workspace.ErrContentUnusable: true, namespace.ErrFenced: false, context.DeadlineExceeded: false,
	} {
		find := encryptionFinder(failingEncryptionReader{err: cause})

		err = find(t.Context(), unit.WithUnitID("ws-1"), namespace.Fence{Namespace: "acme", FailoverVersion: 1})
		if !errors.Is(err, cause) || errors.Is(err, job.ErrStateEncryptionUnknown) != lasting {
			t.Fatalf("find after %v = %v, want an error that ends the job: %t", cause, err, lasting)
		}
	}
}

// TestWireEncryptionFinderNeedsTheClaimer proves that a server does not start with a
// claimer that cannot find a missing encryption record.
func TestWireEncryptionFinderNeedsTheClaimer(t *testing.T) {
	t.Parallel()

	if err := wireEncryptionFinder(nil, nil); !errors.Is(err, errClaimerNoApplyGate) {
		t.Fatalf("wireEncryptionFinder(nil) = %v, want errClaimerNoApplyGate", err)
	}
}
