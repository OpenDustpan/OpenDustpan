//go:build e2e

package e2e_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/e2e"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

var errLauncherFlow = errors.New("the launcher flow did not end as expected")

// pollWait is the longest wait of the poll of the fake runner for a phase.
const pollWait = 10 * time.Second

// launched is the state of a launcher that opened the session of a claim.
type launched struct {
	env      *e2e.Env
	job      string
	handoff  string
	launcher *e2e.FakeLauncher
}

// sessionRoundTrip drives the job session of one claim with a fake runner and
// a fake launcher over HTTP: the exchange, a step, one log chunk, the end of
// the step and the finish. It sends hostile calls to the real recorder and
// store, checks that a second finish gets claim-lost, and, on the binary
// server, that the server log holds none of the secrets of the run, that the
// job log reader returns the stored log, and that the blobs hold no
// plaintext.
func sessionRoundTrip(t *testing.T, env *e2e.Env) {
	t.Helper()

	run := openLaunchedSession(t, env)
	env.LogJobStepsOnFailure(t, e2e.Namespace, run.job, run.handoff)
	step := run.launcher.Assignment.Steps[0].Name
	secretText := "log-secret-line-" + run.job
	chunk := []byte(secretText + "\n")
	finishReason := "finish-secret-reason-" + run.job

	run.refusedBeforeTheStepBegan(t, step, chunk)
	run.writesTheStep(t.Context(), t, step, chunk)
	run.needsThePlan(t.Context(), t)
	run.finishesTwice(t.Context(), t, finishReason)

	if env.InProcess() {
		// The server log, the database and the blob directory of the stopped
		// server are the parts of the binary server.
		return
	}

	// The server log is read before the server stops, and holds none of the
	// secrets of the run.
	if found := env.ServerLogHolds(t, run.handoff, secretText, finishReason); len(found) > 0 {
		t.Fatalf("the server log holds %d secrets of the run: %q", len(found), found)
	}

	if got := env.JobStepLog(t.Context(), t, e2e.Namespace, run.job, step); got != string(chunk) {
		t.Fatalf("stored log = %q, want %q", got, chunk)
	}

	// The stored blobs hold the log sealed: no file of the blob directory holds
	// the text of the log.
	if env.BlobDirHolds(t, secretText) {
		t.Fatal("a blob of the blob directory holds the plaintext of the log")
	}
}

// openLaunchedSession claims a phase and opens the session of the claim.
func openLaunchedSession(t *testing.T, env *e2e.Env) *launched {
	t.Helper()

	c := claimAPhase(t, env)
	launcher := env.OpenSession(t.Context(), t, c.handoff)

	if launcher.Assignment.Job != c.job || len(launcher.Assignment.Steps) == 0 {
		t.Fatalf("assignment = %+v, want the steps of the job %s", launcher.Assignment, c.job)
	}

	return &launched{env: env, job: c.job, handoff: c.handoff, launcher: launcher}
}

// claimed is a phase that the fake runner claimed: its job and the handoff
// token of the claim.
type claimed struct {
	job     string
	handoff string
	// pool is the ID of the pool, and runner the fake runner that holds the
	// claim, for the calls of the same claim that other tests make.
	pool      string
	runner    *e2e.FakeRunner
	operation string
}

// claimAPhase makes the unit and the pool, starts a job, joins a fake runner,
// claims the phase and asks for the handoff token of the claim.
func claimAPhase(t *testing.T, env *e2e.Env) claimed {
	t.Helper()

	return claimAPhaseOf(t, env, func(string) {})
}

// claimAPhaseOf is claimAPhase with a change before the runner claims the phase. The
// change gets the ID of the job.
func claimAPhaseOf(t *testing.T, env *e2e.Env, change func(id string)) claimed {
	t.Helper()

	c, ok := pollAPhaseOf(t, env, change)
	if !ok {
		t.Fatalf("the runner got no work, want the phase of the job %s", c.job)
	}

	return c
}

// pollAPhaseOf is claimAPhaseOf for a job that the server may refuse to give to the
// runner. It returns false when the runner got no work. Then only the ID of the job, the
// pool and the runner are set.
func pollAPhaseOf(t *testing.T, env *e2e.Env, change func(id string)) (claimed, bool) {
	t.Helper()

	ctx := t.Context()
	plan := startAPlanInAPool(t, env)
	change(plan.job)

	fake := env.JoinFakeRunner(ctx, t, e2e.Namespace, plan.pool, "builder-1")
	c := claimed{job: plan.job, handoff: "", pool: plan.pool, runner: fake, operation: ""}

	work := fake.Poll(ctx, t, pollWait)
	if work == nil {
		return c, false
	}

	if work.Job != plan.job {
		t.Fatalf("poll = %+v, want the phase of the job %s", work, plan.job)
	}

	c.handoff, c.operation = fake.Handoff(ctx, t, work.Operation), work.Operation

	return c, true
}

// pooledPlan holds the ID of a plan job and the ID of its pool.
type pooledPlan struct {
	job, pool string
}

// startAPlanInAPool makes the unit and the pool and starts a plan job.
func startAPlanInAPool(t *testing.T, env *e2e.Env) pooledPlan {
	t.Helper()

	ctx := t.Context()

	// A tool step of the launcher asks for the job token of its step, and the
	// credentials path gives it only for a job whose starter has a person
	// record and a grant. The namespace opts out of the default placement, so
	// that the seeded catch-all rules of the harness place its units. The
	// harness may have made the namespace already, so a conflict is fine.
	status, answer, err := env.ServerAPIStatus(ctx, http.MethodPost, "/api/server/namespaces",
		`{"name":"`+e2e.Namespace+`","defaultPlacement":false}`)
	if err != nil || (status != http.StatusCreated && status != http.StatusConflict) {
		t.Fatalf("make the namespace = %d, %v: %s", status, err, answer)
	}

	env.EnsureStarter(ctx, t, access.RoleNamespaceAdmin)

	var poolID string

	env.APIStepA(ctx, t, e2e.APIStepSpec{
		UserAgent: jobsAgent, Name: "create the workspace", Method: http.MethodPost,
		Path: "/api/v2/organizations/" + e2e.Namespace + "/workspaces",
		Body: `{"data":{"type":"workspaces","attributes":{"name":"` + jobsUnit + `"}}}`,
		Want: http.StatusCreated, Scheme: "", Check: nil,
	})
	env.APIStepA(ctx, t, e2e.APIStepSpec{
		UserAgent: jobsAgent, Name: "create the runner pool", Method: http.MethodPost,
		Path: "/api/dustpan/v1/namespaces/" + e2e.Namespace + "/runner-pools",
		Body: `{"name":"` + jobsPool + `","purpose":"jobs"}`,
		Want: http.StatusCreated, Scheme: "token",
		Check: func(body string) error {
			var pool struct {
				ID string `json:"id"`
			}

			if err := json.Unmarshal([]byte(body), &pool); err != nil || pool.ID == "" {
				return fmt.Errorf("%w: pool %s: %w", errLauncherFlow, body, err)
			}

			poolID = pool.ID

			return nil
		},
	})

	return pooledPlan{job: startsAJob(ctx, t, env).ID, pool: poolID}
}

// pathOf returns the path of a step route with the step and the chunk number
// filled in.
func pathOf(pattern, step string, seq int) string {
	return strings.NewReplacer("{step}", step, "{seq}", strconv.Itoa(seq)).Replace(pattern)
}

// refusedBeforeTheStepBegan sends the calls that the real recorder and store
// refuse because the step has no begin record. Each is refused and writes
// nothing.
func (r *launched) refusedBeforeTheStepBegan(t *testing.T, step string, chunk []byte) {
	t.Helper()

	ctx := t.Context()
	now := time.Now().UTC()
	badEnd := protocol.StepEnd{
		ExitCode:      0,
		StartedAt:     now,
		FinishedAt:    now,
		LogChunks:     0,
		LogSHA256:     "",
		CleanupMode:   protocol.CleanupProcessGroup,
		SweepFailure:  protocol.SweepFailureNone,
		RunAs:         nil,
		HelperDenials: nil, GitRefusals: nil,
	}

	wantInvalid(t, "end a step that never began", func() (int, []byte) {
		return r.launcher.Post(ctx, t, pathOf(protocol.PathSessionStepEnd, step, 0), badEnd)
	})
	wantInvalid(t, "report a success with no step record", func() (int, []byte) {
		return r.launcher.Post(
			ctx,
			t,
			protocol.PathSessionFinish,
			protocol.Finish{Succeeded: true, Message: "", ResourcesLeft: nil, LeaseLost: false, UnstoredState: nil},
		)
	})
	wantInvalid(t, "store a chunk for a step that never began", func() (int, []byte) {
		return r.launcher.PutLog(ctx, t, pathOf(protocol.PathSessionLog, step, 0), chunk)
	})
}

// writesTheStep begins the step, refuses a chunk out of sequence, stores one
// chunk, refuses an end with another hash, and ends the step with the right
// count and hash.
func (r *launched) writesTheStep(ctx context.Context, t *testing.T, step string, chunk []byte) {
	t.Helper()

	now := time.Now().UTC()
	sum := hex.EncodeToString(sha256Of(chunk))

	wantNoContent(t, "begin the step", func() (int, []byte) {
		return r.launcher.Post(ctx, t, pathOf(protocol.PathSessionStepBegin, step, 0), nil)
	})
	wantInvalid(t, "store a chunk out of sequence", func() (int, []byte) {
		return r.launcher.PutLog(ctx, t, pathOf(protocol.PathSessionLog, step, outOfSequence), chunk)
	})
	wantNoContent(t, "store one log chunk", func() (int, []byte) {
		return r.launcher.PutLog(ctx, t, pathOf(protocol.PathSessionLog, step, 0), chunk)
	})

	// An end with another hash is refused and writes nothing: the right end
	// that follows still succeeds, and the log it closes is the one stored.
	wrongEnd := protocol.StepEnd{
		ExitCode: 0, StartedAt: now, FinishedAt: now, LogChunks: 1, LogSHA256: strings.Repeat("0", len(sum)),
		CleanupMode: protocol.CleanupProcessGroup, SweepFailure: protocol.SweepFailureNone, RunAs: nil,
		HelperDenials: nil, GitRefusals: nil,
	}
	endPath := pathOf(protocol.PathSessionStepEnd, step, 0)
	if status, body := r.launcher.Post(ctx, t, endPath, wrongEnd); status != http.StatusConflict {
		t.Fatalf("end with another hash = %d %s, want 409", status, body)
	}

	wantNoContent(t, "end the step", func() (int, []byte) {
		return r.launcher.Post(ctx, t, pathOf(protocol.PathSessionStepEnd, step, 0), protocol.StepEnd{
			ExitCode: 0, StartedAt: now, FinishedAt: now.Add(time.Second), LogChunks: 1, LogSHA256: sum,
			CleanupMode: protocol.CleanupProcessGroup, SweepFailure: protocol.SweepFailureNone, RunAs: nil,
			HelperDenials: nil, GitRefusals: nil,
		})
	})
}

// endsTheOtherSteps begins and ends each step of the assignment after the first
// one, with no log. The server refuses the success of a phase that has a step
// with no end record.
func (r *launched) endsTheOtherSteps(ctx context.Context, t *testing.T) {
	t.Helper()

	r.endsTheSteps(ctx, t, r.launcher.Assignment.Steps[1:])
}

// endsTheSteps begins and ends each of the steps, with no log.
func (r *launched) endsTheSteps(ctx context.Context, t *testing.T, steps []protocol.Step) {
	t.Helper()

	now := time.Now().UTC()

	for i := range steps {
		step := &steps[i]
		wantNoContent(t, "begin the step "+step.Name, func() (int, []byte) {
			return r.launcher.Post(ctx, t, pathOf(protocol.PathSessionStepBegin, step.Name, 0), nil)
		})
		wantNoContent(t, "end the step "+step.Name, func() (int, []byte) {
			return r.launcher.Post(ctx, t, pathOf(protocol.PathSessionStepEnd, step.Name, 0), protocol.StepEnd{
				ExitCode: 0, StartedAt: now, FinishedAt: now, LogChunks: 0, LogSHA256: "",
				CleanupMode: protocol.CleanupProcessGroup, SweepFailure: protocol.SweepFailureNone, RunAs: nil,
				HelperDenials: nil, GitRefusals: nil,
			})
		})
	}
}

// storesThePlan uploads and commits each part of the plan that the steps of the
// phase declare, as a launcher does before it reports a success.
func (r *launched) storesThePlan(ctx context.Context, t *testing.T) {
	t.Helper()

	var parts []protocol.PlanPart

	for i := range r.launcher.Assignment.Steps {
		step := &r.launcher.Assignment.Steps[i]
		for _, out := range step.Outputs {
			content := []byte("the plan of " + r.job)
			parts = append(parts, planPartOf(out.Kind, content))

			wantNoContent(t, "upload "+out.Kind, func() (int, []byte) {
				return r.launcher.PutLog(ctx, t, planPartPath(protocol.PathSessionPlanUpload, out.Kind), content)
			})
		}
	}

	if len(parts) == 0 {
		t.Fatal("no step of the phase declares a part of a plan")
	}

	wantNoContent(t, "commit the plan", func() (int, []byte) {
		return r.launcher.Post(ctx, t, protocol.PathSessionPlanCommit, protocol.PlanCommit{Parts: parts})
	})
}

// needsThePlan ends each other step and reports a success before the plan is
// stored, which the server refuses. Then it stores the plan.
func (r *launched) needsThePlan(ctx context.Context, t *testing.T) {
	t.Helper()

	r.endsTheOtherSteps(ctx, t)

	wantInvalid(t, "report a success with no stored plan", func() (int, []byte) {
		return r.launcher.Post(
			ctx,
			t,
			protocol.PathSessionFinish,
			protocol.Finish{Succeeded: true, Message: "", ResourcesLeft: nil, LeaseLost: false, UnstoredState: nil},
		)
	})

	r.storesThePlan(ctx, t)
}

// finishesTwice finishes the phase, and then finishes it again: the second
// finish gets claim-lost.
func (r *launched) finishesTwice(ctx context.Context, t *testing.T, reason string) {
	t.Helper()

	finish := protocol.Finish{
		Succeeded:     true,
		Message:       reason,
		ResourcesLeft: nil,
		LeaseLost:     false,
		UnstoredState: nil,
	}

	wantNoContent(t, "finish the phase", func() (int, []byte) {
		return r.launcher.Post(ctx, t, protocol.PathSessionFinish, finish)
	})

	status, body := r.launcher.Post(ctx, t, protocol.PathSessionFinish, finish)
	if status != http.StatusConflict || !strings.Contains(string(body), protocol.ErrorClaimLost) {
		t.Fatalf("second finish = %d %s, want 409 %s", status, body, protocol.ErrorClaimLost)
	}
}

// outOfSequence is a chunk number above the next one of a log with no chunk.
const outOfSequence = 5

// sha256Of returns the SHA-256 of data.
func sha256Of(data []byte) []byte {
	sum := sha256.Sum256(data)

	return sum[:]
}

// wantInvalid calls send and fails the test when its status is not 400 with
// the code invalid.
func wantInvalid(t *testing.T, name string, send func() (int, []byte)) {
	t.Helper()

	status, body := send()
	if status != http.StatusBadRequest || !strings.Contains(string(body), protocol.ErrorInvalid) {
		t.Fatalf("%s = %d %s, want 400 %s", name, status, body, protocol.ErrorInvalid)
	}
}

// wantNoContent calls send and fails the test when its status is not 204.
func wantNoContent(t *testing.T, name string, send func() (int, []byte)) {
	t.Helper()

	if status, body := send(); status != http.StatusNoContent {
		t.Fatalf("%s = %d %s, want %d", name, status, body, http.StatusNoContent)
	}
}
