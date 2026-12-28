package servertest_test

import (
	"net/http"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/servertest"
	"opendustpan.org/opendustpan/pkg/dustpan"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/launcher/session"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

const executionProfile = "schemaVersion: 1\nvalues: { region: a }\nexecution:\n  commands:\n    plan:\n" +
	"      - { name: mine, role: tool, phase: plan, args: [tofu, plan, -lock=false] }\n  timeouts: { plan: 1h }\n"

// sendIfMatch sends a request that changes the version etag.
func (h *rtHarness) sendIfMatch(method, path, etag, body string, want int) {
	h.t.Helper()

	resp, err := httpTransport{h: h}.Do(h.t.Context(), &session.Request{
		NewConn: false, Method: method, Path: path, Body: []byte(body), Header: map[string]string{
			"Authorization": "Bearer " + servertest.Token, "Content-Type": "application/json", "If-Match": etag,
		},
	})
	if err != nil || resp.Status != want {
		h.t.Fatalf("%s %s = %+v, %v; want %d", method, path, resp, err, want)
	}
}

// TestExecutionSettingsReachTheClaim starts two jobs of a workspace that takes its commands
// from a profile, through the wired server. The first job has the steps and the limit of
// the block. The revision of the second one is retracted before its claim, and the profile of
// the third one is deleted. These jobs fail and the runner gets no work.
func TestExecutionSettingsReachTheClaim(t *testing.T) {
	t.Parallel()

	h := newRoundTripHarness(t, traceOff, dustpan.WithPublicURL(publicURL))
	h.workspace = h.createWorkspace("web")

	client := &session.Client{
		Server: publicURL, Transport: httpTransport{h: h}, Release: "0.0.1", Now: nil, StepUser: nil,
	}
	rn := joinPoolRunner(h, client, createJobPool(h, "main"), "builder")

	var prf struct {
		ID string `json:"id"`
	}

	profiles := "/api/dustpan/v1/namespaces/acme/profiles"
	document := string(encodeJSON(h, map[string]any{"name": "commands", "document": executionProfile}))
	h.decode(h.call(http.MethodPost, profiles, document, http.StatusCreated), &prf)

	h.sendIfMatch(http.MethodPut, "/api/dustpan/v1/namespaces/acme/units/"+h.workspace+"/settings", `"0"`,
		`{"execution":{"source":"profile","profile":"`+prf.ID+`"}}`, http.StatusOK)

	first := queuePlanJob(h, "main")

	resp := pollOnce(h, client, rn)
	if resp.Status != http.StatusOK {
		t.Fatalf("poll = %d %s, want the plan phase of %s", resp.Status, resp.Body, first)
	}

	var work protocol.Work

	h.decode(string(resp.Body), &work)

	got, err := h.cluster.Store(t, 0).Jobs().Get(t.Context(), job.ID(first))
	if err != nil {
		t.Fatal(err)
	}

	checkFirstRevision(t, &got, prf.ID)

	if work.Job != first {
		t.Errorf("work = %+v, want the job %s", work, first)
	}

	for _, end := range []func(path string){h.retractFirstRevision, h.deleteProfile} {
		id := queuePlanJob(h, "main")

		end(profiles + "/" + prf.ID)

		if resp = pollOnce(h, client, rn); resp.Status != http.StatusNoContent {
			t.Errorf("poll without the revision = %d %s, want 204", resp.Status, resp.Body)
		}

		ended, err := h.cluster.Store(t, 0).Jobs().Get(t.Context(), job.ID(id))
		if err != nil || ended.State != job.StateFailed || ended.Reason != job.ReasonPlanRevision {
			t.Errorf("job %s = %s %q, %v; want failed with the reason", id, ended.State, ended.Reason, err)
		}
	}
}

// deleteProfile deletes the profile at path.
func (h *rtHarness) deleteProfile(path string) {
	h.t.Helper()

	var prf struct {
		ETag string `json:"etag"`
	}

	h.decode(h.call(http.MethodGet, path, "", http.StatusOK), &prf)
	h.sendIfMatch(http.MethodDelete, path, prf.ETag, "", http.StatusNoContent)
}

// retractFirstRevision saves a second revision of the profile at path, and retracts the
// first one.
func (h *rtHarness) retractFirstRevision(path string) {
	h.t.Helper()

	var prf struct {
		ETag string `json:"etag"`
	}

	document := encodeJSON(h, map[string]any{"document": strings.Replace(executionProfile, "mine", "other", 1)})

	h.decode(h.call(http.MethodGet, path, "", http.StatusOK), &prf)
	h.sendIfMatch(http.MethodPost, path+"/revisions", prf.ETag, string(document), http.StatusCreated)
	h.decode(h.call(http.MethodGet, path, "", http.StatusOK), &prf)
	h.sendIfMatch(http.MethodPost, path+"/revisions/1/retract", prf.ETag,
		`{"replacement":2,"reason":"a wrong command"}`, http.StatusOK)
}

// checkFirstRevision checks that j has the steps and the limit of the first revision.
func checkFirstRevision(t *testing.T, j *job.Job, profileID string) {
	t.Helper()

	x := j.Spec.Execution()
	if len(j.Spec.Steps) != 1 || j.Spec.Steps[0].Name != "mine" || x.StepsOrigin().ProfileID != profileID ||
		x.StepsOrigin().Revision != 1 || x.Timeout(job.PhasePlan) == 0 {
		t.Errorf("job = %+v with %+v, want the block of revision 1", j.Spec.Steps, x)
	}
}
