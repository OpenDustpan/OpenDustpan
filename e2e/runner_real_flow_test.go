//go:build e2e

package e2e_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"testing"

	"opendustpan.org/opendustpan/e2e"
	"opendustpan.org/opendustpan/pkg/runner/client"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// TestRunnerRefusesRevokedJoinAndRetiredKey checks both sides of enrollment.
// The runner uses a signed join and the production client loop.
func TestRunnerRefusesRevokedJoinAndRetiredKey(t *testing.T) {
	t.Parallel()

	stores, err := e2e.Databases()
	if err != nil {
		t.Fatal(err)
	}

	for _, store := range stores {
		t.Run(string(store), func(t *testing.T) {
			t.Parallel()

			env := e2e.NewEnvWithRealTimeSignIn(t.Context(), t, e2e.NoCLI(), store)
			checkRunnerCredentials(t, env)
		})
	}
}

func checkRunnerCredentials(t *testing.T, env *e2e.Env) {
	t.Helper()

	poolID := makeLoopPool(t, env)
	rec := newLoopRecorder(t, env)
	base := "/api/dustpan/v1/namespaces/" + e2e.Namespace
	pool := base + "/runner-pools/" + poolID
	change := func(name, path string) {
		t.Helper()
		env.APIStepA(t.Context(), t, e2e.APIStepSpec{
			UserAgent: loopAgent, Name: name, Method: http.MethodPost, Path: path,
			Body: "", Want: http.StatusNoContent, Scheme: "token", Check: nil,
		})
	}

	token := makeLoopToken(t, env, poolID)
	change("revoke the unused join token", pool+"/join-tokens/"+token.ID+"/revoke")
	resp, _ := sendLoopJoin(t, env, rec, poolID, token.Token)

	var refusal protocol.Error
	if resp.Status != http.StatusUnauthorized || json.Unmarshal(resp.Body, &refusal) != nil ||
		refusal.Code != protocol.ErrorTokenUsed {
		t.Fatalf("revoked join = %d, want 401 token-used", resp.Status)
	}

	checkLoopMembers(t, env, pool)
	rn := joinLoopRunner(t, env, rec, poolID)
	rec.runnerID = rn.id
	checkLoopMembers(t, env, pool, loopMember{ID: rn.id, Draining: false})
	path := base + "/runners/" + rn.id
	change("drain the runner", path+"/drain")
	checkLoopMembers(t, env, pool, loopMember{ID: rn.id, Draining: true})
	change("retire the runner", path+"/retire")
	checkLoopMembers(t, env, pool)

	if err := runClaimLoop(t, env, rn, rec); !errors.Is(err, client.ErrRetired) {
		t.Fatalf("retired loop = %v, want ErrRetired", err)
	}

	rec.mu.Lock()
	defer rec.mu.Unlock()

	if len(rec.unsigned) != 0 || len(rec.works) != 0 || len(rec.refused) == 0 {
		t.Fatal("expected a signed refusal and no work after retirement")
	}
}

type loopMember struct {
	ID       string `json:"id"`
	Draining bool   `json:"draining"`
}

func checkLoopMembers(t *testing.T, env *e2e.Env, pool string, want ...loopMember) {
	t.Helper()

	env.APIStepA(t.Context(), t, e2e.APIStepSpec{
		UserAgent: loopAgent,
		Name:      "list active runners",
		Method:    http.MethodGet,
		Path:      pool + "/runners",
		Body:      "",
		Want:      http.StatusOK,
		Scheme:    "token",
		Check: func(body string) error {
			var list struct {
				Runners []loopMember `json:"runners"`
			}
			if err := json.Unmarshal([]byte(body), &list); err != nil || list.Runners == nil {
				return fmt.Errorf("%w: missing runner list", errRunnerLoop)
			}
			if !slices.Equal(list.Runners, want) {
				return fmt.Errorf("%w: unexpected runner membership", errRunnerLoop)
			}

			return nil
		},
	})
}
