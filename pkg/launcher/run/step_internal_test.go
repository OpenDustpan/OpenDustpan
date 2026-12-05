package run

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/launcher/session"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// guardTransport answers the session calls of the function tests.
type guardTransport struct {
	mu         sync.Mutex
	assignment protocol.Assignment
	begin      func()
	ends       int
}

// Do answers one session call.
func (t *guardTransport) Do(_ context.Context, req *session.Request) (*session.Response, error) {
	t.mu.Lock()
	defer t.mu.Unlock()

	switch {
	case req.Path == protocol.PathSession:
		body, err := json.Marshal(protocol.SessionResponse{
			Session: "ses-1", ExpiresAt: time.Now(), Lease: protocol.FromStd(time.Minute),
			AssignmentVersion: 1, Assignment: t.assignment,
		})
		if err != nil {
			return nil, err
		}

		return &session.Response{Status: 200, Body: body}, nil
	case req.Path == protocol.PathSessionRenew:
		body, err := json.Marshal(protocol.RenewResponse{ExpiresAt: time.Now(), Canceled: false, SessionOpen: false})
		if err != nil {
			return nil, err
		}

		return &session.Response{Status: 200, Body: body}, nil
	case strings.HasSuffix(req.Path, "/begin"):
		if t.begin != nil {
			t.begin()
		}

		return &session.Response{Status: 204}, nil
	case strings.HasSuffix(req.Path, "/end"):
		t.ends++

		return &session.Response{Status: 204}, nil
	default:
		return &session.Response{Status: 204}, nil
	}
}

// guardAudit records refusals.
type guardAudit struct {
	mu    sync.Mutex
	calls []string
}

// RecordStepRefusal records one refusal.
func (a *guardAudit) RecordStepRefusal(_ context.Context, claim, step, reason string) error {
	a.mu.Lock()
	defer a.mu.Unlock()

	a.calls = append(a.calls, claim+" "+step+" "+reason)

	return nil
}

// guardStore returns the step store of a new directory.
func guardStore(t *testing.T) *StepStore {
	t.Helper()

	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatalf("open the steps root: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := root.Close(); closeErr != nil {
			t.Errorf("close the steps root: %v", closeErr)
		}
	})

	return NewStepState(root)
}

// guardRun returns a run against a session with assignment a.
func guardRun(t *testing.T, tr *guardTransport, a protocol.Assignment) *phaseRun {
	t.Helper()

	if a.Job == "" {
		a.Job = "job-1"
	}

	if a.Phase == "" {
		a.Phase = "plan"
	}

	tr.assignment = a

	client := &session.Client{Server: "https://dustpan.example.com", Transport: tr, Release: "0.0.1", Now: nil}

	sess, err := session.Open(t.Context(), client, "dph_0123456789abcdefSECRET")
	if err != nil {
		t.Fatalf("open the session: %v", err)
	}

	workDir := t.TempDir()

	for _, dir := range []string{"checkout", "home", "tmp"} {
		if err = os.Mkdir(filepath.Join(workDir, dir), 0o700); err != nil {
			t.Fatalf("make the %s directory: %v", dir, err)
		}
	}

	cfg := &Config{
		Client: client, Handoff: "dph_0123456789abcdefSECRET", WorkDir: workDir, Path: os.Getenv("PATH"),
		Logger: slog.New(slog.DiscardHandler), Stop: nil, Grace: nil, RenewEvery: 0, ChunkSize: 0, FlushEvery: 0,
		Retry: 0, Sleep: nil, StepState: nil, Audit: nil,
	}

	return &phaseRun{
		cfg: cfg, log: slog.New(slog.DiscardHandler), sess: sess, profile: "", claim: a.Job + "/" + a.Phase,
		store: guardStore(t), audit: &guardAudit{mu: sync.Mutex{}, calls: nil},
		processIdent: readProcessIdentity, kill: syscall.Kill, mu: sync.Mutex{}, lost: false, canceled: false,
		events: make(chan struct{}, 1), checkout: filepath.Join(workDir, "checkout"),
		home: filepath.Join(workDir, "home"), tmp: filepath.Join(workDir, "tmp"),
	}
}

// killRecorder records each signal and remembers the first.
type killRecorder struct {
	mu    sync.Mutex
	calls []syscall.Signal
	pids  []int
}

func (k *killRecorder) kill(pid int, sig syscall.Signal) error {
	k.mu.Lock()
	defer k.mu.Unlock()

	k.calls = append(k.calls, sig)
	k.pids = append(k.pids, pid)

	return nil
}

func (k *killRecorder) signals() []syscall.Signal {
	k.mu.Lock()
	defer k.mu.Unlock()

	return append([]syscall.Signal(nil), k.calls...)
}

// TestResumeStepEndsOrphan proves that a step that ran before a restart has
// its process group ended once, and that the step is not started again.
func TestResumeStepEndsOrphan(t *testing.T) {
	t.Parallel()

	r := guardRun(t, &guardTransport{mu: sync.Mutex{}, assignment: protocol.Assignment{}, begin: nil, ends: 0},
		protocol.Assignment{})
	rec := &killRecorder{mu: sync.Mutex{}, calls: nil, pids: nil}
	r.kill = rec.kill
	r.processIdent = func(pid int) (processIdentity, error) {
		return processIdentity{bootID: "0123abcd-0000", start: "42"}, nil
	}

	st := StepState{
		Name: "step", State: stepRunning, ExitCode: -1, Reason: "", StartedAt: time.Now().UTC().Format(time.RFC3339Nano),
		FinishedAt: "", NextLogSeq: 0, LogChunks: 0, LogSHA256: "", LogNotStore: false, Pid: 12345,
		PidStart: "0123abcd-0000:42", BootID: "0123abcd-0000", Reported: false,
	}

	res := r.resumeStep(t.Context(), &protocol.Step{Name: "step"}, st)
	if res.exitCode != -1 {
		t.Fatalf("resumeStep = %+v, want the stored exit code -1", res)
	}

	signals := rec.signals()
	if len(signals) != 1 || signals[0] != syscall.SIGKILL {
		t.Fatalf("signals = %v, want one SIGKILL", signals)
	}

	if pids := rec.pids; len(pids) != 1 || pids[0] != -12345 {
		t.Fatalf("kill pids = %v, want -12345", pids)
	}

	if tr := r.sess; tr == nil {
		t.Fatal("the session is nil")
	}
}

// TestOnStartIdentityReadFails proves that a failed read of the process
// identity fails the start with the local state error, and not with the
// unknown identity error.
func TestOnStartIdentityReadFails(t *testing.T) {
	t.Parallel()

	r := guardRun(t, &guardTransport{mu: sync.Mutex{}, assignment: protocol.Assignment{}, begin: nil, ends: 0},
		protocol.Assignment{})
	rec := &killRecorder{mu: sync.Mutex{}, calls: nil, pids: nil}
	r.kill = rec.kill

	ioErr := errors.New("read the stat file")
	r.processIdent = func(int) (processIdentity, error) {
		return processIdentity{}, ioErr
	}

	cmd := exec.Command("sleep", "60")
	cmd.SysProcAttr = sysProcAttr()

	err := r.waitStarted("step", cmd)
	if !errors.Is(err, errStepState) {
		t.Fatalf("waitStarted = %v, want errStepState", err)
	}

	if errors.Is(err, errProcessStartUnknown) {
		t.Fatalf("waitStarted = %v, want an error that is not errProcessStartUnknown", err)
	}

	if !strings.Contains(err.Error(), errStepState.Error()) {
		t.Fatalf("waitStarted = %q, want the text %q", err, errStepState)
	}

	if signals := rec.signals(); len(signals) != 1 || signals[0] != syscall.SIGKILL {
		t.Fatalf("signals = %v, want one SIGKILL", signals)
	}

	if cmd.Process != nil {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		_ = cmd.Wait()
	}
}

// TestWaitStartedKillsGroupWhenOnStartFails proves that a process that does
// not end by itself is killed at once when the local state cannot be stored.
func TestWaitStartedKillsGroupWhenOnStartFails(t *testing.T) {
	t.Parallel()

	r := guardRun(t, &guardTransport{mu: sync.Mutex{}, assignment: protocol.Assignment{}, begin: nil, ends: 0},
		protocol.Assignment{})

	// The state file of the step is a directory, so the store of the start
	// identity fails after the process started.
	if err := os.Mkdir(filepath.Join(r.store.root.Name(), "step"), 0o700); err != nil {
		t.Fatalf("make the hostile state directory: %v", err)
	}

	rec := &killRecorder{mu: sync.Mutex{}, calls: nil, pids: nil}
	r.kill = rec.kill

	cmd := exec.Command("sleep", "60")
	cmd.SysProcAttr = sysProcAttr()

	started := time.Now()
	err := r.waitStarted("step", cmd)
	if !errors.Is(err, errStepState) {
		t.Fatalf("waitStarted = %v, want errStepState", err)
	}

	if time.Since(started) > 5*time.Second {
		t.Fatalf("waitStarted took %v, want the kill before the deadline", time.Since(started))
	}

	if signals := rec.signals(); len(signals) != 1 || signals[0] != syscall.SIGKILL {
		t.Fatalf("signals = %v, want one SIGKILL", signals)
	}

	if cmd.Process != nil {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		_ = cmd.Wait()
	}
}

// TestFreshStepLostClaimSkipsReport proves that a claim lost during a step
// keeps the step result, sends no end report, and leaves no reported state.
func TestFreshStepLostClaimSkipsReport(t *testing.T) {
	t.Parallel()

	tr := &guardTransport{mu: sync.Mutex{}, assignment: protocol.Assignment{}, begin: nil, ends: 0}
	r := guardRun(t, tr, protocol.Assignment{})

	lost := make(chan struct{})
	tr.begin = func() {
		close(lost)
	}

	time.AfterFunc(50*time.Millisecond, r.markLost)

	res := r.freshStep(t.Context(), &protocol.Step{
		Name: "step", Role: "hook", Args: []string{"sleep", "0.2"}, Env: nil, Dir: "", Timeout: 0,
		AllowFailure: false, ChangesResources: false, Outputs: nil,
	})
	<-lost

	if res.exitCode != -1 {
		t.Fatalf("freshStep = %+v, want the result of the killed step", res)
	}

	tr.mu.Lock()
	ends := tr.ends
	tr.mu.Unlock()

	if ends != 0 {
		t.Fatalf("end reports = %d, want no report after a lost claim", ends)
	}

	st, err := r.store.Load("step")
	if err != nil {
		t.Fatalf("load the stored state: %v", err)
	}

	if st.Reported {
		t.Fatal("the stored state is reported after a lost claim")
	}
}

// TestAuthorizeClaimAtUseDenies checks the claim check at use, including a
// session whose job ID is hostile and a claim that is empty.
func TestAuthorizeClaimAtUseDenies(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		job      string
		claim    string
		wantDeny bool
	}{
		{"the claim of the session", "job-1", "job-1/plan", false},
		{"another claim", "job-1", "job-2/plan", true},
		{"an empty claim", "job-1", "", true},
		{"a hostile job ID", "../../escape", "", true},
		{"a hostile job ID with a claim", "../../escape", "../../escape/plan", true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			r := guardRun(t, &guardTransport{mu: sync.Mutex{}, assignment: protocol.Assignment{}, begin: nil, ends: 0},
				protocol.Assignment{Job: tt.job, Phase: "plan"})

			err := r.authorizeClaimAtUse(tt.claim)
			if (err != nil) != tt.wantDeny {
				t.Fatalf("authorizeClaimAtUse(%q) = %v, want denied %t", tt.claim, err, tt.wantDeny)
			}
		})
	}
}
