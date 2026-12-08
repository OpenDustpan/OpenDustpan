//go:build e2e

package e2e_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/e2e"
	"opendustpan.org/opendustpan/internal/unmanaged"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

const (
	sweepClaimAgent  = "opendustpan-e2e-sweep-claim"
	sweepClaimPool   = "sweepers"
	sweepClaimTarget = "aws"
)

// TestSweepClaimReportRefused claims a sweep with a runner key, then sends a
// header with a scope outside the target to PUT /runner/v1/session/sweep-report.
// The server answers 400 invalid, the sweep ends failed and no finding closes.
func TestSweepClaimReportRefused(t *testing.T) {
	t.Parallel()

	stores, err := e2e.Databases()
	if err != nil {
		t.Fatalf("stores: %v", err)
	}

	for _, store := range stores {
		t.Run(string(store), func(t *testing.T) {
			t.Parallel()

			sweepClaimScenario(t, e2e.NewEnv(t.Context(), t, e2e.NoCLI(), store))
		})
	}
}

// sweepClaimScenario makes a sweep pool, joins a runner, seeds a target and a
// sweep, claims it over the runner protocol and sends a refused report.
func sweepClaimScenario(t *testing.T, env *e2e.Env) {
	t.Helper()

	ctx := t.Context()
	poolID := makeSweepClaimPool(t, env)
	sweepID := env.SeedSweepTargetAndScan(ctx, t, sweepClaimPool, sweepClaimTarget)
	fake := env.JoinFakeRunner(ctx, t, e2e.Namespace, poolID, "sweep-builder-1")

	work := fake.Poll(ctx, t, pollWait)
	if work == nil || work.Sweep != sweepID {
		t.Fatalf("poll = %+v, want the sweep %s", work, sweepID)
	}

	launcher := env.OpenSession(ctx, t, fake.Handoff(ctx, t, work.Operation))
	if launcher.Assignment.Sweep != sweepID {
		t.Fatalf("assignment = %+v, want the sweep %s", launcher.Assignment, sweepID)
	}

	foreign := `{"format":"opendustpan-sweep-report","version":1,` +
		`"scopes":[{"provider":"aws","scope":"999999999999"}]}` + "\n"

	status, body := launcher.PutSweepReport(ctx, t, []byte(foreign))
	if status != http.StatusBadRequest || !strings.Contains(string(body), protocol.ErrorInvalid) {
		t.Fatalf("report with a foreign scope = %d %s, want 400 %s", status, body, protocol.ErrorInvalid)
	}

	if got := env.SweepStatus(ctx, t, sweepID); got != string(unmanaged.ScanFailed) {
		t.Fatalf("status after a refused report = %q, want %q", got, unmanaged.ScanFailed)
	}
}

// makeSweepClaimPool creates a runner pool of the sweep purpose and returns
// its ID.
func makeSweepClaimPool(t *testing.T, env *e2e.Env) string {
	t.Helper()

	var poolID string

	env.APIStepA(t.Context(), t, e2e.APIStepSpec{
		UserAgent: sweepClaimAgent, Name: "create the sweep pool", Method: http.MethodPost,
		Path: "/api/dustpan/v1/namespaces/" + e2e.Namespace + "/runner-pools",
		Body: `{"name":"` + sweepClaimPool + `","purpose":"sweeps"}`,
		Want: http.StatusCreated, Scheme: "token",
		Check: func(body string) error {
			var pool struct {
				ID string `json:"id"`
			}

			if err := json.Unmarshal([]byte(body), &pool); err != nil || pool.ID == "" {
				return fmt.Errorf("pool %s: %w", body, err)
			}

			poolID = pool.ID

			return nil
		},
	})

	return poolID
}
