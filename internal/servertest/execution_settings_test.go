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

// sendIfMatch sends a request that changes the version etag, and returns the answer.
func (h *rtHarness) sendIfMatch(method, path, etag, body string, want int) string {
	h.t.Helper()

	resp, err := httpTransport{h: h}.Do(h.t.Context(), &session.Request{
		Method: method, Path: path, Body: []byte(body), Header: map[string]string{
			"Authorization": "Bearer " + servertest.Token, "Content-Type": "application/json", "If-Match": etag,
		},
	})
	if err != nil || resp.Status != want {
		h.t.Fatalf("%s %s = %+v, %v; want %d", method, path, resp, err, want)
	}

	return string(resp.Body)
}

// TestExecutionSettingsReachTheClaim starts two jobs of a workspace that takes its commands
// from a profile, through the wired server. The first job has the steps and the limit of
// the block. The revision of the second one is retracted before its claim, so the job fails
// and the runner gets no work.
func TestExecutionSettingsReachTheClaim(t *testing.T) {
	t.Parallel()

	h := newRoundTripHarness(t, traceOff, dustpan.WithPublicURL(publicURL))
	h.workspace = h.createWorkspace("web")

	client := &session.Client{
		Server: publicURL, Transport: httpTransport{h: h}, Release: "0.0.1", Now: nil, StepUser: nil,
	}
	rn := joinPoolRunner(h, client, createJobPool(h, "main"), "builder")

	var prf struct {
		ID   string `json:"id"`
		ETag string `json:"etag"`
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

	x := got.Spec.Execution()
	if work.Job != first || len(got.Spec.Steps) != 1 || got.Spec.Steps[0].Name != "mine" ||
		x.StepsOrigin().ProfileID != prf.ID || x.StepsOrigin().Revision != 1 || x.Timeout(job.PhasePlan) == 0 {
		t.Errorf("work = %+v, job = %+v with %+v, want the block of revision 1", work, got.Spec.Steps, x)
	}

	second := queuePlanJob(h, "main")

	h.decode(h.call(http.MethodGet, profiles+"/"+prf.ID, "", http.StatusOK), &prf)
	h.sendIfMatch(http.MethodPost, profiles+"/"+prf.ID+"/revisions", prf.ETag, string(encodeJSON(h, map[string]any{
		"document": strings.Replace(executionProfile, "mine", "other", 1),
	})), http.StatusCreated)
	h.decode(h.call(http.MethodGet, profiles+"/"+prf.ID, "", http.StatusOK), &prf)
	h.sendIfMatch(http.MethodPost, profiles+"/"+prf.ID+"/revisions/1/retract", prf.ETag,
		`{"replacement":2,"reason":"a wrong command"}`, http.StatusOK)

	if resp = pollOnce(h, client, rn); resp.Status != http.StatusNoContent {
		t.Errorf("poll after the retraction = %d %s, want 204", resp.Status, resp.Body)
	}

	ended, err := h.cluster.Store(t, 0).Jobs().Get(t.Context(), job.ID(second))
	if err != nil || ended.State != job.StateFailed || ended.Reason != job.ReasonPlanRevision {
		t.Errorf("second job = %s %q, %v; want failed with the reason", ended.State, ended.Reason, err)
	}
}
