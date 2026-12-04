package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/sqlite/internal/db"
	"opendustpan.org/opendustpan/pkg/accesstoken"
	"opendustpan.org/opendustpan/pkg/audit"
)

// TestSweepInactiveFailsClosedWhenARead proves that the inactivity sweep
// returns an error and no result when a read of its transaction fails. The
// sweep reads temp_admins in every statement that selects its records, so a
// hidden table makes its first read fail. The error comes from the first
// statement of the transaction, so the test shows the fail-closed return of
// the sweep and not the text of the later statement that the failure would
// reach.
func TestSweepInactiveFailsClosedWhenARead(t *testing.T) {
	t.Parallel()

	s := openSeededKeepStore(t)

	_, err := s.conn.ExecContext(t.Context(), `ALTER TABLE temp_admins RENAME TO temp_admins_hidden`)
	if err != nil {
		t.Fatalf("hide the temp_admins table: %v", err)
	}

	sw := accesstoken.Sweep{Inactivity: time.Hour, Tokens: true, Accounts: true}
	entry := func(time.Time, string) audit.Entry {
		return audit.Entry{
			At: time.Time{}, Namespace: "", Subject: "", IDPSubject: "", TokenID: "", Action: "", Object: "",
			Version: "", ValuePath: "", ValueCount: nil, Changes: nil, SourceIP: "", UserAgent: "", Channel: "",
			Kind: "", Outcome: "", RequestID: "", ObjectID: "", PrevHash: "", Hash: "", Sequence: 0,
			FenceVersion: 0, PrincipalKind: "", JobID: "", Reason: "", Origin: nil,
		}
	}

	res, err := s.SweepInactive(t.Context(), sw, entry)
	if err == nil {
		t.Fatalf("sweep with a failed read = %+v, nil; want an error", res)
	}

	if len(res.Tokens) != 0 || len(res.Principals) != 0 {
		t.Fatalf("sweep with a failed read returned %+v, want an empty result", res)
	}
}

// errSkippedListFails is the failure of the skipped-list read in
// TestSweepInactiveFailsClosedWhenSkippedListFails.
var errSkippedListFails = errors.New("list skipped break-glass accounts failed for test")

// failingSkippedListDB fails only the list of the skipped break-glass accounts:
// every other statement goes to the wrapped database. The sqlc name of the
// statement is in its first line, so the wrapper matches it without parsing
// the query.
type failingSkippedListDB struct {
	db.DBTX
}

func (f failingSkippedListDB) QueryContext(
	ctx context.Context, query string, args ...any,
) (*sql.Rows, error) {
	if strings.Contains(query, "ListSweepSkippedBreakGlassPrincipals") {
		return nil, errSkippedListFails
	}

	return f.DBTX.QueryContext(ctx, query, args...)
}

// TestSweepInactiveFailsClosedWhenSkippedListFails proves the error return of
// ListSweepSkippedBreakGlassPrincipals alone: the earlier reads succeed, the
// skipped-list read fails, and the sweep returns the error with no result and
// no skipped account. Removing the error return would make the sweep succeed
// with no record for the skipped account, so this test fails without the
// guard.
func TestSweepInactiveFailsClosedWhenSkippedListFails(t *testing.T) {
	t.Parallel()

	s := openSeededKeepStore(t)

	q := db.New(failingSkippedListDB{DBTX: s.conn})
	sw := accesstoken.Sweep{Inactivity: time.Hour, Tokens: true, Accounts: true}

	res, skipped, err := sweepInactive(t.Context(), q, sw)
	if !errors.Is(err, errSkippedListFails) {
		t.Fatalf("sweep with a failed skipped list = %+v, %v; want the skipped-list error", res, err)
	}

	if len(res.Tokens) != 0 || len(res.Principals) != 0 || len(skipped) != 0 {
		t.Fatalf("sweep with a failed skipped list = %+v, %v; want no result and no skipped account",
			res, skipped)
	}
}
