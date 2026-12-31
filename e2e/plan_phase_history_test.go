//go:build e2e

//nolint:exhaustruct_v5 // Optional fields keep their zero values.
package e2e_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"opendustpan.org/opendustpan/e2e"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// attemptsDoc is the part of a job document that names the earlier attempts of a phase.
type attemptsDoc struct {
	Phases []attemptsPhase `json:"phases"`
}

// attemptsPhase is one phase of an attemptsDoc.
type attemptsPhase struct {
	Kind            string         `json:"kind"`
	EarlierAttempts []phaseAttempt `json:"earlierAttempts"`
}

// phaseAttempt is one attempt of a phase that a stale plan ended.
type phaseAttempt struct {
	Claims       int       `json:"claims"`
	Steps        int       `json:"steps"`
	Executor     string    `json:"executor"`
	StateVersion string    `json:"stateVersion"`
	Plan         string    `json:"plan"`
	Reason       string    `json:"reason"`
	StartedAt    time.Time `json:"startedAt"`
	FinishedAt   time.Time `json:"finishedAt"`
	ReplacedAt   time.Time `json:"replacedAt"`
}

// TestStalePlanKeepsTheEarlierAttempt proves on the real server binary that a job whose
// plan became stale plans again, and that its document names the attempt before. The
// state of the workspace changes while the plan phase runs. The worker of the server
// binary dispatches the apply phase, so the test needs the binary.
func TestStalePlanKeepsTheEarlierAttempt(t *testing.T) {
	t.Parallel()

	if !e2e.UseBinaryServer() {
		t.Skip("needs E2E_SERVER=binary: the worker of the server binary dispatches the apply phase")
	}

	stores, err := e2e.Databases()
	if err != nil {
		t.Fatalf("stores: %v", err)
	}

	for _, store := range stores {
		t.Run(string(store), func(t *testing.T) {
			t.Parallel()
			stalePlanRunsAgain(t, e2e.NewEnvWithRealTimeSignIn(t.Context(), t, e2e.NoCLI(), store))
		})
	}
}

func stalePlanRunsAgain(t *testing.T, env *e2e.Env) {
	t.Helper()

	ctx := t.Context()

	var ws, read string

	c, ok := claimAChange(t, env, func(id string) {
		env.AddApplyPhase(t.Context(), t, id)
		env.GiveJobCode(t.Context(), t, id, codeOfTheJob())

		var base mergeUpload

		ws, base = seedState(t, env)
		read = base.id
	})
	if !ok {
		t.Skip("verified the refusal: the runner needs job source and resource claim checks before it can replan")
	}

	run := &launched{env: env, job: c.job, handoff: c.handoff, launcher: env.OpenSession(ctx, t, c.handoff)}
	steps := run.launcher.Assignment.Steps

	run.endsTheSteps(ctx, t, steps)

	plan := []byte("the plan of the first attempt")
	wantNoContent(t, "upload the plan", func() (int, []byte) {
		return run.launcher.PutLog(ctx, t, planPartPath(protocol.PathSessionPlanUpload, "plan-apply"), plan)
	})
	wantNoContent(t, "commit the plan", func() (int, []byte) {
		return run.launcher.Post(ctx, t, protocol.PathSessionPlanCommit,
			protocol.PlanCommit{Parts: []protocol.PlanPart{planPartOf("plan-apply", plan)}})
	})

	// A person writes the state after the plan phase read it.
	mergeLock(t, env, ws, "lock", env.TokenA())
	next := declareMerge(t, env, ws, env.TokenA(), mergeState{serial: 2, resources: ""})
	next.put(t, env)
	mergeLock(t, env, ws, "unlock", env.TokenA())

	wantNoContent(t, "finish the plan phase", func() (int, []byte) {
		return run.launcher.Post(
			ctx,
			t,
			protocol.PathSessionFinish,
			protocol.Finish{Succeeded: true, Message: "", ResourcesLeft: nil, LeaseLost: false},
		)
	})

	work := pollFor(ctx, t, c, reconcileWait)
	again := env.OpenSession(ctx, t, c.runner.Handoff(ctx, t, work.Operation))

	if again.Assignment.Phase != "plan" {
		t.Fatalf("the runner got the phase %q, want the plan phase again", again.Assignment.Phase)
	}

	wantTheEarlierAttempt(t, env, c.job, func(a *phaseAttempt) bool {
		return a.Claims == 1 && a.Steps == len(steps) && a.Executor == c.runner.ID() && a.StateVersion == read &&
			a.Plan != "" && a.Reason != ""
	})
}

// wantTheEarlierAttempt reads the job id, and fails t when its plan phase does not have
// one earlier attempt that matches accepts, with its three times in order.
func wantTheEarlierAttempt(t *testing.T, env *e2e.Env, id string, matches func(a *phaseAttempt) bool) {
	t.Helper()

	env.APIStepA(t.Context(), t, e2e.APIStepSpec{
		UserAgent: jobsAgent, Name: "read the earlier attempt of the plan phase", Method: http.MethodGet,
		Path: jobPath(e2e.Namespace, id), Body: "", Want: http.StatusOK, Scheme: "token",
		Check: func(body string) error {
			var doc attemptsDoc
			if err := json.Unmarshal([]byte(body), &doc); err != nil {
				return fmt.Errorf("%w: %w", errLauncherFlow, err)
			}

			if len(doc.Phases) != 2 || len(doc.Phases[0].EarlierAttempts) != 1 ||
				doc.Phases[1].EarlierAttempts != nil {
				return fmt.Errorf("%w: want one earlier attempt of the plan phase alone in %s", errLauncherFlow, body)
			}

			a := &doc.Phases[0].EarlierAttempts[0]
			if !matches(a) || a.StartedAt.IsZero() || a.FinishedAt.Before(a.StartedAt) ||
				a.ReplacedAt.Before(a.FinishedAt) {
				return fmt.Errorf("%w: earlier attempt %+v", errLauncherFlow, a)
			}

			return nil
		},
	})
}
