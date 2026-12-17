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
	var doc struct {
		Data crashUploadCreate `json:"data"`
	}
	if err = json.Unmarshal([]byte(answer), &doc); err != nil {
		t.Fatal("decode version")
	}
	raw := doc.Data.Attributes.UploadURL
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
	checkClaimView(t, env, ws, credB.Token, base.id)
	checkClaimView(t, env, ws, env.TokenA(), first.id)
	lock("lock", credB.Token)
	second := declareMerge(t, env, ws, credB.Token, mergeState{serial: 3, resources: resource("b")})
	second.put(t, env)
	lock("unlock", credB.Token)
	state := downloadStateVersion(ctx, t, env, second.id)
	if !strings.Contains(state, `"name":"a"`) || !strings.Contains(state, `"name":"b"`) {
		t.Fatal("merged state lost an instance")
	}
	readMergeHistory(t, env, ws, [3]string{second.id, first.id, base.id}, [2]string{b.job, a.job})
}

func readMergeHistory(t *testing.T, env *e2e.Env, ws string, ids [3]string, jobs [2]string) {
	t.Helper()
	path := mergeGuidePath(t, "/api/dustpan/v1/namespaces/", "ws-example", ws)
	status, body, err := env.TFEStatusA(t.Context(), http.MethodGet, path, "")
	if err != nil || status != http.StatusOK {
		t.Fatalf("history = %d, %v", status, err)
	}

	type unit struct {
		Versions []mergedVersion `json:"versions"`
	}
	var doc struct {
		Units []unit `json:"units"`
	}
	if err = json.Unmarshal([]byte(body), &doc); err != nil || len(doc.Units) != 1 || len(doc.Units[0].Versions) != 3 {
		t.Fatalf("history = %s", body)
	}
	versions := doc.Units[0].Versions
	if versions[2].ID != ids[2] || versions[2].Claim != "" || versions[0].Claim == versions[1].Claim {
		t.Fatal("incorrect base or duplicate claim")
	}
	for i, v := range versions[:2] {
		want := mergedVersion{ID: ids[i], Parent: ids[i+1], Job: jobs[i], Base: ids[2], Claim: v.Claim}
		if v.Claim == "" || v != want {
			t.Fatalf("incorrect merge metadata at version %d", i)
		}
		checkMergeAudit(t, env, v)
	}
}

type mergedVersion struct {
	ID     string `json:"id"`
	Job    string `json:"job"`
	Claim  string `json:"claim"`
	Parent string `json:"parent"`
	Base   string `json:"base"`
}

func checkMergeAudit(t *testing.T, env *e2e.Env, v mergedVersion) {
	t.Helper()
	path := mergeGuidePath(t, "/api/audit/entries", "clm-example", url.QueryEscape(v.Claim))
	code, data, err := env.TFEStatusA(t.Context(), http.MethodGet, path, "")
	if err != nil || code != http.StatusOK {
		t.Fatalf("merge audit = %d, %v", code, err)
	}
	type change struct {
		Key string `json:"key"`
		New string `json:"new"`
	}
	type mergeEntry struct {
		Action  string   `json:"action"`
		Reason  string   `json:"reason"`
		Version string   `json:"version"`
		JobID   string   `json:"jobID"`
		Changes []change `json:"changes"`
	}
	var doc struct {
		Entries []mergeEntry `json:"entries"`
	}
	if err = json.Unmarshal([]byte(data), &doc); err != nil {
		t.Fatal(err)
	}
	found := 0
	for _, entry := range doc.Entries {
		if entry.Action != "unit:write" || entry.Reason != "merged" {
			continue
		}
		found++
		changes := map[string]string{}
		for _, c := range entry.Changes {
			changes[c.Key] = c.New
		}
		got := mergedVersion{
			ID:     entry.Version,
			Job:    entry.JobID,
			Base:   changes["baseVersionID"],
			Parent: changes["parentVersionID"],
			Claim:  changes["claimID"],
		}
		if got != v {
			t.Fatal("merge audit disagrees with version history")
		}
	}
	if found != 1 {
		t.Fatalf("merged entries for claim = %d, want one", found)
	}
}

// Both discovery and the state read must agree while another job has
// committed since the reader registered its claim.
func checkClaimView(t *testing.T, env *e2e.Env, ws, token, want string) {
	t.Helper()
	for _, tc := range []struct {
		path         string
		relationship bool
	}{
		{"/api/v2/workspaces/" + ws + "/current-state-version", false},
		{"/api/v2/workspaces/" + ws, true},
		{"/api/v2/organizations/" + e2e.Namespace + "/workspaces/" + jobsUnit, true},
	} {
		status, raw, err := env.TFEStatus(t.Context(), token, http.MethodGet, tc.path, "")
		if err != nil || status != http.StatusOK {
			t.Fatalf("GET %s returned %d, want 200", tc.path, status)
		}
		type resource struct {
			ID            string                     `json:"id"`
			Relationships map[string]json.RawMessage `json:"relationships"`
		}
		var doc struct {
			Data resource `json:"data"`
		}
		if err = json.Unmarshal([]byte(raw), &doc); err != nil {
			t.Fatal(err)
		}
		got := doc.Data.ID
		if tc.relationship {
			var current struct {
				Data resource `json:"data"`
			}
			if err = json.Unmarshal(doc.Data.Relationships["current-state-version"], &current); err != nil {
				t.Fatal(err)
			}
			got = current.Data.ID
		}
		if got != want {
			t.Errorf("GET %s showed state %s, want %s", tc.path, got, want)
		}
	}
}
