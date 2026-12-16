//go:build e2e

package e2e_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/e2e"
)

func TestClaimMergeHistory(t *testing.T) {
	t.Parallel()
	stores, err := e2e.Databases()
	if err != nil {
		t.Fatal(err)
	}
	for _, store := range stores {
		t.Run(string(store), func(t *testing.T) {
			t.Parallel()
			checkClaimMergeHistory(t, e2e.NewEnvWithRealTimeSignIn(t.Context(), t, e2e.NoCLI(), store))
		})
	}
}

type mergeUpload struct {
	id      string
	path    string
	content string
}

func (u mergeUpload) put(t *testing.T, env *e2e.Env) {
	t.Helper()
	status, _, err := env.TFEStatus(t.Context(), "", http.MethodPut, u.path, u.content)
	if err != nil || status != http.StatusOK {
		t.Fatalf("upload %s returned %d", u.id, status)
	}
}

type mergeState struct {
	serial    int
	resources string
}

func declareMerge(t *testing.T, env *e2e.Env, ws, credential string, state mergeState) mergeUpload {
	t.Helper()
	serial, resources := state.serial, state.resources
	content := fmt.Sprintf(
		`{"version":4,"serial":%d,"lineage":"merge-test","outputs":{},"resources":[%s]}`,
		serial,
		resources,
	)
	body := fmt.Sprintf(
		`{"data":{"type":"state-versions","attributes":{"serial":%d,"lineage":"merge-test","md5":%q}}}`,
		serial,
		md5Hex(content),
	)
	status, answer, err := env.TFEStatus(
		t.Context(),
		credential,
		http.MethodPost,
		"/api/v2/workspaces/"+ws+"/state-versions",
		body,
	)
	if err != nil || status != http.StatusCreated {
		t.Fatalf("create serial %d returned %d", serial, status)
	}
	type attributes struct {
		Upload string `json:"hosted-state-upload-url"`
	}
	type version struct {
		ID         string     `json:"id"`
		Attributes attributes `json:"attributes"`
	}
	var doc struct {
		Data version `json:"data"`
	}
	if err = json.Unmarshal([]byte(answer), &doc); err != nil {
		t.Fatal("decode version")
	}
	raw := doc.Data.Attributes.Upload
	u, err := url.Parse(raw)
	if err != nil || !strings.HasPrefix(u.Path, "/api/v2/state-uploads/") {
		t.Fatal("missing upload URL")
	}
	return mergeUpload{id: doc.Data.ID, path: u.Path, content: content}
}

func checkClaimMergeHistory(t *testing.T, env *e2e.Env) {
	t.Helper()
	ctx := t.Context()
	a, credA := jobTokenOfAJob(t, env)
	ws := env.WorkspaceIDByName(ctx, t, jobsUnit)
	lock := func(action, credential string) {
		status, _, err := env.TFEStatus(
			ctx, credential,
			http.MethodPost,
			"/api/v2/workspaces/"+ws+"/actions/"+action,
			`{"data":{}}`,
		)
		if err != nil || status != http.StatusOK {
			t.Fatalf("%s = %d, %v", action, status, err)
		}
	}
	lock("lock", env.TokenA())
	base := declareMerge(t, env, ws, env.TokenA(), mergeState{serial: 1, resources: ""})
	base.put(t, env)
	lock("unlock", env.TokenA())
	b, credB := secondJobToken(ctx, t, env)
	register := func(job, token, name string) {
		env.APIStepWithHeadersAs(
			ctx,
			t,
			token,
			e2e.APIStepSpec{
				UserAgent: claimsAgent,
				Name:      "register " + name,
				Method:    http.MethodPost,
				Path:      "/runner/v1/workspaces/" + ws + "/claims",
				Body:      fmt.Sprintf(`{"base":%q,"jobID":%q,"addresses":["aws_instance.%s"]}`, base.id, job, name),
				Want:      http.StatusCreated,
				Scheme:    "",
				Check:     nil,
			},
			map[string]string{"Dustpan-Release": claimsRelease, "Content-Type": "application/json"},
		)
	}
	register(a.job, credA.Token, "a")
	register(b.job, credB.Token, "b")
	lock("lock", credA.Token)
	resource := func(name string) string {
		return fmt.Sprintf(
			`{"mode":"managed","type":"aws_instance","name":%q,"provider":"aws","instances":[{"attributes":{"id":%q}}]}`,
			name,
			name,
		)
	}
	first := declareMerge(t, env, ws, credA.Token, mergeState{serial: 2, resources: resource("a")})
	first.put(t, env)
	lock("unlock", credA.Token)
	lock("lock", credB.Token)
	second := declareMerge(t, env, ws, credB.Token, mergeState{serial: 3, resources: resource("b")})
	second.put(t, env)
	lock("unlock", credB.Token)
	state := downloadStateVersion(ctx, t, env, second.id)
	if !strings.Contains(state, `"name":"a"`) || !strings.Contains(state, `"name":"b"`) {
		t.Fatal("merged state lost an instance")
	}
	readMergeHistory(t, env, ws, base.id, first.id)
}

func readMergeHistory(t *testing.T, env *e2e.Env, ws, base, first string) {
	t.Helper()
	path := mergeGuidePath(t, "/api/dustpan/v1/namespaces/", "ws-example", ws)
	status, body, err := env.TFEStatusA(t.Context(), http.MethodGet, path, "")
	if err != nil || status != http.StatusOK {
		t.Fatalf("history = %d, %v", status, err)
	}
	type version struct {
		Claim  string `json:"claim"`
		Parent string `json:"parent"`
		Base   string `json:"base"`
	}
	type unit struct {
		Versions []version `json:"versions"`
	}
	var doc struct {
		Units []unit `json:"units"`
	}
	if err = json.Unmarshal([]byte(body), &doc); err != nil || len(doc.Units) != 1 || len(doc.Units[0].Versions) != 3 {
		t.Fatalf("history = %s", body)
	}
	versions := doc.Units[0].Versions
	if versions[0].Parent != first || versions[1].Parent != base || versions[0].Claim == versions[1].Claim {
		t.Fatal("incorrect parent or claim")
	}
	for _, v := range versions[:2] {
		checkMergeAudit(t, env, v.Claim, v.Base, base)
	}
}

func checkMergeAudit(t *testing.T, env *e2e.Env, claim, gotBase, base string) {
	t.Helper()
	if claim == "" || gotBase != base {
		t.Fatal("missing claim or incorrect base")
	}
	code, data, readErr := env.TFEStatusA(
		t.Context(),
		http.MethodGet,
		mergeGuidePath(t, "/api/audit/entries", "clm-example", url.QueryEscape(claim)),
		"",
	)
	if readErr != nil || code != http.StatusOK || !strings.Contains(data, claim) ||
		!strings.Contains(data, base) {
		t.Fatalf("merge audit = %d, %v", code, readErr)
	}
}
