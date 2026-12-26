//go:build e2e

package e2e_test

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/e2e"
	"opendustpan.org/opendustpan/pkg/launcher/session"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// TestRunnerE2EPoolJoinTokenList follows one token from issue to use.
// A second pool holds an unused token throughout the test.
func TestRunnerE2EPoolJoinTokenList(t *testing.T) {
	t.Parallel()
	stores, err := e2e.Databases()
	if err != nil {
		t.Fatal(err)
	}
	for _, store := range stores {
		t.Run(string(store), func(t *testing.T) {
			t.Parallel()
			checkJoinLists(t, e2e.NewEnvWithSignIn(t.Context(), t, e2e.NoCLI(), store))
		})
	}
}

const operatorPools = "/api/dustpan/v1/namespaces/" + e2e.Namespace + "/runner-pools"

func checkJoinLists(t *testing.T, env *e2e.Env) {
	t.Helper()
	pool := makeLoopPool(t, env)
	other := createClockPool(t.Context(), t, env)
	env.CreateNamespace(t.Context(), t, "neighbor")
	status, _, err := env.APIStatus(t.Context(), http.MethodPost, "/api/dustpan/v1/namespaces/neighbor/runner-pools",
		`{"name":"runner-loop","purpose":"jobs"}`)
	if err != nil || status != http.StatusCreated {
		t.Fatalf("create same-name pool in neighbor = %d, want 201", status)
	}

	token := makeLoopToken(t, env, pool)
	spare := makeLoopToken(t, env, other)
	view := joinView{env: env, tokens: []string{token.Token, spare.Token}}
	rec := newLoopRecorder(t, env)
	unused := view.tokenRow(t, other, spare.ID)
	check := func(members ...joinMember) map[string]string {
		t.Helper()
		view.checkPools(t, pool, other)
		if !maps.Equal(view.tokenRow(t, other, spare.ID), unused) {
			t.Fatal("unexpected change to join token metadata")
		}
		view.checkMembers(t, pool, members...)
		view.checkMembers(t, other)
		return view.tokenRow(t, pool, token.ID)
	}
	before := check()
	// Only id, pool, createdBy, createdAt and expiresAt may appear before use.
	if len(before) != 5 || len(unused) != 5 {
		t.Fatal("unexpected fields on an unused token")
	}
	resp, _ := sendLoopJoin(t, env, rec, other, token.Token)
	checkJoinError(t, resp, http.StatusBadRequest, protocol.ErrorInvalid, runner.ErrInvalid)
	if !maps.Equal(check(), before) {
		t.Fatal("wrong-pool join changed the token")
	}

	mismatch := joinDenial{subject: token.ID, reason: "pool-mismatch"}
	checkJoinDenials(t, env, mismatch)
	checkJoinedRunners(t, env)
	member := view.join(t, rec, pool, token.Token)
	joined := joinSuccess{subject: token.ID, pool: pool, runner: member.ID}
	checkJoinedRunners(t, env, joined)
	used := check(member)
	usedAt := tokenTime(t, used["usedAt"])
	if usedAt.Before(tokenTime(t, before["createdAt"])) || !usedAt.Before(tokenTime(t, before["expiresAt"])) {
		t.Fatal("join time outside the token lifetime")
	}
	want := maps.Clone(before)
	want["usedBy"], want["usedAt"] = member.ID, used["usedAt"]
	if !maps.Equal(used, want) {
		t.Fatal("wrong metadata after join")
	}

	// A fresh key and name leave only the used token to block the join.
	target := loopJoinTarget{env: env, rec: rec, poolID: pool}
	audit := runnerAuditCounts(t, env)
	resp, _ = target.send(t, token.Token, "another-runner")
	checkJoinError(t, resp, http.StatusUnauthorized, protocol.ErrorTokenUsed, runner.ErrTokenUsed)
	audit.checkJoinRefusal(t, env)
	checkJoinDenials(t, env, joinDenial{subject: token.ID, reason: "token-used"}, mismatch)
	checkJoinedRunners(t, env, joined)
	if !maps.Equal(check(member), want) {
		t.Fatal("replay changed the used token")
	}
}

type joinView struct {
	env    *e2e.Env
	tokens []string
}

func (v joinView) join(t *testing.T, rec *loopRecorder, pool, token string) joinMember {
	t.Helper()
	resp, priv := sendLoopJoin(t, v.env, rec, pool, token)
	var joined protocol.JoinResponse
	v.checkSecrets(t, string(resp.Body))
	if resp.Status != http.StatusOK || json.Unmarshal(resp.Body, &joined) != nil ||
		joined.Runner == "" || joined.Pool != pool || joined.Namespace != e2e.Namespace {
		t.Fatalf("join = %d, want 200 with the runner, pool and namespace", resp.Status)
	}
	public, ok := priv.Public().(ed25519.PublicKey)
	if !ok {
		t.Fatal("expected an Ed25519 public key")
	}
	return joinMember{
		ID: joined.Runner, Draining: false,
		Pool: pool,
		Name: "loop-runner", KeyIdentifier: fmt.Sprintf("%x", sha256.Sum256(public)),
	}
}

func checkJoinError(t *testing.T, resp *session.Response, want int, code string, reason error) {
	t.Helper()
	var got map[string]string
	if resp.Status != want || json.Unmarshal(resp.Body, &got) != nil ||
		!maps.Equal(got, map[string]string{"code": code, "message": reason.Error()}) {
		t.Fatalf("join = %d, want %d %s", resp.Status, want, code)
	}
}

func (v joinView) checkSecrets(t *testing.T, body string) {
	t.Helper()
	for _, secret := range v.tokens {
		if strings.Contains(body, secret) || strings.Contains(body, fmt.Sprintf("%x", sha256.Sum256([]byte(secret)))) {
			t.Fatal("response contains a join token or its digest")
		}
	}
}

func (v joinView) list(t *testing.T, path, field string, dst any) {
	t.Helper()
	status, body, err := v.env.APIStatus(t.Context(), http.MethodGet, path, "")
	v.checkSecrets(t, body)
	var list map[string]json.RawMessage
	if err != nil || status != http.StatusOK || json.Unmarshal([]byte(body), &list) != nil ||
		len(list) != 1 || json.Unmarshal(list[field], dst) != nil {
		t.Fatalf("list %s = %d, want 200 with only %s", field, status, field)
	}
}

func (v joinView) checkPools(t *testing.T, pool, other string) {
	t.Helper()
	var pools []struct {
		ID        string `json:"id"`
		Namespace string `json:"namespace"`
		Name      string `json:"name"`
		Purpose   string `json:"purpose"`
	}
	v.list(t, operatorPools, "pools", &pools)
	want := map[string]string{pool: loopPool, other: "clock"}
	for _, p := range pools {
		if p.Namespace != e2e.Namespace || p.Purpose != "jobs" || p.Name == "" || want[p.ID] != p.Name {
			t.Fatal("unexpected pool in the operator namespace")
		}
		delete(want, p.ID)
	}
	if len(want) != 0 {
		t.Fatal("missing pool in the operator namespace")
	}
}

type joinMember struct {
	ID            string `json:"id"`
	Draining      bool   `json:"draining"`
	Pool          string `json:"pool"`
	Name          string `json:"name"`
	KeyIdentifier string `json:"keyIdentifier"`
}

func (v joinView) checkMembers(t *testing.T, pool string, want ...joinMember) {
	t.Helper()
	var got []joinMember
	v.list(t, operatorPools+"/"+pool+"/runners", "runners", &got)
	if got == nil || !slices.Equal(got, want) {
		t.Fatal("unexpected runner membership or key")
	}
}

func tokenTime(t *testing.T, value string) time.Time {
	t.Helper()
	at, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		t.Fatal("invalid join token timestamp")
	}
	return at
}

func (v joinView) tokenRow(t *testing.T, pool, id string) map[string]string {
	t.Helper()
	var rows []map[string]string
	v.list(t, operatorPools+"/"+pool+"/join-tokens", "joinTokens", &rows)
	if len(rows) != 1 {
		t.Fatalf("got %d tokens, want one for this pool", len(rows))
	}
	row := rows[0]
	if row["id"] != id || row["pool"] != pool || row["createdBy"] != e2e.Subject ||
		tokenTime(t, row["expiresAt"]).Sub(tokenTime(t, row["createdAt"])) != runner.DefaultJoinTTL {
		t.Fatal("wrong join token identity, creator or lifetime")
	}
	return row
}
