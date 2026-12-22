package gatepasssvc

import (
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/sessionauth"
	"opendustpan.org/opendustpan/pkg/gate"
)

// TestCheckOwnWriteNeedsAStableID calls checkOwnWrite with a record and a
// subject that both have no stable ID. Two empty IDs are not the same person.
func TestCheckOwnWriteNeedsAStableID(t *testing.T) {
	t.Parallel()

	var (
		rec     gate.Record
		subject gate.Subject
	)

	rec.ID, rec.Namespace, rec.Point = "rec", "acme", gate.PointStateWrite
	rec.Change.Kind = gate.ChangeStateWrite

	if err := checkOwnWrite(&rec, "rec", "acme", subject); !errors.Is(err, gate.ErrNotFound) {
		t.Errorf("checkOwnWrite(no stable IDs) = %v, want ErrNotFound", err)
	}

	rec.SubjectID, subject.PrincipalID = "prn-alice", "prn-alice"

	if err := checkOwnWrite(&rec, "rec", "acme", subject); err != nil {
		t.Errorf("checkOwnWrite(the person of the record) = %v, want nil", err)
	}
}

// TestCheckFreshNeedsASession calls checkFresh with a new sign-in in a context
// that no console session made.
func TestCheckFreshNeedsASession(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC)

	var svc Service

	svc.now = func() time.Time { return now }
	in := sessionauth.SignIn{At: now.Add(-time.Second), Provider: "corp"}

	if err := svc.checkFresh(sessionauth.WithSignIn(t.Context(), in)); !errors.Is(err, ErrSignInRequired) {
		t.Errorf("checkFresh(no session) = %v, want ErrSignInRequired", err)
	}

	ctx := sessionauth.WithSignIn(sessionauth.WithSession(t.Context()), in)
	if err := svc.checkFresh(ctx); err != nil {
		t.Errorf("checkFresh(a session) = %v, want nil", err)
	}
}
