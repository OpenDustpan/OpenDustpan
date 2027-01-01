package run

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/launcher/session"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// guardClock returns the injected time of the function tests.
func guardClock() time.Time {
	return time.Date(2026, time.December, 5, 12, 0, 0, 0, time.UTC)
}

// assignmentOf returns the assignment of the function tests.
func assignmentOf(jobID, phase string) protocol.Assignment {
	return protocol.Assignment{
		Namespace:      "acme",
		Unit:           "",
		Tool:           "opentofu",
		Job:            jobID,
		Phase:          phase,
		Sweep:          "",
		ServerURL:      "https://dustpan.example.com",
		Source:         nil,
		FileSet:        nil,
		Variables:      false,
		TimeLimit:      0,
		Steps:          nil,
		Plan:           nil,
		GitCredentials: "",
		GitHelper:      "",
		Profile:        "", Profiles: nil,
	}
}

// stepOf returns the step "step" of the function tests.
func stepOf() protocol.Step {
	return protocol.Step{
		Name: "step", Role: "hook", Args: []string{"true"}, Env: nil, Dir: "", Timeout: 0,
		AllowFailure: false, ChangesResources: false, CountResources: false, Outputs: nil, TakesValues: false,
	}
}

// newGuardTransport returns the transport of the function tests.
func newGuardTransport() *guardTransport {
	return &guardTransport{
		mu: sync.Mutex{}, assignment: assignmentOf("", ""), begin: nil, log: nil,
		logs: map[string]map[int][]byte{}, endsOf: map[string]protocol.StepEnd{}, begins: 0, ends: 0,
		lost: false, away: false, finishes: nil,
	}
}

// sumOf returns the hex SHA-256 of s.
func sumOf(s string) string {
	h := sha256.Sum256([]byte(s))

	return hex.EncodeToString(h[:])
}

// logCall returns the step name and the sequence of a log path.
func logCall(path string) (string, int, bool) {
	rest, ok := strings.CutPrefix(path, "/runner/v1/session/steps/")
	if !ok {
		return "", 0, false
	}

	parts := strings.Split(rest, "/")
	if len(parts) != 3 || parts[1] != "logs" {
		return "", 0, false
	}

	seq, err := strconv.Atoi(parts[2])
	if err != nil {
		return "", 0, false
	}

	return parts[0], seq, true
}

// stopTestProcess ends the process group of cmd and reaps it.
func stopTestProcess(t *testing.T, cmd *exec.Cmd) {
	t.Helper()

	if cmd.Process == nil {
		return
	}

	if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
		t.Errorf("kill the process group: %v", err)
	}

	var exit *exec.ExitError
	if err := cmd.Wait(); err != nil && !errors.As(err, &exit) {
		t.Errorf("wait for the process: %v", err)
	}
}

// guardTransport answers the session calls of the function tests.
type guardTransport struct {
	mu         sync.Mutex
	assignment protocol.Assignment
	begin      func()
	log        func()
	// logs holds the chunk of each step by its sequence number. A chunk
	// with another sequence than the next one is refused, as the server
	// does.
	logs   map[string]map[int][]byte
	endsOf map[string]protocol.StepEnd
	begins int
	ends   int
	// lost makes each renewal answer that the claim is lost.
	lost bool
	// away gives each finish no answer.
	away     bool
	finishes []protocol.Finish
}

// Do answers one session call.
func (t *guardTransport) Do(_ context.Context, req *session.Request) (*session.Response, error) {
	t.mu.Lock()
	defer t.mu.Unlock()

	switch {
	case req.Path == protocol.PathSession:
		return t.openAnswer()
	case req.Path == protocol.PathSessionRenew:
		return t.renewAnswer()
	case req.Path == protocol.PathSessionFinish:
		var f protocol.Finish
		if err := json.Unmarshal(req.Body, &f); err != nil {
			return nil, fmt.Errorf("decode the finish: %w", err)
		}

		t.finishes = append(t.finishes, f)

		if t.away {
			return nil, os.ErrDeadlineExceeded
		}

		return noContent(), nil
	case strings.HasSuffix(req.Path, "/begin"):
		return t.beginAnswer()
	case strings.HasSuffix(req.Path, "/end"):
		return t.endAnswer(req)
	case strings.Contains(req.Path, "/logs/"):
		return t.logAnswer(req)
	default:
		return noContent(), nil
	}
}

// openAnswer answers the session exchange.
func (t *guardTransport) openAnswer() (*session.Response, error) {
	body, err := json.Marshal(protocol.SessionResponse{
		Session: "ses-1", ExpiresAt: guardClock(), Lease: protocol.FromStd(time.Minute),
		AssignmentVersion: 1, Assignment: t.assignment,
	})
	if err != nil {
		return nil, fmt.Errorf("encode the session answer: %w", err)
	}

	return &session.Response{Status: 200, Body: body, RetryAfter: 0}, nil
}

// renewAnswer answers the renewal.
func (t *guardTransport) renewAnswer() (*session.Response, error) {
	if t.lost {
		return &session.Response{
			Status: 409, Body: []byte(`{"code":"` + protocol.ErrorClaimLost + `","message":"lost"}`), RetryAfter: 0,
		}, nil
	}

	body, err := json.Marshal(
		protocol.RenewResponse{
			ExpiresAt:   guardClock(),
			Lease:       protocol.FromStd(time.Minute),
			Canceled:    false,
			SessionOpen: false,
		},
	)
	if err != nil {
		return nil, fmt.Errorf("encode the renewal answer: %w", err)
	}

	return &session.Response{Status: 200, Body: body, RetryAfter: 0}, nil
}

// beginAnswer answers the begin of a step.
func (t *guardTransport) beginAnswer() (*session.Response, error) {
	t.begins++

	if t.begin != nil {
		t.begin()
	}

	return noContent(), nil
}

// endAnswer records the end of a step.
func (t *guardTransport) endAnswer(req *session.Request) (*session.Response, error) {
	t.ends++

	var end protocol.StepEnd
	if err := json.Unmarshal(req.Body, &end); err != nil {
		return &session.Response{Status: 400, Body: nil, RetryAfter: 0},
			fmt.Errorf("decode the end of the step: %w", err)
	}

	name, _, _ := strings.Cut(strings.TrimPrefix(req.Path, "/runner/v1/session/steps/"), "/")
	t.endsOf[name] = end

	return noContent(), nil
}

// logAnswer records one log chunk in its sequence order.
func (t *guardTransport) logAnswer(req *session.Request) (*session.Response, error) {
	name, seq, ok := logCall(req.Path)
	if !ok || len(t.logs[name]) != seq {
		return &session.Response{Status: 400, Body: nil, RetryAfter: 0}, nil
	}

	if t.log != nil {
		t.log()
	}

	if t.logs[name] == nil {
		t.logs[name] = map[int][]byte{}
	}

	t.logs[name][seq] = append([]byte(nil), req.Body...)

	return noContent(), nil
}

// noContent returns the answer 204 of the function tests.
func noContent() *session.Response {
	return &session.Response{Status: 204, Body: nil, RetryAfter: 0}
}

// guardAudit records refusals.
type guardAudit struct {
	mu    sync.Mutex
	calls []string
}

// RecordSweepKill records nothing: the guard tests run no sweep.
func (a *guardAudit) RecordSweepKill(context.Context, string, string, SweepKill) error { return nil }

// RecordSweepFailure records nothing: the guard tests run no sweep.
func (a *guardAudit) RecordSweepFailure(context.Context, string, string, string) error { return nil }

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

	client := &session.Client{
		Server:    "https://dustpan.example.com",
		Transport: tr,
		Release:   "0.0.1",
		Now:       nil,
		StepUser:  nil,
	}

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

	store := guardStore(t)
	audit := &guardAudit{mu: sync.Mutex{}, calls: nil}

	// The test sets the fields it needs on a new Config, so that the only
	// Config literals in the tree stay the launcher binary and the run
	// tests.
	cfg := new(Config)
	cfg.Client = client
	cfg.Handoff = "dph_0123456789abcdefSECRET"
	cfg.WorkDir = workDir
	cfg.Path = os.Getenv("PATH")
	cfg.Logger = slog.New(slog.DiscardHandler)
	cfg.StepState = store
	cfg.Audit = audit

	sys, err := defaultSweepSys()
	if err != nil {
		t.Fatalf("defaultSweepSys: %v", err)
	}

	stepRoot, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatalf("open the step root: %v", err)
	}

	t.Cleanup(func() { closeRoot(stepRoot) })

	return &phaseRun{
		variables: nil,
		clock:     stillClock, leaseEnds: time.Hour, lease: time.Hour,
		cfg:             cfg,
		mask:            nil,
		identity:        stepIdentity{user: nil, self: testOwner(t), exe: childExe},
		stepRoot:        "",
		stepDirPath:     "",
		helperDenials:   nil,
		gitRefusals:     nil,
		stepRootDir:     stepRoot,
		stepDirInfo:     nil,
		procFS:          os.DirFS("/proc"),
		sandboxErr:      nil,
		resourcesLeft:   nil,
		sys:             sys,
		sweep:           processGroupSweeperValue(),
		sweepInitErr:    nil,
		sweepFailure:    "",
		helperBound:     helperBound,
		log:             slog.New(slog.DiscardHandler),
		sess:            sess,
		profile:         "",
		profileMasks:    nil,
		masksLost:       false,
		claim:           a.Job + "/" + a.Phase,
		store:           store,
		audit:           audit,
		processIdent:    readProcessIdentity,
		members:         procGroupMembers,
		kill:            syscall.Kill,
		now:             guardClock,
		claimKey:        sess.ClaimKey,
		start:           nil,
		startWait:       nil,
		startLimitValue: 0,
		mu:              sync.Mutex{},
		lost:            false,
		canceled:        false,
		logStateStopped: false,
		signalErr:       nil,
		events:          make(chan struct{}, 1),
		checkout:        filepath.Join(workDir, "checkout"),
		home:            filepath.Join(workDir, "home"),
		tmp:             filepath.Join(workDir, "tmp"),
		codeDir:         "",
		codeNotes:       nil,
		inputFailure:    "",
		renewSent:       time.Time{},
		endWork:         nil,
		changed:         nil,
		beganChange:     false,
		taken:           false,
		phaseEnd:        time.Time{},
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

	r := guardRun(t, newGuardTransport(),
		assignmentOf("", ""))
	rec := &killRecorder{mu: sync.Mutex{}, calls: nil, pids: nil}
	r.kill = rec.kill
	r.processIdent = func(int) (processIdentity, error) {
		return processIdentity{bootID: "0123abcd-0000", start: "42", group: 12345, session: 12345}, nil
	}

	st := StepState{
		Name:          "step",
		State:         stepRunning,
		ExitCode:      -1,
		Reason:        "",
		StartedAt:     "2026-12-05T12:00:00Z",
		FinishedAt:    "",
		NextLogSeq:    0,
		LogChunks:     0,
		LogSHA256:     "",
		LogNotStore:   false,
		Pid:           12345,
		PidStart:      "0123abcd-0000:42",
		BootID:        "0123abcd-0000",
		Sid:           12345,
		Reported:      false,
		CleanupMode:   "",
		SweepFailure:  "",
		UnstoredState: nil,
	}

	step := stepOf()
	res := r.resumeStep(t.Context(), &step, st)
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
}

// TestResumeStepRefusesAStartingState proves that a starting state after a
// restart fails closed with an audit record: the state names no process, so
// the launcher can neither end the old process group nor start the step
// again, and it sends no report.
func TestResumeStepRefusesAStartingState(t *testing.T) {
	t.Parallel()

	tr := newGuardTransport()
	r := guardRun(t, tr, assignmentOf("", ""))
	rec := &killRecorder{mu: sync.Mutex{}, calls: nil, pids: nil}
	r.kill = rec.kill

	st := StepState{
		Name: "step", State: stepStarting, ExitCode: -1, Reason: "", StartedAt: "2026-12-05T12:00:00Z",
		FinishedAt: "", NextLogSeq: 0, LogChunks: 0, LogSHA256: "", LogNotStore: false, Pid: 0,
		PidStart: "", BootID: "", Sid: 0, Reported: false, CleanupMode: "", SweepFailure: "",
		UnstoredState: nil,
	}

	step := stepOf()
	res := r.resumeStep(t.Context(), &step, st)
	if res.reason != startUnknownReason {
		t.Fatalf("resumeStep = %+v, want the start-unknown reason", res)
	}

	if signals := rec.signals(); len(signals) != 0 {
		t.Fatalf("signals = %v, want no kill: the state names no process", signals)
	}

	tr.mu.Lock()
	ends := tr.ends
	tr.mu.Unlock()

	if ends != 0 {
		t.Fatalf("end reports = %d, want no report of a refused step", ends)
	}

	if refusals := guardRefusals(t, r); refusals != 1 {
		t.Fatalf("refusals = %d, want one audit entry", refusals)
	}
}

// TestOnStartIdentityReadFails proves that a failed read of the process
// identity fails the start with the local state error, and not with the
// unknown identity error.
func TestOnStartIdentityReadFails(t *testing.T) {
	t.Parallel()

	r := guardRun(t, newGuardTransport(),
		assignmentOf("", ""))
	rec := &killRecorder{mu: sync.Mutex{}, calls: nil, pids: nil}
	r.kill = rec.kill

	r.processIdent = func(int) (processIdentity, error) {
		return processIdentity{}, io.ErrUnexpectedEOF
	}

	cmd := exec.CommandContext(t.Context(), "sleep", "60")
	cmd.SysProcAttr = sysProcAttr()

	t.Cleanup(func() { stopTestProcess(t, cmd) })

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

	wantRefusedKill(t, rec, cmd)
}

// TestWaitStartedKillsALateProcess proves that a process whose start outlives
// the deadline is killed too. The test never reads cmd.Process: the pid comes
// from the channel of waitStarted.
func TestWaitStartedKillsALateProcess(t *testing.T) {
	t.Parallel()

	r := guardRun(t, newGuardTransport(), assignmentOf("", ""))
	rec := &killRecorder{mu: sync.Mutex{}, calls: nil, pids: nil}
	r.kill = rec.kill

	// The stored starting state lets onStart succeed once it runs.
	st := StepState{
		Name: "step", State: stepStarting, ExitCode: -1, Reason: "", StartedAt: "2026-12-05T12:00:00Z",
		FinishedAt: "", NextLogSeq: 0, LogChunks: 0, LogSHA256: "", LogNotStore: false, Pid: 0,
		PidStart: "", BootID: "", Sid: 0, Reported: false, CleanupMode: "", SweepFailure: "",
		UnstoredState: nil,
	}
	if err := r.store.Store("step", st); err != nil {
		t.Fatalf("store the starting state: %v", err)
	}

	// The deadline fires while onStart still reads the identity.
	deadline := make(chan time.Time)
	r.startWait = func() <-chan time.Time { return deadline }

	releaseIdent := make(chan struct{})
	r.processIdent = func(int) (processIdentity, error) {
		<-releaseIdent

		return processIdentity{bootID: "0123abcd-0000", start: "42", group: 12345, session: 12345}, nil
	}

	cmd := exec.CommandContext(t.Context(), "sleep", "60")
	cmd.SysProcAttr = sysProcAttr()

	t.Cleanup(func() { stopTestProcess(t, cmd) })

	started := make(chan struct{})
	r.start = func(program *exec.Cmd) error {
		if err := program.Start(); err != nil {
			return fmt.Errorf("start the test program: %w", err)
		}

		close(started)

		return nil
	}

	done := make(chan error, 1)

	go func() { done <- r.waitStarted("step", cmd) }()

	<-started
	// The send ends only when waitStarted took the deadline, so the identity
	// can never win.
	deadline <- time.Time{}

	close(releaseIdent)

	err := <-done
	if !errors.Is(err, errStepState) || !strings.Contains(err.Error(), "did not start in") {
		t.Fatalf("waitStarted = %v, want the start deadline error", err)
	}

	wantRefusedKill(t, rec, cmd)
}

// TestWaitStartedKillsGroupWhenOnStartFails proves that a process that does
// not end by itself is killed at once when the local state cannot be stored.
func TestWaitStartedKillsGroupWhenOnStartFails(t *testing.T) {
	t.Parallel()

	r := guardRun(t, newGuardTransport(),
		assignmentOf("", ""))

	// The state file of the step is a directory, so the store of the start
	// identity fails after the process started.
	if err := os.Mkdir(filepath.Join(r.store.root.Name(), "step"), 0o700); err != nil {
		t.Fatalf("make the hostile state directory: %v", err)
	}

	rec := &killRecorder{mu: sync.Mutex{}, calls: nil, pids: nil}
	r.kill = rec.kill

	cmd := exec.CommandContext(t.Context(), "sleep", "60")
	cmd.SysProcAttr = sysProcAttr()

	t.Cleanup(func() { stopTestProcess(t, cmd) })

	err := r.waitStarted("step", cmd)
	if !errors.Is(err, errStepState) {
		t.Fatalf("waitStarted = %v, want errStepState", err)
	}

	wantRefusedKill(t, rec, cmd)
}

// TestFreshStepLostClaimSkipsReport proves that a claim lost during a step
// keeps the step result, sends no end report, and leaves no reported state.
func TestFreshStepLostClaimSkipsReport(t *testing.T) {
	t.Parallel()

	tr := newGuardTransport()
	r := guardRun(t, tr, assignmentOf("", ""))
	tr.log = r.markLost

	res := r.freshStep(t.Context(), &protocol.Step{
		Name: "step", Role: "hook", Args: []string{"echo", "hello"}, Env: nil, Dir: "", Timeout: 0,
		AllowFailure: false, ChangesResources: false, CountResources: false, Outputs: nil, TakesValues: false,
	})

	if res.exitCode != 0 {
		t.Fatalf("freshStep = %+v, want the result of the step before the lost claim", res)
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

// guardHelper is the variable that makes the test binary run as a step
// program. It is the same name as helperVar of the black-box test.
const guardHelper = "LAUNCHER_TEST_HELPER"

// TestPersistFailureStopsTheStep proves that a step whose next log sequence
// the launcher cannot store ends at once, with the local state error, and
// does not run to its own end.
func TestPersistFailureStopsTheStep(t *testing.T) {
	t.Parallel()

	tr := newGuardTransport()
	r := guardRun(t, tr, assignmentOf("", ""))
	r.cfg.ChunkSize = 1

	// The starting state and the identity of the running process are the
	// first two stores; the store after the first acknowledged chunk fails.
	stores := 0
	r.store.fault = func(op string) error {
		if op != opStore {
			return nil
		}

		stores++
		if stores < 3 {
			return nil
		}

		return io.ErrUnexpectedEOF
	}

	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("executable: %v", err)
	}

	step := stepOf()
	step.Args = []string{exe}
	step.Env = map[string]string{guardHelper: "pid-wait"}
	step.Timeout = protocol.FromStd(2 * time.Second)

	// The program prints its pid and then waits for a signal, so only the
	// launcher can end it. Without the stop it ends at the timeout with
	// another reason.
	res := r.freshStep(t.Context(), &step)
	if res.reason != errStepState.Error() {
		t.Fatalf("freshStep = %+v, want the local state error, not the timeout", res)
	}
}

// TestDrainNextLogSeqReadFails proves that a failed read of the next log
// sequence stops the step, and that its stored log is what the server got.
func TestDrainNextLogSeqReadFails(t *testing.T) {
	t.Parallel()

	tr := newGuardTransport()
	r := guardRun(t, tr, assignmentOf("", ""))

	reads := 0
	r.store.fault = func(op string) error {
		if op != opLoad {
			return nil
		}

		reads++
		if reads < 2 {
			return nil
		}

		return io.ErrUnexpectedEOF
	}

	res := r.freshStep(t.Context(), &protocol.Step{
		Name: "step", Role: "hook", Args: []string{"echo", "hello"}, Env: nil, Dir: "", Timeout: 0,
		AllowFailure: false, ChangesResources: false, CountResources: false, Outputs: nil, TakesValues: false,
	})
	if !strings.Contains(res.reason, errStepState.Error()) {
		t.Fatalf("freshStep = %+v, want the local state error", res)
	}

	// The chunk was stored before the state failed, so the report gives the
	// chunk that the server holds, not a sequence that the launcher sent
	// twice.
	assertStoredLog(t, tr, "step")
}

// TestDrainNextLogSeqStoreFails proves that a failed store of the next log
// sequence stops the step, and that its stored log is what the server got.
func TestDrainNextLogSeqStoreFails(t *testing.T) {
	t.Parallel()

	tr := newGuardTransport()
	r := guardRun(t, tr, assignmentOf("", ""))

	// The starting state and the identity of the running process are the
	// first two stores; the store after the acknowledged chunk fails. The
	// store of the done state succeeds, so the step still reports the log
	// that the server stored.
	stores := 0
	r.store.fault = func(op string) error {
		if op != opStore {
			return nil
		}

		stores++
		if stores == 3 {
			return io.ErrUnexpectedEOF
		}

		return nil
	}

	res := r.freshStep(t.Context(), &protocol.Step{
		Name: "step", Role: "hook", Args: []string{"echo", "hello"}, Env: nil, Dir: "", Timeout: 0,
		AllowFailure: false, ChangesResources: false, CountResources: false, Outputs: nil, TakesValues: false,
	})
	if !strings.Contains(res.reason, errStepState.Error()) {
		t.Fatalf("freshStep = %+v, want the local state error", res)
	}

	assertStoredLog(t, tr, "step")
}

// assertStoredLog checks that the end report names the log that the server
// stored.
func assertStoredLog(t *testing.T, tr *guardTransport, name string) {
	t.Helper()

	tr.mu.Lock()
	chunks := tr.logs[name]
	tr.mu.Unlock()

	var joined []byte

	for seq := range len(chunks) {
		joined = append(joined, chunks[seq]...)
	}

	stored := string(joined)

	end := endOf(t, tr, name)
	if len(chunks) == 0 || end.LogChunks != len(chunks) || end.LogSHA256 != sumOf(stored) {
		t.Fatalf("end = %+v with %d chunks, want the count and the hash of the stored log", end, len(chunks))
	}
}

// TestReportStoredSaveFails proves that a failed save of the done state
// after the report sends no sequence twice and reports the exit once.
func TestReportStoredSaveFails(t *testing.T) {
	t.Parallel()

	tr := newGuardTransport()
	r := guardRun(t, tr, assignmentOf("", ""))

	// The save of the reported state after the exit report fails: the
	// fault fires only once the server has the end, so the failed save is
	// the one after the report and not the done state before it.
	r.store.fault = func(op string) error {
		if op != opStore {
			return nil
		}

		tr.mu.Lock()
		ended := tr.ends > 0
		tr.mu.Unlock()

		if ended {
			return io.ErrUnexpectedEOF
		}

		return nil
	}

	res := r.freshStep(t.Context(), &protocol.Step{
		Name: "step", Role: "hook", Args: []string{"echo", "hello"}, Env: nil, Dir: "", Timeout: 0,
		AllowFailure: false, ChangesResources: false, CountResources: false, Outputs: nil, TakesValues: false,
	})
	if res.exitCode != 0 {
		t.Fatalf("freshStep = %+v, want the exit code of the step", res)
	}

	tr.mu.Lock()
	ends := tr.ends
	tr.mu.Unlock()

	if ends != 1 {
		t.Fatalf("end reports = %d, want one report", ends)
	}

	if len(tr.logs["step"]) != 1 {
		t.Fatalf("chunks = %d, want one chunk with no sequence twice", len(tr.logs["step"]))
	}
}

// endOf returns the end report of the step in tr.
func endOf(t *testing.T, tr *guardTransport, name string) protocol.StepEnd {
	t.Helper()

	tr.mu.Lock()
	defer tr.mu.Unlock()

	return tr.endsOf[name]
}

// TestCheckStepArgsRefusesTheBounds proves each argument bound on its own.
func TestCheckStepArgsRefusesTheBounds(t *testing.T) {
	t.Parallel()

	many := make([]string, 0, job.MaxArgs+1)
	many = append(many, "true")
	many = append(many, make([]string, job.MaxArgs)...)

	tests := []struct {
		name string
		args []string
		want bool
	}{
		{"one argument", []string{"true"}, true},
		{"the largest list", make([]string, job.MaxArgs), true},
		{"257 arguments", many, false},
		{"a NUL byte", []string{"true", "a\x00b"}, false},
		{"above the byte bound", []string{"true", strings.Repeat("a", job.MaxArgsBytes)}, false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			err := CheckStepArgs(tt.args)
			if (err == nil) != tt.want || (!tt.want && !errors.Is(err, ErrStepRefused)) {
				t.Fatalf("CheckStepArgs = %v, want valid %t", err, tt.want)
			}
		})
	}
}

// TestCheckCommandRefusesTheProgramForm proves the empty list, the empty
// program, the relative path and the unclean absolute path on their own.
func TestCheckCommandRefusesTheProgramForm(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		args []string
		want bool
	}{
		{"a bare name", []string{"true"}, true},
		{"a clean absolute path", []string{"/usr/bin/true"}, true},
		{"zero arguments", nil, false},
		{"an empty program", []string{""}, false},
		{"a relative path", []string{"bin/true"}, false},
		{"an unclean absolute path", []string{"/usr/../bin/true"}, false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			_, err := CheckCommand(tt.args)
			if (err == nil) != tt.want || (!tt.want && !errors.Is(err, ErrStepRefused)) {
				t.Fatalf("CheckCommand = %v, want valid %t", err, tt.want)
			}
		})
	}
}

// TestFreshStepRefusesALostClaimAtUse proves that a claim that the session
// no longer names refuses the step at its start and writes the refusal.
func TestFreshStepRefusesALostClaimAtUse(t *testing.T) {
	t.Parallel()

	tr := newGuardTransport()
	r := guardRun(t, tr, assignmentOf("", ""))
	r.claimKey = func() (string, error) { return "job-2/plan", nil }

	res := r.freshStep(t.Context(), &protocol.Step{
		Name: "step", Role: "hook", Args: []string{"true"}, Env: nil, Dir: "", Timeout: 0,
		AllowFailure: false, ChangesResources: false, CountResources: false, Outputs: nil, TakesValues: false,
	})
	if res.reason != claimLostReason {
		t.Fatalf("freshStep = %+v, want the lost claim before the start", res)
	}

	tr.mu.Lock()
	begun, ends := tr.begins, tr.ends
	tr.mu.Unlock()

	if begun != 0 || ends != 0 {
		t.Fatalf("begun = %d, ends = %d; want no call after the claim is lost", begun, ends)
	}

	if refusals := guardRefusals(t, r); refusals != 1 {
		t.Fatalf("refusals = %d, want one audit entry", refusals)
	}
}

// TestPrepareDirsRefusesABadWorkDir proves that the work-directory guard of
// the launcher itself names --work-dir in each refusal.
func TestPrepareDirsRefusesABadWorkDir(t *testing.T) {
	t.Parallel()

	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatalf("write the file: %v", err)
	}

	tests := []struct {
		name    string
		workDir string
	}{
		{"a relative path", "relative-work"},
		{"the root", "/"},
		{"a missing directory", filepath.Join(t.TempDir(), "missing")},
		{"a file", file},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			r := guardRun(t, newGuardTransport(), assignmentOf("", ""))
			r.cfg.WorkDir = tt.workDir

			err := r.prepareDirs()
			if err == nil {
				t.Fatal("prepareDirs = nil error, want a refusal")
			}

			if !strings.Contains(err.Error(), "--work-dir") {
				t.Fatalf("prepareDirs = %v, want --work-dir in the text", err)
			}
		})
	}
}

// guardRefusals returns the number of refusals that the test audit holds.
func guardRefusals(t *testing.T, r *phaseRun) int {
	t.Helper()

	audit, ok := r.audit.(*guardAudit)
	if !ok {
		t.Fatalf("audit type = %T, want *guardAudit", r.audit)
	}

	audit.mu.Lock()
	defer audit.mu.Unlock()

	return len(audit.calls)
}

// TestReportStoredRefusesALostClaimAtUse proves that a claim that the
// session no longer names refuses the report and writes the refusal.
func TestReportStoredRefusesALostClaimAtUse(t *testing.T) {
	t.Parallel()

	tr := newGuardTransport()
	r := guardRun(t, tr, assignmentOf("", ""))
	r.claimKey = func() (string, error) { return "job-2/plan", nil }

	st := StepState{
		Name: "step", State: stepDone, ExitCode: 0, Reason: "", StartedAt: "", FinishedAt: "",
		NextLogSeq: 0, LogChunks: 0, LogSHA256: "", LogNotStore: false, Pid: 0, PidStart: "", BootID: "", Sid: 0,
		Reported: false, CleanupMode: "", SweepFailure: "",
		UnstoredState: nil,
	}

	res := r.reportStored(t.Context(), &protocol.Step{
		Name: "step", Role: "hook", Args: []string{"true"}, Env: nil, Dir: "", Timeout: 0,
		AllowFailure: false, ChangesResources: false, CountResources: false, Outputs: nil, TakesValues: false,
	}, st)
	if res.reason != claimLostReason {
		t.Fatalf("reportStored = %+v, want the lost claim", res)
	}

	tr.mu.Lock()
	ends := tr.ends
	tr.mu.Unlock()

	if ends != 0 {
		t.Fatalf("end reports = %d, want no report after the claim is lost", ends)
	}

	if refusals := guardRefusals(t, r); refusals != 1 {
		t.Fatalf("refusals = %d, want one audit entry", refusals)
	}
}

// TestResumeStepRefusesABogusState proves that a stored state that the
// launcher did not write is refused with an audit entry and no report.
func TestResumeStepRefusesABogusState(t *testing.T) {
	t.Parallel()

	tr := newGuardTransport()
	r := guardRun(t, tr, assignmentOf("", ""))

	step := stepOf()
	st := StepState{
		Name: "step", State: "bogus", ExitCode: 0, Reason: "", StartedAt: "", FinishedAt: "",
		NextLogSeq: 0, LogChunks: 0, LogSHA256: "", LogNotStore: false, Pid: 0, PidStart: "", BootID: "", Sid: 0,
		Reported: false, CleanupMode: "", SweepFailure: "",
		UnstoredState: nil,
	}

	res := r.resumeStep(t.Context(), &step, st)
	if res.reason != errStepState.Error() {
		t.Fatalf("resumeStep = %+v, want the local state error", res)
	}

	tr.mu.Lock()
	ends := tr.ends
	tr.mu.Unlock()

	if ends != 0 {
		t.Fatalf("end reports = %d, want no report of a bogus state", ends)
	}

	if refusals := guardRefusals(t, r); refusals != 1 {
		t.Fatalf("refusals = %d, want one audit entry", refusals)
	}
}

// TestResumeStepRefusesAFailedSave proves that a running step whose done
// state the launcher cannot store stops with no end report: the report would
// name a state that a later restart cannot read back.
func TestResumeStepRefusesAFailedSave(t *testing.T) {
	t.Parallel()

	tr := newGuardTransport()
	r := guardRun(t, tr, assignmentOf("", ""))
	rec := &killRecorder{mu: sync.Mutex{}, calls: nil, pids: nil}
	r.kill = rec.kill
	r.processIdent = func(int) (processIdentity, error) {
		return processIdentity{bootID: "0123abcd-0000", start: "42", group: 12345, session: 12345}, nil
	}

	step := stepOf()
	st := StepState{
		Name:          "step",
		State:         stepRunning,
		ExitCode:      -1,
		Reason:        "",
		StartedAt:     "2026-12-05T12:00:00Z",
		FinishedAt:    "",
		NextLogSeq:    0,
		LogChunks:     0,
		LogSHA256:     "",
		LogNotStore:   false,
		Pid:           12345,
		PidStart:      "0123abcd-0000:42",
		BootID:        "0123abcd-0000",
		Sid:           12345,
		Reported:      false,
		CleanupMode:   "",
		SweepFailure:  "",
		UnstoredState: nil,
	}

	r.store.fault = func(op string) error {
		if op == opStore {
			return io.ErrUnexpectedEOF
		}

		return nil
	}

	res := r.resumeStep(t.Context(), &step, st)
	if res.reason != errStepState.Error() {
		t.Fatalf("resumeStep = %+v, want the local state error", res)
	}

	tr.mu.Lock()
	ends := tr.ends
	tr.mu.Unlock()

	if ends != 0 {
		t.Fatalf("end reports = %d, want no report after a failed save", ends)
	}

	if refusals := guardRefusals(t, r); refusals != 1 {
		t.Fatalf("refusals = %d, want one audit entry", refusals)
	}
}

// TestFinishStepRefusesAFailedSave proves that a step whose done state the
// launcher cannot store stops with no end report, and that the result keeps
// the exit code of the step.
func TestFinishStepRefusesAFailedSave(t *testing.T) {
	t.Parallel()

	tr := newGuardTransport()
	r := guardRun(t, tr, assignmentOf("", ""))

	step := stepOf()

	r.store.fault = func(op string) error {
		if op == opStore {
			return io.ErrUnexpectedEOF
		}

		return nil
	}

	end := &stepFinish{
		state: StepState{
			Name: "step", State: stepStarting, ExitCode: -1, Reason: "", StartedAt: "", FinishedAt: "",
			NextLogSeq: 0, LogChunks: 0, LogSHA256: "", LogNotStore: false, Pid: 0, PidStart: "",
			BootID: "", Sid: 0, Reported: false, CleanupMode: "", SweepFailure: "",
			UnstoredState: nil,
		},
		res:    stepResult{exitCode: 3, reason: "", unstored: nil},
		logs:   newLogSink(t.Context(), r, "step"),
		logErr: nil,
	}

	res := r.finishStep(t.Context(), &step, end)
	if res.exitCode != 3 || res.reason != errStepState.Error() {
		t.Fatalf("finishStep = %+v, want the exit code of the step and the local state error", res)
	}

	tr.mu.Lock()
	ends := tr.ends
	tr.mu.Unlock()

	if ends != 0 {
		t.Fatalf("end reports = %d, want no report after a failed save", ends)
	}

	if refusals := guardRefusals(t, r); refusals != 1 {
		t.Fatalf("refusals = %d, want one audit entry", refusals)
	}
}

// TestRefuseAuditFailureFailsClosed proves that a failed audit record makes
// refuse return an error that names the step, and that logRefusal writes it.
func TestRefuseAuditFailureFailsClosed(t *testing.T) {
	t.Parallel()

	tr := newGuardTransport()
	r := guardRun(t, tr, assignmentOf("", ""))

	var messages bytes.Buffer

	r.audit = &failingAudit{err: io.ErrUnexpectedEOF}
	r.log = slog.New(slog.NewTextHandler(&messages, nil))

	err := r.refuse(t.Context(), "step", "a reason")
	if err == nil {
		t.Fatal("refuse = nil, want the audit error")
	}

	if !errors.Is(err, io.ErrUnexpectedEOF) || !strings.Contains(err.Error(), "step") {
		t.Fatalf("refuse = %v, want the step and the audit error", err)
	}

	r.logRefusal(t.Context(), err)

	text := messages.String()
	if !strings.Contains(text, "step") || !strings.Contains(text, io.ErrUnexpectedEOF.Error()) {
		t.Fatalf("log = %q, want the refusal with the step and the error", text)
	}
}

// failingAudit returns err from each record.
type failingAudit struct {
	err error
}

// RecordSweepKill returns the stored error.
func (a *failingAudit) RecordSweepKill(context.Context, string, string, SweepKill) error {
	return a.err
}

// RecordSweepFailure returns the stored error.
func (a *failingAudit) RecordSweepFailure(context.Context, string, string, string) error {
	return a.err
}

// RecordStepRefusal returns the stored error.
func (a *failingAudit) RecordStepRefusal(context.Context, string, string, string) error {
	return a.err
}

// TestRefuseWithNoAuditFailsClosed proves that a refusal that has no audit
// sink returns an error instead of passing in silence.
func TestRefuseWithNoAuditFailsClosed(t *testing.T) {
	t.Parallel()

	r := guardRun(t, newGuardTransport(), assignmentOf("", ""))
	r.audit = nil

	if err := r.refuse(t.Context(), "step", "a reason"); !errors.Is(err, errStepState) {
		t.Fatalf("refuse = %v, want errStepState", err)
	}
}

// TestFreshStepRefusesAFailedFirstStore proves that a start of the step
// whose first local store fails refuses the step with an audit entry and
// starts no process.
func TestFreshStepRefusesAFailedFirstStore(t *testing.T) {
	t.Parallel()

	tr := newGuardTransport()
	r := guardRun(t, tr, assignmentOf("", ""))
	r.store.fault = func(op string) error {
		if op != opStore {
			return nil
		}

		return io.ErrUnexpectedEOF
	}

	step := stepOf()
	res := r.freshStep(t.Context(), &step)
	if res.reason != errStepState.Error() {
		t.Fatalf("freshStep = %+v, want the local state error", res)
	}

	tr.mu.Lock()
	chunks, ends := len(tr.logs["step"]), tr.ends
	tr.mu.Unlock()

	if chunks != 0 {
		t.Fatalf("chunks = %d, want no chunk of a step that cannot store its state", chunks)
	}

	if ends != 0 {
		t.Fatalf("ends = %d, want no report", ends)
	}

	if refusals := guardRefusals(t, r); refusals != 1 {
		t.Fatalf("refusals = %d, want one audit entry", refusals)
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
		key      string
		keyErr   error
		wantDeny bool
	}{
		{"the claim of the session", "job-1", "job-1/plan", "", nil, false},
		{"another claim", "job-1", "job-2/plan", "", nil, true},
		{"an empty claim", "job-1", "", "", nil, true},
		{"a hostile job ID", "../../escape", "", "", nil, true},
		{"a hostile job ID with a claim", "../../escape", "../../escape/plan", "", nil, true},
		// The key is not empty, so only the err term denies this row. It
		// fails if authorizeClaimAtUse drops the err term.
		{"a key with an error", "job-1", "job-1/plan", "job-1/plan", io.ErrUnexpectedEOF, true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			r := guardRun(t, newGuardTransport(), assignmentOf(tt.job, "plan"))

			if tt.key != "" || tt.keyErr != nil {
				r.claimKey = func() (string, error) { return tt.key, tt.keyErr }
			}

			err := r.authorizeClaimAtUse(tt.claim)
			if (err != nil) != tt.wantDeny {
				t.Fatalf("authorizeClaimAtUse(%q) = %v, want denied %t", tt.claim, err, tt.wantDeny)
			}
		})
	}
}

// TestStreamStopsOnALostClaim proves that the launcher checks the claim
// before each chunk: a session that no longer names the claim sends no
// chunk, reports no exit and writes the refusal.
func TestStreamStopsOnALostClaim(t *testing.T) {
	t.Parallel()

	tr := newGuardTransport()
	r := guardRun(t, tr, assignmentOf("", ""))

	tr.begin = func() {
		r.claimKey = func() (string, error) { return "job-2/plan", nil }
	}

	res := r.freshStep(t.Context(), &protocol.Step{
		Name: "step", Role: "hook", Args: []string{"echo", "hello"}, Env: nil, Dir: "", Timeout: 0,
		AllowFailure: false, ChangesResources: false, CountResources: false, Outputs: nil, TakesValues: false,
	})
	if !r.isLost() {
		t.Fatal("the lost claim is not marked")
	}

	if !strings.Contains(res.reason, "claim") {
		t.Fatalf("freshStep = %+v, want the lost claim", res)
	}

	tr.mu.Lock()
	chunks := len(tr.logs["step"])
	ends := tr.ends
	tr.mu.Unlock()

	if chunks != 0 {
		t.Fatalf("chunks = %d, want no chunk after the claim is lost", chunks)
	}

	if ends != 0 {
		t.Fatalf("end reports = %d, want no report after the claim is lost", ends)
	}

	if refusals := guardRefusals(t, r); refusals != 1 {
		t.Fatalf("refusals = %d, want one audit entry for the lost claim", refusals)
	}
}

// wantRefusedKill checks that the launcher killed the group and the process
// of a refused start, in that order.
func wantRefusedKill(t *testing.T, rec *killRecorder, cmd *exec.Cmd) {
	t.Helper()

	if cmd.Process == nil {
		t.Fatal("the process did not start")
	}

	pid := cmd.Process.Pid

	rec.mu.Lock()
	defer rec.mu.Unlock()

	// The launcher can send the two signals again until the start ends.
	if len(rec.pids) < 2 || len(rec.pids)%2 != 0 {
		t.Fatalf("kill pids = %v, want the group %d and the process %d", rec.pids, -pid, pid)
	}

	for i, got := range rec.pids {
		if want := []int{-pid, pid}[i%2]; got != want {
			t.Fatalf("kill pids = %v, want the group %d and the process %d", rec.pids, -pid, pid)
		}
	}

	for _, sig := range rec.calls {
		if sig != syscall.SIGKILL {
			t.Fatalf("signals = %v, want only SIGKILL", rec.calls)
		}
	}
}

// stillClock is a lease clock that stands still.
func stillClock() (time.Duration, error) { return 0, nil }
