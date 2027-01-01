package job_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/job/jobtest"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// TestUnitHeldErrorHostileHolder proves that the text of a refused take, which is the
// reason of the blocked job, holds no control character and no long text of the
// holder. The holder comes from a claim or a lock of someone else.
func TestUnitHeldErrorHostileHolder(t *testing.T) {
	t.Parallel()

	hostile := "pat\r\nroot \x1b[31m\u202e" + strings.Repeat("a", 500)

	for name, held := range map[string]*job.UnitHeldError{
		"lock":  {Claim: "", Job: "", Holder: hostile},
		"claim": {Claim: "clm-1", Job: "", Holder: hostile},
		"job":   {Claim: "clm-1", Job: job.ID(hostile), Holder: ""},
	} {
		text := held.Error()
		if strings.ContainsFunc(text, func(r rune) bool { return r < ' ' || r > '~' }) || len(text) > 150 {
			t.Errorf("%s: text = %q (%d bytes), want printable ASCII and at most 150 bytes", name, text, len(text))
		}

		if !strings.Contains(text, "pat??root") {
			t.Errorf("%s: text = %q, want the holder with each bad character as ?", name, text)
		}
	}
}

// claimRefusalStore is a job.Store with one dispatched job. It refuses the claim of
// the phase with refusal and records the change that follows.
type claimRefusalStore struct {
	job.Store

	j       job.Job
	refusal error
	after   []job.Change
	// entries are the audit entries of the changes of after.
	entries []audit.Entry
	// claims counts the claims. The store refuses the first until ones, and each one
	// when until is 0.
	claims int
	until  int
}

// Get implements job.Store.
func (s *claimRefusalStore) Get(context.Context, job.ID) (job.Job, error) { return s.j, nil }

// Apply implements job.Store.
func (s *claimRefusalStore) Apply(
	_ context.Context, c job.Change, _ namespace.Fence, entries []audit.Entry,
) (job.Job, error) {
	if c.Event == job.EventClaim {
		s.claims++
		if s.until == 0 || s.claims <= s.until {
			return job.Job{}, s.refusal
		}

		return s.j, nil
	}

	s.after = append(s.after, c)
	s.entries = append(s.entries, entries...)

	return s.j, nil
}

// oneOperation is a durable.Store with one operation of the job, which it gives
// one time.
type oneOperation struct {
	durable.Store

	op    durable.Operation
	given bool
	// returned counts the calls of GiveBack.
	returned int
}

// Claim implements durable.Store.
func (o *oneOperation) Claim(context.Context, durable.ClaimRequest) (durable.Operation, error) {
	if o.given {
		return durable.Operation{}, durable.ErrNoWork
	}

	o.given = true

	return o.op, nil
}

// GiveBack implements durable.Store.
func (o *oneOperation) GiveBack(context.Context, durable.Claim) error {
	o.returned++

	return nil
}

// TestRefusedTakeDecidesTheJob proves what a refused take does with the job: a
// plan that is out of date plans again, and an approval of another plan fails the job,
// because no new plan can make that approval right.
func TestRefusedTakeDecidesTheJob(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name   string
		err    error
		event  job.Event
		reason string
	}{
		{"stale plan", job.ErrPlanStale, job.EventHold, ""},
		{"approval of another plan", job.ErrPlanChanged, job.EventPhaseFailed, "another plan"},
		{"unit gone", job.ErrUnitGone, job.EventPhaseFailed, "not in the inventory"},
		{"unit held", &job.UnitHeldError{Claim: "clm-1", Job: "", Holder: "pat"}, job.EventBlocked, "clm-1"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var noJob job.Job

			store := &claimRefusalStore{
				Store:   nil,
				j:       noJob,
				refusal: tt.err,
				after:   nil,
				entries: nil,
				claims:  0,
				until:   0,
			}
			claimer, kind := claimerOf(t, store)

			_, err := claimer.Claim(t.Context(), job.ClaimRequest{
				Owner: "runner-1", Kinds: []durable.Kind{kind}, MaxVersions: nil, Lease: time.Minute, Labels: nil,
			})
			if !errors.Is(err, durable.ErrNoWork) {
				t.Fatalf("Claim = %v, want ErrNoWork", err)
			}

			if len(store.after) != 1 || store.after[0].Event != tt.event ||
				!strings.Contains(store.after[0].Reason, tt.reason) {
				t.Fatalf(
					"changes after the refusal = %+v, want one %s with the reason %q",
					store.after,
					tt.event,
					tt.reason,
				)
			}
		})
	}
}

// claimerOf returns a claimer of one dispatched apply phase of store, and the kind of
// its operation.
func claimerOf(t *testing.T, store *claimRefusalStore) (*job.DurableClaimer, durable.Kind) {
	t.Helper()

	claimer, operations := claimerWithOperation(t, store)

	return claimer, operations.op.Kind
}

// claimerWithOperation is claimerOf that also returns the store of the operation.
func claimerWithOperation(t *testing.T, store *claimRefusalStore) (*job.DurableClaimer, *oneOperation) {
	t.Helper()

	unit, held := claimerUnit(t)
	at := claimerClock()

	j := claimerJob(unit, held.ID)
	j.State = job.StateDispatched
	j.Phases[0].Kind, j.Phases[0].Operation = job.PhaseApply, "op-1"

	base := newSkippingOperations()

	var request durable.ClaimRequest

	op, err := base.Claim(t.Context(), request)
	if err != nil {
		t.Fatalf("operation of the test = %v", err)
	}

	op.ID, op.Claim.Operation, op.Key = "op-1", "op-1", job.PhaseKey(j.ID, 0)
	op.Claim.ExpiresAt = at.Add(time.Hour)
	op.Kind = job.RunnerKind(j.Spec.Pool)

	store.j = j

	operations := &oneOperation{Store: base, op: op, given: false, returned: 0}

	return job.NewClaimer(store, operations, oneNamespace{ns: held},
		jobtest.NoGates{}, job.WithClaimerClock(func() time.Time { return at })), operations
}

// TestClaimFindsTheUnknownEncryption proves that the claimer asks one time for a missing
// encryption record and tries the claim again one time, and that the second answer of
// the store decides. Damaged state ends the job. A temporary read error defers the
// claim until the last try.
func TestClaimFindsTheUnknownEncryption(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name    string
		findErr error
		until   int
		claims  int
		// end is the event that ends the phase, or empty when the runner gets it.
		end    job.Event
		reason string
	}{
		{"the record is found", nil, 1, 2, "", ""},
		{"the store still refuses", nil, 9, 2, job.EventPhaseFailed, "does not know whether"},
		{"the state cannot tell", job.ErrStateEncryptionUnknown, 9, 1, job.EventPhaseFailed, "does not know whether"},
		{"the storage does not answer", errReadState, 9, 1, job.EventDefer, "try 1 of 6 failed"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var noJob job.Job

			store := &claimRefusalStore{
				Store:   nil,
				j:       noJob,
				refusal: job.ErrStateEncryptionUnknown,
				after:   nil,
				entries: nil,
				claims:  0,
				until:   tt.until,
			}
			claimer, kind := claimerOf(t, store)

			var asked []identity.Object

			err := claimer.UseEncryptionFinder(func(_ context.Context, unit identity.Object, _ namespace.Fence) error {
				asked = append(asked, unit)

				return tt.findErr
			})
			if err != nil {
				t.Fatalf("UseEncryptionFinder = %v", err)
			}

			_, err = claimer.Claim(t.Context(), job.ClaimRequest{
				Owner: "runner-1", Kinds: []durable.Kind{kind}, MaxVersions: nil, Lease: time.Minute, Labels: nil,
			})
			if errors.Is(err, durable.ErrNoWork) != (tt.end != "") || (err != nil) != (tt.end != "") {
				t.Fatalf("Claim = %v, want the event %q", err, tt.end)
			}

			if store.claims != tt.claims || !slices.Equal(asked, []identity.Object{store.j.Spec.Unit}) {
				t.Fatalf("%d claims after the questions %v, want %d and one question", store.claims, asked, tt.claims)
			}

			checkUnknownEnd(t, store.after, tt.end, tt.reason)
		})
	}
}

// TestClaimWaitsForAStorageThatDoesNotAnswer proves the pause of each try, that the
// operation gives its place to the other jobs of the pool, and that the last try fails
// the job.
func TestClaimWaitsForAStorageThatDoesNotAnswer(t *testing.T) {
	t.Parallel()

	for failures, tt := range []struct {
		event  job.Event
		reason string
		pause  time.Duration
	}{
		{job.EventDefer, "try 1 of 6 failed, and the next one is in 30s", 30 * time.Second},
		{job.EventDefer, "try 2 of 6 failed, and the next one is in 1m0s", time.Minute},
		{job.EventDefer, "try 3 of 6 failed, and the next one is in 2m0s", 2 * time.Minute},
		{job.EventDefer, "try 4 of 6 failed, and the next one is in 4m0s", 4 * time.Minute},
		{job.EventDefer, "try 5 of 6 failed, and the next one is in 8m0s", 8 * time.Minute},
		{job.EventPhaseFailed, "after 6 tries: check the storage", 0},
	} {
		var noJob job.Job

		store := &claimRefusalStore{
			Store: nil, j: noJob, refusal: job.ErrStateEncryptionUnknown, after: nil, entries: nil, claims: 0, until: 9,
		}
		claimer, operations := claimerWithOperation(t, store)
		operations.op.Failures = failures

		err := claimer.UseEncryptionFinder(func(context.Context, identity.Object, namespace.Fence) error {
			return errReadState
		})
		if err != nil {
			t.Fatalf("UseEncryptionFinder = %v", err)
		}

		_, err = claimer.Claim(t.Context(), job.ClaimRequest{
			Owner: "runner-1", Kinds: []durable.Kind{operations.op.Kind}, MaxVersions: nil, Lease: time.Minute,
			Labels: nil,
		})
		if !errors.Is(err, durable.ErrNoWork) {
			t.Fatalf("Claim = %v, want no work", err)
		}

		checkUnknownEnd(t, store.after, tt.event, tt.reason)

		if len(store.entries) != 1 || store.entries[0].Outcome != audit.OutcomeDenied ||
			!strings.Contains(store.entries[0].Reason, tt.reason) {
			t.Fatalf("entries = %+v, want one denied entry with the reason %q", store.entries, tt.reason)
		}

		end := store.after[0].End
		if end == nil || end.Kind != job.EndFail || end.Failure.RetryAfter != tt.pause ||
			end.Failure.Final != (tt.event == job.EventPhaseFailed) {
			t.Fatalf("end after %d failures = %+v, want the pause %s", failures, end, tt.pause)
		}
	}
}

// checkUnknownEnd checks that a refused claim ends the phase with the event end, and that
// a claim with no refusal changes nothing more.
func checkUnknownEnd(t *testing.T, after []job.Change, end job.Event, reason string) {
	t.Helper()

	if end == "" {
		if len(after) != 0 {
			t.Fatalf("changes = %+v, want none after the claim", after)
		}

		return
	}

	if len(after) != 1 || after[0].Event != end || !strings.Contains(after[0].Reason, reason) {
		t.Fatalf("changes = %+v, want one %s with the reason %q", after, end, reason)
	}
}

// TestClaimReadsTheEncryptionAgainAfterAFenceMove proves that a fence that moved during
// the read makes the claimer read the job and the fence again, and does not end the job.
func TestClaimReadsTheEncryptionAgainAfterAFenceMove(t *testing.T) {
	t.Parallel()

	var noJob job.Job

	store := &claimRefusalStore{
		Store: nil, j: noJob, refusal: job.ErrStateEncryptionUnknown, after: nil, entries: nil, claims: 0, until: 2,
	}
	claimer, kind := claimerOf(t, store)
	answers := []error{namespace.ErrFenced, nil}

	err := claimer.UseEncryptionFinder(func(context.Context, identity.Object, namespace.Fence) error {
		answer := answers[0]
		answers = answers[1:]

		return answer
	})
	if err != nil {
		t.Fatalf("UseEncryptionFinder = %v", err)
	}

	_, err = claimer.Claim(t.Context(), job.ClaimRequest{
		Owner: "runner-1", Kinds: []durable.Kind{kind}, MaxVersions: nil, Lease: time.Minute, Labels: nil,
	})
	if err != nil || len(answers) != 0 || len(store.after) != 0 {
		t.Fatalf("Claim = %v with %d answers left and the changes %+v, want the claim", err, len(answers), store.after)
	}
}

// TestClaimCanceledDuringTheReadGivesBack proves that a runner that goes away during the
// read does not end the job.
func TestClaimCanceledDuringTheReadGivesBack(t *testing.T) {
	t.Parallel()

	var noJob job.Job

	store := &claimRefusalStore{
		Store: nil, j: noJob, refusal: job.ErrStateEncryptionUnknown, after: nil, entries: nil, claims: 0, until: 9,
	}
	claimer, operations := claimerWithOperation(t, store)
	ctx, cancel := context.WithCancel(t.Context())

	err := claimer.UseEncryptionFinder(func(context.Context, identity.Object, namespace.Fence) error {
		cancel()

		return errReadState
	})
	if err != nil {
		t.Fatalf("UseEncryptionFinder = %v", err)
	}

	_, err = claimer.Claim(ctx, job.ClaimRequest{
		Owner: "runner-1", Kinds: []durable.Kind{operations.op.Kind}, MaxVersions: nil, Lease: time.Minute, Labels: nil,
	})
	if !errors.Is(err, context.Canceled) || len(store.after) != 0 || operations.returned != 1 {
		t.Fatalf("Claim = %v with the changes %+v, want the phase given back", err, store.after)
	}
}

// errReadState is the failure of a read of the stored state.
var errReadState = errors.New("the storage does not answer")

// TestUseEncryptionFinderRefusesNil proves that a claimer never loses its finder.
func TestUseEncryptionFinderRefusesNil(t *testing.T) {
	t.Parallel()

	var noJob job.Job

	store := &claimRefusalStore{Store: nil, j: noJob, refusal: nil, after: nil, entries: nil, claims: 0, until: 0}

	claimer, _ := claimerOf(t, store)
	if err := claimer.UseEncryptionFinder(nil); !errors.Is(err, job.ErrInvalid) {
		t.Fatalf("UseEncryptionFinder(nil) = %v, want ErrInvalid", err)
	}
}
