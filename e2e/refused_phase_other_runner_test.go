//go:build e2e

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

// refusalsDoc is the part of a job document that names the refusals of a phase.
type refusalsDoc struct {
	Phases []refusalsPhase `json:"phases"`
}

// refusalsPhase is one phase of a refusalsDoc.
type refusalsPhase struct {
	Refusals []phaseRefusal `json:"refusals"`
}

// phaseRefusal is one refused claim of a refusalsPhase.
type phaseRefusal struct {
	Runner           string    `json:"runner"`
	Reason           string    `json:"reason"`
	At               time.Time `json:"at"`
	OthersFirstUntil time.Time `json:"othersFirstUntil"`
}

// TestRefusedPhaseGoesToAnotherRunner proves on the real server that a phase that a
// runner refused goes to another runner of the pool, and that the job document names
// the runner that refused it.
func TestRefusedPhaseGoesToAnotherRunner(t *testing.T) {
	t.Parallel()

	stores, err := e2e.Databases()
	if err != nil {
		t.Fatalf("stores: %v", err)
	}

	for _, store := range stores {
		t.Run(string(store), func(t *testing.T) {
			t.Parallel()
			refusedPhaseMoves(t, e2e.NewEnvWithRealTimeSignIn(t.Context(), t, e2e.NoCLI(), store))
		})
	}
}

func refusedPhaseMoves(t *testing.T, env *e2e.Env) {
	t.Helper()

	ctx := t.Context()
	c := claimAPhase(t, env)
	other := env.JoinFakeRunner(ctx, t, e2e.Namespace, c.pool, "builder-2")

	err := c.runner.Opener().Release(ctx, c.operation,
		protocol.ReleaseRequest{Reason: "image-pull-failed", ExitCode: nil, Refusal: ""})
	if err != nil {
		t.Fatalf("release with a refusal: %v", err)
	}

	if again := c.runner.Poll(ctx, t, time.Second); again != nil {
		t.Fatalf("poll of the runner that refused = %+v, want no work", again)
	}

	if work := other.Poll(ctx, t, pollWait); work == nil || work.Operation != c.operation {
		t.Fatalf("poll of the other runner = %+v, want the operation %s", work, c.operation)
	}

	env.APIStepA(ctx, t, e2e.APIStepSpec{
		UserAgent: jobsAgent, Name: "read the refusals of the phase", Method: http.MethodGet,
		Path: "/api/dustpan/v1/namespaces/" + e2e.Namespace + "/jobs/" + c.job, Body: "",
		Want: http.StatusOK, Scheme: "token",
		Check: func(body string) error {
			var doc refusalsDoc
			if err := json.Unmarshal([]byte(body), &doc); err != nil {
				return fmt.Errorf("%w: %w", errLauncherFlow, err)
			}

			if len(doc.Phases) == 0 || len(doc.Phases[0].Refusals) != 1 {
				return fmt.Errorf("%w: want one refusal in %s", errLauncherFlow, body)
			}

			r := doc.Phases[0].Refusals[0]
			if r.Runner != c.runner.ID() || r.Reason != "image-pull-failed" || !r.OthersFirstUntil.After(r.At) {
				return fmt.Errorf("%w: refusal %+v, want the runner %s", errLauncherFlow, r, c.runner.ID())
			}

			return nil
		},
	})
}
