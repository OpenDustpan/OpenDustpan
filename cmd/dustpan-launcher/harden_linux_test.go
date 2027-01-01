package main

import (
	"bytes"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/launcher"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// stepCount is the number of steps of the hardening test. The steps fork
// from the threads that run their goroutines: with many steps, a flag on
// one thread only shows as a step without it.
const stepCount = 30

// memoryVolume is the memory-backed volume of the tests.
const memoryVolume = "/dev/shm"

// needMemory skips the test when memoryVolume is not on tmpfs. In CI the test
// fails, so that a runner without tmpfs does not pass with no check run.
func needMemory(t *testing.T) {
	t.Helper()

	if onMemory(memoryVolume) {
		return
	}

	if os.Getenv("CI") != "" {
		t.Fatalf("needs %s on tmpfs in CI", memoryVolume)
	}

	t.Skipf("needs %s on tmpfs", memoryVolume)
}

// sessionServer is the session side of a server, in memory: it opens one
// session with steps, stores the log of each step and the finish.
type sessionServer struct {
	steps []protocol.Step

	mu       sync.Mutex
	logs     map[string][]byte
	finished *protocol.Finish
}

func newSessionServer() *sessionServer {
	return &sessionServer{steps: nil, mu: sync.Mutex{}, logs: map[string][]byte{}, finished: nil}
}

// ServeHTTP answers the calls of the launcher. It checks no proof: the
// session client has its own tests.
func (s *sessionServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)

		return
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	switch {
	case r.URL.Path == protocol.PathSession:
		s.writeJSON(w, &protocol.SessionResponse{
			Session: "ses-1", ExpiresAt: time.Now().Add(time.Minute), Lease: protocol.FromStd(time.Minute),
			AssignmentVersion: 1,
			Assignment: protocol.Assignment{
				Namespace:      "acme",
				Unit:           "",
				Tool:           "",
				Job:            "job-1",
				Phase:          "plan",
				Sweep:          "",
				ServerURL:      "",
				Source:         nil,
				TimeLimit:      0,
				Steps:          s.steps,
				Plan:           nil,
				GitCredentials: "none",
				GitHelper:      "",
				Profile:        "",
				FileSet:        nil,
				Variables:      false,
				Profiles:       nil,
			},
		})
	case r.URL.Path == protocol.PathSessionRenew:
		s.writeJSON(
			w,
			&protocol.RenewResponse{
				ExpiresAt:   time.Now().Add(time.Minute),
				Lease:       protocol.FromStd(time.Minute),
				Canceled:    false,
				SessionOpen: false,
			},
		)
	case r.URL.Path == protocol.PathSessionFinish:
		var f protocol.Finish
		if json.Unmarshal(body, &f) == nil {
			s.finished = &f
		}

		w.WriteHeader(http.StatusNoContent)
	case strings.Contains(r.URL.Path, "/logs/"):
		step, _, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/runner/v1/session/steps/"), "/")
		s.logs[step] = append(s.logs[step], body...)

		w.WriteHeader(http.StatusNoContent)
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}

func (s *sessionServer) writeJSON(w http.ResponseWriter, v any) {
	raw, err := json.Marshal(v)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)

		return
	}

	w.Header().Set("Content-Type", "application/json")

	if _, err = w.Write(raw); err != nil {
		return
	}
}

// TestEachStepHasNoNewPrivs runs the launcher binary against a fake server
// with many steps. Each step reads its own NoNewPrivs flag, which every
// step must have, whatever thread of the launcher forked it.
func TestEachStepHasNoNewPrivs(t *testing.T) {
	t.Parallel()

	needMemory(t)

	grep, err := exec.LookPath("grep")
	if err != nil {
		t.Skip("needs grep")
	}

	srv := newSessionServer()

	for i := range stepCount {
		srv.steps = append(srv.steps, protocol.Step{
			Name:             "read-" + strconv.Itoa(i),
			Role:             "hook",
			Args:             []string{grep, "NoNewPrivs", "/proc/self/status"},
			Env:              nil,
			Dir:              "",
			Timeout:          0,
			AllowFailure:     false,
			ChangesResources: false,
			CountResources:   false,
			Outputs:          nil,
			TakesValues:      false,
		})
	}

	ts := httptest.NewTLSServer(srv)
	t.Cleanup(ts.Close)

	code, stderr := runAgainst(t, ts, buildLauncher(t))
	if code != int(launcher.ExitOK) {
		t.Fatalf("exit %d, want 0: %s", code, stderr)
	}

	srv.mu.Lock()
	defer srv.mu.Unlock()

	if srv.finished == nil || !srv.finished.Succeeded {
		t.Fatalf("finish = %+v, want succeeded", srv.finished)
	}

	for _, s := range srv.steps {
		if got := strings.Join(strings.Fields(stepOutput(srv.logs[s.Name])), " "); got != "NoNewPrivs: 1" {
			t.Errorf("step %s: %q, want NoNewPrivs: 1", s.Name, got)
		}
	}
}

// runAgainst runs bin in the mode run against ts, with the handoff token
// on a pipe as descriptor 3 and the files extra from descriptor 4, and
// returns its exit code and its messages.
func runAgainst(t *testing.T, ts *httptest.Server, bin string, extra ...*os.File) (int, string) {
	t.Helper()

	start := defaultStart(t)
	start.extra = extra

	return runAgainstWith(t, ts, bin, &start)
}

// launcherStart holds how a test starts the launcher in the mode run.
type launcherStart struct {
	// attr are the process attributes. Nil gives those of the test.
	attr *syscall.SysProcAttr
	// handoff is the value of --handoff: pipe or stdin.
	handoff runner.Handoff
	// workDir and volume are the values of --work-dir and --secrets-dir.
	workDir, volume string
	// env holds variables that the launcher gets besides PATH and SSL_CERT_FILE.
	env []string
	// extra are open files from descriptor 4. They need the handoff pipe.
	extra []*os.File
	// pid is the process ID of the launcher, which runAgainstWith sets.
	pid int
}

// defaultStart returns a start with the handoff on a pipe, a new work directory
// and memoryVolume as the memory volume.
func defaultStart(t *testing.T) launcherStart {
	t.Helper()

	return launcherStart{
		attr: nil, handoff: runner.HandoffPipe, workDir: t.TempDir(), volume: memoryVolume, env: nil, extra: nil,
		pid: 0,
	}
}

// runAgainstWith is runAgainst with the start that the test gives.
func runAgainstWith(t *testing.T, ts *httptest.Server, bin string, start *launcherStart) (int, string) {
	t.Helper()

	dir := t.TempDir()
	cert := filepath.Join(dir, "server.pem")
	pemData := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Headers: nil, Bytes: ts.Certificate().Raw})

	if err := os.WriteFile(cert, pemData, 0o600); err != nil {
		t.Fatalf("write the certificate: %v", err)
	}

	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("pipe: %v", err)
	}

	if _, err = w.WriteString("dph_" + "0123456789abcdef"); err != nil {
		t.Fatalf("write the handoff: %v", err)
	}

	if err = w.Close(); err != nil {
		t.Fatalf("close the pipe: %v", err)
	}

	var stderr bytes.Buffer

	cmd := command(bin, "run", "--server", ts.URL, "--handoff", string(start.handoff),
		"--work-dir", start.workDir, "--secrets-dir", start.volume)
	cmd.Env = append([]string{"PATH=" + os.Getenv("PATH"), "SSL_CERT_FILE=" + cert}, start.env...)
	cmd.Stderr = &stderr
	cmd.SysProcAttr = start.attr

	if start.handoff == runner.HandoffStdin {
		cmd.Stdin = r
	} else {
		cmd.ExtraFiles = append([]*os.File{r}, start.extra...)
	}

	runErr := cmd.Run()
	if closeErr := r.Close(); closeErr != nil {
		t.Errorf("close the read end: %v", closeErr)
	}

	var exit *exec.ExitError
	if runErr != nil && !errors.As(runErr, &exit) {
		t.Fatalf("run the launcher: %v", runErr)
	}

	start.pid = cmd.ProcessState.Pid()

	return cmd.ProcessState.ExitCode(), stderr.String()
}

// TestNoInheritedDescriptorReachesAStep starts the launcher with three
// open files above the handoff pipe, as a runner could leave them. A step
// that lists its own descriptors finds only the standard three and the
// directory that it reads.
func TestNoInheritedDescriptorReachesAStep(t *testing.T) {
	t.Parallel()

	needMemory(t)

	ls, err := exec.LookPath("ls")
	if err != nil {
		t.Skip("needs ls")
	}

	extra := make([]*os.File, 0, 3)

	for range 3 {
		f, openErr := os.OpenInRoot(t.TempDir(), ".")
		if openErr != nil {
			t.Fatalf("open: %v", openErr)
		}

		t.Cleanup(func() {
			if closeErr := f.Close(); closeErr != nil {
				t.Errorf("close: %v", closeErr)
			}
		})

		extra = append(extra, f)
	}

	srv := newSessionServer()
	srv.steps = []protocol.Step{{
		Name: "fds", Role: "hook", Args: []string{ls, "-1", "/proc/self/fd"}, Env: nil, Dir: "", Timeout: 0,
		AllowFailure: false, ChangesResources: false, CountResources: false, Outputs: nil, TakesValues: false,
	}}

	ts := httptest.NewTLSServer(srv)
	t.Cleanup(ts.Close)

	code, stderr := runAgainst(t, ts, buildLauncher(t), extra...)
	if code != int(launcher.ExitOK) {
		t.Fatalf("exit %d, want 0: %s", code, stderr)
	}

	srv.mu.Lock()
	defer srv.mu.Unlock()

	// ls reads the directory through the lowest free descriptor, 3.
	if got := strings.Join(strings.Fields(stepOutput(srv.logs["fds"])), " "); got != "0 1 2 3" {
		t.Fatalf("descriptors of the step = %q, want 0 1 2 3", got)
	}
}

// stepOutput returns the output of a step without the lines that the launcher
// itself writes to the log, for example the note of the cleanup mode.
func stepOutput(log []byte) string {
	var out []string

	for line := range strings.SplitSeq(string(log), "\n") {
		if !strings.HasPrefix(line, "dustpan-launcher: ") {
			out = append(out, line)
		}
	}

	return strings.Join(out, "\n")
}
