package runnerapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/api/runnerapi"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

type keptCall struct {
	claim   job.PhaseClaim
	unit    identity.Object
	session string
	step    string
	body    string
	sha     []byte
}

type lostCall struct {
	claim   job.PhaseClaim
	session string
	step    string
	report  job.UnstoredState
}

type checkCall struct {
	claim  job.PhaseClaim
	step   string
	report job.UnstoredState
}

type fakeUnstoredRecorder struct {
	mu       sync.Mutex
	kept     []keptCall
	lost     []lostCall
	checks   []checkCall
	putErr   error
	lostErr  error
	checkErr error
}

func newFakeUnstoredRecorder() *fakeUnstoredRecorder {
	return &fakeUnstoredRecorder{
		mu: sync.Mutex{}, kept: nil, lost: nil, checks: nil,
		putErr: nil, lostErr: nil, checkErr: nil,
	}
}

func (f *fakeUnstoredRecorder) PutKept(
	_ context.Context, in runnerapi.UnstoredKept,
) (job.UnstoredReceipt, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.kept = append(f.kept, keptCall{
		claim:   in.Claim,
		unit:    in.Unit,
		session: in.SessionID,
		step:    in.Step,
		body:    string(in.Body),
		sha:     append([]byte(nil), in.SignedSHA...),
	})
	if f.putErr != nil {
		return job.UnstoredReceipt{}, f.putErr
	}
	return job.UnstoredReceipt{
		Step:            in.Step,
		NamespaceID:     "",
		Job:             "",
		Attempt:         "",
		Invocation:      "",
		WorkspaceID:     "",
		SessionID:       "",
		ClaimID:         "",
		Timing:          "",
		Result:          "",
		Reason:          "",
		ItemKey:         "",
		BlobKey:         "",
		StoredMD5:       "",
		StoredSize:      0,
		SHA256:          "",
		Size:            nil,
		ReceivedAt:      time.Time{},
		StoredAt:        time.Time{},
		ExpiresAt:       time.Time{},
		Reconciled:      time.Time{},
		StoredVersionID: "",
		StoredBy:        "",
	}, nil
}

func (f *fakeUnstoredRecorder) PutLost(
	_ context.Context, pc job.PhaseClaim, sessionID, step string, report job.UnstoredState,
) (job.UnstoredReceipt, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lost = append(f.lost, lostCall{claim: pc, session: sessionID, step: step, report: report})
	if f.lostErr != nil {
		return job.UnstoredReceipt{}, f.lostErr
	}
	return job.UnstoredReceipt{
		Step:            step,
		Result:          job.UnstoredLost,
		NamespaceID:     "",
		Job:             "",
		Attempt:         "",
		Invocation:      "",
		WorkspaceID:     "",
		SessionID:       "",
		ClaimID:         "",
		Timing:          "",
		Reason:          "",
		ItemKey:         "",
		BlobKey:         "",
		StoredMD5:       "",
		StoredSize:      0,
		SHA256:          "",
		Size:            nil,
		ReceivedAt:      time.Time{},
		StoredAt:        time.Time{},
		ExpiresAt:       time.Time{},
		Reconciled:      time.Time{},
		StoredVersionID: "",
		StoredBy:        "",
	}, nil
}

func (f *fakeUnstoredRecorder) CheckFinishKept(
	_ context.Context, pc job.PhaseClaim, step string, report job.UnstoredState,
) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.checks = append(f.checks, checkCall{claim: pc, step: step, report: report})
	return f.checkErr
}

func unstoredUploadPath(step string) string {
	return strings.Replace(protocol.PathSessionUnstoredState, "{step}", step, 1)
}

func newUnstoredSessionEnv(t *testing.T, fake *fakeUnstoredRecorder) *sessionEnv {
	t.Helper()
	return newSessionEnvWith(t, wiringBackends()[0], func(cfg *runnerapi.Config) {
		cfg.Unstored = fake
	})
}

func errorCodeOf(t *testing.T, body []byte) string {
	t.Helper()
	var e protocol.Error
	if err := json.Unmarshal(body, &e); err != nil {
		t.Fatalf("decode error %q: %v", body, err)
	}
	return e.Code
}

func TestUnstoredStateUpload(t *testing.T) {
	t.Parallel()
	t.Run("valid upload reaches the recorder with the signed digest", func(t *testing.T) {
		t.Parallel()
		unstoredUploadValid(t)
	})
	t.Run("invalid step is 400 and reaches no recorder", func(t *testing.T) {
		t.Parallel()
		unstoredUploadInvalidStep(t)
	})
	t.Run("body with another hash than the signed header is bad-proof", func(t *testing.T) {
		t.Parallel()
		unstoredUploadHashMismatch(t)
	})
	t.Run("a file over the limit is 413 too-large", func(t *testing.T) {
		t.Parallel()
		unstoredUploadTooLarge(t)
	})
	t.Run("store refusals", func(t *testing.T) {
		t.Parallel()
		unstoredUploadStoreRefusals(t)
	})
}

func unstoredUploadValid(t *testing.T) {
	t.Helper()
	fake := newFakeUnstoredRecorder()
	s := newUnstoredSessionEnv(t, fake)
	l := s.launch()
	body := []byte("state bytes")
	status, out := l.do(l.upload(unstoredUploadPath("apply"), body))
	if status != http.StatusNoContent {
		t.Fatalf("upload = %d %s, want 204", status, out)
	}
	fake.mu.Lock()
	if len(fake.kept) != 1 {
		fake.mu.Unlock()
		t.Fatalf("kept calls = %d, want 1", len(fake.kept))
	}
	got := fake.kept[0]
	fake.mu.Unlock()
	if got.session != l.id || got.step != "apply" || got.body != string(body) || !bytes.Equal(got.sha, sum(body)) {
		t.Fatalf("kept call = %+v", got)
	}
	if got.claim.Job == "" || got.claim.Claim.Token < 1 || got.claim.Claim.Operation == "" ||
		got.unit.String() != "opentofu:acme/network" {
		t.Fatalf("claim/unit = %+v %+v", got.claim, got.unit)
	}
	status, out = l.do(l.upload(unstoredUploadPath("apply"), body))
	if status != http.StatusNoContent {
		t.Fatalf("retry = %d %s, want 204", status, out)
	}
}

func unstoredUploadInvalidStep(t *testing.T) {
	t.Helper()
	fake := newFakeUnstoredRecorder()
	s := newUnstoredSessionEnv(t, fake)
	l := s.launch()
	status, out := l.do(l.upload(unstoredUploadPath("BAD"), []byte("x")))
	if status != http.StatusBadRequest || errorCodeOf(t, out) != protocol.ErrorInvalid {
		t.Fatalf("bad step = %d %s, want 400 invalid", status, out)
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if len(fake.kept) != 0 {
		t.Fatalf("recorder got %d calls for an invalid step", len(fake.kept))
	}
}

func unstoredUploadHashMismatch(t *testing.T) {
	t.Helper()
	fake := newFakeUnstoredRecorder()
	s := newUnstoredSessionEnv(t, fake)
	l := s.launch()
	c := l.upload(unstoredUploadPath("apply"), []byte("state bytes"))
	c.content = []byte("other bytes")
	status, out := l.do(c)
	if status != http.StatusUnauthorized || errorCodeOf(t, out) != protocol.ErrorBadProof {
		t.Fatalf("hash mismatch = %d %s, want 401 bad-proof", status, out)
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if len(fake.kept) != 0 {
		t.Fatalf("recorder got %d calls for a hash mismatch", len(fake.kept))
	}
}

func unstoredUploadTooLarge(t *testing.T) {
	t.Helper()
	fake := newFakeUnstoredRecorder()
	s := newUnstoredSessionEnv(t, fake)
	l := s.launch()
	body := bytes.Repeat([]byte("x"), job.MaxUnstoredStateBytes+1)
	status, out := l.do(l.upload(unstoredUploadPath("apply"), body))
	if status != http.StatusRequestEntityTooLarge || errorCodeOf(t, out) != protocol.ErrorTooLarge {
		t.Fatalf("too large = %d %s, want 413 too-large", status, out)
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if len(fake.kept) != 0 {
		t.Fatalf("recorder got %d calls for an oversized file", len(fake.kept))
	}
}

func unstoredUploadStoreRefusals(t *testing.T) {
	t.Helper()
	for _, tc := range []struct {
		name   string
		err    error
		status int
		code   string
	}{
		{"conflicting bytes", job.ErrUnstoredConflict, http.StatusConflict, protocol.ErrorConflict},
		{"closed window", job.ErrUnstoredClosed, http.StatusConflict, protocol.ErrorClaimLost},
		{"too large from store", job.ErrUnstoredTooLarge, http.StatusRequestEntityTooLarge, protocol.ErrorTooLarge},
		{"invalid", job.ErrInvalid, http.StatusBadRequest, protocol.ErrorInvalid},
	} {
		t.Run("store refusal "+tc.name, func(t *testing.T) {
			t.Parallel()
			unstoredUploadStoreRefusal(t, tc.err, tc.status, tc.code)
		})
	}
}

func unstoredUploadStoreRefusal(t *testing.T, err error, status int, code string) {
	t.Helper()
	fake := newFakeUnstoredRecorder()
	fake.putErr = err
	s := newUnstoredSessionEnv(t, fake)
	l := s.launch()
	gotStatus, out := l.do(l.upload(unstoredUploadPath("apply"), []byte("state bytes")))
	if gotStatus != status || errorCodeOf(t, out) != code {
		t.Fatalf("upload = %d %s, want %d %s", gotStatus, out, status, code)
	}
}

func TestUnstoredStateFinish(t *testing.T) {
	t.Parallel()
	size := int64(11)
	sha := sha256Hex("state bytes")
	t.Run("kept file checks the server receipt", func(t *testing.T) {
		t.Parallel()
		unstoredFinishKept(t, size, sha)
	})
	t.Run("kept file that the server lacks is 400 invalid and finishes nothing", func(t *testing.T) {
		t.Parallel()
		unstoredFinishKeptMissing(t, size, sha)
	})
	t.Run("lost file records the loss", func(t *testing.T) {
		t.Parallel()
		unstoredFinishLost(t)
	})
	t.Run("lost file after a kept one is 400 invalid", func(t *testing.T) {
		t.Parallel()
		unstoredFinishLostConflict(t)
	})
	t.Run("malformed report is 400 invalid before the recorder", func(t *testing.T) {
		t.Parallel()
		unstoredFinishMalformed(t)
	})
	t.Run("no recorder refuses a report", func(t *testing.T) {
		t.Parallel()
		unstoredFinishNoRecorder(t)
	})
}

func unstoredKeptReport(size int64, sha string) *protocol.UnstoredState {
	return &protocol.UnstoredState{Step: "apply", Result: "kept", Size: &size, SHA256: sha, Reason: ""}
}

func unstoredLostReport(reason string) *protocol.UnstoredState {
	return &protocol.UnstoredState{Step: "apply", Result: "lost", Reason: reason, Size: nil, SHA256: ""}
}

func unstoredFinishKept(t *testing.T, size int64, sha string) {
	t.Helper()
	fake := newFakeUnstoredRecorder()
	s := newUnstoredSessionEnv(t, fake)
	l := s.launch()
	s.jobs.endPlan()
	status, out := l.do(l.post(protocol.PathSessionFinish, protocol.Finish{
		Succeeded: true, Message: "", ResourcesLeft: nil, LeaseLost: false,
		UnstoredState: unstoredKeptReport(size, sha),
	}))
	if status != http.StatusNoContent {
		t.Fatalf("finish = %d %s, want 204", status, out)
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if len(fake.checks) != 1 || fake.checks[0].step != "apply" || fake.checks[0].report.SHA256 != sha ||
		fake.checks[0].report.Size == nil || *fake.checks[0].report.Size != size {
		t.Fatalf("keep checks = %+v", fake.checks)
	}
	if len(fake.lost) != 0 {
		t.Fatalf("lost calls = %d, want 0", len(fake.lost))
	}
}

func unstoredFinishKeptMissing(t *testing.T, size int64, sha string) {
	t.Helper()
	fake := newFakeUnstoredRecorder()
	fake.checkErr = job.ErrUnstoredNone
	s := newUnstoredSessionEnv(t, fake)
	l := s.launch()
	s.jobs.endPlan()
	status, out := l.do(l.post(protocol.PathSessionFinish, protocol.Finish{
		Succeeded: true, UnstoredState: unstoredKeptReport(size, sha),
		Message: "", ResourcesLeft: nil, LeaseLost: false,
	}))
	if status != http.StatusBadRequest || errorCodeOf(t, out) != protocol.ErrorInvalid {
		t.Fatalf("finish = %d %s, want 400 invalid", status, out)
	}
	if s.claimer.finished.Load() != 0 {
		t.Fatal("the phase finished after a refused kept file")
	}
}

func unstoredFinishLost(t *testing.T) {
	t.Helper()
	fake := newFakeUnstoredRecorder()
	s := newUnstoredSessionEnv(t, fake)
	l := s.launch()
	s.jobs.endPlan()
	status, out := l.do(l.post(protocol.PathSessionFinish, protocol.Finish{
		Succeeded: true, UnstoredState: unstoredLostReport("too-large"),
		Message: "", ResourcesLeft: nil, LeaseLost: false,
	}))
	if status != http.StatusNoContent {
		t.Fatalf("finish = %d %s, want 204", status, out)
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if len(fake.lost) != 1 || fake.lost[0].step != "apply" || fake.lost[0].report.Reason != "too-large" {
		t.Fatalf("lost calls = %+v", fake.lost)
	}
}

func unstoredFinishLostConflict(t *testing.T) {
	t.Helper()
	fake := newFakeUnstoredRecorder()
	fake.lostErr = job.ErrUnstoredConflict
	s := newUnstoredSessionEnv(t, fake)
	l := s.launch()
	s.jobs.endPlan()
	status, out := l.do(l.post(protocol.PathSessionFinish, protocol.Finish{
		Succeeded: true, UnstoredState: unstoredLostReport("not-accepted"),
		Message: "", ResourcesLeft: nil, LeaseLost: false,
	}))
	if status != http.StatusBadRequest || errorCodeOf(t, out) != protocol.ErrorInvalid {
		t.Fatalf("finish = %d %s, want 400 invalid", status, out)
	}
}

func unstoredFinishMalformed(t *testing.T) {
	t.Helper()
	fake := newFakeUnstoredRecorder()
	s := newUnstoredSessionEnv(t, fake)
	l := s.launch()
	status, out := l.do(l.post(protocol.PathSessionFinish, protocol.Finish{
		Succeeded: true, UnstoredState: unstoredLostReport("other"),
		Message: "", ResourcesLeft: nil, LeaseLost: false,
	}))
	if status != http.StatusBadRequest || errorCodeOf(t, out) != protocol.ErrorInvalid {
		t.Fatalf("finish = %d %s, want 400 invalid", status, out)
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if len(fake.lost) != 0 || len(fake.checks) != 0 {
		t.Fatalf("recorder got a malformed report: lost=%d checks=%d", len(fake.lost), len(fake.checks))
	}
}

func unstoredFinishNoRecorder(t *testing.T) {
	t.Helper()
	s := newSessionEnvWith(t, wiringBackends()[0], nil)
	l := s.launch()
	s.jobs.endPlan()
	status, out := l.do(l.post(protocol.PathSessionFinish, protocol.Finish{
		Succeeded: true, UnstoredState: unstoredLostReport("too-large"),
		Message: "", ResourcesLeft: nil, LeaseLost: false,
	}))
	if status != http.StatusBadRequest || errorCodeOf(t, out) != protocol.ErrorInvalid {
		t.Fatalf("finish = %d %s, want 400 invalid", status, out)
	}
}

// lateJobs wraps sessionJobs.Get so that the phase operation matches the
// durable claim of the session, as a real job record does.
type lateJobs struct {
	env func() *sessionEnv
}

func (j lateJobs) Get(ctx context.Context, id job.ID) (job.Job, error) {
	s := j.env()
	got, err := s.jobs.Get(ctx, id)
	if err != nil {
		return job.Job{}, err
	}
	if len(got.Phases) > 0 {
		got.Phases[0].Operation = s.work.Operation
	}
	return got, nil
}

func TestUnstoredStateLateUpload(t *testing.T) {
	t.Parallel()
	fake := newFakeUnstoredRecorder()
	s, l := unstoredLateSession(t, fake)
	s.jobs.endPlan()
	endLatePhase(t, l)
	body := []byte("state bytes")
	checkLateKeptUpload(t, l, fake, body)
	checkLateClosedUpload(t, l, fake, body)
}

func unstoredLateSession(t *testing.T, fake *fakeUnstoredRecorder) (*sessionEnv, *launcher) {
	t.Helper()
	var env *sessionEnv
	s := newSessionEnvWith(t, wiringBackends()[0], func(cfg *runnerapi.Config) {
		cfg.Unstored = fake
		cfg.Jobs = lateJobs{env: func() *sessionEnv { return env }}
	})
	env = s

	l := s.launch()

	return s, l
}

func endLatePhase(t *testing.T, l *launcher) {
	t.Helper()
	status, out := l.do(l.post(protocol.PathSessionFinish, protocol.Finish{
		Succeeded: false, Message: "", ResourcesLeft: nil, LeaseLost: false, UnstoredState: nil,
	}))
	if status != http.StatusNoContent {
		t.Fatalf("finish = %d %s, want 204", status, out)
	}
}

func checkLateKeptUpload(t *testing.T, l *launcher, fake *fakeUnstoredRecorder, body []byte) {
	t.Helper()
	status, out := l.do(l.upload(unstoredUploadPath("apply"), body))
	if status != http.StatusNoContent {
		t.Fatalf("late upload = %d %s, want 204", status, out)
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if len(fake.kept) != 1 || fake.kept[0].session != l.id || fake.kept[0].step != "apply" ||
		fake.kept[0].body != string(body) || !bytes.Equal(fake.kept[0].sha, sum(body)) {
		t.Fatalf("late kept calls = %+v", fake.kept)
	}
	if fake.kept[0].claim.Claim.Operation == "" || fake.kept[0].claim.Claim.Token < 1 ||
		fake.kept[0].claim.Job != job.ID("job-1/0") {
		t.Fatalf("late claim = %+v", fake.kept[0].claim)
	}
}

func checkLateClosedUpload(t *testing.T, l *launcher, fake *fakeUnstoredRecorder, body []byte) {
	t.Helper()
	fake.mu.Lock()
	fake.putErr = job.ErrUnstoredClosed
	fake.mu.Unlock()
	status, out := l.do(l.upload(unstoredUploadPath("apply"), body))
	if status != http.StatusConflict || errorCodeOf(t, out) != protocol.ErrorClaimLost {
		t.Fatalf("closed late upload = %d %s, want 409 claim-lost", status, out)
	}
}
