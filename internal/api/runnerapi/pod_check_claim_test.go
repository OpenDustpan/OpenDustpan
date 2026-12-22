package runnerapi_test

import (
	"net/http"
	"testing"

	"opendustpan.org/opendustpan/pkg/runner"
)

// TestClaimCarriesThePodCheck proves that the work of a claim carries the
// effective pod check of the pool, so that the coordinator checks the
// admitted pod of an operation with the setting of the pool.
func TestClaimCarriesThePodCheck(t *testing.T) {
	t.Parallel()

	for _, check := range []runner.PodCheck{"", runner.PodCheckDesigned, runner.PodCheckStrict} {
		t.Run("pod check "+string(check), func(t *testing.T) {
			t.Parallel()
			checkClaimPodCheck(t, check)
		})
	}
}

// checkClaimPodCheck makes a pool with the pod check check, or with none for
// empty, claims its first phase and checks the pod check of the work.
func checkClaimPodCheck(t *testing.T, check runner.PodCheck) {
	t.Helper()

	e := newEnv(t)

	body := map[string]any{"name": "prod", "purpose": "jobs"}
	if check != "" {
		body["podCheck"] = string(check)
	}

	status, raw := e.admin("/api/dustpan/v1/namespaces/acme/runner-pools", body)
	if status != http.StatusCreated {
		t.Fatalf("create pool = %d %s, want 201", status, raw)
	}

	var pool struct {
		ID string `json:"id"`
	}

	decode(t, raw, &pool)

	r := e.newRunner("builder-1")
	if status, raw = r.join(pool.ID, e.joinToken(pool.ID)); status != http.StatusOK {
		t.Fatalf("join = %d %s, want 200", status, raw)
	}

	want := check
	if want == "" {
		want = runner.PodCheckDesigned
	}

	if work := claimFirstPhase(t, e, r, pool.ID); work.PodCheck != string(want) {
		t.Fatalf("work.PodCheck = %q, want %q", work.PodCheck, want)
	}
}
