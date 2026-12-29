package postgres

import (
	"errors"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/audit/audittest"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// chainTestAt answers the time of the first audit entry of the chain tests.
func chainTestAt() time.Time {
	return time.UnixMilli(1_700_000_000_000).UTC()
}

// chainTestEntry returns entry i of scope ns, for an append.
func chainTestEntry(ns namespace.Name, i int) audit.Entry {
	return audit.Entry{
		At: chainTestAt().Add(time.Duration(i) * time.Second), Namespace: ns,
		Subject: "alice", IDPSubject: "", TokenID: "", Action: "unit:read-secrets",
		Object: "opentofu:acme/prod", ObjectID: "", Version: "", ValuePath: "",
		ValueCount: nil, Changes: nil, SourceIP: "192.0.2.1", UserAgent: "test",
		Channel: audit.ChannelAPI, Kind: audit.KindReveal, Outcome: audit.OutcomeSuccess,
		RequestID: "req", PrevHash: "", Hash: "", Sequence: 0, FenceVersion: 0,
		Reason: "", PrincipalKind: "", JobID: "", Origin: nil,
	}
}

// seedAuditChain makes the namespace acme and appends four chained entries
// to its audit log.
func seedAuditChain(t *testing.T, s *Store) {
	t.Helper()

	seedDriftNamespace(t, s)

	fence := namespace.Fence{Namespace: "acme", FailoverVersion: 1}

	for i := range 4 {
		if _, err := s.Append(t.Context(), fence, chainTestEntry("acme", i)); err != nil {
			t.Fatalf("append entry %d: %v", i, err)
		}
	}
}

// TestCheckStagedAuditChain is the hostile table of the restore check of the
// audit chain. Each case changes the staged rows as a changed backup could,
// and the check must refuse it with backup.ErrCorrupt. The test fails when
// the check, or a guard of the walk that it uses, is removed.
func TestCheckStagedAuditChain(t *testing.T) {
	t.Parallel()

	t.Run("the rows that the store wrote pass", func(t *testing.T) {
		t.Parallel()

		s := openForSavedViews(t)
		seedAuditChain(t, s)

		if err := checkStagedAuditChain(t.Context(), s.pool, currentSchema(t, s)); err != nil {
			t.Fatalf("check = %v, want nil", err)
		}
	})

	otherHash := strings.Repeat("ab", 32)

	for _, tc := range []struct {
		name    string
		updates []string
	}{
		{name: "an altered field", updates: []string{
			`UPDATE audit_entries SET subject = 'mallory' WHERE namespace = 'acme' AND sequence = 2`,
		}},
		{name: "an altered time", updates: []string{
			`UPDATE audit_entries SET at_ms = at_ms + 1 WHERE namespace = 'acme' AND sequence = 3`,
		}},
		{name: "an altered changes text", updates: []string{
			`UPDATE audit_entries SET changes = '[]' WHERE namespace = 'acme' AND sequence = 2`,
		}},
		{name: "an altered hash", updates: []string{
			`UPDATE audit_entries SET hash = '` + otherHash + `' WHERE namespace = 'acme' AND sequence = 2`,
		}},
		{name: "a broken previous hash link", updates: []string{
			`UPDATE audit_entries SET prev_hash = '` + otherHash + `' WHERE namespace = 'acme' AND sequence = 3`,
		}},
		{name: "a removed row", updates: []string{
			`DELETE FROM audit_entries WHERE namespace = 'acme' AND sequence = 2`,
		}},
		{name: "a removed hash", updates: []string{
			`UPDATE audit_entries SET hash = '', prev_hash = '' WHERE namespace = 'acme' AND sequence = 4`,
		}},
		{name: "a scope without a chain while the log never turned it off", updates: []string{
			`UPDATE audit_entries SET hash = '', prev_hash = '' WHERE namespace = 'acme'`,
		}},
		{name: "a row below sequence 1", updates: []string{
			`INSERT INTO audit_entries SELECT * FROM audit_entries WHERE namespace = 'acme' AND sequence = 1`,
		}},
		{name: "a partial agent block", updates: []string{
			`UPDATE audit_entries SET tool = 'x' WHERE namespace = 'acme' AND sequence = 2`,
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			s := openForSavedViews(t)
			seedAuditChain(t, s)

			for _, update := range tc.updates {
				if _, err := s.pool.Exec(t.Context(), rowBelowOne(update)); err != nil {
					t.Fatalf("change the rows: %v", err)
				}
			}

			err := checkStagedAuditChain(t.Context(), s.pool, currentSchema(t, s))
			if !errors.Is(err, backup.ErrCorrupt) {
				t.Fatalf("check = %v, want ErrCorrupt", err)
			}
		})
	}
}

// rowBelowOne turns the copy of a row into a copy at sequence 0, so the
// primary key takes it.
func rowBelowOne(update string) string {
	if !strings.HasPrefix(update, "INSERT INTO audit_entries SELECT") {
		return update
	}

	return "INSERT INTO audit_entries (" + stagedAuditColumns + ") SELECT " +
		strings.Replace(stagedAuditColumns, "namespace, sequence,", "namespace, 0,", 1) +
		" FROM audit_entries WHERE namespace = 'acme' AND sequence = 1"
}

// TestCheckStagedAuditChainAcceptsAScopeAfterTheChainWentOff proves that the
// check takes the state of the chain from the staged log: a scope that began
// after a hashed change to off holds no chain, and it passes. Without the
// change in the log, the same scope fails.
func TestCheckStagedAuditChainAcceptsAScopeAfterTheChainWentOff(t *testing.T) {
	t.Parallel()

	s := openForSavedViews(t)
	seedAuditChain(t, s)

	change := audit.ChainChange{At: chainTestAt().Add(time.Minute), By: "alice", To: audit.ChainStateOff}
	set := audit.ChainSetEntry(chainTestEntry(audit.ServerScope, 0), change)
	if _, err := s.AppendServer(t.Context(), set); err != nil {
		t.Fatalf("append the change: %v", err)
	}

	fences := []namespace.Fence{audit.ServerFence(), {Namespace: "acme", FailoverVersion: 1}}
	if err := audittest.Migrate(t.Context(), s, fences, change); err != nil {
		t.Fatalf("migrate the chain: %v", err)
	}

	beta := namespace.Namespace{
		ID: namespace.NewID(), CreatedAt: chainTestAt(), Name: "beta", PrimaryInstallation: "eu-west",
		FailoverVersion: 1, Overrides: namespace.Overrides{Forced: false, Unlocked: false},
	}
	if err := s.CreateNamespace(t.Context(), beta); err != nil {
		t.Fatalf("create namespace: %v", err)
	}

	fence := namespace.Fence{Namespace: "beta", FailoverVersion: 1}
	// The server append stamps the change with the clock of the store, so
	// the first entry of beta comes after the stored time of the change.
	var setAtMs int64

	const setAt = `SELECT at_ms FROM audit_entries WHERE namespace = '@server' AND action = 'server:set-audit-chain'`
	if err := s.pool.QueryRow(t.Context(), setAt).Scan(&setAtMs); err != nil {
		t.Fatalf("read the time of the change: %v", err)
	}

	first := chainTestEntry("beta", 0)
	first.At = time.UnixMilli(setAtMs).Add(time.Minute).UTC()

	if _, err := s.Append(t.Context(), fence, first); err != nil {
		t.Fatalf("append after the change: %v", err)
	}

	if err := checkStagedAuditChain(t.Context(), s.pool, currentSchema(t, s)); err != nil {
		t.Fatalf("check = %v, want nil", err)
	}

	// The same log without the change and the end entry after it reads as
	// a log whose chain is on, so the scope beta without a chain fails.
	const cut = `DELETE FROM audit_entries WHERE namespace = '@server' AND sequence >=
(SELECT sequence FROM audit_entries WHERE namespace = '@server' AND action = 'server:set-audit-chain')`
	if _, err := s.pool.Exec(t.Context(), cut); err != nil {
		t.Fatalf("remove the change: %v", err)
	}

	err := checkStagedAuditChain(t.Context(), s.pool, currentSchema(t, s))
	if err == nil || !errors.Is(err, backup.ErrCorrupt) || !strings.Contains(err.Error(), `"beta"`) {
		t.Fatalf("check after the cut = %v, want ErrCorrupt for beta", err)
	}
}

// TestCheckStagedRefusesAChangedAuditChain is the restore-level test of
// the check of the audit chain: it calls the whole check of the staged rows.
// It fails when the call of checkStagedAuditChain is removed from
// checkStaged.
func TestCheckStagedRefusesAChangedAuditChain(t *testing.T) {
	t.Parallel()

	s := openForSavedViews(t)
	seedAuditChain(t, s)

	if err := checkStaged(t.Context(), s.pool, currentSchema(t, s), chainTestAt()); err != nil {
		t.Fatalf("check of the rows that the store wrote = %v, want nil", err)
	}

	const change = `UPDATE audit_entries SET outcome = 'denied' WHERE namespace = 'acme' AND sequence = 2`
	if _, err := s.pool.Exec(t.Context(), change); err != nil {
		t.Fatalf("change the row: %v", err)
	}

	err := checkStaged(t.Context(), s.pool, currentSchema(t, s), chainTestAt())
	if err == nil || !errors.Is(err, backup.ErrCorrupt) || !strings.Contains(err.Error(), "audit chain") {
		t.Fatalf("check = %v, want ErrCorrupt of the audit chain", err)
	}
}

// TestCheckStagedAuditChainIdent proves that the audit chain check refuses a
// staging name before it runs a query: the fake querier fails the test on any
// query. The test fails when the check of the name in checkStagedAuditChain
// is removed.
func TestCheckStagedAuditChainIdent(t *testing.T) {
	t.Parallel()

	for _, staging := range []string{"bad-name", "1abc", `x"; DROP TABLE audit_entries; --`, ""} {
		t.Run(staging, func(t *testing.T) {
			t.Parallel()

			err := checkStagedAuditChain(t.Context(), failQuerier{t: t}, staging)
			if !errors.Is(err, backup.ErrCorrupt) {
				t.Fatalf("check of %q = %v, want ErrCorrupt", staging, err)
			}
		})
	}
}

// seedAuditScopes makes the log of three scopes: acme from seedAuditChain,
// @server with three chained entries and a change of the chain to on, and
// the namespace beta with three chained entries.
func seedAuditScopes(t *testing.T, s *Store) {
	t.Helper()

	seedAuditChain(t, s)

	for i := range 3 {
		if _, err := s.AppendServer(t.Context(), chainTestEntry(audit.ServerScope, i)); err != nil {
			t.Fatalf("append server entry %d: %v", i, err)
		}
	}

	change := audit.ChainChange{At: chainTestAt().Add(time.Minute), By: "alice", To: audit.ChainStateOn}
	set := audit.ChainSetEntry(chainTestEntry(audit.ServerScope, 0), change)
	if _, err := s.AppendServer(t.Context(), set); err != nil {
		t.Fatalf("append the change: %v", err)
	}

	beta := namespace.Namespace{
		ID: namespace.NewID(), CreatedAt: chainTestAt(), Name: "beta", PrimaryInstallation: "eu-west",
		FailoverVersion: 1, Overrides: namespace.Overrides{Forced: false, Unlocked: false},
	}
	if err := s.CreateNamespace(t.Context(), beta); err != nil {
		t.Fatalf("create namespace: %v", err)
	}

	fence := namespace.Fence{Namespace: "beta", FailoverVersion: 1}

	for i := range 3 {
		if _, err := s.Append(t.Context(), fence, chainTestEntry("beta", i)); err != nil {
			t.Fatalf("append beta entry %d: %v", i, err)
		}
	}
}

// TestCheckStagedAuditChainWalksEachScope proves that the check walks every
// scope of the staged log, @server too: a changed row in any one scope
// refuses the backup, and the error names that scope. The test fails when
// the check skips a scope.
func TestCheckStagedAuditChainWalksEachScope(t *testing.T) {
	t.Parallel()

	t.Run("the rows that the store wrote pass", func(t *testing.T) {
		t.Parallel()

		s := openForSavedViews(t)
		seedAuditScopes(t, s)

		if err := checkStagedAuditChain(t.Context(), s.pool, currentSchema(t, s)); err != nil {
			t.Fatalf("check = %v, want nil", err)
		}
	})

	for _, scope := range []string{"@server", "acme", "beta"} {
		t.Run(scope, func(t *testing.T) {
			t.Parallel()

			s := openForSavedViews(t)
			seedAuditScopes(t, s)

			const change = `UPDATE audit_entries SET subject = 'mallory' WHERE namespace = $1 AND sequence = 2`
			if _, err := s.pool.Exec(t.Context(), change, scope); err != nil {
				t.Fatalf("change the row: %v", err)
			}

			err := checkStagedAuditChain(t.Context(), s.pool, currentSchema(t, s))
			if err == nil || !errors.Is(err, backup.ErrCorrupt) || !strings.Contains(err.Error(), `"`+scope+`"`) {
				t.Fatalf("check = %v, want ErrCorrupt for %q", err, scope)
			}
		})
	}
}

// TestCheckStagedAuditChainRefusesAMalformedChainChange proves that a
// change of the chain that does not read as an entry refuses the backup as
// corrupt, before any scope is walked. A read error would let the restore
// try again with the same backup.
func TestCheckStagedAuditChainRefusesAMalformedChainChange(t *testing.T) {
	t.Parallel()

	s := openForSavedViews(t)
	seedAuditScopes(t, s)

	const change = `UPDATE audit_entries SET tool = 'x'
WHERE namespace = '@server' AND action = 'server:set-audit-chain'`
	if _, err := s.pool.Exec(t.Context(), change); err != nil {
		t.Fatalf("change the row: %v", err)
	}

	err := checkStagedAuditChain(t.Context(), s.pool, currentSchema(t, s))
	if err == nil || !errors.Is(err, backup.ErrCorrupt) || !strings.Contains(err.Error(), "chain change") {
		t.Fatalf("check = %v, want ErrCorrupt of the chain change", err)
	}
}
