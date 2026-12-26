package session_test

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/session"
)

// TestValidEndReason proves that a caller cannot end a session with the reason
// of a restore, which only the swap of a restore writes.
func TestValidEndReason(t *testing.T) {
	t.Parallel()

	for _, r := range []session.EndReason{session.ReasonSignOut, session.ReasonEnded} {
		if err := session.ValidEndReason(r); err != nil {
			t.Errorf("ValidEndReason(%q) = %v, want nil", r, err)
		}
	}

	for _, r := range []session.EndReason{session.ReasonRestore, "", "other"} {
		if err := session.ValidEndReason(r); !errors.Is(err, session.ErrInvalid) {
			t.Errorf("ValidEndReason(%q) = %v, want %v", r, err, session.ErrInvalid)
		}
	}
}
