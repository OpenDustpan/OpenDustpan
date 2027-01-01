package writebacksvc

import (
	"context"
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/forge"
)

// errOther is an error that the port does not name.
var errOther = errors.New("unknown")

// TestRefusedCommitIsAnAllowlist checks which errors of a commit call are a clear refusal. Each other
// error leaves it open if the Git host made the commit.
func TestRefusedCommitIsAnAllowlist(t *testing.T) {
	t.Parallel()

	for _, err := range []error{
		forge.ErrRefused, forge.ErrConflict, forge.ErrNotFound, forge.ErrInvalid, forge.ErrAuth,
	} {
		if !refusedCommit(err) {
			t.Errorf("refusedCommit(%v) = false, want true", err)
		}
	}

	for name, err := range map[string]error{
		"no error":                 nil,
		"no answer":                forge.Unavailable(0, "down"),
		"a refusal and no answer":  errors.Join(forge.ErrRefused, forge.Unavailable(0, "down")),
		"an answer that is large":  forge.ErrTooLarge,
		"a canceled context":       context.Canceled,
		"a deadline that passed":   context.DeadlineExceeded,
		"an error of another kind": errOther,
	} {
		if refusedCommit(err) {
			t.Errorf("refusedCommit(%s) = true, want false", name)
		}
	}
}
