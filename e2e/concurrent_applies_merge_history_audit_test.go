//go:build e2e

//nolint:exhaustruct_v5 // Optional fields keep their zero values.
package e2e_test

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/e2e"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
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
		t.Fatalf("state upload returned %d", status)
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
	return declareMergeContent(t, env, ws, credential, content)
}

func declareMergeContent(t *testing.T, env *e2e.Env, ws, credential, content string) mergeUpload {
	t.Helper()
	var state struct {
		Serial  int    `json:"serial"`
		Lineage string `json:"lineage"`
	}
	if err := json.Unmarshal([]byte(content), &state); err != nil {
		t.Fatal("decode state metadata")
	}
	body := fmt.Sprintf(
		`{"data":{"type":"state-versions","attributes":{"serial":%d,"lineage":%q,"md5":%q}}}`,
		state.Serial, state.Lineage,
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
		t.Fatalf("create serial %d returned %d", state.Serial, status)
	}
	var doc struct {
		Data crashUploadCreate `json:"data"`
	}
	if err = json.Unmarshal([]byte(answer), &doc); err != nil {
		t.Fatal("decode version")
	}
	raw := doc.Data.Attributes.UploadURL
	path, ok := mergeUploadPath(raw, doc.Data.ID)
	if !ok {
		t.Fatal("invalid state upload URL")
	}
	return mergeUpload{id: doc.Data.ID, path: path, content: content}
}

type mergeRun struct {
	env  *e2e.Env
	ws   string
	base string
}

func checkClaimMergeHistory(t *testing.T, env *e2e.Env) {
	t.Helper()
	ctx := t.Context()
	a, credA := jobTokenOfAJob(t, env)
	// The plan goes in before the base: a plan that is older than the current
	// state version is stale, and its upload is refused.
	storeClaimPlan(ctx, t, a, claimPlanManaged)
	ws := env.WorkspaceIDByName(ctx, t, jobsUnit)
	mergeLock(t, env, ws, "lock", env.TokenA())
	base := declareMerge(t, env, ws, env.TokenA(), mergeState{serial: 1, resources: ""})
	base.put(t, env)
	mergeLock(t, env, ws, "unlock", env.TokenA())
	b, credB := secondJobToken(ctx, t, env)
	storeClaimPlan(ctx, t, b, claimPlanManaged)
	run := mergeRun{env: env, ws: ws, base: base.id}
	// Only a job that applies registers a claim.
	env.AddApplyPhaseToJob(ctx, t, a.job)
	env.AddApplyPhaseToJob(ctx, t, b.job)
	claimA := run.register(t, a.job, credA.Token, "aws_instance.a")
	claimB := run.register(t, b.job, credB.Token, "aws_instance.b")
	// Only a job that passed the apply decision writes state.
	env.PassApplyOfJob(ctx, t, a.job)
	env.PassApplyOfJob(ctx, t, b.job)
	mergeLock(t, env, ws, "lock", credA.Token)
	resource := func(name string) string {
		return fmt.Sprintf(
			`{"mode":"managed","type":"aws_instance","name":%q,"provider":"aws","instances":[{"attributes":{"id":%q}}]}`,
			name,
			name,
		)
	}
	first := declareMerge(t, env, ws, credA.Token, mergeState{serial: 2, resources: resource("a")})
	first.put(t, env)
	mergeLock(t, env, ws, "unlock", credA.Token)
	checkClaimView(t, env, ws, credB.Token, base.id)
	checkClaimView(t, env, ws, env.TokenA(), first.id)
	mergeLock(t, env, ws, "lock", credB.Token)
	second := declareMerge(t, env, ws, credB.Token, mergeState{serial: 3, resources: resource("b")})
	second.put(t, env)
	mergeLock(t, env, ws, "unlock", credB.Token)
	state := downloadStateVersion(ctx, t, env, second.id)
	if !strings.Contains(state, `"name":"a"`) || !strings.Contains(state, `"name":"b"`) {
		t.Fatal("merged state lost an instance")
	}
	run.readHistory(t, [2]string{second.id, first.id}, [2]string{b.job, a.job}, [2]string{claimB, claimA})
	// Job A ends, so its claim ends and frees aws_instance.a for the claims of
	// the stale-base step.
	env.ReturnToPlanOfJob(ctx, t, a.job)
	a.writesTheStep(ctx, t, a.launcher.Assignment.Steps[0].Name, []byte("merged\n"))
	a.endsTheOtherSteps(ctx, t)
	wantNoContent(t, "finish the phase of job A", func() (int, []byte) {
		return a.launcher.Post(
			ctx,
			t,
			protocol.PathSessionFinish,
			protocol.Finish{
				Succeeded:     true,
				Message:       "the merge of job A committed",
				ResourcesLeft: nil,
				LeaseLost:     false,
			},
		)
	})
	run.checkStaleBase(t, second.id, "aws_instance.a")
}

// checkStaleBase registers claims with the access token of the harness, the
// local wrapper path, after the two merges. The merge of job A touched
// address after the first base, so a claim on that base and address is
// refused with 422 claim-stale-base. A claim on the current version and the
// same address is accepted: the touch is in its base.
func (m mergeRun) checkStaleBase(t *testing.T, current, address string) {
	t.Helper()
	headers := map[string]string{"Dustpan-Release": claimsRelease, "Content-Type": "application/json"}
	register := func(name, base string, want int, check func(string) error) {
		m.env.APIStepWithHeaders(t.Context(), t, e2e.APIStepSpec{
			UserAgent: claimsAgent,
			Name:      name,
			Method:    http.MethodPost,
			Path:      "/runner/v1/workspaces/" + m.ws + "/claims",
			Body:      fmt.Sprintf(`{"base":%q,"addresses":[%q]}`, base, address),
			Want:      want,
			Scheme:    "token",
			Check:     check,
		}, headers)
	}
	register("refuse a claim on a stale base", m.base, http.StatusUnprocessableEntity, func(body string) error {
		if !strings.Contains(body, protocol.ErrorClaimStaleBase) {
			return fmt.Errorf(
				"%w: the refusal names no %s code: %s",
				errDisjointClaims,
				protocol.ErrorClaimStaleBase,
				body,
			)
		}
		return nil
	})
	register("accept a claim on the current version", current, http.StatusCreated, nil)
}

func (m mergeRun) readHistory(t *testing.T, versionsByJob, jobs, claims [2]string) {
	t.Helper()
	env, ws := m.env, m.ws
	ids := [3]string{versionsByJob[0], versionsByJob[1], m.base}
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
		t.Fatal("expected three versions in the workspace history")
	}
	versions := doc.Units[0].Versions
	if versions[2].ID != ids[2] || versions[2].Claim != "" || versions[0].Claim == versions[1].Claim {
		t.Fatal("incorrect base or duplicate claim")
	}
	for i, v := range versions[:2] {
		want := mergedVersion{ID: ids[i], Parent: ids[i+1], Job: jobs[i], Base: ids[2], Claim: claims[i]}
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

func mergeLock(t *testing.T, env *e2e.Env, ws, action, credential string) {
	t.Helper()
	status, _, err := env.TFEStatus(
		t.Context(), credential,
		http.MethodPost,
		"/api/v2/workspaces/"+ws+"/actions/"+action,
		`{"data":{}}`,
	)
	if err != nil || status != http.StatusOK {
		t.Fatalf("%s = %d, %v", action, status, err)
	}
}

func (m mergeRun) register(t *testing.T, job, token string, addresses ...string) string {
	t.Helper()
	env, ws, base := m.env, m.ws, m.base
	list, err := json.Marshal(addresses)
	if err != nil {
		t.Fatalf("encode the addresses: %v", err)
	}
	var claim disjointClaimDoc
	env.APIStepWithHeadersAs(
		t.Context(),
		t,
		token,
		e2e.APIStepSpec{
			UserAgent: claimsAgent,
			Name:      "register " + strings.Join(addresses, ", "),
			Method:    http.MethodPost,
			Path:      "/runner/v1/workspaces/" + ws + "/claims",
			Body:      fmt.Sprintf(`{"base":%q,"jobID":%q,"addresses":%s}`, base, job, list),
			Want:      http.StatusCreated,
			Scheme:    "",
			Check:     func(body string) error { return json.Unmarshal([]byte(body), &claim) },
		},
		map[string]string{"Dustpan-Release": claimsRelease, "Content-Type": "application/json"},
	)
	if claim.ID == "" || claim.State != "accepted" || claim.Base != base ||
		!slices.Equal(claim.Addresses, addresses) {
		t.Fatal("incorrect apply claim")
	}
	return claim.ID
}

// TestClaimMergeHistoryOpenTofu runs two local applies from the state that
// each job reads through the TFE-compatible API. Each job takes the workspace
// lock only to publish its result.
func TestClaimMergeHistoryOpenTofu(t *testing.T) {
	t.Parallel()
	cli := installOneVersion(t, e2e.OpenTofu())
	for _, store := range databasesUnderTest(t) {
		t.Run(string(store), func(t *testing.T) {
			t.Parallel()
			env := e2e.NewEnvWithRealTimeSignIn(t.Context(), t, e2e.NoCLI(), store)
			checkOverlappingApplies(t, env, cli)
		})
	}
}

const mergeBaseConfig = `resource "terraform_data" "base" { input = "base" }
`

func checkOverlappingApplies(t *testing.T, env *e2e.Env, cli e2e.Install) {
	t.Helper()
	ctx := t.Context()
	a, credA := jobTokenOfAJob(t, env)
	// The plan goes in before the base: a plan that is older than the current
	// state version is stale, and its upload is refused.
	storeClaimPlan(ctx, t, a, claimPlanManaged)
	ws := env.WorkspaceIDByName(ctx, t, jobsUnit)
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "main.tf"), mergeBaseConfig)
	if !applyMergeConfig(ctx, env, cli, dir) {
		t.Fatal("OpenTofu base apply failed")
	}
	seed := mergeStateFile(t, dir)
	baseIDs := checkMergeResources(t, seed, "base")
	base := publishMerge(t, env, ws, env.TokenA(), seed)
	b, credB := secondJobToken(ctx, t, env)
	storeClaimPlan(ctx, t, b, claimPlanManaged)
	run := mergeRun{env: env, ws: ws, base: base.id}
	baseSerial := run.currentSerial(t, base.id)
	// Only a job that applies registers a claim.
	env.AddApplyPhaseToJob(ctx, t, a.job)
	env.AddApplyPhaseToJob(ctx, t, b.job)
	claimA := run.register(t, a.job, credA.Token, "terraform_data.a")
	claimB := run.register(t, b.job, credB.Token, "terraform_data.b")
	// Only a job that passed the apply decision writes state.
	env.PassApplyOfJob(ctx, t, a.job)
	env.PassApplyOfJob(ctx, t, b.job)
	dirs := run.overlapMergeApplies(t, cli, [2]string{credA.Token, credB.Token})
	left, right := mergeStateFile(t, dirs[0]), mergeStateFile(t, dirs[1])
	leftIDs := checkMergeResources(t, left, "a", "base")
	rightIDs := checkMergeResources(t, right, "b", "base")
	first := publishMerge(t, env, ws, credA.Token, left)
	checkClaimView(t, env, ws, credB.Token, base.id)
	checkClaimView(t, env, ws, env.TokenA(), first.id)
	serial := run.currentSerial(t, first.id)
	if serial != baseSerial+1 {
		t.Fatal("first merge did not advance the base serial by one")
	}
	// Both applies start from the base, so OpenTofu writes a serial that the
	// first merge already reached. The upload keeps that serial unchanged.
	if got := localSerial(t, right); got <= baseSerial || got > serial {
		t.Fatalf("serial of the second apply = %d, want one after %d and not after %d", got, baseSerial, serial)
	}
	second := publishMerge(t, env, ws, credB.Token, right)
	checkClaimView(t, env, ws, env.TokenA(), second.id)
	if run.currentSerial(t, second.id) != serial+1 {
		t.Fatal("second merge did not advance the first serial by one")
	}
	if !maps.Equal(run.storedMerge(t, first.id, serial, "a", "base"), leftIDs) {
		t.Fatal("first version changed after the second merge")
	}
	final := run.storedMerge(t, second.id, serial+1, "a", "b", "base")
	if final["a"] != leftIDs["a"] || final["b"] != rightIDs["b"] || final["base"] != baseIDs["base"] ||
		leftIDs["base"] != baseIDs["base"] ||
		rightIDs["base"] != baseIDs["base"] {
		t.Fatal("merge changed an instance ID")
	}
	run.readHistory(t, [2]string{second.id, first.id}, [2]string{b.job, a.job}, [2]string{claimB, claimA})
}

func applyMergeConfig(ctx context.Context, env *e2e.Env, cli e2e.Install, dir string) bool {
	result, err := env.RunAs(ctx, cli, dir, nil, "apply", "-auto-approve", "-input=false", "-no-color")
	return err == nil && result.ExitCode == 0
}

func mergeStateFile(t *testing.T, dir string) string {
	t.Helper()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if closeErr := root.Close(); closeErr != nil {
			t.Error(closeErr)
		}
	}()
	data, err := root.ReadFile("terraform.tfstate")
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func localSerial(t *testing.T, body string) int64 {
	t.Helper()
	var doc struct {
		Serial int64 `json:"serial"`
	}
	if err := json.Unmarshal([]byte(body), &doc); err != nil {
		t.Fatal(err)
	}
	return doc.Serial
}

func publishMerge(t *testing.T, env *e2e.Env, ws, token, body string) mergeUpload {
	t.Helper()
	mergeLock(t, env, ws, "lock", token)
	defer mergeLock(t, env, ws, "unlock", token)
	defer env.Recorder.BeforeRequest(nil)
	create := observeMergeRequest(
		env.Recorder,
		http.MethodPost,
		"/api/v2/workspaces/"+ws+"/state-versions",
		[]string{"Bearer " + token},
	)
	upload := declareMergeContent(t, env, ws, token, body)
	put := observeMergeRequest(env.Recorder, http.MethodPut, upload.path, nil)
	upload.put(t, env)
	if !create() || !put() {
		t.Fatal("expected one authenticated state create and one capability-only upload")
	}
	return upload
}

// Both create provisioners must enter the fixture before either can finish.
// The timeout only bounds a failed run. The event order proves overlap.
func (m mergeRun) overlapMergeApplies(t *testing.T, cli e2e.Install, tokens [2]string) [2]string {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	events := make(chan string, 4)
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case events <- r.URL.Path:
		case <-ctx.Done():
			http.Error(w, "apply canceled", http.StatusRequestTimeout)
			return
		}
		select {
		case <-release:
		case <-ctx.Done():
			http.Error(w, "apply canceled", http.StatusRequestTimeout)
		}
	}))
	defer server.Close()
	var workers sync.WaitGroup
	defer workers.Wait()
	defer cancel()
	dirs := m.mergeProjects(t, server.URL, tokens)
	for _, dir := range dirs {
		workers.Go(func() {
			if !applyMergeConfig(ctx, m.env, cli, dir) {
				cancel()
			}
		})
	}
	checkMergeEvents(ctx, t, events, release)
	workers.Wait()
	if ctx.Err() != nil {
		t.Fatal("OpenTofu apply failed")
	}
	return dirs
}

func checkMergeEvents(ctx context.Context, t *testing.T, events <-chan string, release chan struct{}) {
	t.Helper()
	for _, phase := range []string{"start", "end"} {
		got := make([]string, 0, 2)
		for range 2 {
			select {
			case event := <-events:
				got = append(got, event)
			case <-ctx.Done():
				t.Fatalf("OpenTofu did not reach %s", phase)
			}
		}
		slices.Sort(got)
		if !slices.Equal(got, []string{"/" + phase + "/a", "/" + phase + "/b"}) {
			t.Fatalf("unexpected %s events", phase)
		}
		t.Logf("OpenTofu create events %s", got)
		if phase == "start" {
			close(release)
		}
	}
}

func (m mergeRun) mergeProjects(t *testing.T, endpoint string, tokens [2]string) [2]string {
	t.Helper()
	env, ws, base := m.env, m.ws, m.base
	var dirs [2]string
	names := [2]string{"a", "b"}
	for i, name := range names {
		checkClaimView(t, env, ws, tokens[i], base)
		status, body, err := env.TFEStatus(
			t.Context(),
			tokens[i],
			http.MethodGet,
			"/api/v2/state-versions/"+base+"/download",
			"",
		)
		if err != nil || status != http.StatusOK {
			t.Fatalf("download claim base returned %d", status)
		}
		checkMergeResources(t, body, "base")
		dirs[i] = t.TempDir()
		writeFile(t, filepath.Join(dirs[i], "terraform.tfstate"), body)
		config := fmt.Sprintf(mergeBaseConfig+`
resource "terraform_data" "%[1]s" {
  input = "%[1]s"
  provisioner "local-exec" {
    command = "curl -qfsS --noproxy '*' %[2]s/start/%[1]s && curl -qfsS --noproxy '*' %[2]s/end/%[1]s"
  }
}
`, name, endpoint)
		writeFile(t, filepath.Join(dirs[i], "main.tf"), config)
	}
	return dirs
}

func checkMergeResources(t *testing.T, body string, want ...string) map[string]string {
	t.Helper()
	type input struct {
		Value string `json:"value"`
	}
	type attributes struct {
		ID    string `json:"id"`
		Input input  `json:"input"`
	}
	type instance struct {
		Attributes attributes `json:"attributes"`
	}
	type stateResource struct {
		Type      string     `json:"type"`
		Name      string     `json:"name"`
		Instances []instance `json:"instances"`
	}
	var state struct {
		Resources []stateResource `json:"resources"`
	}
	if err := json.Unmarshal([]byte(body), &state); err != nil {
		t.Fatal("decode OpenTofu resources")
	}
	ids := map[string]string{}
	got := make([]string, 0, len(state.Resources))
	for _, resource := range state.Resources {
		if resource.Type != "terraform_data" || len(resource.Instances) != 1 {
			t.Fatal("unexpected OpenTofu resource")
		}
		attrs := resource.Instances[0].Attributes
		if attrs.ID == "" || attrs.Input.Value != resource.Name {
			t.Fatal("incorrect OpenTofu instance")
		}
		ids[resource.Name] = attrs.ID
		got = append(got, resource.Name)
	}
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Fatal("OpenTofu resource names differ from the expected set")
	}
	return ids
}
