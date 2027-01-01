package jobstore_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/jobstore"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// restoreFake is the swap transaction of EndRestored on the rows of fakeTx.
type restoreFake struct {
	*fakeTx

	operations map[string]durable.ID
	canceled   []durable.ID
	cancelErr  error
	locks      []jobstore.UnitLock
}

// LockUnit implements jobstore.RestoreTx.
func (f *restoreFake) LockUnit(_ context.Context, l jobstore.UnitLock) (bool, error) {
	f.locks = append(f.locks, l)

	return true, nil
}

// OpenJobs implements jobstore.RestoreTx. It returns the ended rows too, so
// that the test shows the check of EndRestored and not the filter of a query.
func (f *restoreFake) OpenJobs(_ context.Context, after job.ID, limit int) ([]jobstore.Row, error) {
	var out []jobstore.Row

	for _, id := range slices.Sorted(slices.Values(f.order)) {
		if id > after && len(out) < limit {
			out = append(out, f.rows[id])
		}
	}

	return out, nil
}

// OperationByKey implements jobstore.RestoreTx.
func (f *restoreFake) OperationByKey(_ context.Context, key string) (durable.ID, bool, error) {
	id, ok := f.operations[key]

	return id, ok, nil
}

// CancelOperation implements jobstore.RestoreTx.
func (f *restoreFake) CancelOperation(_ context.Context, id durable.ID) error {
	f.canceled = append(f.canceled, id)

	return f.cancelErr
}

// restoreRow returns the row of a job in state, with the stored text body when
// it is not empty.
func restoreRow(t *testing.T, id job.ID, state job.State, body string) jobstore.Row {
	t.Helper()

	at := time.UnixMilli(testClockMs - 1000)
	unit := testUnit(t)
	j := runningJob(id, unit, at)

	if body == "" {
		var err error
		if body, err = jobstore.EncodeJobBody(&j); err != nil {
			t.Fatalf("encode body: %v", err)
		}
	}

	var r jobstore.Row

	r.ID, r.Namespace, r.UnitID, r.State, r.Wait = id, testNamespace, testUnitID, state, job.WaitNone
	r.Version, r.Body = 3, body
	r.CreatedMs, r.UpdatedMs, r.StateChangedMs = at.UnixMilli(), at.UnixMilli(), at.UnixMilli()

	return r
}

// newRestoreFake returns a swap transaction with the rows.
func newRestoreFake(rows ...jobstore.Row) *restoreFake {
	f := &restoreFake{
		fakeTx: newFakeTx(time.UnixMilli(testClockMs)), operations: map[string]durable.ID{}, canceled: nil,
		cancelErr: nil, locks: nil,
	}

	for i := range rows {
		f.rows[rows[i].ID] = rows[i]
		f.order = append(f.order, rows[i].ID)
	}

	return f
}

// setChanges sets the column of a phase that changes the unit on the rows ids.
func setChanges(f *restoreFake, ids ...job.ID) {
	for _, id := range ids {
		r := f.rows[id]
		r.Changes = true
		f.rows[id] = r
	}
}

// TestEndRestoredWithRowsThatDoNotDecode proves the layer below the check of
// the staged backup, which refuses such a row: an open job that does not
// decode ends with an audit entry, an ended one stays as it is, and neither
// stops the restore from ending the next job.
func TestEndRestoredWithRowsThatDoNotDecode(t *testing.T) {
	t.Parallel()

	damaged := "not a job"
	f := newRestoreFake(
		restoreRow(t, "job-1", job.StateQueued, damaged),
		restoreRow(t, "job-2", job.StateSucceeded, damaged),
		restoreRow(t, "job-3", job.StateRunning, ""),
		restoreRow(t, "job-4", job.StateRunning, damaged),
	)
	// The columns say that a runner had a phase that changes the unit. The
	// queued row changes the unit too, but no runner had it.
	setChanges(f, "job-1", "job-4")

	f.operations[job.PhaseKey("job-1", 0)] = "op-live"

	ended, err := jobstore.EndRestored(t.Context(), f, "rst-1", nil)
	if err != nil {
		t.Fatalf("EndRestored: %v", err)
	}

	if want := (jobstore.Ended{Canceled: 0, Failed: 3}); ended != want {
		t.Fatalf("ended = %+v, want %+v", ended, want)
	}

	for id, want := range map[job.ID]struct {
		state   job.State
		version int64
	}{"job-1": {job.StateFailed, 4}, "job-2": {job.StateSucceeded, 3}, "job-3": {job.StateFailed, 4}, "job-4": {job.StateFailed, 4}} {
		if r := f.rows[id]; r.State != want.state || r.Version != want.version {
			t.Errorf("%s = %s at version %d, want %s at version %d", id, r.State, r.Version, want.state, want.version)
		}
	}

	if f.rows["job-1"].Body != damaged {
		t.Error("the restore changed the body of the job that does not decode")
	}

	if !slices.Equal(f.canceled, []durable.ID{"op-live"}) {
		t.Errorf("canceled operations = %v, want op-live", f.canceled)
	}

	if len(f.locks) != 1 || f.locks[0].Job != "job-4" || f.locks[0].Restore != "rst-1" {
		t.Errorf("locks = %+v, want one for job-4", f.locks)
	}

	if jobs := endedJobs(f); !slices.Equal(jobs, []string{"job-1", "job-3", "job-4"}) {
		t.Errorf("audit entries for %v, want job-1, job-3 and job-4", jobs)
	}
}

// TestLiveJobsOfHostileRows proves that no row of the replaced data stops the
// restore: a row that nobody can read gives the entry "not known", and the job
// of the backup keeps a mark that decodes.
func TestLiveJobsOfHostileRows(t *testing.T) {
	t.Parallel()

	valid := restoreRow(t, "job-1", job.StateRunning, "")

	otherUnit := valid
	otherUnit.UnitID = "ws-other"

	unknownState := valid
	unknownState.State = "paused"

	for name, row := range map[string]jobstore.Row{
		"a body that does not decode": restoreRow(t, "job-1", job.StateRunning, "not a job"),
		"an empty object":             restoreRow(t, "job-1", job.StateRunning, "{}"),
		"the unit of another row":     otherUnit,
		"an unknown state":            unknownState,
		"a branch with a line break":  restoreRow(t, "job-1", job.StateAwaitingState, deliveredBody(t, "fix\nnet")),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			checkHostileLiveRow(t, &row)
		})
	}
}

// deliveredBody returns the body of job-1 with a delivery on branch.
func deliveredBody(t *testing.T, branch string) string {
	t.Helper()

	j := runningJob("job-1", testUnit(t), time.UnixMilli(testClockMs-1000))
	j.Delivery = &job.DeliveryResult{
		Delivery: job.DeliveryDirectPush, Commit: "abc", Branch: branch, ReviewRequest: "",
		MergedAt: time.Time{}, DeliveredAt: time.UnixMilli(testClockMs - 1000),
	}

	body, err := jobstore.EncodeJobBody(&j)
	if err != nil {
		t.Fatalf("encode body: %v", err)
	}

	return body
}

// checkHostileLiveRow checks the entry of row, the live row of job-1 that
// nobody can read, and the end of the queued job-1 of the backup.
func checkHostileLiveRow(t *testing.T, row *jobstore.Row) {
	t.Helper()

	live := jobstore.LiveJobs{}
	live.Add(row)

	if got, ok := live["job-1"]; !ok || got != (job.LiveJob{State: "", Step: "", Branch: ""}) {
		t.Fatalf("live = %+v, want one entry with no state", live)
	}

	f := newRestoreFake(restoreRow(t, "job-1", job.StateQueued, ""))

	ended, err := jobstore.EndRestored(t.Context(), f, "rst-1", live)
	if want := (jobstore.Ended{Canceled: 0, Failed: 1}); err != nil || ended != want {
		t.Fatalf("EndRestored = %+v, %v; want %+v", ended, err, want)
	}

	var got job.Job
	if err = jobstore.DecodeJobBody(f.rows["job-1"].Body, &got); err != nil {
		t.Fatalf("decode: %v", err)
	}

	if got.Restored == nil || got.Restored.Live == nil || got.Restored.Live.State != "" ||
		!strings.Contains(got.Reason, "it is not known if a change ran") {
		t.Fatalf("mark %+v, reason %q; want a live state that is not known", got.Restored, got.Reason)
	}
}

// liveChangeCase is one case of TestLockOfALiveChange.
type liveChangeCase struct {
	name string
	// body is the body of the job in the backup.
	body   string
	live   *job.LiveJob
	want   workspace.RestoreLockCause
	reason string
}

// noRestoreLockCause is the cause of a job that does not lock the workspace.
const noRestoreLockCause = workspace.RestoreLockCause(-1)

// TestLockOfALiveChange proves which live record makes the restore lock the
// workspace, for a job that decodes in the backup and for one that does not. Each
// audit entry keeps the fact, and its reason is valid.
func TestLockOfALiveChange(t *testing.T) {
	t.Parallel()

	longest := strings.Repeat("a", job.MaxStepName)
	began := &job.LiveJob{State: job.StateRunning, Step: longest, Branch: ""}
	commit := &job.LiveJob{State: job.StateRunning, Step: job.WriteBackStepCommit, Branch: strings.Repeat("b", 255)}
	unknown := &job.LiveJob{State: "", Step: "", Branch: ""}

	for _, tc := range []liveChangeCase{
		{"a begun step", "", began, workspace.RestoreLockLiveChange, longest},
		{"a live record that does not decode", "", unknown, workspace.RestoreLockLiveUnknown, "it is not known"},
		{
			"a phase with no begun step", "", &job.LiveJob{State: job.StateRunning, Step: "", Branch: ""},
			noRestoreLockCause, "no begin of a change",
		},
		{"no live change", "", nil, noRestoreLockCause, job.ReasonRestored},
		{"a write-back that nobody can read", writeBackBody(t), unknown, noRestoreLockCause, "it is not known"},
		{"a write-back with a commit", writeBackBody(t), commit, noRestoreLockCause, "its commit"},
		{"a damaged job with a begun step", "not a job", began, workspace.RestoreLockLiveChange, longest},
		{
			"a damaged job with no live record", "not a job", unknown,
			workspace.RestoreLockLiveUnknown, "live state could not be read",
		},
		{"a damaged job with a commit", "not a job", commit, noRestoreLockCause, `"commit" had begun`},
		{"a damaged job with no live change", "not a job", nil, noRestoreLockCause, "does not decode"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			checkLockOfALiveChange(t, tc)
		})
	}
}

// checkLockOfALiveChange runs one case of TestLockOfALiveChange.
func checkLockOfALiveChange(t *testing.T, tc liveChangeCase) {
	t.Helper()

	f := newRestoreFake(restoreRow(t, "job-1", job.StateQueued, tc.body))
	live := jobstore.LiveJobs{}

	if tc.live != nil {
		live["job-1"] = *tc.live
	}

	if _, err := jobstore.EndRestored(t.Context(), f, "rst-1", live); err != nil {
		t.Fatalf("EndRestored: %v", err)
	}

	got := noRestoreLockCause
	if len(f.locks) == 1 {
		got = f.locks[0].Cause
	}

	if got != tc.want || len(f.locks) > 1 {
		t.Errorf("locks = %+v, want the cause %d (-1 for no lock)", f.locks, tc.want)
	}

	if len(f.audits) != 1 {
		t.Fatalf("audit entries = %+v, want one", f.audits)
	}

	reason := f.audits[0].Reason
	if err := audit.ValidateReason(reason); err != nil || !strings.Contains(reason, tc.reason) {
		t.Errorf("reason %q, %v; want a valid one with %q", reason, err, tc.reason)
	}
}

// writeBackBody returns the body of the write-back job-1.
func writeBackBody(t *testing.T) string {
	t.Helper()

	j := runningJob("job-1", testUnit(t), time.UnixMilli(testClockMs-1000))
	j.Spec.Executor, j.Spec.Delivery, j.Spec.Steps = job.ExecutorWriteBack, job.DeliveryDirectPush, nil

	body, err := jobstore.EncodeJobBody(&j)
	if err != nil {
		t.Fatalf("encode body: %v", err)
	}

	return body
}

// endedJobs returns the job of each entry that a restore wrote in f.
func endedJobs(f *restoreFake) []string {
	var jobs []string

	for i := range f.audits {
		if f.audits[i].Action == jobstore.ActionRestoreJob {
			jobs = append(jobs, f.audits[i].JobID)
		}
	}

	return jobs
}

// TestEndRestoredCancelsAnOperation proves that an operation that ended or is
// gone does not stop the restore, and that another error does.
func TestEndRestoredCancelsAnOperation(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		err  error
		ok   bool
	}{
		{"canceled", nil, true},
		{"ended", durable.ErrFinished, true},
		{"gone", durable.ErrNotFound, true},
		{"another error", namespace.ErrFenced, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newRestoreFake(restoreRow(t, "job-1", job.StateRunning, ""))
			f.operations[job.PhaseKey("job-1", 0)] = "op-1"
			f.cancelErr = tc.err

			_, err := jobstore.EndRestored(t.Context(), f, "rst-1", nil)
			if tc.ok != (err == nil) || (err != nil && !errors.Is(err, tc.err)) {
				t.Fatalf("EndRestored = %v, want ok %v", err, tc.ok)
			}
		})
	}
}

// TestBodyKeepsTheMarkOfARestore proves that the body of a job keeps the mark,
// and that a mark that no restore writes does not decode.
func TestBodyKeepsTheMarkOfARestore(t *testing.T) {
	t.Parallel()

	at := time.UnixMilli(testClockMs)
	unit := testUnit(t)

	for _, tc := range []struct {
		name string
		mark *job.RestoreMark
		ok   bool
	}{
		{"none", nil, true},
		{"valid", &job.RestoreMark{Restore: "rst-1", At: at, State: job.StateRunning, Live: nil}, true},
		{
			"live step",
			&job.RestoreMark{
				Restore: "rst-1", At: at, State: job.StateQueued,
				Live: &job.LiveJob{State: job.StateRunning, Step: "apply", Branch: ""},
			},
			true,
		},
		{
			"live record that did not decode",
			&job.RestoreMark{
				Restore: "rst-1", At: at, State: job.StateQueued, Live: &job.LiveJob{State: "", Step: "", Branch: ""},
			},
			true,
		},
		{"ended state", &job.RestoreMark{Restore: "rst-1", At: at, State: job.StateFailed, Live: nil}, false},
		{"line break", &job.RestoreMark{Restore: "a\nb", At: at, State: job.StateRunning, Live: nil}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			j := runningJob("job-1", unit, at)
			j.Restored = tc.mark

			if tc.ok {
				checkMarkIsKept(t, &j)
			} else {
				checkMarkIsRefused(t, &j)
			}
		})
	}
}

// checkMarkIsKept checks that the stored body of j keeps its mark.
func checkMarkIsKept(t *testing.T, j *job.Job) {
	t.Helper()

	body, err := jobstore.EncodeJobBody(j)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}

	var got job.Job

	if err = jobstore.DecodeJobBody(body, &got); err != nil {
		t.Fatalf("decode: %v", err)
	}

	if !sameMark(got.Restored, j.Restored) {
		t.Fatalf("mark = %+v, want %+v", got.Restored, j.Restored)
	}
}

// checkMarkIsRefused checks that the encoder and the decoder each refuse the
// mark of j. The encoder writes no such body, so the test writes the mark into
// a valid one, as a restored backup can hold it.
func checkMarkIsRefused(t *testing.T, j *job.Job) {
	t.Helper()

	if _, err := jobstore.EncodeJobBody(j); !errors.Is(err, job.ErrInvalid) {
		t.Fatalf("encode = %v, want ErrInvalid", err)
	}

	var got job.Job

	if err := jobstore.DecodeJobBody(bodyWithMark(t, j, *j.Restored), &got); !errors.Is(err, jobstore.ErrDamaged) {
		t.Fatalf("decode = %v, want ErrDamaged", err)
	}
}

// sameMark reports whether a and b are the same mark, or both nil.
func sameMark(a, b *job.RestoreMark) bool {
	if a == nil || b == nil {
		return a == b
	}

	if a.Live != nil && b.Live != nil && *a.Live != *b.Live || (a.Live == nil) != (b.Live == nil) {
		return false
	}

	return a.Restore == b.Restore && a.State == b.State && a.At.Equal(b.At)
}

// bodyWithMark returns the body of j with the mark m, without the check of the
// encoder.
func bodyWithMark(t *testing.T, j *job.Job, m job.RestoreMark) string {
	t.Helper()

	marked := *j
	marked.Restored = &job.RestoreMark{Restore: "rst-valid", At: m.At, State: job.StateRunning, Live: nil}

	body, err := jobstore.EncodeJobBody(&marked)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}

	id, err := json.Marshal(m.Restore)
	if err != nil {
		t.Fatalf("encode the restore ID: %v", err)
	}

	const valid = `"restore":"rst-valid"`

	mark := strings.Index(body, valid)
	if mark < 0 {
		t.Fatalf("body %s holds no mark", body)
	}

	tail := strings.Replace(body[mark:], valid, `"restore":`+string(id), 1)

	return body[:mark] + strings.Replace(tail, `"state":"running"`, `"state":"`+string(m.State)+`"`, 1)
}
