package postgres

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"opendustpan.org/opendustpan/internal/authgate"
	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/notify"
)

// TestNameLockAppendsWaitForTheServerAuditScopeLock proves that each
// name-lock path that appends to the server audit scope takes the advisory
// lock of the scope first. The test holds the lock by hand: a path that does
// not take the lock runs while the hold is open, and its append can then
// read the same last entry as another append. Each case opens a database of
// its own, so no case waits for the lock of another one.
func TestNameLockAppendsWaitForTheServerAuditScopeLock(t *testing.T) {
	t.Parallel()

	cases := []struct {
		start func(t *testing.T, s *Store) <-chan error
		name  string
	}{
		{name: "AddNameFailure appends the entry of a new lock", start: startAddNameFailure},
		{name: "ClearName appends the entry of a clear", start: startClearName},
		{name: "PruneNameLocks appends the entry of a prune", start: startPruneNameLocks},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			s, _ := createLockSetup(t, "acme")
			hold := holdScopeLock(t, s)

			done := tc.start(t, s)

			assertCreateBlocked(t, done, tc.name)
			hold.release(t)
			assertCreateDone(t, done, tc.name)
		})
	}
}

// scopeLockHold is a transaction that holds the advisory lock of the server
// audit scope.
type scopeLockHold struct {
	tx pgx.Tx
}

// holdScopeLock takes the advisory lock of the server audit scope in its own
// transaction, which stays open until release.
func holdScopeLock(t *testing.T, s *Store) scopeLockHold {
	t.Helper()

	tx, err := s.pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin: %v", err)
	}

	hold := scopeLockHold{tx: tx}

	t.Cleanup(func() {
		// A release has ended the transaction already, which is not an error.
		rollbackErr := tx.Rollback(context.Background())
		if rollbackErr != nil && !errors.Is(rollbackErr, pgx.ErrTxClosed) {
			t.Errorf("roll back the hold: %v", rollbackErr)
		}
	})

	if err := takeServerAuditLock(t.Context(), s.queries.WithTx(tx)); err != nil {
		t.Fatalf("take the server audit scope lock: %v", err)
	}

	return hold
}

// release ends the transaction and so frees the lock.
func (h scopeLockHold) release(t *testing.T) {
	t.Helper()

	if err := h.tx.Rollback(t.Context()); err != nil {
		t.Fatalf("release the server audit scope lock: %v", err)
	}
}

// TestServerAuditScopeLockHoldsWithNoLiveSchema proves that the key of the lock
// does not depend on the catalog. A restore swap renames the live schema, and
// current_schema() can then return another name or NULL for a moment. The test
// renames the schemas away while a transaction holds the lock. A second
// transaction must still wait for it.
func TestServerAuditScopeLockHoldsWithNoLiveSchema(t *testing.T) {
	t.Parallel()

	s, _ := createLockSetup(t, "acme")
	hold := holdScopeLock(t, s)
	live := liveSchema(t.Context(), t, s)

	for _, name := range []string{live, live + "_control"} {
		rename := "ALTER SCHEMA " + pgIdent(name) + " RENAME TO " + pgIdent(name+"_away")
		if _, err := s.pool.Exec(t.Context(), rename); err != nil {
			t.Fatalf("rename the schema %s: %v", name, err)
		}
	}

	done := make(chan error, 1)

	go func() { done <- takeServerAuditLock(t.Context(), s.queries) }()

	assertCreateBlocked(t, done, "the second lock")
	hold.release(t)
	assertCreateDone(t, done, "the second lock")
}

// TestServerAuditScopeLockIsOneForEachWayToNameTheSchema proves that the stores
// of one installation take the same lock, however the URL of each one writes the
// search path. The default of the database names a different schema, as the
// default of a role can. A store does not use it.
func TestServerAuditScopeLockIsOneForEachWayToNameTheSchema(t *testing.T) {
	t.Parallel()

	// LIVE stands for the name of the live schema.
	paths := map[string]string{
		"with quotes":                  `"LIVE"`,
		"with a second schema":         `LIVE, public`,
		"with quotes and more spaces":  ` "LIVE" ,  public , pg_catalog`,
		"with the control schema last": `LIVE,"LIVE_control"`,
	}

	for name, path := range paths {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			stores := openWithTwoPaths(t, path)
			hold := holdScopeLock(t, stores[0])
			done := make(chan error, 1)

			go func() { done <- takeServerAuditLock(t.Context(), stores[1].queries) }()

			assertCreateBlocked(t, done, "the lock of the other store")
			hold.release(t)
			assertCreateDone(t, done, "the lock of the other store")
		})
	}
}

// openWithTwoPaths opens two stores on one schema of a new database. The URL of
// the second store writes the search path as path, with the name of the schema
// for LIVE. The options of that URL and the default of the database name a
// different schema.
func openWithTwoPaths(t *testing.T, path string) [2]*Store {
	t.Helper()

	base := membershipURL(t)

	first, err := Open(t.Context(), base)
	if err != nil {
		t.Fatalf("open the first store: %v", err)
	}

	t.Cleanup(first.Close)

	setDefault := `DO $$ BEGIN EXECUTE format('ALTER DATABASE %I SET search_path = elsewhere', current_database()); END $$`
	if _, err = first.pool.Exec(t.Context(), setDefault); err != nil {
		t.Fatalf("set the default of the database: %v", err)
	}

	u, err := url.Parse(base)
	if err != nil {
		t.Fatalf("parse the URL: %v", err)
	}

	q := u.Query()
	q.Set("search_path", strings.ReplaceAll(path, "LIVE", liveSchema(t.Context(), t, first)))
	q.Set("options", "-c search_path=elsewhere")
	// pgx reads a plus sign as it is, not as a space.
	u.RawQuery = strings.ReplaceAll(q.Encode(), "+", "%20")

	other, err := Open(t.Context(), u.String())
	if err != nil {
		t.Fatalf("open the other store: %v", err)
	}

	t.Cleanup(other.Close)

	return [2]*Store{first, other}
}

// TestServerAuditScopeLockNeedsASearchPath proves that a write to the scope
// @server fails on a connection with no search path. The lock has no key there,
// so the write must not continue without it.
func TestServerAuditScopeLockNeedsASearchPath(t *testing.T) {
	t.Parallel()

	s, _ := createLockSetup(t, "acme")
	ran := false

	noPath := func(ctx context.Context, fn func(q *db.Queries) error) error {
		return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, "SELECT set_config('search_path', '', true)"); err != nil {
				return fmt.Errorf("clear the search path: %w", err)
			}

			return fn(s.queries.WithTx(tx))
		})
	}

	err := runServerAuditTx(t.Context(), noPath, func(serverAuditTx) error {
		ran = true

		return nil
	})
	if !errors.Is(err, errNoServerAuditLock) || ran {
		t.Fatalf("error = %v, write ran = %t, want errNoServerAuditLock and no write", err, ran)
	}
}

// startAddNameFailure starts an add that reaches the limit of its rule, so
// the add appends the entry and the alert of a new lock to the server scope.
func startAddNameFailure(t *testing.T, s *Store) <-chan error {
	t.Helper()

	done := make(chan error, 1)

	go func() {
		_, err := s.AddNameFailure(t.Context(), scopeLockFailure())
		done <- err
	}()

	return done
}

// startClearName starts a clear of a name, which appends the entry of the
// clear to the server scope.
func startClearName(t *testing.T, s *Store) <-chan error {
	t.Helper()

	done := make(chan error, 1)

	go func() {
		_, err := s.ClearName(
			t.Context(),
			[]string{authgate.ScopePassword},
			"n1",
			serverScopeEntry("local-user.name-unlocked"),
		)
		done <- err
	}()

	return done
}

// startPruneNameLocks starts a prune of the name counts, which appends the
// entry of the prune to the server scope.
func startPruneNameLocks(t *testing.T, s *Store) <-chan error {
	t.Helper()

	done := make(chan error, 1)

	go func() {
		_, err := s.PruneNameLocks(t.Context(), time.Hour, 1, 1, serverScopeEntry("sign-in.name-locks-pruned"))
		done <- err
	}()

	return done
}

// scopeLockFailure returns a failure that reaches the limit of its rule on
// its first add, so the add appends the records of a new lock.
func scopeLockFailure() authgate.NameFailure {
	return authgate.NameFailure{
		Events: scopeLockEvents(),
		Scope:  authgate.ScopePassword,
		Name:   "n1",
		Sub:    "s",
		Rule:   authgate.LockRule{Limit: 1, LockFor: time.Minute, MaxLockFor: time.Minute, ResetAfter: 0},
	}
}

// scopeLockEvents returns valid records for one add: the entries of a lock
// and of the end of a lock, and the alert of a lock.
func scopeLockEvents() *authgate.LockEvents {
	return &authgate.LockEvents{
		Locked: serverScopeEntry(authgate.ActionNameLocked),
		Ended:  serverScopeEntry(authgate.ActionNameLockEnded),
		Alert: notify.Notification{
			ID:         ident.NewID(notify.IDPrefix),
			Type:       notify.SignInLocked,
			Scope:      notify.ServerScope(),
			Object:     notify.NotificationsObject(notify.ServerScope()),
			ObjectID:   "",
			Subject:    "",
			Agent:      "",
			Severity:   notify.SeverityWarning,
			Summary:    "",
			Links:      nil,
			Attributes: nil,
			Recipients: []notify.Recipient{{Principal: "", Group: "", Admins: true}},
			DedupeKey:  "",
			At:         time.Date(2026, time.November, 14, 12, 0, 0, 0, time.UTC),
			Sequence:   0,
		},
	}
}

// serverScopeEntry returns a valid audit entry of the server scope with the
// action.
func serverScopeEntry(action string) audit.Entry {
	return audit.Entry{
		At:            time.Date(2026, time.November, 14, 12, 0, 0, 0, time.UTC),
		Namespace:     audit.ServerScope,
		Subject:       "server",
		IDPSubject:    "",
		TokenID:       "",
		Action:        action,
		Object:        "name-locks",
		Version:       "",
		ValuePath:     "",
		ValueCount:    nil,
		Changes:       nil,
		SourceIP:      "",
		UserAgent:     "",
		Channel:       audit.ChannelAPI,
		Kind:          audit.KindChange,
		Outcome:       audit.OutcomeSuccess,
		RequestID:     "",
		ObjectID:      "",
		PrevHash:      "",
		Hash:          "",
		Sequence:      0,
		FenceVersion:  0,
		PrincipalKind: "",
		JobID:         "",
		Reason:        "",
		Origin:        nil,
	}
}

// TestAServerScopeAppendWithATakenSequenceFailsClosed proves that the primary
// key of the server scope fails closed. The test appends one entry through the
// normal path, then writes an append with the taken sequence 1 by hand, as one
// that read a stale last entry does when it skips the scope lock. The append
// must be refused, and the stored entries must stay unchanged. The test takes
// no lock, so it does not depend on the lock of the normal path.
func TestAServerScopeAppendWithATakenSequenceFailsClosed(t *testing.T) {
	t.Parallel()

	s, _ := createLockSetup(t, "acme")

	if _, err := s.AppendServer(t.Context(), serverScopeEntry("server:append")); err != nil {
		t.Fatalf("append the first server entry: %v", err)
	}

	sequencesBefore, actionsBefore := serverScopeRows(t, s)

	tx, err := s.pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin: %v", err)
	}

	stale := serverScopeEntry("server:stale")
	stale.Sequence = 1

	_, insertErr := insertPlacedEntry(t.Context(), s.queries.WithTx(tx), stale, "", hashNone)

	rollbackErr := tx.Rollback(t.Context())
	if rollbackErr != nil {
		t.Fatalf("roll back the stale append: %v", rollbackErr)
	}

	if insertErr == nil {
		t.Fatal("an append with the taken sequence 1 was stored, want the primary key to refuse it")
	}

	sequencesAfter, actionsAfter := serverScopeRows(t, s)
	assertServerScopeSequences(t, sequencesAfter, len(sequencesBefore))

	if len(actionsBefore) == 0 {
		t.Fatal("the server scope holds no entry before the stale append")
	}

	if !slices.Equal(actionsBefore, actionsAfter) {
		t.Fatalf("the server scope changed after the refused append: before %q, after %q",
			actionsBefore, actionsAfter)
	}
}

// TestTwoStoresAppendToTheServerScopeInOrder proves that the scope lock orders
// the appends of two stores that share one database. A prune on one store and
// an append on the other start together in every round. Both must succeed in
// every round, and the server scope must keep one gap-free sequence. Without
// the lock of the prune, the two appends can read the same last entry, and one
// fails on the primary key.
func TestTwoStoresAppendToTheServerScopeInOrder(t *testing.T) {
	t.Parallel()

	storeURL := membershipURL(t)

	storeA, err := Open(t.Context(), storeURL)
	if err != nil {
		t.Fatalf("open store A: %v", err)
	}
	t.Cleanup(storeA.Close)

	storeB, err := Open(t.Context(), storeURL)
	if err != nil {
		t.Fatalf("open store B: %v", err)
	}
	t.Cleanup(storeB.Close)

	base, _ := serverScopeRows(t, storeA)

	for round := range raceRounds {
		var (
			wg        sync.WaitGroup
			pruneErr  error
			appendErr error
			start     = make(chan struct{})
		)

		wg.Go(func() {
			<-start

			_, pruneErr = storeA.PruneNameLocks(
				t.Context(), time.Hour, 1, 1, serverScopeEntry("sign-in.name-locks-pruned"),
			)
		})
		wg.Go(func() {
			<-start

			_, appendErr = storeB.AppendServer(t.Context(), serverScopeEntry("server:append"))
		})

		close(start)
		wg.Wait()

		if pruneErr != nil {
			t.Fatalf("prune in round %d: %v", round, pruneErr)
		}

		if appendErr != nil {
			t.Fatalf("append in round %d: %v", round, appendErr)
		}
	}

	sequences, _ := serverScopeRows(t, storeA)
	assertServerScopeSequences(t, sequences, len(base)+2*raceRounds)
}

// serverScopeRows returns the sequence and the action of each entry of the
// server audit scope, oldest first.
func serverScopeRows(t *testing.T, s *Store) ([]int64, []string) {
	t.Helper()

	rows, err := s.pool.Query(t.Context(),
		"SELECT sequence, action FROM audit_entries WHERE namespace = $1 ORDER BY sequence",
		audit.ServerScope.String())
	if err != nil {
		t.Fatalf("read the server audit scope: %v", err)
	}

	defer rows.Close()

	var (
		sequences []int64
		actions   []string
	)

	for rows.Next() {
		var (
			sequence int64
			action   string
		)

		if err := rows.Scan(&sequence, &action); err != nil {
			t.Fatalf("scan a server audit entry: %v", err)
		}

		sequences = append(sequences, sequence)
		actions = append(actions, action)
	}

	if err := rows.Err(); err != nil {
		t.Fatalf("read the server audit scope: %v", err)
	}

	return sequences, actions
}

// assertServerScopeSequences checks that the server scope holds want entries
// with the sequences 1..want, without a gap and without a duplicate.
func assertServerScopeSequences(t *testing.T, sequences []int64, want int) {
	t.Helper()

	if len(sequences) != want {
		t.Fatalf("the server audit scope holds %d entries, want %d", len(sequences), want)
	}

	for i, sequence := range sequences {
		if sequence != int64(i+1) {
			t.Fatalf("the server audit scope holds the sequence %d at position %d, want %d",
				sequence, i, i+1)
		}
	}
}
