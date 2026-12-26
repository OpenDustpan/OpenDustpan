//go:build e2e

package e2e_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/e2e"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/namespace"
)

const (
	claimLimitAgent = "opendustpan-e2e-claim-limit"
	claimLimitUnit  = "claim-limit-unit"
	claimLimitPool  = "claim-limit-pool"
)

// claimPoolList is the answer of the runner pool list.
type claimPoolList struct {
	Pools []claimLimitPoolEntry `json:"pools"`
}

// claimLimitPoolEntry is one runner pool of the answer of the pool list.
type claimLimitPoolEntry struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// claimStateVersionDoc is the answer of a state version, in the TFE-compatible API.
type claimStateVersionDoc struct {
	Data claimStateVersionData `json:"data"`
}

// claimStateVersionData is the data member of claimStateVersionDoc.
type claimStateVersionData struct {
	Attributes claimStateVersionAttributes `json:"attributes"`
}

// claimStateVersionAttributes holds the serial and the lineage of a state version.
type claimStateVersionAttributes struct {
	Serial  int64  `json:"serial"`
	Lineage string `json:"lineage"`
}

// claimVersionWrite is one state version write of the test. The token takes the lock and writes the version.
type claimVersionWrite struct {
	wsID    string
	token   string
	serial  int64
	lineage string
}

// claimLockRefusal is a lock that the test sends and expects to be refused by the named access limit.
type claimLockRefusal struct {
	wsID    string
	token   string
	limitID string
}

func TestAccessLimitReadsTokenClaims(t *testing.T) {
	t.Parallel()

	if e2e.UseBinaryServer() {
		t.Skip("the fake Git host needs the in-process server")
	}

	stores, err := e2e.Databases()
	if err != nil {
		t.Fatalf("stores: %v", err)
	}

	for _, store := range stores {
		t.Run(string(store), func(t *testing.T) {
			t.Parallel()
			skipWithoutStore(t, store)

			accessLimitReadsTokenClaims(t, store)
		})
	}
}

func accessLimitReadsTokenClaims(t *testing.T, store e2e.Store) {
	t.Helper()

	ctx := t.Context()
	ns := e2e.Namespace
	fake := e2e.NewGitHostFakeWithWorker(t)
	env := e2e.NewEnvWithGitHostAndCLI(ctx, t, e2e.NoCLI(), store, fake)
	setupClaimLimitUnit(ctx, t, env, ns)
	location := claimLimitLocations(t, env, fake)

	protected := claimLimitJobToken(ctx, t, env, location("main"), "claim-limit-key-main")
	other := claimLimitJobToken(ctx, t, env, location("feature/x"), "claim-limit-key-other")

	scope, err := gate.UnitScope(namespace.Name(ns), "opentofu", claimLimitUnit)
	if err != nil {
		t.Fatalf("unit scope: %v", err)
	}
	limit := gate.AccessLimit{
		Scope:   scope,
		ID:      "protected-ref-only",
		Version: 0,
		Policy:  `forbid(principal, action == OpenDustpan::Action::"unit:write", resource) when { context.principal.credential == "job-token" && !context.refProtected };`,
	}
	if err := env.PutAccessLimit(ctx, t, limit); err != nil {
		t.Fatalf("put access limit: %v", err)
	}
	// No cleanup removes the limit: the environment belongs to this test only. A t.Cleanup would run after
	// t.Context() is canceled, which is also the context of the server, so its request would race the shutdown.

	wsID := env.WorkspaceIDByName(ctx, t, claimLimitUnit)

	serial, lineage := claimCreateStateVersion(ctx, t, env, claimVersionWrite{
		wsID: wsID, token: protected, serial: 1, lineage: "",
	})
	if serial != 1 || lineage == "" {
		t.Fatalf("protected ref created version serial=%d lineage=%q", serial, lineage)
	}

	// The state gate runs at the lock, so the unprotected ref is refused there, before it can write a version.
	claimLockRefused(ctx, t, env, claimLockRefusal{wsID: wsID, token: other, limitID: string(limit.ID)})
	// The refused lock left no version behind: the next write of the protected ref takes serial 2.
	next, _ := claimCreateStateVersion(ctx, t, env, claimVersionWrite{
		wsID: wsID, token: protected, serial: 2, lineage: lineage,
	})
	if next != 2 {
		t.Fatalf("protected ref wrote serial %d after the refused write, want 2", next)
	}
}

// claimLimitLocations makes a connection and a repository with the branches main and
// feature/x. It returns the function that gives the code location of a branch: only a
// location with a connection can be protected.
func claimLimitLocations(t *testing.T, env *e2e.Env, fake *e2e.GitHostFake) func(ref string) string {
	t.Helper()

	fake.Events().AddGitRepo(t, jobSourceRepo).Commit(t, map[string]string{"net/main.tf": "\n"})
	if err := fake.Events().Branch(jobSourceRepo, "feature/x"); err != nil {
		t.Fatalf("make the branch: %v", err)
	}

	host := newHostScenario(env, fake)
	host.operatorRegisters(t)
	connection := host.makeConnection(t).ID

	return func(ref string) string {
		return fmt.Sprintf(`{"connection":%q,"repository":%q,"ref":%q,"directory":"net"}`,
			connection, jobSourceRepo, ref)
	}
}

func setupClaimLimitUnit(ctx context.Context, t *testing.T, env *e2e.Env, ns string) {
	t.Helper()

	env.APIStepA(ctx, t, e2e.APIStepSpec{
		UserAgent: claimLimitAgent, Name: "create the workspace", Method: http.MethodPost,
		Path: "/api/v2/organizations/" + ns + "/workspaces",
		Body: `{"data":{"type":"workspaces","attributes":{"name":"` + claimLimitUnit + `"}}}`,
		Want: http.StatusCreated, Scheme: "", Check: nil,
	})
	env.APIStepA(ctx, t, e2e.APIStepSpec{
		UserAgent: claimLimitAgent, Name: "create the runner pool", Method: http.MethodPost,
		Path: "/api/dustpan/v1/namespaces/" + ns + "/runner-pools",
		Body: `{"name":"` + claimLimitPool + `","purpose":"jobs"}`,
		Want: http.StatusCreated, Scheme: "token", Check: nil,
	})
	env.APIStepA(ctx, t, e2e.APIStepSpec{
		UserAgent: claimLimitAgent, Name: "protect main", Method: http.MethodPut,
		Path: "/api/dustpan/v1/namespaces/" + ns + "/source-filter",
		Body: `{"submodules":[],"largeFiles":[],"failOnDenied":false,"protectedBranches":["main"]}`,
		Want: http.StatusOK, Scheme: "token", Check: nil,
	})

	status, answer, err := env.ServerAPIStatus(ctx, http.MethodPost, "/api/server/namespaces",
		`{"name":"`+ns+`","defaultPlacement":false}`)
	if err != nil || (status != http.StatusCreated && status != http.StatusConflict) {
		t.Fatalf("make the namespace = %d, %v: %s", status, err, answer)
	}
	env.SeedStarter(ctx, t, access.RoleNamespaceAdmin)
}

func claimLimitJobToken(ctx context.Context, t *testing.T, env *e2e.Env, location, key string) string {
	t.Helper()

	ns := e2e.Namespace
	var jobID string
	headers := map[string]string{"Idempotency-Key": key}
	env.APIStepWithHeaders(ctx, t, e2e.APIStepSpec{
		UserAgent: claimLimitAgent, Name: "start job " + key, Method: http.MethodPost,
		Path: "/api/dustpan/v1/namespaces/" + ns + "/jobs",
		Body: fmt.Sprintf(`{"unit":{"tool":"opentofu","name":%q},"operation":"plan","pool":%q,`+
			`"location":%s,"reason":"e2e"}`,
			claimLimitUnit, claimLimitPool, location),
		Want: http.StatusCreated, Scheme: "token",
		Check: func(body string) error {
			var doc struct {
				ID string `json:"id"`
			}
			if err := json.Unmarshal([]byte(body), &doc); err != nil || doc.ID == "" {
				return fmt.Errorf("decode job: %w (%s)", err, body)
			}
			jobID = doc.ID
			return nil
		},
	}, headers)
	if jobID == "" {
		t.Fatal("no job id")
	}

	fake := env.JoinFakeRunner(ctx, t, ns, claimLimitPoolID(ctx, t, env, ns), "builder-"+key)
	work := fake.Poll(ctx, t, 10*time.Second)
	if work == nil || work.Job != jobID {
		t.Fatalf("poll = %+v, want job %s", work, jobID)
	}
	handoff := fake.Handoff(ctx, t, work.Operation)
	launcher := env.OpenSession(ctx, t, handoff)
	issued := launcher.JobToken(ctx, t, launcher.Assignment.Steps[0].Name)
	// Only a job that passed the apply decision writes state. Each job passed it
	// here, so the access limit is the only rule that tells the refs apart.
	env.PassApplyOfJob(ctx, t, jobID)
	return issued.Token
}

func claimLimitPoolID(ctx context.Context, t *testing.T, env *e2e.Env, ns string) string {
	t.Helper()

	status, body, err := env.ServerAPIStatus(ctx, http.MethodGet, "/api/dustpan/v1/namespaces/"+ns+"/runner-pools", "")
	if err != nil || status != http.StatusOK {
		t.Fatalf("list pools: %d %v %s", status, err, body)
	}
	var list claimPoolList
	if err := json.Unmarshal([]byte(body), &list); err != nil {
		t.Fatalf("decode pools: %v", err)
	}
	for _, p := range list.Pools {
		if p.Name == claimLimitPool {
			return p.ID
		}
	}
	t.Fatalf("pool %q not found: %s", claimLimitPool, body)
	return ""
}

// claimLock locks the workspace of w with the lock token of w. Each call expects the one answer 200 and stops the
// test for any other answer, so a refusal at the lock cannot hide a write that never reached the create.
func claimLock(ctx context.Context, t *testing.T, env *e2e.Env, w claimVersionWrite) {
	t.Helper()

	lockPath := "/api/v2/workspaces/" + w.wsID + "/actions/lock"
	lockStatus, lockBody, err := env.TFEStatus(ctx, w.token, http.MethodPost, lockPath, `{"data":{}}`)
	if err != nil {
		t.Fatalf("lock: %v", err)
	}
	if lockStatus != http.StatusOK {
		t.Fatalf("lock status=%d want=%d body=%s", lockStatus, http.StatusOK, lockBody)
	}
}

// claimUnlock releases the lock that claimLock took with the token of w.
func claimUnlock(ctx context.Context, t *testing.T, env *e2e.Env, w claimVersionWrite) {
	t.Helper()

	unlockPath := "/api/v2/workspaces/" + w.wsID + "/actions/unlock"
	status, body, err := env.TFEStatus(ctx, w.token, http.MethodPost, unlockPath, `{"data":{}}`)
	if err != nil || status != http.StatusOK {
		t.Errorf("unlock status=%d err=%v body=%s", status, err, body)
	}
}

// claimCreateStateVersion writes a state version as w describes it. It returns the serial and the lineage of the
// created version. The lock is taken with the token and released when the write ends.
func claimCreateStateVersion(ctx context.Context, t *testing.T, env *e2e.Env, w claimVersionWrite) (int64, string) {
	t.Helper()

	if w.lineage == "" {
		w.lineage = "claim-limit-lineage"
	}
	claimLock(ctx, t, env, w)
	// The lock stays held until the unlock. A later write with another token would get 409 workspace.locked
	// and never reach the access limit, so each write releases its own lock.
	defer claimUnlock(context.WithoutCancel(ctx), t, env, w)

	reqBody := `{"data":{"type":"state-versions","attributes":{"serial":` + strconv.FormatInt(w.serial, 10) +
		`,"lineage":"` + w.lineage + `","md5":"d41d8cd98f00b204e9800998ecf8427e"}}}`
	versionsPath := "/api/v2/workspaces/" + w.wsID + "/state-versions"
	status, resp, err := env.TFEStatus(ctx, w.token, http.MethodPost, versionsPath, reqBody)
	if err != nil {
		t.Fatalf("create state version: %v", err)
	}
	if status != http.StatusCreated {
		t.Fatalf("create state version status=%d want=%d body=%s", status, http.StatusCreated, resp)
	}

	var doc claimStateVersionDoc
	if err := json.Unmarshal([]byte(resp), &doc); err != nil {
		t.Fatalf("decode state version: %v (%s)", err, resp)
	}
	return doc.Data.Attributes.Serial, doc.Data.Attributes.Lineage
}

// claimLockRefused sends the lock of the workspace and expects the refusal 403 gate.limited that names the access
// limit.
func claimLockRefused(ctx context.Context, t *testing.T, env *e2e.Env, r claimLockRefusal) {
	t.Helper()

	path := "/api/v2/workspaces/" + r.wsID + "/actions/lock"
	status, body, err := env.TFEStatus(ctx, r.token, http.MethodPost, path, `{"data":{}}`)
	if err != nil {
		t.Fatalf("lock: %v", err)
	}
	if status != http.StatusForbidden {
		t.Fatalf("lock status=%d want=%d body=%s", status, http.StatusForbidden, body)
	}
	if !strings.Contains(body, "gate.limited") {
		t.Fatalf("refusal missing gate.limited: %s", body)
	}
	if !strings.Contains(body, r.limitID) {
		t.Fatalf("refusal does not name the limit %q: %s", r.limitID, body)
	}
}
