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
	"time"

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

func unstoredStateRecovery(t *testing.T, env *e2e.Env) {
	t.Helper()
	sc := newUnstoredRecovery(t, env)
	run, issued := jobTokenOfAJob(t, env)
	sc.run = run
	sc.start(issued)
	sc.upload()
	sc.checks()
	sc.downloadStore()
	sc.release()
}

type unstoredRecoveryScenario struct {
	t     *testing.T
	env   *e2e.Env
	run   *launched
	ws    string
	base  mergeUpload
	step  string
	token string
	body  []byte
	sha   string
	item  unstoredStateDoc
}

func newUnstoredRecovery(t *testing.T, env *e2e.Env) *unstoredRecoveryScenario {
	t.Helper()
	sc := new(unstoredRecoveryScenario)
	sc.t, sc.env = t, env

	return sc
}

func (s *unstoredRecoveryScenario) start(issued protocol.CredentialsResponse) {
	s.t.Helper()
	s.token = issued.Token
	s.ws = s.env.WorkspaceIDByName(s.t.Context(), s.t, jobsUnit)
	mergeLock(s.t, s.env, s.ws, "lock", s.env.TokenA())
	s.base = declareMerge(s.t, s.env, s.ws, s.env.TokenA(), mergeState{serial: 1, resources: ""})
	s.base.put(s.t, s.env)
	mergeLock(s.t, s.env, s.ws, "unlock", s.env.TokenA())
	s.env.PassApplyOfJob(s.t.Context(), s.t, s.run.job)
	mergeRun{env: s.env, ws: s.ws, base: s.base.id}.register(s.t, s.run.job, issued.Token, "aws_instance.a")
	s.env.MakeApplyClaimWhole(s.t.Context(), s.t, s.run.job)
	mergeLock(s.t, s.env, s.ws, "lock", issued.Token)
	s.step = s.run.launcher.Assignment.Steps[0].Name
}

func (s *unstoredRecoveryScenario) upload() {
	s.t.Helper()
	wantNoContent(s.t, "begin the changing step", func() (int, []byte) {
		return s.run.launcher.Post(s.t.Context(), s.t, pathOf(protocol.PathSessionStepBegin, s.step, 0), nil)
	})
	s.body = []byte(`{"version":4,"serial":2,"lineage":"merge-test","outputs":{},` +
		`"resources":[{"mode":"managed","type":"aws_instance","name":"a","provider":"aws",` +
		`"instances":[{"attributes":{"id":"a"}}]}]}`)
	sum := sha256.Sum256(s.body)
	s.sha = hex.EncodeToString(sum[:])
	size := int64(len(s.body))
	wantNoContent(s.t, "upload the recovery file", func() (int, []byte) {
		return s.run.launcher.PutLog(s.t.Context(), s.t, pathOf(protocol.PathSessionUnstoredState, s.step, 0), s.body)
	})
	now := time.Date(2026, time.November, 1, 12, 0, 0, 0, time.UTC)
	wantNoContent(s.t, "end the changing step", func() (int, []byte) {
		return s.run.launcher.Post(s.t.Context(), s.t, pathOf(protocol.PathSessionStepEnd, s.step, 0), protocol.StepEnd{
			ExitCode: 0, StartedAt: now, FinishedAt: now, LogChunks: 0, LogSHA256: "",
			CleanupMode: protocol.CleanupProcessGroup, SweepFailure: protocol.SweepFailureNone, RunAs: nil,
			HelperDenials: nil, GitRefusals: nil,
		})
	})
	mergeLock(s.t, s.env, s.ws, "unlock", s.token)
	wantNoContent(s.t, "finish with the kept recovery file", func() (int, []byte) {
		return s.run.launcher.Post(s.t.Context(), s.t, protocol.PathSessionFinish, protocol.Finish{
			Succeeded: false, Message: "final state was not stored", ResourcesLeft: nil, LeaseLost: false,
			UnstoredState: &protocol.UnstoredState{
				Step: s.step, Result: job.UnstoredKept, Size: &size, SHA256: s.sha, Reason: "",
			},
		})
	})
	var jobDoc unstoredJobDoc
	status, answer, err := s.env.APIStatus(s.t.Context(), http.MethodGet, jobPath(e2e.Namespace, s.run.job), "")
	if err != nil || status != http.StatusOK || json.Unmarshal([]byte(answer), &jobDoc) != nil {
		s.t.Fatalf("read the job = %d, %v: %s", status, err, answer)
	}
	s.item = s.jobItem(jobDoc, size)
}

func (s *unstoredRecoveryScenario) jobItem(jobDoc unstoredJobDoc, size int64) unstoredStateDoc {
	s.t.Helper()
	if jobDoc.State != "failed" || len(jobDoc.UnstoredState) != 1 {
		s.t.Fatalf("job = %s with %d recovery files, want failed with one", jobDoc.State, len(jobDoc.UnstoredState))
	}
	item := jobDoc.UnstoredState[0]
	if item.Step != s.step || item.Result != job.UnstoredKept || item.SHA256 != s.sha || item.Size == nil ||
		*item.Size != size || item.Scope != "whole-workspace" || item.LastDurableVersion != s.base.id ||
		item.Attempt == "" || item.Invocation == "" {
		s.t.Fatalf("unstoredState = %+v", item)
	}

	return item
}

func (s *unstoredRecoveryScenario) checks() {
	s.t.Helper()
	status, answer, err := s.env.APIStatus(s.t.Context(), http.MethodGet,
		"/api/dustpan/v1/namespaces/-/units/"+s.ws, "")
	if err != nil || status != http.StatusOK || !strings.Contains(answer, `"state":"state-not-stored"`) {
		s.t.Fatalf("unit = %d, %v: %s, want state-not-stored", status, err, answer)
	}
	status, answer, err = s.env.TFEStatus(s.t.Context(), s.env.TokenA(), http.MethodPost,
		"/api/v2/workspaces/"+s.ws+"/actions/lock", `{"data":{}}`)
	if err != nil || status != http.StatusConflict || !strings.Contains(strings.ToLower(answer), "change hold") {
		s.t.Fatalf("second lock = %d, %v: %s, want 409 for the change hold", status, err, answer)
	}
}

func (s *unstoredRecoveryScenario) downloadStore() {
	s.t.Helper()
	basePath := "/api/dustpan/v1/namespaces/" + e2e.Namespace + "/jobs/" + s.run.job + "/attempts/" +
		s.item.Attempt + "/invocations/" + s.item.Invocation + "/unstored-state"
	status, downloaded, err := s.env.APIStatus(s.t.Context(), http.MethodGet, basePath, "")
	if err != nil || status != http.StatusOK || downloaded != string(s.body) {
		s.t.Fatalf("download = %d, %v, %d bytes; want the exact recovery file", status, err, len(downloaded))
	}
	var jobDoc unstoredJobDoc
	status, answer, err := s.env.APIStatus(s.t.Context(), http.MethodPost, basePath+"/store",
		fmt.Sprintf(`{"sha256":%q,"version":%q}`, s.sha, s.base.id))
	if err != nil || status != http.StatusOK || json.Unmarshal([]byte(answer), &jobDoc) != nil ||
		len(jobDoc.UnstoredState) != 1 || jobDoc.UnstoredState[0].Stored == nil ||
		jobDoc.UnstoredState[0].Stored.Version == "" {
		s.t.Fatalf("store recovery file = %d, %v: %s, want a stored version", status, err, answer)
	}
}

func (s *unstoredRecoveryScenario) release() {
	s.t.Helper()
	releaser := changeOrderPerson(s.t.Context(), s.t, s.env, personGrants{name: "release", role: "admin", unitRole: ""})
	releaseBody := fmt.Sprintf(`{"jobs":[%q],"reason":"I checked the real resources before release"}`, s.run.job)
	status, answer, err := s.env.APIStatusAs(s.t.Context(), releaser, http.MethodPost,
		"/api/dustpan/v1/namespaces/"+e2e.Namespace+"/units/"+s.ws+"/change-hold/release", releaseBody)
	if err != nil || status != http.StatusNoContent {
		s.t.Fatalf("release = %d, %v: %s, want 204", status, err, answer)
	}
	status, answer, err = s.env.TFEStatus(s.t.Context(), s.env.TokenA(), http.MethodPost,
		"/api/v2/workspaces/"+s.ws+"/actions/lock", `{"data":{}}`)
	if err != nil || status != http.StatusOK {
		s.t.Fatalf("lock after release = %d, %v: %s, want 200", status, err, answer)
	}
	mergeLock(s.t, s.env, s.ws, "unlock", s.env.TokenA())
}
