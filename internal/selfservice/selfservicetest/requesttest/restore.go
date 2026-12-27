package requesttest

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/quota"
	"opendustpan.org/opendustpan/internal/selfservice"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// Live is the database of a restore case. Fence is the current fence of Ours.
type Live struct {
	Store   selfservice.Store
	Ops     durable.Store
	Quota   quota.Counter
	Entries func(ctx context.Context, ns namespace.Name) ([]audit.Entry, error)
	Unit    identity.Object
	Fence   namespace.Fence
}

// InFlight are the requests of a backup that a restore brings back into the
// database that it comes from.
type InFlight struct {
	// flying has a create in each state in flight, and one update.
	flying []flying
	// ended has a last revision that ended.
	ended selfservice.Request
	// applied has a last revision that was applied.
	applied flying
}

// flying is a request with its revision in flight, as the backup has them.
type flying struct {
	req selfservice.Request
	rev selfservice.Revision
}

// SeedInFlight stores the requests of InFlight. The running create has a unit.
func SeedInFlight(t *testing.T, l *Live) InFlight {
	t.Helper()

	var out InFlight

	for _, state := range []selfservice.RevisionState{
		selfservice.StateAccepted, selfservice.StateQueued, selfservice.StateAwaitingApproval,
		selfservice.StateRunning, selfservice.StateAwaitingMerge, selfservice.StateAwaitingState,
	} {
		s := reserving(create(string(state)), quota.ReservationID(state))
		s.Quota.Units[0].Max = 100

		if state == selfservice.StateRunning {
			s.Request.Unit = l.Unit
		}

		saved := l.fly(t, s, state)
		l.retryReservation(t, &saved.rev, s.Quota)
		out.flying = append(out.flying, saved)
	}

	update := create("update")
	update.Revision.Operation = selfservice.OperationUpdate
	out.flying = append(out.flying, l.fly(t, update, selfservice.StateRunning))

	ended := create("ended")
	ended.Revision.Operation = selfservice.OperationUpdate
	out.ended = l.fly(t, ended, selfservice.StateFailed).req

	done := create("applied")
	done.Revision.Operation = selfservice.OperationUpdate
	out.applied = l.fly(t, done, selfservice.StateApplied)

	return out
}

func (l *Live) fly(t *testing.T, s *selfservice.Submission, state selfservice.RevisionState) flying {
	t.Helper()

	req, rev, err := l.Store.Submit(t.Context(), s, l.Fence)
	if err != nil {
		t.Fatalf("Submit(%s) = %v, want nil", s.Request.Ref, err)
	}

	if state == selfservice.StateAccepted {
		return flying{req: req, rev: rev}
	}

	c := move(&req, state)
	if !state.Terminal() {
		c.Job, c.JobVersion = "job-1", 1
	}

	rev, err = l.Store.Change(t.Context(), c, l.Fence, saying(&c))
	if err != nil {
		t.Fatalf("Change(%s, %s) = %v, want nil", req.Ref, state, err)
	}

	return flying{req: l.get(t, req.Ref), rev: rev}
}

func (l *Live) get(t *testing.T, r selfservice.RequestRef) selfservice.Request {
	t.Helper()

	req, err := l.Store.Get(t.Context(), r)
	if err != nil {
		t.Fatalf("Get(%s) = %v, want nil", r, err)
	}

	return req
}

// retryReservation uses the ID read from the revision. A second reservation
// would exceed the new limit, even for the first create.
func (l *Live) retryReservation(t *testing.T, rev *selfservice.Revision, q *selfservice.QuotaWrite) {
	t.Helper()

	stored, err := l.Store.Revision(t.Context(), rev.Request, rev.Number)
	if err != nil || stored.Reservation != q.Reservation.ID {
		t.Fatalf("read the reservation of revision %d: %v, want the submitted ID", rev.Number, err)
	}

	retry := reserve(stored.Reservation)
	retry.Units[0].Max = 1

	err = l.Quota.InTx(t.Context(), l.Fence, func(tx quota.Tx) error {
		got, reserveErr := tx.Reserve(t.Context(), *retry.Reservation, retry.Units)
		if reserveErr == nil && !reflect.DeepEqual(got, *q.Reservation) {
			t.Error("Reserve on retry changed the reservation")
		}

		return reserveErr
	})
	if err != nil {
		t.Fatalf("Reserve on retry: %v", err)
	}
}

// next submits the revision after the last one of req.
func (l *Live) next(t *testing.T, req *selfservice.Request) selfservice.Revision {
	t.Helper()

	s := create(req.Ref.Name)
	s.Request, s.Revision.Operation = *req, selfservice.OperationUpdate

	_, rev, err := l.Store.Submit(t.Context(), s, l.Fence)
	if err != nil {
		t.Fatalf("Submit(the next revision of %s) = %v, want nil", req.Ref, err)
	}

	return rev
}

// operations returns the operations of the self-service by start key.
func (l *Live) operations(t *testing.T) map[string]*durable.Operation {
	t.Helper()

	out := map[string]*durable.Operation{}

	for _, kind := range []durable.Kind{selfservice.KindStart, selfservice.KindQuota} {
		found, err := l.Ops.List(t.Context(), durable.Filter{Kind: kind, States: nil, Limit: 0})
		if err != nil {
			t.Fatalf("List(%s) = %v, want nil", kind, err)
		}

		for i := range found {
			out[found[i].Key] = &found[i]
		}
	}

	return out
}

// WorkAfterBackup ends each revision in flight, submits the next revision of
// each request, and ends each durable operation. So each key of the time after
// the backup belongs to an operation that ended.
func (f *InFlight) WorkAfterBackup(t *testing.T, l *Live) {
	t.Helper()

	for i := range f.flying {
		req := &f.flying[i].req

		_, err := l.Store.Change(t.Context(), move(req, selfservice.StateFailed), l.Fence, []audit.Entry{entry(Ours)})
		if err != nil {
			t.Fatalf("Change(%s) = %v, want nil", req.Ref, err)
		}

		l.next(t, new(l.get(t, req.Ref)))
	}

	l.next(t, &f.ended)
	l.next(t, &f.applied.req)

	for key, op := range l.operations(t) {
		if err := l.Ops.Cancel(t.Context(), op.ID); err != nil {
			t.Fatalf("Cancel(%s) = %v, want nil", key, err)
		}
	}
}

// CheckRestored checks that the restore ended each revision in flight as failed,
// with an unknown result and one audit entry, that it started nothing except
// the release of the quota, and that each request takes a new submit.
func (f *InFlight) CheckRestored(t *testing.T, l *Live, restore string) {
	t.Helper()

	ops := l.operations(t)
	running := 0

	for key, op := range ops {
		if !op.State.Terminal() {
			running++

			if op.Kind != selfservice.KindQuota {
				t.Errorf("the restore left the operation %s in the state %s", key, op.State)
			}
		}
	}

	creates := 0

	for i := range f.flying {
		if f.flying[i].checkEnded(t, l, ops, restore) {
			creates++
		}
	}

	if running != creates {
		t.Errorf("%d operations run after the restore, want one for each of the %d creates", running, creates)
	}

	f.checkReserved(t, l, creates)

	if got := l.get(t, f.ended.Ref); got.Version != f.ended.Version || got.Last != 1 {
		t.Errorf("the request with no revision in flight = %+v, want it as in the backup", got)
	}

	f.checkApplied(t, l)

	for i := range f.flying {
		l.checkNext(t, f.flying[i].req.Ref, ops)
	}

	l.checkNext(t, f.ended.Ref, ops)
}

// checkApplied checks that the applied revision still says how it was applied.
func (f *InFlight) checkApplied(t *testing.T, l *Live) {
	t.Helper()

	rev, err := l.Store.Revision(t.Context(), f.applied.req.ID, 1)
	if err != nil || rev.Applied == nil || rev.Applied.Facts() != pipeline() {
		t.Errorf("the applied revision after the restore = %+v, %v, want the facts of the backup", rev, err)
	}
}

// checkReserved checks that each create still counts: only the operation of the
// quota decides whether its unit has state.
func (*InFlight) checkReserved(t *testing.T, l *Live, creates int) {
	t.Helper()

	usage, err := l.Quota.Usage(t.Context(), []quota.Check{{Key: unitsKey(Ours), Window: 0, Max: 0}}, at())
	if err != nil || len(usage) != 1 || usage[0].Reserved != creates {
		t.Errorf("Usage() after the restore = %+v, %v, want %d reserved", usage, err, creates)
	}
}

// checkEnded checks the end of f, and reports whether f is a create.
func (f *flying) checkEnded(t *testing.T, l *Live, ops map[string]*durable.Operation, restore string) bool {
	t.Helper()

	got := l.get(t, f.req.Ref)
	if got.Version != f.req.Version+1 || got.Unit != f.req.Unit || got.Applied != 0 ||
		!slices.Equal(got.QuotaKeys, f.req.QuotaKeys) {
		t.Errorf("request %s after the restore = %+v, want version %d and the unit and the keys of %+v",
			f.req.Ref, got, f.req.Version+1, f.req)
	}

	f.checkRevision(t, l)
	f.checkEntry(t, l, restore)

	started := 0

	for key, op := range ops {
		if strings.HasPrefix(key, selfservice.QuotaKey(f.rev.Key())+"/") && !op.State.Terminal() {
			started++
		}
	}

	want := 0
	if f.rev.Operation == selfservice.OperationCreate {
		want = 1
	}

	if started != want {
		t.Errorf("the restore started %d quota operations of %s, want %d", started, f.req.Ref, want)
	}

	return want == 1
}

// checkRevision checks that the revision failed with an unknown result, and
// that each other field is as in the backup.
func (f *flying) checkRevision(t *testing.T, l *Live) {
	t.Helper()

	rev, err := l.Store.Revision(t.Context(), f.req.ID, f.rev.Number)
	if err != nil || len(rev.Failures) != 1 {
		t.Fatalf("revision of %s after the restore = %+v, %v, want one failure", f.req.Ref, rev, err)
	}

	wantUnknown(t, "the failure of "+f.req.Ref.String(), rev.Failures[0].Message)

	want := f.rev
	want.State, want.Reason, want.UpdatedAt = selfservice.StateFailed, "restored", rev.UpdatedAt
	want.Failures = []selfservice.Failure{
		{Input: "", Code: selfservice.FailureRestored, Message: rev.Failures[0].Message},
	}

	if !reflect.DeepEqual(rev, want) {
		t.Errorf("revision of %s after the restore = %+v, want %+v", f.req.Ref, rev, want)
	}
}

// checkEntry checks the one audit entry of the end of f.
func (f *flying) checkEntry(t *testing.T, l *Live, restore string) {
	t.Helper()

	all, err := l.Entries(t.Context(), Ours)
	if err != nil {
		t.Fatalf("read the audit entries: %v", err)
	}

	found := 0

	for i := range all {
		e := &all[i]
		if e.ObjectID != string(f.req.ID) || e.Action != "restore:end-self-service-revision" {
			continue
		}

		found++

		f.checkEntryText(t, e, restore)
	}

	if found != 1 {
		t.Errorf("%d audit entries of the end of %s, want 1", found, f.req.Ref)
	}
}

func (f *flying) checkEntryText(t *testing.T, e *audit.Entry, restore string) {
	t.Helper()

	wantUnknown(t, "the audit entry of "+f.req.Ref.String(), e.Reason)

	reason := fmt.Sprintf("restored: revision %d was %s in the backup of the restore %s. %s",
		f.rev.Number, f.rev.State, restore, selfservice.RestoredMessage)

	if e.Namespace != Ours || e.Subject != history.ServerSubject || e.Object != f.req.Ref.String() ||
		e.Reason != reason || e.Kind != audit.KindChange || e.Outcome != audit.OutcomeSuccess ||
		changesOf(e) != fmt.Sprintf("revision=%d state=failed", f.rev.Number) {
		t.Errorf("audit entry of %s = %+v, want the server, the restore and the revision", f.req.Ref, *e)
	}
}

func changesOf(e *audit.Entry) string {
	out := make([]string, 0, len(e.Changes))
	for _, c := range e.Changes {
		out = append(out, c.Key+"="+c.New)
	}

	return strings.Join(out, " ")
}

// wantUnknown checks that text says that the result is unknown and what a person
// must do. A text that says that nothing happened would be false.
func wantUnknown(t *testing.T, what, text string) {
	t.Helper()

	for _, part := range []string{
		"result is unknown", "may have changed the infrastructure", "compare the infrastructure with the state",
	} {
		if !strings.Contains(text, part) {
			t.Errorf("%s says %q, want %q in it", what, text, part)
		}
	}
}

// checkNext submits the next revision of the restored request r. Its start key
// must not be in before, and its operation must run.
func (l *Live) checkNext(t *testing.T, r selfservice.RequestRef, before map[string]*durable.Operation) {
	t.Helper()

	req := l.get(t, r)
	rev := l.next(t, &req)
	stored, err := l.Store.Revision(t.Context(), req.ID, rev.Number)
	if err != nil || stored.KeyID == "" || stored.Key() != rev.Key() {
		t.Fatalf("read the next revision of %s: %v, want the same start key", r, err)
	}

	if _, used := before[rev.Key()]; used {
		t.Errorf("the start key %s of %s belongs to an earlier operation", rev.Key(), r)
	}

	op, ok := l.operations(t)[rev.Key()]
	if !ok || op.State.Terminal() || op.Kind != selfservice.KindStart {
		t.Fatalf("the operation of the submit of %s = %+v, %v, want one that runs", r, op, ok)
	}

	// A retry after a lost reply must find this operation, even though
	// an older operation used the same request ID and revision number.
	retry, created, err := l.Ops.Start(t.Context(), durable.StartRequest{
		Key: stored.Key(), Kind: selfservice.KindStart, Version: 1, Input: nil,
	})
	if err != nil || created || retry.ID != op.ID {
		t.Errorf("Start on retry of %s: created %t, error %v, want the same operation", r, created, err)
	}
}
