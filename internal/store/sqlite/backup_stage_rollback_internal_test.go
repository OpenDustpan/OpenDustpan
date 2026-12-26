package sqlite

import (
	"database/sql"
	"errors"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/backup"
)

var errRollback = errors.New("driver text of a rollback")

// rollbacker is a transaction whose rollback gives err.
type rollbacker struct{ err error }

func (r rollbacker) Rollback() error { return r.err }

// TestRollBackLoad checks that a failed rollback shows in the error, that the
// kind of the first error stays, and that no driver text goes to the caller.
func TestRollBackLoad(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		err  error
		says bool
	}{
		{"rolled back", nil, false},
		{"already done", sql.ErrTxDone, false},
		{"rollback failed", errRollback, true},
	} {
		err := rollBackLoad(rollbacker{err: tc.err}, backup.ErrCorrupt)
		if !errors.Is(err, backup.ErrCorrupt) || errors.Is(err, errRollback) ||
			strings.Contains(err.Error(), "the rollback of the load failed too") != tc.says {
			t.Errorf("%s: rollBackLoad = %v, want ErrCorrupt and the rollback in the text: %v", tc.name, err, tc.says)
		}
	}
}
