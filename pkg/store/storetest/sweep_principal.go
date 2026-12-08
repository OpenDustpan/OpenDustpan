package storetest

import (
	"bytes"
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/authgate"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/principal"
)

// SweepPrincipalStore is the store that RunSweepPrincipal needs: the append
// and the read of the server audit entries, the durable operations that keep
// the run record of a sweep, and the counts of the lockout by name, whose
// prune appends its own audit entry.
type SweepPrincipalStore interface {
	audit.ServerStore
	audit.EntryReader
	authgate.NameLockCounter
	// DurableOperationsPort returns the store of the durable operations on
	// the same database.
	DurableOperationsPort() durable.Store
}

// SweepPrincipalFactory returns a fresh, empty store for one subtest of
// RunSweepPrincipal.
type SweepPrincipalFactory func(t *testing.T) SweepPrincipalStore

// sweepPrincipalKind is the operation kind of the run record case.
const sweepPrincipalKind durable.Kind = "sweep-principal-kind"

// RunSweepPrincipal checks that the store keeps the subject that a sweep
// gives it. The store writes the audit entry and the run record of a sweep
// with that subject, and never replaces it with the server scope or another
// subject. Each case sends its input straight to the store, as if the
// housekeeping service had failed to set the subject.
func RunSweepPrincipal(t *testing.T, newStore SweepPrincipalFactory) {
	t.Helper()

	cases := []struct {
		test func(t *testing.T, s SweepPrincipalStore)
		name string
	}{
		{name: "server entry of each purpose keeps its subject", test: testSweepEntryKeepsSubject},
		{name: "denied entry keeps its subject and outcome", test: testSweepDeniedEntryKeepsSubject},
		{name: "entry with no subject is refused", test: testSweepEntryNoSubject},
		{name: "name count prune entry keeps its subject", test: testSweepPruneEntryKeepsSubject},
		{name: "run record keeps the principal", test: testSweepRunRecordKeepsPrincipal},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tc.test(t, newStore(t))
		})
	}
}

// sweepEntry returns a valid server entry of a sweep that subject ran, with
// outcome.
func sweepEntry(subject string, outcome audit.Outcome) audit.Entry {
	return audit.Entry{
		At: now(), Namespace: audit.ServerScope, Subject: subject, IDPSubject: "", TokenID: "",
		Action: "server:sweep", Object: "sweep", Version: "", ValuePath: "", ValueCount: nil, Changes: nil,
		SourceIP: "", UserAgent: "", Channel: audit.ChannelAPI, Kind: audit.KindChange, Outcome: outcome, RequestID: "",
		ObjectID: "", PrevHash: "", Hash: "", Sequence: 0, FenceVersion: 0, Reason: "sweep run",
		PrincipalKind: audit.PrincipalKindService, JobID: "", Origin: nil,
	}
}

// newestServerEntry returns the newest entry of the server scope of s.
func newestServerEntry(t *testing.T, s SweepPrincipalStore) audit.Entry {
	t.Helper()

	e, found, err := s.LastEntry(t.Context(), audit.ServerScope)
	if err != nil {
		t.Fatalf("read the newest server entry: %v", err)
	}

	if !found {
		t.Fatal("the server scope holds no entry")
	}

	return e
}

// checkSweepSubject fails t when got does not name want, or names the server
// scope.
func checkSweepSubject(t *testing.T, got audit.Entry, want string) {
	t.Helper()

	if got.Subject != want || got.Subject == string(audit.ServerScope) {
		t.Fatalf("stored subject = %q, want %q", got.Subject, want)
	}

	if got.PrincipalKind != audit.PrincipalKindService {
		t.Fatalf("stored principal kind = %q, want %q", got.PrincipalKind, audit.PrincipalKindService)
	}
}

// testSweepEntryKeepsSubject appends one server entry for each housekeeping
// purpose, and reads back the subject of each from the store.
func testSweepEntryKeepsSubject(t *testing.T, s SweepPrincipalStore) {
	t.Helper()

	for _, purpose := range principal.HousekeepingPurposes() {
		subject := principal.Housekeeping(purpose).Subject

		stored, err := s.AppendServer(t.Context(), sweepEntry(subject, audit.OutcomeSuccess))
		if err != nil {
			t.Fatalf("append the entry of %s: %v", purpose.Name(), err)
		}

		checkSweepSubject(t, stored, subject)
		checkSweepSubject(t, newestServerEntry(t, s), subject)
	}
}

// testSweepDeniedEntryKeepsSubject appends the denial of a sweep, and reads
// back its subject and its outcome.
func testSweepDeniedEntryKeepsSubject(t *testing.T, s SweepPrincipalStore) {
	t.Helper()

	purpose, ok := principal.HousekeepingPurposeNamed("artifact-sweep")
	if !ok {
		t.Fatal("no housekeeping purpose artifact-sweep")
	}

	subject := principal.Housekeeping(purpose).Subject

	if _, err := s.AppendServer(t.Context(), sweepEntry(subject, audit.OutcomeDenied)); err != nil {
		t.Fatalf("append the denial: %v", err)
	}

	got := newestServerEntry(t, s)
	checkSweepSubject(t, got, subject)

	if got.Outcome != audit.OutcomeDenied {
		t.Fatalf("stored outcome = %q, want %q", got.Outcome, audit.OutcomeDenied)
	}
}

// testSweepEntryNoSubject sends an entry with no subject. The store refuses
// it and writes no entry in its place, also not one with the server as the
// subject.
func testSweepEntryNoSubject(t *testing.T, s SweepPrincipalStore) {
	t.Helper()

	before, _, err := s.LastEntry(t.Context(), audit.ServerScope)
	if err != nil {
		t.Fatalf("read the newest server entry: %v", err)
	}

	if _, appendErr := s.AppendServer(t.Context(), sweepEntry("", audit.OutcomeSuccess)); !errors.Is(
		appendErr, audit.ErrInvalidEntry,
	) {
		t.Fatalf("append an entry with no subject: err = %v, want %v", appendErr, audit.ErrInvalidEntry)
	}

	after, _, err := s.LastEntry(t.Context(), audit.ServerScope)
	if err != nil {
		t.Fatalf("read the newest server entry: %v", err)
	}

	if after.Sequence != before.Sequence {
		t.Fatalf("newest server sequence = %d after a refused append, want %d", after.Sequence, before.Sequence)
	}
}

// testSweepPruneEntryKeepsSubject runs one batch of the prune of the name
// counts with the entry of the principal name-lock-prune. The store appends
// the entry of the batch in its own transaction, with that subject.
func testSweepPruneEntryKeepsSubject(t *testing.T, s SweepPrincipalStore) {
	t.Helper()

	purpose, ok := principal.HousekeepingPurposeNamed("name-lock-prune")
	if !ok {
		t.Fatal("no housekeeping purpose name-lock-prune")
	}

	subject := principal.Housekeeping(purpose).Subject

	if _, err := s.PruneNameLocks(t.Context(), time.Hour, 1, 1, sweepEntry(subject, audit.OutcomeSuccess)); err != nil {
		t.Fatalf("prune the name counts: %v", err)
	}

	checkSweepSubject(t, newestServerEntry(t, s), subject)
}

// testSweepRunRecordKeepsPrincipal records the step of a sweep run with a
// result that names its principal, and reads back the same bytes.
func testSweepRunRecordKeepsPrincipal(t *testing.T, st SweepPrincipalStore) {
	t.Helper()

	ctx := t.Context()
	s := st.DurableOperationsPort()
	result := []byte(`{"principal":"housekeeping:artifact-sweep","deleted":0}`)

	req := durable.StartRequest{Key: "sweep-principal", Kind: sweepPrincipalKind, Version: 0, Input: nil}
	if _, _, err := s.Start(ctx, req); err != nil {
		t.Fatalf("start the run: %v", err)
	}

	op, err := s.Claim(ctx, durable.ClaimRequest{
		Owner: "instance-a", Kinds: []durable.Kind{sweepPrincipalKind}, MaxVersions: nil, Lease: time.Hour,
		TakeCanceled: false,
	})
	if err != nil {
		t.Fatalf("claim the run: %v", err)
	}

	if recordErr := s.RecordStep(ctx, op.Claim.Step("sweep"), result); recordErr != nil {
		t.Fatalf("record the step: %v", recordErr)
	}

	got, err := s.Get(ctx, op.ID)
	if err != nil {
		t.Fatalf("get the run: %v", err)
	}

	if len(got.Steps) != 1 || !bytes.Equal(got.Steps[0].Result, result) {
		t.Fatalf("run record steps = %+v, want one step with %s", got.Steps, result)
	}
}
