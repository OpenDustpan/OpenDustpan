package jobtest

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/secret"
	"opendustpan.org/opendustpan/pkg/secret/secrettest"
)

const (
	fixtureSizeFive  int64 = 5
	fixtureSizeNine  int64 = 9
	fixtureStoredSz  int64 = 10
	fixtureStoredMD5       = "5d41402abc4b2a76b9719d911017c592"
)

// RunUnstoredFinishHold tests that a signed finish that reports a kept or lost
// recovery file keeps the hold even when the changing step stored a final
// state. The job keeps its recorded result.
func RunUnstoredFinishHold(
	t *testing.T,
	newHarness func(t *testing.T) (RecorderHarness, func(t *testing.T, unitID string) []string),
	write func(*testing.T, RecorderHarness, job.PhaseClaim, identity.Object, string),
) {
	t.Helper()

	for _, tc := range []struct {
		name   string
		report job.UnstoredState
	}{
		{"kept file", job.UnstoredState{
			Step: stepApply, Result: job.UnstoredKept, Size: func() *int64 { v := fixtureSizeFive; return &v }(),
			SHA256: hashHex([]byte("hello")),
			Reason: "",
		}},
		{"lost file", job.UnstoredState{
			Step: stepApply, Result: job.UnstoredLost, Reason: job.UnstoredTooLarge,
			Size:   nil,
			SHA256: "",
		}},
	} {
		t.Run("finish reports "+tc.name, func(t *testing.T) {
			t.Parallel()
			h, holds := newHarness(t)
			f := setUp(t, h.Harness)
			j := dispatched(t, h.Harness, f, plannedJob{unit: "", op: job.OperationRefresh, steps: stepsThatMayFail()})
			a := claimOf(t, h.Harness, runnerOne, time.Minute, runnerKind(&j))
			runSteps(t, h, a, 0)
			write(t, h, a.Claim, a.Job.Spec.Unit, "during")
			result := job.Outcome{
				Succeeded:     true,
				LeaseLost:     false,
				Message:       "",
				ResourcesLeft: nil,
				UnstoredState: &tc.report,
			}
			if err := h.Claimer.Finish(t.Context(), a.Claim, result); err != nil {
				t.Fatal(err)
			}
			got := jobOf(t, h.Harness, j.ID)
			if got.State != job.StateSucceeded {
				t.Fatalf("job = %s, want the recorded success", got.State)
			}
			if rows := holds(t, got.Spec.Unit.UnitID()); len(rows) != 1 || rows[0] != "0/final-state-missing/" {
				t.Fatalf("holds = %v, want one open final-state-missing hold", rows)
			}
		})
	}
}

type unstoredWorldFactory = func(t *testing.T) (
	RecorderHarness,
	func(t *testing.T, statement string),
	func(t *testing.T, session, operation string, token int64, runner string),
)

// RunUnstoredStates tests the recovery file records of a job store: timely
// and late receipt, retry identity, conflict, closed window, takeover,
// restore fence, loss and the unfinished step checks. The newWorld function
// returns a fresh harness, a function that runs raw SQL for fixture rows that
// no port writes, and a function that inserts a launcher session row.
func RunUnstoredStates(
	t *testing.T,
	newWorld func(t *testing.T) (
		RecorderHarness,
		func(t *testing.T, statement string),
		func(t *testing.T, session, operation string, token int64, runner string),
	),
) {
	t.Helper()

	t.Run("kept receipt, retry and conflict", func(t *testing.T) {
		t.Parallel()
		unstoredStatesKeptRetry(t, newWorld)
	})
	t.Run("finish closes the window and refuses an identical retry", func(t *testing.T) {
		t.Parallel()
		unstoredStatesClosed(t, newWorld)
	})
	t.Run("late window after lease loss and deadline", func(t *testing.T) {
		t.Parallel()
		unstoredStatesLate(t, newWorld)
	})
	t.Run("takeover, wrong session and restore fence", func(t *testing.T) {
		t.Parallel()
		unstoredStatesTakeover(t, newWorld)
	})
	t.Run("loss record and no kept replacement", func(t *testing.T) {
		t.Parallel()
		unstoredStatesLoss(t, newWorld)
	})
}

func unstoredStatesKeptRetry(t *testing.T, newWorld unstoredWorldFactory) {
	t.Helper()
	h, _, insertSession := newWorld(t)
	records := unstoredRecords(t, h)
	f := setUp(t, h.Harness)
	j := dispatched(t, h.Harness, f, plannedJob{unit: "", op: job.OperationRefresh, steps: stepsThatMayFail()})
	a := claimOf(t, h.Harness, runnerOne, time.Minute, runnerKind(&j))
	mustBegin(t, h, a, stepApply)
	session := "ses-" + string(a.Claim.Job)
	insertSession(t, session, string(a.Claim.Claim.Operation), a.Claim.Claim.Token, a.Claim.Claim.Owner)
	key := unstoredKey(t, h, a, "ust-1")
	size := fixtureSizeFive
	body := []byte("hello")
	sha := hashHex(body)
	in := job.UnstoredStateInput{
		PC: a.Claim, SessionID: session, Step: stepApply, Result: job.UnstoredKept,
		Size: &size, SHA256: sha, ItemKey: key, BlobKey: blobKeyOf(t, a, stepApply),
		StoredSize: fixtureStoredSz, StoredMD5: fixtureStoredMD5, Reason: "",
	}
	rec, created, err := records.PutUnstoredState(t.Context(), in)
	if err != nil || !created || rec.Timing != job.UnstoredTimely || rec.SHA256 != sha || rec.Size == nil ||
		*rec.Size != size {
		t.Fatalf("PutUnstoredState = %+v, %v, %v; want a timely kept receipt", rec, created, err)
	}
	checkUnstoredIDs(t, &j, a, rec)
	again, created, err := records.PutUnstoredState(t.Context(), in)
	if err != nil || created || again.Attempt != rec.Attempt || again.SHA256 != sha {
		t.Fatalf("identical retry = %+v, %v, %v; want the same receipt", again, created, err)
	}
	other := in
	other.SHA256 = hashHex([]byte("other"))
	other.BlobKey = blobKeyOf(t, a, "apply-other")
	_, _, conflictErr := records.PutUnstoredState(t.Context(), other)
	if !errors.Is(conflictErr, job.ErrUnstoredConflict) {
		t.Fatalf("other bytes = %v, want ErrUnstoredConflict", conflictErr)
	}
	checkUnstoredStored(t, records, a, rec, in)
}

func checkUnstoredIDs(t *testing.T, j *job.Job, a *job.Assignment, rec job.UnstoredReceipt) {
	t.Helper()
	wantAttempt := job.UnstoredAttemptID(j.ID, 0, string(a.Claim.Claim.Operation), a.Claim.Claim.Token)
	if rec.Attempt != wantAttempt {
		t.Fatalf("attempt = %q, want the server-derived ID", rec.Attempt)
	}
	if rec.Invocation != job.UnstoredInvocationID(rec.Attempt, stepApply) {
		t.Fatalf("invocation = %q, want the server-derived ID", rec.Invocation)
	}
}

func checkUnstoredStored(
	t *testing.T, records job.UnstoredStates, a *job.Assignment, rec job.UnstoredReceipt, in job.UnstoredStateInput,
) {
	t.Helper()
	got, err := records.UnstoredState(t.Context(), a.Claim.Fence.Namespace, a.Claim.Job, rec.Attempt, rec.Invocation)
	if err != nil || got.SHA256 != in.SHA256 || got.BlobKey != in.BlobKey {
		t.Fatalf("UnstoredState = %+v, %v", got, err)
	}
	list, err := records.JobUnstoredStates(t.Context(), a.Claim.Fence.Namespace, a.Claim.Job)
	if err != nil || len(list) != 1 || list[0].Invocation != rec.Invocation {
		t.Fatalf("JobUnstoredStates = %+v, %v", list, err)
	}
}

func unstoredStatesClosed(t *testing.T, newWorld unstoredWorldFactory) {
	t.Helper()
	h, _, insertSession := newWorld(t)
	records := unstoredRecords(t, h)
	f := setUp(t, h.Harness)
	j := dispatched(t, h.Harness, f, plannedJob{unit: "", op: job.OperationRefresh, steps: stepsThatMayFail()})
	a := claimOf(t, h.Harness, runnerOne, time.Minute, runnerKind(&j))
	runSteps(t, h, a, 0)
	session := "ses-" + string(a.Claim.Job)
	insertSession(t, session, string(a.Claim.Claim.Operation), a.Claim.Claim.Token, a.Claim.Claim.Owner)
	key := unstoredKey(t, h, a, "ust-2")
	body := []byte("hello")
	size := int64(len(body))
	in := job.UnstoredStateInput{
		PC: a.Claim, SessionID: session, Step: stepApply, Result: job.UnstoredKept,
		Size: &size, SHA256: hashHex(body), ItemKey: key, BlobKey: blobKeyOf(t, a, stepApply),
		StoredSize: fixtureStoredSz, StoredMD5: fixtureStoredMD5, Reason: "",
	}
	if _, _, err := records.PutUnstoredState(t.Context(), in); err != nil {
		t.Fatal(err)
	}
	finishPhase(t, h, a, true, false)
	if _, _, err := records.PutUnstoredState(t.Context(), in); !errors.Is(err, job.ErrUnstoredClosed) {
		t.Fatalf("upload after finish = %v, want ErrUnstoredClosed", err)
	}
}

func unstoredStatesLate(t *testing.T, newWorld unstoredWorldFactory) {
	t.Helper()
	h, execSQL, insertSession := newWorld(t)
	records := unstoredRecords(t, h)
	f := setUp(t, h.Harness)
	j := dispatched(t, h.Harness, f, plannedJob{unit: "", op: job.OperationRefresh, steps: stepsThatMayFail()})
	a := claimOf(t, h.Harness, runnerOne, time.Minute, runnerKind(&j))
	mustBegin(t, h, a, stepApply)
	session := "ses-" + string(a.Claim.Job)
	insertSession(t, session, string(a.Claim.Claim.Operation), a.Claim.Claim.Token, a.Claim.Claim.Owner)
	expireMs := time.Now().Add(-10 * time.Minute).UnixMilli()
	execSQL(t, fmt.Sprintf("UPDATE durable_operations SET claim_expires_at_ms = %d WHERE id = '%s'",
		expireMs, a.Claim.Claim.Operation))
	key := unstoredKey(t, h, a, "ust-3")
	size := fixtureSizeFive
	in := job.UnstoredStateInput{
		PC: a.Claim, SessionID: session, Step: stepApply, Result: job.UnstoredKept,
		Size: &size, SHA256: hashHex([]byte("hello")), ItemKey: key,
		BlobKey: blobKeyOf(t, a, stepApply), StoredSize: fixtureStoredSz, StoredMD5: fixtureStoredMD5,
		Reason: "",
	}
	rec, _, err := records.PutUnstoredState(t.Context(), in)
	if err != nil || rec.Timing != job.UnstoredLate {
		t.Fatalf("late upload = %+v, %v, want late receipt", rec, err)
	}
	j2 := dispatched(
		t,
		h.Harness,
		f,
		plannedJob{unit: "unit-late2", op: job.OperationRefresh, steps: stepsThatMayFail()},
	)
	a2 := claimOf(t, h.Harness, runnerOne, time.Minute, runnerKind(&j2))
	mustBegin(t, h, a2, stepApply)
	session2 := "ses-" + string(a2.Claim.Job)
	insertSession(t, session2, string(a2.Claim.Claim.Operation), a2.Claim.Claim.Token, a2.Claim.Claim.Owner)
	oldMs := time.Now().Add(-30 * time.Minute).UnixMilli()
	execSQL(t, fmt.Sprintf("UPDATE durable_operations SET claim_expires_at_ms = %d WHERE id = '%s'",
		oldMs, a2.Claim.Claim.Operation))
	key2 := unstoredKey(t, h, a2, "ust-4")
	in2 := in
	in2.PC, in2.SessionID, in2.ItemKey, in2.BlobKey = a2.Claim, session2, key2, blobKeyOf(t, a2, stepApply)
	if _, _, err := records.PutUnstoredState(t.Context(), in2); !errors.Is(err, job.ErrUnstoredClosed) {
		t.Fatalf("upload past deadline = %v, want ErrUnstoredClosed", err)
	}
}

func unstoredStatesTakeover(t *testing.T, newWorld unstoredWorldFactory) {
	t.Helper()
	h, execSQL, insertSession := newWorld(t)
	records := unstoredRecords(t, h)
	f := setUp(t, h.Harness)
	j := dispatched(t, h.Harness, f, plannedJob{unit: "", op: job.OperationRefresh, steps: stepsThatMayFail()})
	a := claimOf(t, h.Harness, runnerOne, time.Minute, runnerKind(&j))
	mustBegin(t, h, a, stepApply)
	session := "ses-" + string(a.Claim.Job)
	insertSession(t, session, string(a.Claim.Claim.Operation), a.Claim.Claim.Token, a.Claim.Claim.Owner)
	key := unstoredKey(t, h, a, "ust-5")
	size := fixtureSizeFive
	in := job.UnstoredStateInput{
		PC: a.Claim, SessionID: session, Step: stepApply, Result: job.UnstoredKept,
		Size: &size, SHA256: hashHex([]byte("hello")), ItemKey: key,
		BlobKey: blobKeyOf(t, a, stepApply), StoredSize: fixtureStoredSz, StoredMD5: fixtureStoredMD5,
		Reason: "",
	}
	wrong := in
	wrong.SessionID = "ses-other"
	if _, _, err := records.PutUnstoredState(t.Context(), wrong); !errors.Is(err, job.ErrClaimLost) {
		t.Fatalf("other session = %v, want ErrClaimLost", err)
	}
	badStep := in
	badStep.Step = "prepare"
	if _, _, err := records.PutUnstoredState(t.Context(), badStep); !errors.Is(err, job.ErrInvalid) {
		t.Fatalf("non-changing step = %v, want ErrInvalid", err)
	}
	execSQL(t, fmt.Sprintf("UPDATE durable_operations SET claim_token = claim_token + 1 WHERE id = '%s'",
		a.Claim.Claim.Operation))
	if _, _, err := records.PutUnstoredState(t.Context(), in); !errors.Is(err, job.ErrUnstoredClosed) {
		t.Fatalf("after takeover = %v, want ErrUnstoredClosed", err)
	}
	if _, err := h.Domain.BumpFence(t.Context(), a.Claim.Fence); err != nil {
		t.Fatal(err)
	}
	if _, _, err := records.PutUnstoredState(t.Context(), in); !errors.Is(err, namespace.ErrFenced) {
		t.Fatalf("stale fence = %v, want namespace.ErrFenced", err)
	}
}

func unstoredStatesLoss(t *testing.T, newWorld unstoredWorldFactory) {
	t.Helper()
	h, _, insertSession := newWorld(t)
	records := unstoredRecords(t, h)
	f := setUp(t, h.Harness)
	j := dispatched(t, h.Harness, f, plannedJob{unit: "", op: job.OperationRefresh, steps: stepsThatMayFail()})
	a := claimOf(t, h.Harness, runnerOne, time.Minute, runnerKind(&j))
	mustBegin(t, h, a, stepApply)
	session := "ses-" + string(a.Claim.Job)
	insertSession(t, session, string(a.Claim.Claim.Operation), a.Claim.Claim.Token, a.Claim.Claim.Owner)
	size := fixtureSizeNine
	sha := hashHex([]byte("too-large"))
	lost := job.UnstoredStateInput{
		PC: a.Claim, SessionID: session, Step: stepApply, Result: job.UnstoredLost, Reason: job.UnstoredTooLarge,
		Size: &size, SHA256: sha, ItemKey: secret.PreparedItemKey{}, BlobKey: "", StoredSize: 0, StoredMD5: "",
	}
	rec, created, err := records.PutUnstoredState(t.Context(), lost)
	if err != nil || !created || rec.Result != job.UnstoredLost || rec.Reason != job.UnstoredTooLarge {
		t.Fatalf("lost receipt = %+v, %v, %v", rec, created, err)
	}
	key := unstoredKey(t, h, a, "ust-6")
	kept := job.UnstoredStateInput{
		PC: a.Claim, SessionID: session, Step: stepApply, Result: job.UnstoredKept,
		Size: &size, SHA256: sha, ItemKey: key, BlobKey: blobKeyOf(t, a, stepApply),
		StoredSize: fixtureStoredSz, StoredMD5: fixtureStoredMD5, Reason: "",
	}
	if _, _, err := records.PutUnstoredState(t.Context(), kept); !errors.Is(err, job.ErrUnstoredConflict) {
		t.Fatalf("kept after loss = %v, want ErrUnstoredConflict", err)
	}
}

type unstoredRecordsView struct {
	job.UnstoredStates
}

func unstoredRecords(t *testing.T, h RecorderHarness) *unstoredRecordsView {
	t.Helper()
	records, ok := h.Jobs.(job.UnstoredStates)
	if !ok {
		t.Fatal("the job store keeps no recovery file records")
	}

	return &unstoredRecordsView{UnstoredStates: records}
}

func unstoredKey(t *testing.T, h RecorderHarness, a *job.Assignment, itemID string) secret.PreparedItemKey {
	t.Helper()
	ns, err := h.Namespaces.GetNamespace(t.Context(), a.Claim.Fence.Namespace)
	if err != nil {
		t.Fatal(err)
	}
	unit := history.Unit{Namespace: ns.Name, Tool: a.Job.Spec.Unit.Tool(), ID: a.Job.Spec.Unit.UnitID()}
	ref, err := (history.ItemRef{Unit: unit, Kind: secret.ItemKindUnstoredState, Item: itemID}).KeyRef()
	if err != nil {
		t.Fatal(err)
	}
	return secrettest.PreparedKey(t, ref)
}

func blobKeyOf(t *testing.T, a *job.Assignment, write string) string {
	t.Helper()
	attempt := job.UnstoredAttemptID(a.Claim.Job, a.Claim.Phase, string(a.Claim.Claim.Operation), a.Claim.Claim.Token)
	invocation := job.UnstoredInvocationID(attempt, stepApply)
	key, err := job.UnstoredStateBlobKey(a.Claim.Job, attempt, invocation, "ustw-"+write)
	if err != nil {
		t.Fatal(err)
	}

	return key.String()
}

func hashHex(b []byte) string {
	sum := sha256.Sum256(b)

	return hex.EncodeToString(sum[:])
}
