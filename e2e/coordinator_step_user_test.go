//go:build e2e

package e2e_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"opendustpan.org/opendustpan/e2e"
	"opendustpan.org/opendustpan/internal/runnerproxysvc"
	"opendustpan.org/opendustpan/pkg/launcher"
	"opendustpan.org/opendustpan/pkg/runner"
)

// errSandboxMustNotStart is what the sandbox of a refused claim returns: the
// coordinator must not start it.
var errSandboxMustNotStart = errors.New("the coordinator started the sandbox of a refused claim")

// errCoordinatorRow is the error of a check of this file.
var errCoordinatorRow = errors.New("the coordinator step user check failed")

// refusedSandbox is a gVisor sandbox that counts its starts. A refused claim
// never starts it.
type refusedSandboxOf[H runner.SandboxHandle] struct {
	starts atomic.Int32
}

// refusedSandbox has the handle type of the port. The type parameter lets Start
// return it with no named interface result in the source of the method.
type refusedSandbox = refusedSandboxOf[runner.SandboxHandle]

func (*refusedSandboxOf[H]) Isolation() runner.Isolation { return runner.IsolationGVisor }

func (*refusedSandboxOf[H]) Check(context.Context) error { return nil }

func (s *refusedSandboxOf[H]) Start(context.Context, runner.SandboxSpec, io.Reader) (H, error) {
	var none H

	s.starts.Add(1)

	return none, errSandboxMustNotStart
}

// TestCoordinatorStepUser drives the real coordinator against the real server
// with the proxy session client of the runner. A claim whose command line and
// spec name different step users is refused, released and recorded. It needs
// no capability, so it runs in each e2e job. A claim with a matching step user
// starts the real launcher binary through setpriv, with only CAP_SETUID and
// CAP_SETGID, and skips with the reason when the host cannot give that: no
// CI job has gVisor or such a host.
func TestCoordinatorStepUser(t *testing.T) {
	t.Parallel()

	stores, err := e2e.Databases()
	if err != nil {
		t.Fatalf("stores: %v", err)
	}

	for _, store := range stores {
		t.Run(string(store), func(t *testing.T) {
			t.Parallel()

			t.Run("mismatch", func(t *testing.T) {
				t.Parallel()

				coordinatorRefusesAMismatch(t, e2e.NewEnvWithRealTimeSignIn(t.Context(), t, e2e.NoCLI(), store))
			})
			t.Run("matching", func(t *testing.T) {
				t.Parallel()

				coordinatorStartsAMatchingClaim(t, e2e.NewEnvWithRealTimeSignIn(t.Context(), t, e2e.NoCLI(), store))
			})
		})
	}
}

// launcherCommand returns the command line of the launcher for env with the
// step user uid:gid in the flags.
func launcherCommand(env *e2e.Env, uid, gid uint32, work, secrets string) []string {
	args := launcher.Args{
		Mode: launcher.ModeRun, Server: env.URL, Handoff: runner.HandoffPipe,
		Coordinator: "", CAFile: "", TokenFile: "", WorkDir: work, SecretsDir: secrets, Dest: "", HelperArgs: nil,
		StepUser:   &launcher.StepUser{UID: uid, GID: gid},
		AllowTLS12: false, TLS12Destinations: nil,
	}

	return launcher.Command("/dustpan/bin", &args)
}

// coordinatorRefusesAMismatch checks the refusal row: no sandbox starts, the
// job log gets the blocked line, the server writes one denied entry with the
// reason step-user-refused, and the operation waits for the next claim.
func coordinatorRefusesAMismatch(t *testing.T, env *e2e.Env) {
	t.Helper()

	ctx := t.Context()
	c := claimAPhase(t, env)

	sb := &refusedSandbox{starts: atomic.Int32{}}
	coord := runnerproxysvc.NewCoordinator(sb, c.runner.Opener(), netip.MustParseAddr("127.0.0.1"), nil)

	var log bytes.Buffer

	_, err := coord.Start(ctx, &runnerproxysvc.Claim{
		Operation: c.operation,
		Spec: runner.SandboxSpec{
			Name: "claim-a", Image: "img", Args: launcherCommand(env, stepUserID, stepUserID, "", ""),
			Env: nil, Deadline: 0, Grace: 0, MemoryVolumeSize: 0, CPU: 0, Memory: 0,
			StepUID: stepUserID, StepGID: stepUserID + 1,
		},
		Handoff: strings.NewReader(c.handoff), Log: &log,
	})
	if !errors.Is(err, runnerproxysvc.ErrStepUserRefused) || errors.Is(err, runnerproxysvc.ErrReleaseFailed) {
		t.Fatalf("Start = %v, want ErrStepUserRefused and a release that worked", err)
	}

	if sb.starts.Load() != 0 || !strings.Contains(log.String(), "start-failed") {
		t.Fatalf("sandbox starts %d, job log %q; want no start and the blocked line start-failed",
			sb.starts.Load(), log.String())
	}

	checkRefusalEntry(ctx, t, env)

	// The release gave the operation back: the next poll claims it again.
	if again := c.runner.Poll(ctx, t, pollWait); again == nil || again.Operation != c.operation {
		t.Fatalf("poll after the release = %+v, want the operation %s", again, c.operation)
	}
}

// refusalEntries is the part of the audit list that the check reads.
type refusalEntries struct {
	Entries []refusalEntry `json:"entries"`
}

// refusalEntry is one entry of refusalEntries.
type refusalEntry struct {
	Action  string          `json:"action"`
	Outcome string          `json:"outcome"`
	Reason  string          `json:"reason"`
	Changes []refusalChange `json:"changes"`
}

// refusalChange is one change of a refusalEntry.
type refusalChange struct {
	Key string `json:"key"`
	New string `json:"new"`
}

// isRefusal reports whether e is the entry of a refused claim: denied, with the
// reason step-user-refused, the event claim-refused and the release released.
func (e *refusalEntry) isRefusal() bool {
	if e.Action != "runner:claim" || e.Outcome != "denied" || e.Reason != "step-user-refused" {
		return false
	}

	changes := map[string]string{}
	for _, ch := range e.Changes {
		changes[ch.Key] = ch.New
	}

	return changes["event"] == "claim-refused" && changes["release"] == "released"
}

// checkRefusalEntry reads the audit log through the API and checks that it
// holds one denied runner:claim entry with the event claim-refused, the reason
// step-user-refused and the release result released.
func checkRefusalEntry(ctx context.Context, t *testing.T, env *e2e.Env) {
	t.Helper()

	env.APIStepA(ctx, t, e2e.APIStepSpec{
		UserAgent: jobsAgent, Name: "read the audit entry of the refused claim", Method: http.MethodGet,
		Path: "/api/audit/entries?organization=" + e2e.Namespace + "&pageSize=200", Body: "",
		Want: http.StatusOK, Scheme: "token",
		Check: func(body string) error {
			var doc refusalEntries
			if err := json.Unmarshal([]byte(body), &doc); err != nil {
				return fmt.Errorf("decode the audit entries: %w", err)
			}

			found := 0

			for i := range doc.Entries {
				if doc.Entries[i].isRefusal() {
					found++
				}
			}

			if found != 1 {
				return fmt.Errorf("%w: %d claim-refused entries, want 1", errCoordinatorRow, found)
			}

			return nil
		},
	})
}

// setprivSandbox is a sandbox of the harness: it starts the real launcher
// binary through setpriv, with only CAP_SETUID and CAP_SETGID, and gives it
// the handoff token on descriptor 3.
type setprivSandboxOf[H runner.SandboxHandle] struct {
	t    *testing.T
	dirs stepUserDirs
	// ca is the certificate bundle that the launcher trusts for the server.
	ca  string
	log *syncBuffer
}

// setprivSandbox has the handle type of the port.
type setprivSandbox = setprivSandboxOf[runner.SandboxHandle]

// syncBuffer is a buffer that the launcher process and the test use.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	n, err := s.b.Write(p)
	if err != nil {
		return n, fmt.Errorf("write the buffer: %w", err)
	}

	return n, nil
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.b.String()
}

func (*setprivSandboxOf[H]) Isolation() runner.Isolation { return runner.IsolationGVisor }

func (*setprivSandboxOf[H]) Check(context.Context) error { return nil }

func (s *setprivSandboxOf[H]) Start(_ context.Context, spec runner.SandboxSpec, handoff io.Reader) (H, error) {
	var none H

	token, err := io.ReadAll(handoff)
	if err != nil {
		return none, fmt.Errorf("read the handoff: %w", err)
	}

	r, w, err := os.Pipe()
	if err != nil {
		return none, fmt.Errorf("make the handoff pipe: %w", err)
	}

	if _, err = w.Write(token); err != nil {
		return none, fmt.Errorf("write the handoff: %w", err)
	}

	if err = w.Close(); err != nil {
		return none, fmt.Errorf("close the handoff pipe: %w", err)
	}

	setpriv, err := exec.LookPath("setpriv")
	if err != nil {
		return none, fmt.Errorf("find setpriv: %w", err)
	}

	// The command line of the claim names the launcher in the image: the
	// harness runs the copy that the step user can execute.
	args := append([]string{
		"--bounding-set=-all,+setuid,+setgid", "--inh-caps=-all", "--ambient-caps=-all", "--no-new-privs",
		"--groups=" + launcherGroup, s.dirs.launcher,
	}, spec.Args[1:]...)

	cmd := process(setpriv, args, []string{
		"PATH=" + s.dirs.tools + string(os.PathListSeparator) + os.Getenv("PATH"),
		"SSL_CERT_FILE=" + s.ca,
	})
	cmd.ExtraFiles = []*os.File{r}
	cmd.Stderr = s.log

	err = cmd.Start()
	if closeErr := r.Close(); closeErr != nil {
		s.t.Errorf("close the read end: %v", closeErr)
	}

	if err != nil {
		return none, fmt.Errorf("start the launcher: %w", err)
	}

	out, ok := any(&setprivHandle{cmd: cmd}).(H)
	if !ok {
		return none, errCoordinatorRow
	}

	return out, nil
}

// setprivHandle is the handle of a launcher that setprivSandbox started.
type setprivHandle struct {
	cmd *exec.Cmd
}

func (h *setprivHandle) Wait(context.Context) (int, error) {
	err := h.cmd.Wait()

	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		return -1, fmt.Errorf("wait for the launcher: %w", err)
	}

	return h.cmd.ProcessState.ExitCode(), nil
}

func (h *setprivHandle) Interrupt(context.Context) error {
	if err := h.cmd.Process.Signal(os.Interrupt); err != nil {
		return fmt.Errorf("interrupt the launcher: %w", err)
	}

	return nil
}

func (h *setprivHandle) Destroy(context.Context) error {
	if err := h.cmd.Process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
		return fmt.Errorf("kill the launcher: %w", err)
	}

	return nil
}

// coordinatorStartsAMatchingClaim checks the start row: a claim with the step
// user 3000:3000 in the spec and in the flags starts the real launcher, which
// logs its step user, and the job API holds runAs. It skips when the host
// cannot give the launcher its two capabilities.
func coordinatorStartsAMatchingClaim(t *testing.T, env *e2e.Env) {
	t.Helper()

	switch {
	case runtime.GOOS != "linux":
		t.Skip("the launcher runs steps on Linux only")
	case os.Geteuid() != 0:
		t.Skip("the step user row needs user 0 to give the launcher its capabilities")
	case !onMemoryVolume():
		t.Skip("the launcher needs " + memoryDir + " on tmpfs")
	default:
	}

	if _, err := exec.LookPath("setpriv"); err != nil {
		t.Skip("the step user row needs setpriv to drop the capabilities: " + err.Error())
	}

	c := claimAPhase(t, env)
	env.LogJobStepsOnFailure(t, e2e.Namespace, c.job, c.handoff)

	dirs := stepUserTree(t)
	writeShim(t, dirs.tools, stepUserShim)

	if err := os.Chmod(dirs.tools+"/tofu", executableMode); err != nil {
		t.Fatalf("chmod the shim: %v", err)
	}

	sb := &setprivSandbox{t: t, dirs: dirs, ca: env.CABundle(), log: &syncBuffer{mu: sync.Mutex{}, b: bytes.Buffer{}}}
	coord := runnerproxysvc.NewCoordinator(sb, c.runner.Opener(), netip.MustParseAddr("127.0.0.1"), nil)

	ph, err := coord.Start(t.Context(), &runnerproxysvc.Claim{
		Operation: c.operation,
		Spec: runner.SandboxSpec{
			Name: "claim-a", Image: "img", Args: launcherCommand(env, stepUserID, stepUserID, dirs.work, dirs.secrets),
			Env: nil, Deadline: 0, Grace: 0, MemoryVolumeSize: 0, CPU: 0, Memory: 0,
			StepUID: stepUserID, StepGID: stepUserID,
		},
		Handoff: strings.NewReader(c.handoff), Log: io.Discard,
	})
	if err != nil {
		t.Fatalf("Start = %v", err)
	}

	out, err := ph.Wait(t.Context())
	if err != nil || out.ExitCode != int(launcher.ExitOK) || out.Released {
		t.Fatalf("Wait = %+v, %v; want exit 0 and no release\n%s", out, err, sb.log.String())
	}

	if !strings.Contains(sb.log.String(), `msg="steps run as a step user" program=dustpan-launcher uid=`+
		strconv.Itoa(stepUserID)+` gid=`+strconv.Itoa(stepUserID)) {
		t.Fatalf("the launcher log has no step user line:\n%s", sb.log.String())
	}

	checkRunAs(t, env, c.job)
}
