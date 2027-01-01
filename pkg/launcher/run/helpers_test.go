package run_test

import (
	"bytes"
	"context"
	"crypto/rand"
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
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/source/fileset/launcherfiles"
	"opendustpan.org/opendustpan/pkg/launcher"
	"opendustpan.org/opendustpan/pkg/launcher/helper"
	"opendustpan.org/opendustpan/pkg/launcher/run"
	"opendustpan.org/opendustpan/pkg/launcher/session"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

const (
	server  = "https://dustpan.example.com"
	handoff = "dph_0123456789abcdefSECRET"
	// helperVar makes the test binary run as a step program.
	helperVar = "LAUNCHER_TEST_HELPER"
)

// stepProgram is the test binary as a step program. It writes to the
// standard output, which is the log of the step.
//   - spawn: start a child that sleeps, print its process ID and end.
//   - spawn-wait: the same, then wait until a signal ends it.
//   - pid-wait: print its own process ID, then wait until a signal ends it.
//   - names: print the names of the variables of the environment, never
//     their values.
//   - helper-bad: send a line that is not a request to the helper socket, and
//     print helper-closed when the launcher closes the connection.
//   - helper-git: ask the git helper for the repository acme/infra, for
//     another repository and with no path, and print each answer.
func stepProgram(mode string) {
	switch mode {
	case "helper-bad", "helper-git":
		helperProgram(mode)
	case "pid-wait":
		if _, err := fmt.Fprintf(os.Stdout, "pid=%d\n", os.Getpid()); err != nil {
			return
		}

		<-time.After(5 * time.Minute)
	case "spawn", "spawn-wait":
		child := exec.CommandContext(context.Background(), "sleep", "300")
		if err := child.Start(); err != nil {
			return
		}

		if _, err := fmt.Fprintf(os.Stdout, "child=%d\n", child.Process.Pid); err != nil {
			return
		}

		if mode == "spawn-wait" {
			<-time.After(5 * time.Minute)
		}
	case "names":
		var names []string

		for _, kv := range os.Environ() {
			name, _, _ := strings.Cut(kv, "=")
			names = append(names, name)
		}

		slices.Sort(names)

		if _, err := fmt.Fprintln(os.Stdout, strings.Join(names, " ")); err != nil {
			return
		}
	default:
		sweepProgram(mode)
	}
}

// badHelperRequest sends a line that is not a request to the helper socket of
// the step, reads until the launcher closes the connection, and prints
// helper-closed. It prints nothing when it cannot connect.
func badHelperRequest() {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()

	conn, err := helper.UnixDialer(ctx, os.Getenv(launcher.EnvHelperSocket))
	if err != nil {
		return
	}

	defer func() {
		if cerr := conn.Close(); cerr != nil {
			return
		}
	}()

	if _, err = conn.Write([]byte("not a request\n")); err != nil {
		return
	}

	if _, err = io.Copy(io.Discard, conn); err != nil {
		return
	}

	if _, err = fmt.Fprintln(os.Stdout, "helper-closed"); err != nil {
		return
	}
}

// helperProgram runs the programs of the helper socket tests.
func helperProgram(mode string) {
	if mode == "helper-git" {
		gitHelperRequests()

		return
	}

	badHelperRequest()
}

// gitHelperRequests runs the git helper for three requests and prints whether
// each one got a credential.
func gitHelperRequests() {
	for _, path := range []string{"path=acme/infra.git\n", "path=acme/other.git\n", ""} {
		var out strings.Builder

		err := helper.Run(context.Background(), &helper.Call{
			Mode: launcher.ModeGitHelper, Args: []string{"get"},
			Stdin:  strings.NewReader("protocol=https\nhost=git.example.test\n" + path),
			Stdout: &out, Socket: os.Getenv(launcher.EnvHelperSocket), Dial: helper.UnixDialer,
		})

		line := fmt.Sprintf("credential=%v refused=%v\n", out.Len() > 0, errors.Is(err, helper.ErrRefused))
		if _, err = os.Stdout.WriteString(line); err != nil {
			return
		}
	}
}

// sweepProgram runs the programs of the sweep tests: the launcher harness,
// the nested step, and the signals that end the program.
func sweepProgram(mode string) {
	switch mode {
	case "sweep-setsid", "sweep-double-fork", "sweep-nested":
		if code := run.SweepHarness(mode); code != 0 {
			if _, err := fmt.Fprintf(os.Stdout, "harness-error=%d\n", code); err != nil {
				return
			}
		}
	case "sweep-nested-step":
		nestedStep()
	case "sigterm", "sigkill":
		signalSelf(mode)
	default:
	}
}

// signalSelf ends the process with SIGTERM, or with SIGKILL for sigkill.
func signalSelf(mode string) {
	sig := syscall.SIGTERM
	if mode == "sigkill" {
		sig = syscall.SIGKILL
	}

	if err := syscall.Kill(os.Getpid(), sig); err != nil {
		return
	}
}

// fakeServer is the session side of the server, in memory.
type fakeServer struct {
	mu         sync.Mutex
	version    int
	assignment protocol.Assignment
	// openAnswer replaces the answer to the exchange when it is not nil.
	openAnswer *session.Response
	// renew answers the renewal number n, from 1. Nil answers 200.
	renew func(n int) *session.Response
	// begin runs when the launcher begins a step, before the answer. It runs
	// without the lock, so that a renewal is answered while it waits. A
	// non-nil answer replaces the default answer.
	begin func(name string) *session.Response
	// logAnswer replaces the answer to a log chunk when it is not nil.
	logAnswer func(name string, seq int) *session.Response
	// endAnswer replaces the answer to the end of a step when it is not nil.
	endAnswer *session.Response
	// finishAnswer replaces the answer to the finish when it is not nil.
	finishAnswer *session.Response
	// credentials answers the request for the credentials of a step when it
	// is not nil. The default answer holds the token stubBearer.
	credentials func(step string) *session.Response
	// variables answers the request for the run variables when it is not nil.
	variables func() *session.Response
	// credentialCalls holds the step of each request for credentials.
	credentialCalls []string
	renewals        int
	begun           []string
	logs            map[string][][]byte
	ends            map[string]protocol.StepEnd
	finish          *protocol.Finish
	finishes        int
	// planParts holds the uploaded parts, and the parts that a launcher reads.
	planParts map[string]string
	// unstored holds the uploaded recovery file of each step, and unstoredAtEnd
	// records the steps whose file was already uploaded when their end came.
	unstored      map[string]string
	unstoredAtEnd map[string]bool
	// code is the pack that the launcher downloads.
	code []byte
	// commits holds each commit of a plan.
	commits []protocol.PlanCommit
	// commitAnswer replaces the answer to a commit when it is not nil.
	commitAnswer *session.Response
	// streamAnswer replaces the answer to the call number n of a plan part,
	// from 1, when it returns a non-nil answer or an error.
	streamAnswer func(n int, req *session.StreamRequest) (*session.Response, error)
	streams      int
}

func newFake(steps ...protocol.Step) *fakeServer {
	return &fakeServer{
		mu: sync.Mutex{}, version: 1,
		assignment: protocol.Assignment{
			Namespace: "acme",
			Unit:      "opentofu/acme/net",
			Tool:      "opentofu",
			Job:       "job-1",
			Phase:     "plan",
			Sweep:     "",
			ServerURL: server,
			Source:    nil,
			FileSet:   nil,
			Variables: false,
			TimeLimit: 0, Steps: steps,
			Plan:           nil,
			GitCredentials: "none",
			GitHelper:      "",
			Profile:        "", Profiles: nil,
		},
		openAnswer: nil, renew: nil, begin: nil, logAnswer: nil, endAnswer: nil, finishAnswer: nil, renewals: 0,
		begun: nil, credentials: nil, variables: nil, credentialCalls: nil,
		logs: map[string][][]byte{}, ends: map[string]protocol.StepEnd{}, finish: nil, finishes: 0,
		planParts: map[string]string{}, unstored: map[string]string{}, unstoredAtEnd: map[string]bool{},
		code: nil, commits: nil, commitAnswer: nil, streamAnswer: nil, streams: 0,
	}
}

// answer returns an answer with the status and the JSON of v, or no body
// for nil.
func answer[T any](status int, v *T) *session.Response {
	var body []byte

	if v != nil {
		var err error

		if body, err = json.Marshal(v); err != nil {
			panic(err)
		}
	}

	return &session.Response{Status: status, Body: body, RetryAfter: 0}
}

// noBody is the answer 204.
func noBody() *session.Response {
	return &session.Response{Status: 204, Body: nil, RetryAfter: 0}
}

func refusal(status int, code string) *session.Response {
	return answer(status, &protocol.Error{Code: code, Message: "refused", Supported: ""})
}

// beginName returns the step name of a begin call, and false for another
// call.
func beginName(path string) (string, bool) {
	rest, ok := strings.CutPrefix(path, "/runner/v1/session/steps/")
	if !ok {
		return "", false
	}

	name, action, _ := strings.Cut(rest, "/")

	return name, action == "begin"
}

// Do implements session.Transport.
func (f *fakeServer) Do(_ context.Context, req *session.Request) (*session.Response, error) {
	if resp := f.runBegin(req); resp != nil {
		return resp, nil
	}

	f.mu.Lock()
	defer f.mu.Unlock()

	switch req.Path {
	case protocol.PathSession:
		if f.openAnswer != nil {
			return f.openAnswer, nil
		}

		return answer(200, &protocol.SessionResponse{
			Session: "ses-1", ExpiresAt: time.Now(), Lease: protocol.FromStd(time.Minute),
			AssignmentVersion: f.version, Assignment: f.assignment,
		}), nil
	case protocol.PathSessionRenew:
		f.renewals++
		if f.renew != nil {
			if a := f.renew(f.renewals); a != nil {
				return a, nil
			}
		}

		return answer(
			200,
			&protocol.RenewResponse{
				ExpiresAt:   time.Now(),
				Lease:       protocol.FromStd(time.Minute),
				Canceled:    false,
				SessionOpen: false,
			},
		), nil
	case protocol.PathSessionCredentials:
		return f.credentialsAnswer(req), nil
	case protocol.PathSessionPlanCommit:
		return f.commitPlan(req), nil
	case protocol.PathSessionFinish:
		return f.finishPhase(req), nil
	default:
		return f.step(req)
	}
}

// finishPhase stores the finish of req. The caller holds the lock.
func (f *fakeServer) finishPhase(req *session.Request) *session.Response {
	f.finishes++
	if f.finishAnswer != nil {
		return f.finishAnswer
	}

	var fin protocol.Finish
	if !decode(req.Body, &fin) {
		return refusal(400, protocol.ErrorInvalid)
	}

	f.finish = &fin

	return noBody()
}

// credentialExpiry is the expiry of the job token that the fake server gives.
func credentialExpiry() time.Time { return time.Date(2026, time.December, 1, 12, 0, 0, 0, time.UTC) }

// stubBearer is the job token that the fake server gives to a tool step.
func stubBearer() string { return "djt_FAKETOKEN0123456789" }

// credentialsAnswer answers a request for the credentials of a step. The
// caller holds the lock.
func (f *fakeServer) credentialsAnswer(req *session.Request) *session.Response {
	var cr protocol.CredentialsRequest
	if !decode(req.Body, &cr) {
		return refusal(400, protocol.ErrorInvalid)
	}

	f.credentialCalls = append(f.credentialCalls, cr.Step)

	if f.credentials != nil {
		return f.credentials(cr.Step)
	}

	return answer(200, &protocol.CredentialsResponse{
		Withheld: nil,
		Token:    stubBearer(), ExpiresAt: credentialExpiry(), Files: nil, Git: nil,
		Variables: nil, Values: nil, Secrets: nil, Profiles: nil,
	})
}

// runBegin runs the begin hook for req and returns its answer, or nil when
// there is no hook and no answer. The hook runs without the lock, so that a
// renewal is answered while it waits. It also answers the request for the run
// variables.
func (f *fakeServer) runBegin(req *session.Request) *session.Response {
	if req.Path == protocol.PathSessionVariables && f.variables != nil {
		return f.variables()
	}

	name, ok := beginName(req.Path)
	if !ok {
		return nil
	}

	f.mu.Lock()
	hook := f.begin
	f.mu.Unlock()

	if hook == nil {
		return nil
	}

	return hook(name)
}

// step answers the calls of a step.
func (f *fakeServer) step(req *session.Request) (*session.Response, error) {
	rest, ok := strings.CutPrefix(req.Path, "/runner/v1/session/steps/")
	if !ok {
		return refusal(404, protocol.ErrorNotFound), nil
	}

	name, action, _ := strings.Cut(rest, "/")

	switch {
	case action == "begin":
		f.begun = append(f.begun, name)
	case action == "end":
		return f.endStep(name, req), nil
	case strings.HasPrefix(action, "logs/"):
		return f.logStep(name, action, req)
	default:
		return refusal(404, protocol.ErrorNotFound), nil
	}

	return noBody(), nil
}

func (f *fakeServer) endStep(name string, req *session.Request) *session.Response {
	if f.endAnswer != nil {
		return f.endAnswer
	}
	if _, ok := f.unstored[name]; ok {
		f.unstoredAtEnd[name] = true
	}
	var end protocol.StepEnd
	if !decode(req.Body, &end) {
		return refusal(400, protocol.ErrorInvalid)
	}
	f.ends[name] = end

	return noBody()
}

func (f *fakeServer) logStep(name, action string, req *session.Request) (*session.Response, error) {
	seq, ok := chunkNumber(action)
	if !ok || seq != len(f.logs[name]) {
		return refusal(400, protocol.ErrorInvalid), nil
	}
	if f.logAnswer != nil {
		if answer := f.logAnswer(name, seq); answer != nil {
			return answer, nil
		}
	}
	f.logs[name] = append(f.logs[name], bytes.Clone(req.Body))

	return noBody(), nil
}

// log returns the stored log of the step.
func (f *fakeServer) log(step string) string {
	f.mu.Lock()
	defer f.mu.Unlock()

	// The first line is the note of the cleanup mode. TestRunWritesTheCleanupMode
	// checks it; the other tests compare the output of the step.
	log := strings.TrimPrefix(string(bytes.Join(f.logs[step], nil)), run.CleanupModeLine("process-group"))

	// TestNoSource and TestCodeDirectory check the line on missing code.
	return strings.TrimPrefix(strings.TrimPrefix(log, run.NoCodeLine), noSubmodule)
}

// stepLog returns the stored log of the step with the notes of the launcher.
func (f *fakeServer) stepLog(step string) string {
	f.mu.Lock()
	defer f.mu.Unlock()

	return string(bytes.Join(f.logs[step], nil))
}

// lockedBuffer is a buffer that the logger of a run writes to.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	n, err := b.buf.Write(p)
	if err != nil {
		return n, fmt.Errorf("write the test log: %w", err)
	}

	return n, nil
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()

	return b.buf.String()
}

// auditRefusal is one refusal that the test audit recorded.
type auditRefusal struct {
	claim  string
	step   string
	reason string
}

// recordingAudit records each refusal in memory.
type recordingAudit struct {
	mu       sync.Mutex
	calls    []auditRefusal
	kills    []run.SweepKill
	failures []string
}

// RecordSweepKill records one process that a sweep ended.
func (a *recordingAudit) RecordSweepKill(_ context.Context, _, _ string, kill run.SweepKill) error {
	a.mu.Lock()
	defer a.mu.Unlock()

	a.kills = append(a.kills, kill)

	return nil
}

// RecordSweepFailure records the reason of a failed sweep.
func (a *recordingAudit) RecordSweepFailure(_ context.Context, _, _, reason string) error {
	a.mu.Lock()
	defer a.mu.Unlock()

	a.failures = append(a.failures, reason)

	return nil
}

// RecordStepRefusal records one refusal.
func (a *recordingAudit) RecordStepRefusal(_ context.Context, claim, step, reason string) error {
	a.mu.Lock()
	defer a.mu.Unlock()

	a.calls = append(a.calls, auditRefusal{claim: claim, step: step, reason: reason})

	return nil
}

// stepStore returns the step store of workDir, and makes the steps directory.
func stepStore(t *testing.T, workDir string) *run.StepStore {
	t.Helper()

	work, err := os.OpenRoot(workDir)
	if err != nil {
		t.Fatalf("open the work directory: %v", err)
	}

	if err = work.Mkdir("steps", 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		t.Fatalf("make the steps directory: %v", err)
	}

	steps, err := work.OpenRoot("steps")
	if err != nil {
		t.Fatalf("open the steps directory: %v", err)
	}

	if err = work.Close(); err != nil {
		t.Fatalf("close the work directory: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := steps.Close(); closeErr != nil {
			t.Errorf("close the steps directory: %v", closeErr)
		}
	})

	return run.NewStepState(steps)
}

// runConfig is the configuration of a run and the buffer of its messages.
type runConfig struct {
	*run.Config

	messages *lockedBuffer
	workDir  string
	store    *run.StepStore
	audit    *recordingAudit
}

// noCapabilities is the capability reader of a launcher with no capability and
// no_new_privs set: the state of a launcher with no step user.
func noCapabilities() (runner.CapabilitySets, error) {
	return runner.CapabilitySets{Permitted: 0, Effective: 0, Ambient: 0, NoNewPrivs: true}, nil
}

// shortSecretsDir returns a new memory volume directory with a short path: the
// path of the helper socket in it must fit in a socket address.
func shortSecretsDir(t *testing.T) string {
	t.Helper()

	dir := filepath.Join(os.TempDir(), "ds"+rand.Text()[:8])
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatalf("make the secrets directory: %v", err)
	}

	t.Cleanup(func() {
		if rmErr := os.RemoveAll(dir); rmErr != nil {
			t.Errorf("remove the secrets directory: %v", rmErr)
		}
	})

	return dir
}

// config returns the configuration of a run against f.
func config(t *testing.T, f *fakeServer) runConfig {
	t.Helper()

	messages := &lockedBuffer{mu: sync.Mutex{}, buf: bytes.Buffer{}}
	workDir := t.TempDir()
	audit := &recordingAudit{mu: sync.Mutex{}, calls: nil, kills: nil, failures: nil}
	store := stepStore(t, workDir)

	cfg := &run.Config{
		Client:  &session.Client{Server: server, Transport: f, Release: "0.0.1", Now: nil, StepUser: nil},
		Handoff: handoff, WorkDir: workDir, Path: os.Getenv("PATH"), Stop: nil,
		Logger: slog.New(slog.NewTextHandler(messages, nil)), LogMask: nil,
		Grace:      func(bool) time.Duration { return 2 * time.Second },
		RenewEvery: 50 * time.Millisecond, ChunkSize: 0, FlushEvery: 50 * time.Millisecond, Retry: time.Millisecond,
		Sleep: nil, StepState: store, Audit: audit, StepUser: nil, SecretsDir: shortSecretsDir(t),
		Capabilities: noCapabilities, Clock: nil, MarkPlan: nil,
		FileSets: launcherfiles.Unpacker{},
	}

	// The tests run steps in parallel in one process: a sweep of one run
	// would end the steps of the others.
	run.NoSweep(cfg)

	return runConfig{messages: messages, workDir: workDir, store: store, audit: audit, Config: cfg}
}

// step returns a step of the role hook with args.
func step(name string, args ...string) protocol.Step {
	return protocol.Step{
		Name: name, Role: "hook", Args: args, Env: nil, Dir: "", Timeout: 0, AllowFailure: false,
		ChangesResources: false, CountResources: false, Outputs: nil, TakesValues: false,
	}
}

// selfStep returns a step that runs the test binary as the step program
// mode.
func selfStep(t *testing.T, name, mode string) protocol.Step {
	t.Helper()

	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("executable: %v", err)
	}

	s := step(name, exe)
	s.Env = map[string]string{helperVar: mode}

	return s
}

// childOf returns the process ID that the step program printed.
func childOf(t *testing.T, log string) int {
	t.Helper()

	return pidOf(t, log, "child=")
}

// pidOf returns the process ID after key in the log of a step program.
func pidOf(t *testing.T, log, key string) int {
	t.Helper()

	_, rest, ok := strings.Cut(log, key)
	if !ok {
		t.Fatalf("the log %q has no %q", log, key)
	}

	pid, err := strconv.Atoi(strings.TrimSpace(strings.SplitN(rest, "\n", 2)[0]))
	if err != nil {
		t.Fatalf("pid in %q: %v", log, err)
	}

	return pid
}

// wantGone fails the test when the process pid still runs after a few
// seconds. A zombie counts as ended.
func wantGone(t *testing.T, pid int) {
	t.Helper()

	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()

	for range 100 {
		if gone(pid) {
			return
		}

		<-tick.C
	}

	if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
		t.Errorf("kill the process %d: %v", pid, err)
	}

	t.Fatalf("the process %d of the step still runs", pid)
}

func gone(pid int) bool {
	if err := syscall.Kill(pid, 0); errors.Is(err, syscall.ESRCH) {
		return true
	}

	if runtime.GOOS != "linux" {
		return false
	}

	stat, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return true
	}

	// The state follows the name in parentheses.
	_, rest, _ := strings.Cut(string(stat), ") ")

	return strings.HasPrefix(rest, "Z") || strings.HasPrefix(rest, "X")
}

// sum returns the hex SHA-256 of s.
func sum(s string) string {
	h := sha256.Sum256([]byte(s))

	return hex.EncodeToString(h[:])
}

// wantExit runs cfg and fails the test when the exit code is not want or
// when a message of the launcher holds the handoff token.
func wantExit(t *testing.T, cfg runConfig, want launcher.ExitCode) {
	t.Helper()

	got := run.Run(t.Context(), cfg.Config)

	messages := cfg.messages.String()
	if got != want {
		t.Fatalf("Run = %d, want %d; messages: %s", got, want, messages)
	}

	if strings.Contains(messages, handoff) {
		t.Fatal("the messages of the launcher hold the handoff token")
	}
}

// decode reports whether body decodes into v.
func decode[T any](body []byte, v *T) bool {
	return json.Unmarshal(body, v) == nil
}

// chunkNumber returns the chunk number of the action "logs/{seq}".
func chunkNumber(action string) (int, bool) {
	seq, err := strconv.Atoi(strings.TrimPrefix(action, "logs/"))

	return seq, err == nil
}
