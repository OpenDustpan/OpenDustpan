//go:build e2e

package e2e_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/e2e"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

type unstoredJobDoc struct {
	State         string             `json:"state"`
	UnstoredState []unstoredStateDoc `json:"unstoredState"`
}

type unstoredStateDoc struct {
	Attempt            string             `json:"attempt"`
	Invocation         string             `json:"invocation"`
	Step               string             `json:"step"`
	Result             string             `json:"result"`
	Scope              string             `json:"scope"`
	LastDurableVersion string             `json:"lastDurableVersion"`
	SHA256             string             `json:"sha256"`
	Size               *int64             `json:"size"`
	Stored             *unstoredStoredDoc `json:"stored"`
}

type unstoredStoredDoc struct {
	Version string `json:"version"`
	By      string `json:"by"`
	At      string `json:"at"`
}

// TestUnstoredStateRecovery drives the server path of a recovery file with a
// fake runner and a fake launcher over HTTP on each store: an apply step
// begins, the launcher uploads errored.tfstate and finishes with the kept
// file, the hold stays, the workspace reports state-not-stored, another lock
// is refused, a person downloads the file, releases the hold, and a later
// lock succeeds.
func TestUnstoredStateRecovery(t *testing.T) {
	t.Parallel()

	stores, err := e2e.Databases()
	if err != nil {
		t.Fatal(err)
	}

	for _, store := range stores {
		t.Run(string(store), func(t *testing.T) {
			t.Parallel()
			unstoredStateRecovery(t, e2e.NewEnvWithRealTimeSignIn(t.Context(), t, e2e.NoCLI(), store))
		})
	}
}

//nolint:cyclop,gocognit // The scenario checks each step of the operator path in order.
func unstoredStateRecovery(t *testing.T, env *e2e.Env) {
	t.Helper()

	ctx := t.Context()
	run, issued := jobTokenOfAJob(t, env)
	ws := env.WorkspaceIDByName(ctx, t, jobsUnit)

	mergeLock(t, env, ws, "lock", env.TokenA())
	base := declareMerge(t, env, ws, env.TokenA(), mergeState{serial: 1, resources: ""})
	base.put(t, env)
	mergeLock(t, env, ws, "unlock", env.TokenA())

	env.PassApplyOfJob(ctx, t, run.job)
	mergeRun{env: env, ws: ws, base: base.id}.register(t, run.job, issued.Token, "aws_instance.a")
	mergeLock(t, env, ws, "lock", issued.Token)

	step := run.launcher.Assignment.Steps[0].Name
	wantNoContent(t, "begin the changing step", func() (int, []byte) {
		return run.launcher.Post(ctx, t, pathOf(protocol.PathSessionStepBegin, step, 0), nil)
	})

	body := []byte(`{"version":4,"serial":2,"lineage":"merge-test","outputs":{},` +
		`"resources":[{"mode":"managed","type":"aws_instance","name":"a","provider":"aws",` +
		`"instances":[{"attributes":{"id":"a"}}]}]}`)
	sum := sha256.Sum256(body)
	sha := hex.EncodeToString(sum[:])
	size := int64(len(body))
	wantNoContent(t, "upload the recovery file", func() (int, []byte) {
		return run.launcher.PutLog(ctx, t, pathOf(protocol.PathSessionUnstoredState, step, 0), body)
	})
	wantNoContent(t, "finish with the kept recovery file", func() (int, []byte) {
		return run.launcher.Post(ctx, t, protocol.PathSessionFinish, protocol.Finish{
			Succeeded: false, Message: "final state was not stored", ResourcesLeft: nil, LeaseLost: false,
			UnstoredState: &protocol.UnstoredState{
				Step: step, Result: job.UnstoredKept, Size: &size, SHA256: sha, Reason: "",
			},
		})
	})

	var jobDoc unstoredJobDoc
	status, answer, err := env.APIStatus(ctx, http.MethodGet, jobPath(e2e.Namespace, run.job), "")
	if err != nil || status != http.StatusOK || json.Unmarshal([]byte(answer), &jobDoc) != nil {
		t.Fatalf("read the job = %d, %v: %s", status, err, answer)
	}
	if jobDoc.State != "failed" || len(jobDoc.UnstoredState) != 1 {
		t.Fatalf("job = %s with %d recovery files, want failed with one", jobDoc.State, len(jobDoc.UnstoredState))
	}
	item := jobDoc.UnstoredState[0]
	if item.Step != step || item.Result != job.UnstoredKept || item.SHA256 != sha || item.Size == nil ||
		*item.Size != size || item.Scope != "whole-workspace" || item.LastDurableVersion != base.id ||
		item.Attempt == "" || item.Invocation == "" {
		t.Fatalf("unstoredState = %+v", item)
	}

	status, answer, err = env.APIStatus(ctx, http.MethodGet,
		"/api/dustpan/v1/namespaces/"+e2e.Namespace+"/units/"+ws, "")
	if err != nil || status != http.StatusOK || !strings.Contains(answer, `"state":"state-not-stored"`) {
		t.Fatalf("unit = %d, %v: %s, want state-not-stored", status, err, answer)
	}

	// A second lock, as a second apply would take, is refused while the hold stands.
	status, answer, err = env.TFEStatus(ctx, env.TokenA(), http.MethodPost, "/api/v2/workspaces/"+ws+"/actions/lock",
		`{"data":{}}`)
	if err != nil || status != http.StatusConflict || !strings.Contains(strings.ToLower(answer), "change hold") {
		t.Fatalf("second lock = %d, %v: %s, want 409 for the change hold", status, err, answer)
	}

	basePath := "/api/dustpan/v1/namespaces/" + e2e.Namespace + "/jobs/" + run.job + "/attempts/" + item.Attempt +
		"/invocations/" + item.Invocation + "/unstored-state"
	status, downloaded, err := env.APIStatus(ctx, http.MethodGet, basePath, "")
	if err != nil || status != http.StatusOK || downloaded != string(body) {
		t.Fatalf("download = %d, %v, %d bytes; want the exact recovery file", status, err, len(downloaded))
	}

	status, answer, err = env.APIStatus(ctx, http.MethodPost, basePath+"/store",
		fmt.Sprintf(`{"sha256":%q,"version":%q}`, sha, base.id))
	if err != nil || status != http.StatusOK || json.Unmarshal([]byte(answer), &jobDoc) != nil ||
		len(jobDoc.UnstoredState) != 1 || jobDoc.UnstoredState[0].Stored == nil ||
		jobDoc.UnstoredState[0].Stored.Version == "" {
		t.Fatalf("store recovery file = %d, %v: %s, want a stored version", status, err, answer)
	}

	releaseBody := fmt.Sprintf(`{"jobs":[%q],"reason":"I checked the real resources before release"}`,
		run.job)
	status, answer, err = env.APIStatus(ctx, http.MethodPost,
		"/api/dustpan/v1/namespaces/"+e2e.Namespace+"/units/"+ws+"/change-hold/release", releaseBody)
	if err != nil || status != http.StatusNoContent {
		t.Fatalf("release = %d, %v: %s, want 204", status, err, answer)
	}

	status, answer, err = env.TFEStatus(ctx, env.TokenA(), http.MethodPost, "/api/v2/workspaces/"+ws+"/actions/lock",
		`{"data":{}}`)
	if err != nil || status != http.StatusOK {
		t.Fatalf("lock after release = %d, %v: %s, want 200", status, err, answer)
	}
	mergeLock(t, env, ws, "unlock", env.TokenA())
}
