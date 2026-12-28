package selfservicestore_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/policy"
	"opendustpan.org/opendustpan/internal/selfservice"
	"opendustpan.org/opendustpan/internal/store/selfservicestore"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// permissiveTx is a selfservicestore.RequestTx whose database takes every write
// and finds the same request for every unit. A test with it sees only the
// checks of the shared code, as if each check of the SQL failed. A method that
// it does not set panics.
type permissiveTx struct {
	selfservicestore.RequestTx

	req   selfservicestore.RequestRow
	rev   selfservicestore.RevisionRow
	wrote bool
}

func (*permissiveTx) Now(context.Context) (time.Time, error) {
	return time.UnixMilli(1_700_000_000_000).UTC(), nil
}

func (p *permissiveTx) Request(
	context.Context, selfservice.RequestRef,
) (selfservicestore.RequestRow, bool, error) {
	return p.req, true, nil
}

func (p *permissiveTx) RequestByID(
	context.Context, namespace.Name, string,
) (selfservicestore.RequestRow, bool, error) {
	return p.req, true, nil
}

func (p *permissiveTx) RequestOfUnit(
	context.Context, identity.Object,
) (selfservicestore.RequestRow, bool, error) {
	return p.req, true, nil
}

func (p *permissiveTx) Revision(context.Context, string, int64) (selfservicestore.RevisionRow, bool, error) {
	return p.rev, true, nil
}

func (p *permissiveTx) UpdateRequest(context.Context, *selfservicestore.RequestRow) (bool, error) {
	p.wrote = true

	return true, nil
}

func (p *permissiveTx) UpdateRevision(context.Context, *selfservicestore.RevisionRow) (bool, error) {
	p.wrote = true

	return true, nil
}

func (*permissiveTx) VersionExists(context.Context, selfservice.BlueprintRef, int64) (bool, error) {
	return true, nil
}

func (*permissiveTx) UnitExists(context.Context, identity.Object) (bool, error) { return true, nil }

func (*permissiveTx) FinalJob(context.Context, namespace.Name, string) (job.ID, error) {
	return "", nil
}

func (*permissiveTx) Append(context.Context, []audit.Entry) error { return nil }

// permissiveRunner runs each function with tx and checks no fence. A nil tx
// fails the call, so a test sees that a check comes before the transaction.
type permissiveRunner struct {
	tx *permissiveTx
}

var errOpened = errors.New("the store opened a transaction")

func (r permissiveRunner) Write(
	_ context.Context, _ namespace.Fence, fn func(selfservicestore.RequestTx) error,
) error {
	if r.tx == nil {
		return errOpened
	}

	return fn(r.tx)
}

func (r permissiveRunner) WriteUnit(
	ctx context.Context, fence namespace.Fence, fn func(selfservicestore.RequestTx) error,
) error {
	return r.Write(ctx, fence, fn)
}

func (r permissiveRunner) Read(ctx context.Context, fn func(selfservicestore.RequestTx) error) error {
	return r.Write(ctx, namespace.Fence{Namespace: "", FailoverVersion: 0}, fn)
}

func layerRef() selfservice.RequestRef {
	return selfservice.RequestRef{Namespace: "payments", Blueprint: "postgres", Name: "orders-db"}
}

func layerFence() namespace.Fence {
	return namespace.Fence{Namespace: "payments", FailoverVersion: 1}
}

func layerSubmission() *selfservice.Submission {
	var s selfservice.Submission

	s.Request.Ref, s.Request.UnitName = layerRef(), "databases/orders-db"
	s.Revision.Origin, s.Revision.Operation = selfservice.OriginAPI, selfservice.OperationCreate
	s.Revision.Decision.Effect, s.Revision.BlueprintVersion = policy.EffectAllow, 1
	s.Revision.Deadline = time.UnixMilli(1_800_000_000_000).UTC()
	s.Revision.Document = selfservice.Document{
		Blueprint: selfservice.BlueprintPin{Name: "postgres", Version: 1}, Ensure: "", Home: nil,
		Inputs: map[string]json.RawMessage{}, Name: "orders-db", Namespace: "payments", SchemaVersion: 1,
	}

	s.Audit = layerEntries()

	return &s
}

func layerEntries() []audit.Entry {
	var e audit.Entry

	e.At, e.Namespace, e.Subject = time.UnixMilli(1_700_000_000_000).UTC(), "payments", "alice"
	e.Action, e.Object = string(selfservice.ActionSelfServiceRequest), "payments/postgres"
	e.Channel, e.Kind, e.Outcome = audit.ChannelAPI, audit.KindChange, audit.OutcomeSuccess

	return []audit.Entry{e}
}

// TestRequestStoreChecksSubmitsBeforeTheTransaction proves that the check of the
// submission alone stops a hostile submit, with no help from the check of the
// rows or from the database.
func TestRequestStoreChecksSubmitsBeforeTheTransaction(t *testing.T) {
	t.Parallel()

	store := selfservicestore.NewRequestStore(permissiveRunner{tx: nil})

	if _, _, err := store.Submit(t.Context(), layerSubmission(), layerFence()); !errors.Is(err, errOpened) {
		t.Fatalf("Submit(valid) = %v, want a transaction", err)
	}

	for _, tc := range []struct {
		change func(s *selfservice.Submission)
		name   string
	}{
		{func(s *selfservice.Submission) { s.Revision.Document.Name = "other" }, "a document of another request"},
		{func(s *selfservice.Submission) { s.Revision.Deadline = time.Time{} }, "no deadline"},
	} {
		s := layerSubmission()
		tc.change(s)

		if _, _, err := store.Submit(t.Context(), s, layerFence()); !errors.Is(err, selfservice.ErrInvalid) {
			t.Errorf("Submit(%s) = %v, want ErrInvalid", tc.name, err)
		}
	}
}

func layerTx(state selfservice.RevisionState) *permissiveTx {
	const document = `{"blueprint":{"name":"postgres","version":1},"inputs":{},"name":"orders-db",` +
		`"namespace":"payments","schemaVersion":1}`

	return &permissiveTx{
		RequestTx: nil,
		req: selfservicestore.RequestRow{
			Namespace:       "payments",
			ID:              "req-1",
			Blueprint:       "postgres",
			Name:            "orders-db",
			HomeJSON:        `{"kind":"opendustpan"}`,
			Ensure:          "",
			UnitName:        "databases/orders-db",
			UnitTool:        "",
			UnitID:          "",
			UnitCurrentName: "",
			UnitRevision:    0,
			QuotaScopesJSON: "[]",
			LastRevision:    1,
			AppliedRevision: 0,
			Version:         1,
			CreatedAtMs:     1,
			UpdatedAtMs:     1,
		},
		rev: selfservicestore.RevisionRow{
			Namespace: "payments", Blueprint: "postgres", Name: "orders-db", RequestID: "req-1",
			Origin: string(selfservice.OriginGit), State: string(state), Operation: string(selfservice.OperationUpdate),
			GitCommit: "c0ffee", JobID: "", SubmittedBy: "alice", Agent: "", Reason: "", ReservationID: "",
			DocumentJSON: document, RecordJSON: `{"decision":{"effect":"allow"}}`, Number: 1, BlueprintVersion: 1,
			KeyID: "k1", JobVersion: 0, DeadlineAtMs: 1_700_003_600_000, CreatedAtMs: 1, UpdatedAtMs: 1,
		},
		wrote: false,
	}
}

// TestGetByIDChecksTheRow proves that the shared code alone refuses a row of
// another namespace or of another request, as if the query had no condition,
// and that a text that is no request ID opens no transaction.
func TestGetByIDChecksTheRow(t *testing.T) {
	t.Parallel()

	store := selfservicestore.NewRequestStore(permissiveRunner{tx: layerTx(selfservice.StateRunning)})

	if got, err := store.GetByID(t.Context(), "payments", "req-1"); err != nil || got.ID != "req-1" {
		t.Fatalf("GetByID() = %+v, %v, want the request", got, err)
	}

	for _, tc := range []struct {
		name string
		ns   namespace.Name
		id   selfservice.RequestID
	}{
		{"another namespace", "other", "req-1"},
		{"another request", "payments", "req-2"},
	} {
		if _, err := store.GetByID(t.Context(), tc.ns, tc.id); !errors.Is(err, selfservice.ErrNotFound) {
			t.Errorf("GetByID(%s) = %v, want ErrNotFound", tc.name, err)
		}
	}

	closed := selfservicestore.NewRequestStore(permissiveRunner{tx: nil})
	for _, id := range []selfservice.RequestID{"", "req-", "req-1/2", "req-%", "x"} {
		if _, err := closed.GetByID(t.Context(), "payments", id); !errors.Is(err, selfservice.ErrNotFound) {
			t.Errorf("GetByID(%q) = %v, want ErrNotFound and no transaction", id, err)
		}
	}
}

// TestRequestStoreChecksTheUnitRevision proves that the shared code alone refuses
// a row whose unit and unit revision do not agree.
func TestRequestStoreChecksTheUnitRevision(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		id string
		n  int64
		ok bool
	}{
		{"", 0, true},
		{"ws-1", 1, true},
		{"", 1, false},
		{"ws-1", 0, false},
		{"ws-1", 2, false},
		{"ws-1", -1, false},
	} {
		tx := layerTx(selfservice.StateRunning)
		tx.req.UnitID, tx.req.UnitRevision = tc.id, tc.n

		if tc.id != "" {
			tx.req.UnitTool = "opentofu"
			tx.req.UnitName = "databases-orders-db"
		}

		_, err := selfservicestore.NewRequestStore(permissiveRunner{tx: tx}).GetByID(t.Context(), "payments", "req-1")
		if (err == nil) != tc.ok {
			t.Errorf("GetByID(unit %q of revision %d) = %v, want ok %v", tc.id, tc.n, err, tc.ok)
		}
	}
}

// TestRequestStoreExtendRefusesAnEndedRevision proves that the shared code alone
// refuses a new deadline of a terminal revision. The update has the same guard
// in its WHERE clause.
func TestRequestStoreExtendRefusesAnEndedRevision(t *testing.T) {
	t.Parallel()

	for state, want := range map[selfservice.RevisionState]error{
		selfservice.StateRunning: nil, selfservice.StateFailed: selfservice.ErrFinished,
	} {
		tx := layerTx(state)
		_, err := selfservicestore.NewRequestStore(permissiveRunner{tx: tx}).Extend(t.Context(),
			selfservice.DeadlineChange{
				Ref: layerRef(), Deadline: time.UnixMilli(1_900_000_000_000).UTC(), Number: 1, Version: 1,
			}, layerFence(), layerEntries())

		if !errors.Is(err, want) || tx.wrote != (want == nil) {
			t.Errorf("Extend(%s) = %v and wrote %v, want %v", state, err, tx.wrote, want)
		}
	}
}

// layerWrite is a state write that applies the revision of layerTx.
func layerWrite(t *testing.T) selfservice.StateWrite {
	t.Helper()

	u, err := identity.UnitObject("opentofu", "payments", "databases/orders-db")
	if err != nil {
		t.Fatalf("unit reference: %v", err)
	}

	return selfservice.StateWrite{
		Unit:          u.WithUnitID("ws-1"),
		Version:       "sv-1",
		Job:           "job-1",
		Subject:       "runner-1",
		PrincipalKind: audit.PrincipalKindWorkload,
		Credential:    identity.CredentialJobToken,
		TokenID:       "", Bootstrap: false,
		Succeeded: true,
		Owned:     true,
	}
}

// noTx is a transaction whose every method panics.
type noTx struct{ selfservicestore.RequestTx }

// TestStateMarkerMakesNoRoundTrip proves that a state write that can apply no
// revision never uses the transaction: a unit with no request, a person, and an
// apply that did not succeed.
func TestStateMarkerMakesNoRoundTrip(t *testing.T) {
	t.Parallel()

	for name, edit := range map[string]func(w *selfservice.StateWrite){
		"a unit with no request": func(w *selfservice.StateWrite) { w.Owned = false },
		"no job":                 func(w *selfservice.StateWrite) { w.Job = "" },
		"no job token":           func(w *selfservice.StateWrite) { w.Credential = identity.CredentialTrustToken },
		"a failed apply":         func(w *selfservice.StateWrite) { w.Succeeded = false },
	} {
		w := layerWrite(t)
		edit(&w)

		marker := selfservicestore.NewStateMarker(noTx{RequestTx: nil}, layerFence())
		if applied, err := marker.MarkApplied(t.Context(), &w); err != nil || applied {
			t.Errorf("MarkApplied(%s) = %v, %v, want no mark", name, applied, err)
		}
	}
}

// TestStateMarkerChecksAlone proves that the shared code alone refuses a
// hostile state write, when the database finds a request for each unit and
// takes each write.
func TestStateMarkerChecksAlone(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		edit  func(w *selfservice.StateWrite)
		want  error
		name  string
		job   string
		state selfservice.RevisionState
		mark  bool
	}{
		{func(*selfservice.StateWrite) {}, nil, "its own job", "job-1", selfservice.StateRunning, true},
		{func(*selfservice.StateWrite) {}, nil, "another job", "job-2", selfservice.StateRunning, false},
		{func(*selfservice.StateWrite) {}, nil, "no job of the revision", "", selfservice.StateAwaitingState, false},
		{func(*selfservice.StateWrite) {}, nil, "an ended revision", "job-1", selfservice.StateFailed, false},
		{
			func(w *selfservice.StateWrite) { w.Unit = w.Unit.WithUnitID("") },
			selfservice.ErrInvalid, "no unit ID", "job-1", selfservice.StateRunning, false,
		},
		{
			func(w *selfservice.StateWrite) { w.Unit = identity.NamespaceObject("billing").WithUnitID("ws-1") },
			namespace.ErrFenced, "another namespace", "job-1", selfservice.StateRunning, false,
		},
	} {
		tx := layerTx(tc.state)
		tx.rev.JobID = tc.job
		w := layerWrite(t)
		tc.edit(&w)

		applied, err := selfservicestore.NewStateMarker(tx, layerFence()).MarkApplied(t.Context(), &w)
		if !errors.Is(err, tc.want) || applied != tc.mark || tx.wrote != tc.mark {
			t.Errorf("MarkApplied(%s) = %v, %v and wrote %v, want %v, %v", tc.name, applied, err, tx.wrote,
				tc.mark, tc.want)
		}
	}
}

// endedTx is a permissiveTx whose every start key has an operation that ended.
type endedTx struct{ *permissiveTx }

func (endedTx) Start(context.Context, durable.StartRequest) (durable.Operation, error) {
	var op durable.Operation

	op.State = durable.StateSucceeded

	return op, nil
}

func (endedTx) InFlight(context.Context) ([]selfservicestore.InFlightRow, error) {
	return []selfservicestore.InFlightRow{{Ref: layerRef(), Number: 1, Version: 1}}, nil
}

func (endedTx) CountInFlight(context.Context, namespace.Name) (int64, error) { return 0, nil }

func (endedTx) InsertRevision(context.Context, *selfservicestore.RevisionRow) error { return nil }

type endedRunner struct{ permissiveRunner }

func (r endedRunner) Write(_ context.Context, _ namespace.Fence, fn func(selfservicestore.RequestTx) error) error {
	return fn(endedTx{permissiveTx: r.tx})
}

// TestRequestStoreRefusesAnEndedOperation proves that the store refuses an
// operation that ended, as if a random key had an earlier operation.
func TestRequestStoreRefusesAnEndedOperation(t *testing.T) {
	t.Parallel()

	s := layerSubmission()
	s.Request.Version, s.Request.Home.Kind = 1, selfservice.HomeOpenDustpan

	store := selfservicestore.NewRequestStore(endedRunner{permissiveRunner{tx: layerTx(selfservice.StateFailed)}})
	if _, _, err := store.Submit(t.Context(), s, layerFence()); !errors.Is(err, durable.ErrFinished) {
		t.Errorf("Submit(an ended start operation) = %v, want durable.ErrFinished", err)
	}

	tx := layerTx(selfservice.StateRunning)
	tx.rev.Operation = string(selfservice.OperationCreate)

	if err := selfservicestore.EndRestored(t.Context(), endedTx{tx}, "rst-1"); !errors.Is(err, durable.ErrFinished) {
		t.Errorf("EndRestored(an ended quota operation) = %v, want durable.ErrFinished", err)
	}
}

var errAppend = errors.New("the audit log takes no entry")

// noAuditTx is an endedTx whose operations run and whose audit log fails.
type noAuditTx struct{ endedTx }

func (noAuditTx) Start(context.Context, durable.StartRequest) (durable.Operation, error) {
	var op durable.Operation

	op.State = durable.StatePending

	return op, nil
}

func (noAuditTx) Append(context.Context, []audit.Entry) error { return errAppend }

// TestFailedEntryFailsTheWrite proves that a failure of the audit entry reaches
// the caller, which then rolls the state write or the restore back.
func TestFailedEntryFailsTheWrite(t *testing.T) {
	t.Parallel()

	tx := layerTx(selfservice.StateRunning)
	tx.rev.JobID = "job-1"
	w := layerWrite(t)
	marker := selfservicestore.NewStateMarker(noAuditTx{endedTx{tx}}, layerFence())

	if applied, err := marker.MarkApplied(t.Context(), &w); !errors.Is(err, errAppend) || applied {
		t.Errorf("MarkApplied(no audit log) = %v, %v, want the error of the audit log", applied, err)
	}

	restored := noAuditTx{endedTx{layerTx(selfservice.StateRunning)}}
	if err := selfservicestore.EndRestored(t.Context(), restored, ""); !errors.Is(err, errAppend) {
		t.Errorf("EndRestored(no audit log) = %v, want the error of the audit log", err)
	}
}

// The JSON of the record of layerRecord around its one reason.
const recordHead, recordTail = `{"decision":{"effect":"allow","reasons":["`, `"]}}`

// maxSubmitRecord is the longest record of a submit: 1 MiB without the room of
// 64 KiB for the failures of the end and of 12 KiB for how it was applied.
const maxSubmitRecord = 1<<20 - 64<<10 - 12<<10

// TestEachRecordCanEnd proves that a revision with the largest record of a
// submit still ends, with the largest failures and in a restore: one such
// revision must not stay in flight or fail the restore of the installation.
func TestEachRecordCanEnd(t *testing.T) {
	t.Parallel()

	largest := func() *permissiveTx { return recordTx(maxSubmitRecord) }

	if err := selfservicestore.EndRestored(t.Context(), endedTx{largest()}, "rst-1"); err != nil {
		t.Errorf("EndRestored(the largest record) = %v, want nil", err)
	}

	hostile := selfservice.Failure{Input: "", Code: selfservice.FailurePolicy, Message: strings.Repeat("\x01", 1<<20)}
	change := selfservice.RevisionChange{
		Ref:        layerRef(),
		To:         selfservice.StateFailed,
		Job:        "",
		JobVersion: 0,
		Reason:     "failed",
		Applied:    nil,
		Provision:  nil,
		Failures:   slices.Repeat([]selfservice.Failure{hostile}, 100),
		Unit:       identity.Object{},
		Number:     1,
		Version:    1,
	}

	_, err := selfservicestore.NewRequestStore(permissiveRunner{tx: largest()}).
		Change(t.Context(), change, layerFence(), layerEntries())
	if err != nil {
		t.Errorf("Change(the largest record, the largest failures) = %v, want nil", err)
	}
}

func recordTx(size int) *permissiveTx {
	tx := layerTx(selfservice.StateRunning)
	tx.rev.RecordJSON = recordHead + strings.Repeat("a", size-len(recordHead)-len(recordTail)) + recordTail

	return tx
}

// TestEachRecordCanBeApplied proves that a revision whose record also holds the
// largest failures takes the largest facts of its apply. The JSON writes the byte
// < as six bytes, which is the most for a text of the facts: the safe form of a
// subject with a control character is a shorter one, and an ID takes none.
func TestEachRecordCanBeApplied(t *testing.T) {
	t.Parallel()

	for _, char := range []string{"<", "\x01"} {
		applied, err := selfservice.NewApplied(selfservice.AppliedFacts{
			Version:       strings.Repeat("<", selfservice.MaxAppliedIDBytes),
			Subject:       strings.Repeat(char, selfservice.MaxAppliedSubjectBytes),
			PrincipalKind: identity.KindWorkload, Credential: identity.CredentialJobToken,
			TokenID: strings.Repeat("<", selfservice.MaxAppliedIDBytes), Bootstrap: false,
			Job: job.ID(strings.Repeat("<", audit.MaxJobIDLen)), NoWrite: false,
		})
		if err != nil {
			t.Fatalf("NewApplied(the largest facts) = %v, want nil", err)
		}

		e := layerEntries()
		e[0].Changes = applied.Changes()

		_, err = selfservicestore.NewRequestStore(permissiveRunner{tx: recordTx(maxSubmitRecord + 64<<10)}).
			Change(t.Context(), selfservice.RevisionChange{
				Ref:        layerRef(),
				To:         selfservice.StateApplied,
				Job:        applied.Facts().Job,
				JobVersion: 1,
				Reason:     "",
				Failures:   nil,
				Applied:    applied, Provision: nil,
				Unit:    identity.Object{},
				Number:  1,
				Version: 1,
			}, layerFence(), e)
		if err != nil {
			t.Errorf("Change(the largest record, the largest facts) = %v, want nil", err)
		}
	}
}

// TestAppliedFactsAreCheckedFirst proves that the change and the submit refuse
// facts that do not fit, and do not rely on the check of the row before its
// write. An operation that ended would give another error after the check.
func TestAppliedFactsAreCheckedFirst(t *testing.T) {
	t.Parallel()

	tx := layerTx(selfservice.StateRunning)
	tx.rev.Operation = string(selfservice.OperationCreate)

	_, err := selfservicestore.NewRequestStore(txRunner{endedTx{tx}}).
		Change(t.Context(), selfservice.RevisionChange{
			Ref: layerRef(), To: selfservice.StateApplied, Job: "", JobVersion: 0, Reason: "", Failures: nil,
			Applied: nil, Provision: nil, Unit: identity.Object{}, Number: 1, Version: 1,
		}, layerFence(), layerEntries())
	if !errors.Is(err, selfservice.ErrInvalid) {
		t.Errorf("Change(applied with no facts) = %v, want ErrInvalid", err)
	}

	applied, err := selfservice.NewApplied(selfservice.AppliedFacts{
		Version:       "",
		Subject:       "",
		PrincipalKind: "",
		Credential:    "",
		TokenID:       "",
		Bootstrap:     false,
		Job:           "job-1",
		NoWrite:       true,
	})
	if err != nil {
		t.Fatalf("NewApplied() = %v, want nil", err)
	}

	s := layerSubmission()
	s.Request.Version, s.Request.Home.Kind = 1, selfservice.HomeOpenDustpan
	s.Revision.Operation, s.Revision.Applied = selfservice.OperationUpdate, applied

	_, _, err = selfservicestore.NewRequestStore(txRunner{endedTx{layerTx(selfservice.StateFailed)}}).
		Submit(t.Context(), s, layerFence())
	if !errors.Is(err, selfservice.ErrInvalid) || !strings.Contains(err.Error(), "a new revision has") {
		t.Errorf("Submit(an applied revision) = %v, want the refusal of a new revision", err)
	}
}

// TestSubmitLeavesRoomForItsEnd proves that a submit cannot use the room of
// the record that the end of the revision needs.
func TestSubmitLeavesRoomForItsEnd(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		want error
		size int
	}{
		"the largest record":      {nil, maxSubmitRecord},
		"one byte more":           {selfservice.ErrLimit, maxSubmitRecord + 1},
		"in the last KiB":         {selfservice.ErrLimit, 1<<20 - 512},
		"the limit of the column": {selfservice.ErrLimit, 1 << 20},
	} {
		s := layerSubmission()
		s.Request.Version, s.Request.Home.Kind = 1, selfservice.HomeOpenDustpan
		s.Revision.Operation = selfservice.OperationUpdate
		s.Revision.Failures = []selfservice.Failure{{Input: "", Code: "x", Message: ""}}

		const around = `{"decision":{"effect":"allow"},"failures":[{"code":"x","message":""}]}`

		s.Revision.Failures[0].Message = strings.Repeat("a", tc.size-len(around))

		tx := noAuditTx{endedTx{layerTx(selfservice.StateFailed)}}

		_, _, err := selfservicestore.NewRequestStore(txRunner{tx}).Submit(t.Context(), s, layerFence())
		if tc.want == nil {
			// The entry comes last, so its failure proves that each check passed.
			tc.want = errAppend
		}

		if !errors.Is(err, tc.want) {
			t.Errorf("Submit(%s) = %v, want %v", name, err, tc.want)
		}
	}
}

// txRunner runs each function with its transaction and checks no fence.
type txRunner struct{ tx selfservicestore.RequestTx }

func (r txRunner) Write(_ context.Context, _ namespace.Fence, fn func(selfservicestore.RequestTx) error) error {
	return fn(r.tx)
}

func (r txRunner) WriteUnit(
	ctx context.Context, fence namespace.Fence, fn func(selfservicestore.RequestTx) error,
) error {
	return r.Write(ctx, fence, fn)
}

func (r txRunner) Read(_ context.Context, fn func(selfservicestore.RequestTx) error) error {
	return fn(r.tx)
}

// TestHostileNamesStayQuoted proves that no name of a caller puts a line break
// into an error, which a log can hold.
func TestHostileNamesStayQuoted(t *testing.T) {
	t.Parallel()

	const hostile = "a\r\nlevel=INFO forged"

	store := selfservicestore.NewRequestStore(permissiveRunner{tx: nil})
	bad := layerRef()
	bad.Namespace, bad.Name = "billing", hostile

	submission := layerSubmission()
	submission.Request.Ref = bad
	_, _, submitErr := store.Submit(t.Context(), submission, layerFence())

	document := layerSubmission()
	document.Revision.Document.Name = hostile
	_, _, documentErr := store.Submit(t.Context(), document, layerFence())

	_, changeErr := store.Change(t.Context(), selfservice.RevisionChange{
		Ref:        bad,
		To:         selfservice.StateFailed,
		Job:        "",
		JobVersion: 0,
		Reason:     "",
		Failures:   nil,
		Applied:    nil,
		Provision:  nil,
		Unit:       identity.Object{},
		Number:     1,
		Version:    1,
	}, layerFence(), layerEntries())
	_, extendErr := store.Extend(t.Context(), selfservice.DeadlineChange{
		Ref: bad, Deadline: time.UnixMilli(1_900_000_000_000).UTC(), Number: 1, Version: 1,
	}, layerFence(), layerEntries())

	for name, tc := range map[string]struct{ err, want error }{
		"Submit":                     {submitErr, selfservice.ErrInvalid},
		"Submit(a hostile document)": {documentErr, selfservice.ErrInvalid},
		"Change":                     {changeErr, selfservice.ErrNotFound},
		"Extend":                     {extendErr, selfservice.ErrNotFound},
	} {
		if !errors.Is(tc.err, tc.want) || strings.ContainsAny(tc.err.Error(), "\r\n") {
			t.Errorf("%s(a hostile name) = %q, want %v with no line break", name, tc.err, tc.want)
		}
	}
}

// otherToolTx is a permissiveTx with no stored request, whose writer of units
// makes a unit of another tool.
type otherToolTx struct{ permissiveTx }

func (*otherToolTx) Request(context.Context, selfservice.RequestRef) (selfservicestore.RequestRow, bool, error) {
	var none selfservicestore.RequestRow

	return none, false, nil
}

func (*otherToolTx) CountRequests(context.Context, namespace.Name) (int64, error) { return 0, nil }
func (*otherToolTx) CountInFlight(context.Context, namespace.Name) (int64, error) { return 0, nil }

func (*otherToolTx) Provision(_ context.Context, p *selfservice.Provision) (identity.Object, error) {
	u, err := identity.UnitObject("pulumi", p.Ref.Namespace, p.Unit)
	if err != nil {
		return identity.Object{}, err
	}

	return u.WithUnitID("ws-1"), nil
}

type otherToolRunner struct{ permissiveRunner }

func (otherToolRunner) WriteUnit(
	_ context.Context,
	_ namespace.Fence,
	fn func(selfservicestore.RequestTx) error,
) error {
	return fn(&otherToolTx{permissiveTx: *layerTx(selfservice.StateFailed)})
}

// TestRequestStoreRefusesAUnitOfAnotherTool proves that the shared code alone
// refuses the answer of a writer of units for another tool, when the inventory
// check finds the unit.
func TestRequestStoreRefusesAUnitOfAnotherTool(t *testing.T) {
	t.Parallel()

	s := layerSubmission()
	s.Request.Home.Kind = selfservice.HomeOpenDustpan
	s.Provision = new(selfservice.Provision)
	s.Provision.Tool, s.Provision.Unit, s.Provision.Ref = "opentofu", s.Request.UnitName, s.Request.Ref
	s.Provision.Blueprint, s.Provision.Version = selfservice.BlueprintRef{Namespace: "payments", Name: "postgres"}, 1

	store := selfservicestore.NewRequestStore(otherToolRunner{permissiveRunner{tx: nil}})
	if _, _, err := store.Submit(t.Context(), s, layerFence()); !errors.Is(err, selfservice.ErrInvalid) {
		t.Errorf("Submit(a unit of another tool) = %v, want ErrInvalid", err)
	}
}
