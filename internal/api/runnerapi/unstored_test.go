//nolint:exhaustruct_v5 // Optional fields keep their zero values.
package runnerapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"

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

//nolint:revive // The port names each part of the recovery upload.
func (f *fakeUnstoredRecorder) PutKept(
	_ context.Context, pc job.PhaseClaim, unit identity.Object, sessionID, step string, body, signedSHA []byte,
) (job.UnstoredReceipt, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.kept = append(f.kept, keptCall{
		claim:   pc,
		unit:    unit,
		session: sessionID,
		step:    step,
		body:    string(body),
		sha:     append([]byte(nil), signedSHA...),
	})
	if f.putErr != nil {
		return job.UnstoredReceipt{}, f.putErr
	}
	return job.UnstoredReceipt{Step: step}, nil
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
	return job.UnstoredReceipt{Step: step, Result: job.UnstoredLost}, nil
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

//nolint:cyclop,gocognit // The test covers each refused and accepted upload case.
func TestUnstoredStateUpload(t *testing.T) {
	t.Parallel()

	t.Run("valid upload reaches the recorder with the signed digest", func(t *testing.T) {
		t.Parallel()
		fake := &fakeUnstoredRecorder{}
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
		if got.session != l.id || got.step != "apply" || got.body != string(body) ||
			!bytes.Equal(got.sha, sum(body)) {
			t.Fatalf("kept call = %+v", got)
		}
		if got.claim.Job == "" || got.claim.Claim.Token < 1 || got.claim.Claim.Operation == "" ||
			got.unit.String() != "opentofu:acme/network" {
			t.Fatalf("claim/unit = %+v %+v", got.claim, got.unit)
		}

		// A retry with the same bytes reaches the recorder too; the store
		// decides that it is the same receipt.
		status, out = l.do(l.upload(unstoredUploadPath("apply"), body))
		if status != http.StatusNoContent {
			t.Fatalf("retry = %d %s, want 204", status, out)
		}
	})

	t.Run("invalid step is 400 and reaches no recorder", func(t *testing.T) {
		t.Parallel()
		fake := &fakeUnstoredRecorder{}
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
	})

	t.Run("body with another hash than the signed header is bad-proof", func(t *testing.T) {
		t.Parallel()
		fake := &fakeUnstoredRecorder{}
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
	})

	t.Run("a file over the limit is 413 too-large", func(t *testing.T) {
		t.Parallel()
		fake := &fakeUnstoredRecorder{}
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
	})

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
			fake := &fakeUnstoredRecorder{putErr: tc.err}
			s := newUnstoredSessionEnv(t, fake)
			l := s.launch()
			status, out := l.do(l.upload(unstoredUploadPath("apply"), []byte("state bytes")))
			if status != tc.status || errorCodeOf(t, out) != tc.code {
				t.Fatalf("upload = %d %s, want %d %s", status, out, tc.status, tc.code)
			}
		})
	}
}

//nolint:cyclop,gocognit // The test covers each refused and accepted upload case.
func TestUnstoredStateFinish(t *testing.T) {
	t.Parallel()

	size := int64(11)
	sha := sha256Hex("state bytes")

	t.Run("kept file checks the server receipt", func(t *testing.T) {
		t.Parallel()
		fake := &fakeUnstoredRecorder{}
		s := newUnstoredSessionEnv(t, fake)
		l := s.launch()
		s.jobs.endPlan()
		status, out := l.do(l.post(protocol.PathSessionFinish, protocol.Finish{
			Succeeded: true, Message: "", ResourcesLeft: nil, LeaseLost: false,
			UnstoredState: &protocol.UnstoredState{Step: "apply", Result: "kept", Size: &size, SHA256: sha},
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
	})

	t.Run("kept file that the server lacks is 400 invalid and finishes nothing", func(t *testing.T) {
		t.Parallel()
		fake := &fakeUnstoredRecorder{checkErr: job.ErrUnstoredNone}
		s := newUnstoredSessionEnv(t, fake)
		l := s.launch()
		s.jobs.endPlan()
		status, out := l.do(l.post(protocol.PathSessionFinish, protocol.Finish{
			Succeeded:     true,
			UnstoredState: &protocol.UnstoredState{Step: "apply", Result: "kept", Size: &size, SHA256: sha},
		}))
		if status != http.StatusBadRequest || errorCodeOf(t, out) != protocol.ErrorInvalid {
			t.Fatalf("finish = %d %s, want 400 invalid", status, out)
		}
		if s.claimer.finished.Load() != 0 {
			t.Fatal("the phase finished after a refused kept file")
		}
	})

	t.Run("lost file records the loss", func(t *testing.T) {
		t.Parallel()
		fake := &fakeUnstoredRecorder{}
		s := newUnstoredSessionEnv(t, fake)
		l := s.launch()
		s.jobs.endPlan()
		status, out := l.do(l.post(protocol.PathSessionFinish, protocol.Finish{
			Succeeded: true, UnstoredState: &protocol.UnstoredState{Step: "apply", Result: "lost", Reason: "too-large"},
		}))
		if status != http.StatusNoContent {
			t.Fatalf("finish = %d %s, want 204", status, out)
		}
		fake.mu.Lock()
		defer fake.mu.Unlock()
		if len(fake.lost) != 1 || fake.lost[0].step != "apply" || fake.lost[0].report.Reason != "too-large" {
			t.Fatalf("lost calls = %+v", fake.lost)
		}
	})

	t.Run("lost file after a kept one is 400 invalid", func(t *testing.T) {
		t.Parallel()
		fake := &fakeUnstoredRecorder{lostErr: job.ErrUnstoredConflict}
		s := newUnstoredSessionEnv(t, fake)
		l := s.launch()
		s.jobs.endPlan()
		status, out := l.do(l.post(protocol.PathSessionFinish, protocol.Finish{
			Succeeded:     true,
			UnstoredState: &protocol.UnstoredState{Step: "apply", Result: "lost", Reason: "not-accepted"},
		}))
		if status != http.StatusBadRequest || errorCodeOf(t, out) != protocol.ErrorInvalid {
			t.Fatalf("finish = %d %s, want 400 invalid", status, out)
		}
	})

	t.Run("malformed report is 400 invalid before the recorder", func(t *testing.T) {
		t.Parallel()
		fake := &fakeUnstoredRecorder{}
		s := newUnstoredSessionEnv(t, fake)
		l := s.launch()
		status, out := l.do(l.post(protocol.PathSessionFinish, protocol.Finish{
			Succeeded: true, UnstoredState: &protocol.UnstoredState{Step: "apply", Result: "lost", Reason: "other"},
		}))
		if status != http.StatusBadRequest || errorCodeOf(t, out) != protocol.ErrorInvalid {
			t.Fatalf("finish = %d %s, want 400 invalid", status, out)
		}
		fake.mu.Lock()
		defer fake.mu.Unlock()
		if len(fake.lost) != 0 || len(fake.checks) != 0 {
			t.Fatalf("recorder got a malformed report: lost=%d checks=%d", len(fake.lost), len(fake.checks))
		}
	})

	t.Run("no recorder refuses a report", func(t *testing.T) {
		t.Parallel()
		s := newSessionEnvWith(t, wiringBackends()[0], nil)
		l := s.launch()
		s.jobs.endPlan()
		status, out := l.do(l.post(protocol.PathSessionFinish, protocol.Finish{
			Succeeded: true, UnstoredState: &protocol.UnstoredState{Step: "apply", Result: "lost", Reason: "too-large"},
		}))
		if status != http.StatusBadRequest || errorCodeOf(t, out) != protocol.ErrorInvalid {
			t.Fatalf("finish = %d %s, want 400 invalid", status, out)
		}
	})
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

//nolint:cyclop // The test covers the late upload window.
func TestUnstoredStateLateUpload(t *testing.T) {
	t.Parallel()

	fake := &fakeUnstoredRecorder{}
	var env *sessionEnv
	s := newSessionEnvWith(t, wiringBackends()[0], func(cfg *runnerapi.Config) {
		cfg.Unstored = fake
		cfg.Jobs = lateJobs{env: func() *sessionEnv { return env }}
	})
	env = s
	l := s.launch()
	s.jobs.endPlan()

	// Finish the phase with no recovery file. The claim ends, and the session
	// becomes an ended launcher session for the late window.
	status, out := l.do(l.post(protocol.PathSessionFinish, protocol.Finish{Succeeded: false}))
	if status != http.StatusNoContent {
		t.Fatalf("finish = %d %s, want 204", status, out)
	}

	body := []byte("state bytes")
	status, out = l.do(l.upload(unstoredUploadPath("apply"), body))
	if status != http.StatusNoContent {
		t.Fatalf("late upload = %d %s, want 204", status, out)
	}
	fake.mu.Lock()
	if len(fake.kept) != 1 || fake.kept[0].session != l.id || fake.kept[0].step != "apply" ||
		fake.kept[0].body != string(body) || !bytes.Equal(fake.kept[0].sha, sum(body)) {
		fake.mu.Unlock()
		t.Fatalf("late kept calls = %+v", fake.kept)
	}
	// The late path derives the operation from the ended session.
	if fake.kept[0].claim.Claim.Operation == "" || fake.kept[0].claim.Claim.Token < 1 ||
		fake.kept[0].claim.Job != job.ID("job-1/0") {
		fake.mu.Unlock()
		t.Fatalf("late claim = %+v", fake.kept[0].claim)
	}
	fake.mu.Unlock()

	// A closed late window is 409 claim-lost.
	fake.mu.Lock()
	fake.putErr = job.ErrUnstoredClosed
	fake.mu.Unlock()
	status, out = l.do(l.upload(unstoredUploadPath("apply"), body))
	if status != http.StatusConflict || errorCodeOf(t, out) != protocol.ErrorClaimLost {
		t.Fatalf("closed late upload = %d %s, want 409 claim-lost", status, out)
	}
}
