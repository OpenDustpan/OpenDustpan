package servertest_test

import (
	"encoding/base64"
	"net/http"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/dustpan"
	"opendustpan.org/opendustpan/pkg/launcher/session"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// unitGrantsPath is the route of the grants on the workspace web.
const unitGrantsPath = "/api/server/namespaces/acme/unit-grants?tool=opentofu&unit=web"

// closedRouteText is the start of the answer to a job token on a route that is closed to it.
const closedRouteText = "a job token cannot use the route"

// TestJobTokenGivesNoAccess starts a plan as an administrator of the namespace
// and sends the grant requests of this administrator with the job token of the
// plan. A step of the plan can do this, and so can a person who only joins a
// runner to the pool and starts no job. Each request gets 403, and the unit
// has no new grant.
func TestJobTokenGivesNoAccess(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name      string
		ownRunner bool
	}{
		{name: "a step of the plan", ownRunner: false},
		{name: "the runner of a maintainer", ownRunner: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			h := newRoundTripHarness(t, traceOff, dustpan.WithPublicURL(publicURL))
			h.workspace = h.createWorkspace("web")

			eve := h.servicePrincipal("eve", "/api/server/grants", "maintainer")
			alice := h.servicePrincipal("alice", "/api/server/namespaces/acme/grants", "admin")
			body := `{"subject":"principal:` + eve.id + `","role":"admin"}`
			url := h.cluster.URL(0) + unitGrantsPath

			status, answer := h.send(http.MethodPost, url, "Bearer "+eve.secret, body)
			if status != http.StatusForbidden {
				t.Fatalf("grant by the maintainer = %d %s, want 403", status, answer)
			}

			if tc.ownRunner {
				h.joinRunnerAs(eve.secret)
			}

			token := h.planTokenOf(alice.secret)
			h.wantJobTokenRefused(url, token, body)
			h.wantDeniedGrantOfJob()

			// The control: the starter can send the same request, so the
			// refusal is the job token.
			status, answer = h.send(http.MethodPost, url, "Bearer "+alice.secret, body)
			if status != http.StatusCreated {
				t.Errorf("grant by the starter = %d %s, want 201", status, answer)
			}
		})
	}
}

// wantJobTokenRefused checks that the job token cannot list the grants at url
// and cannot send the grant request body.
func (h *rtHarness) wantJobTokenRefused(url, token, body string) {
	h.t.Helper()

	for _, method := range []string{http.MethodGet, http.MethodPost} {
		status, answer := h.send(method, url, "Bearer "+token, body)
		if status != http.StatusForbidden || !strings.Contains(answer, closedRouteText) {
			h.t.Errorf("%s with the job token = %d %s, want 403 with %q", method, status, answer, closedRouteText)
		}
	}

	// The routes of the server API take no job token as a password.
	basic := "Basic " + base64.StdEncoding.EncodeToString([]byte("job:"+token))
	if status, answer := h.send(http.MethodPost, url, basic, body); status != http.StatusUnauthorized {
		h.t.Errorf("grant with the job token as a password = %d %s, want 401", status, answer)
	}
}

// serviceLogin is the ID of a service principal and the secret of its access
// token.
type serviceLogin struct {
	id     string
	secret string
}

// servicePrincipal makes a service principal of the installation with an access
// token, and gives it role at path.
func (h *rtHarness) servicePrincipal(subject, path, role string) serviceLogin {
	h.t.Helper()

	h.token = ""

	var p struct {
		ID string `json:"id"`
	}

	h.decode(h.call(http.MethodPost, "/api/server/principals", `{"subject":"`+subject+`","kind":"service"}`,
		http.StatusCreated), &p)

	var token struct {
		Secret string `json:"secret"`
	}

	h.decode(h.call(http.MethodPost, "/api/server/principals/"+p.ID+"/tokens", `{"name":"proof"}`,
		http.StatusCreated), &token)
	h.call(http.MethodPost, path, `{"subject":"principal:`+p.ID+`","role":"`+role+`"}`, http.StatusCreated)

	return serviceLogin{id: p.ID, secret: token.Secret}
}

// joinRunnerAs makes the pool of the jobs as an administrator, and joins a
// runner to it with the access token secret. The next job session uses this
// runner.
func (h *rtHarness) joinRunnerAs(secret string) {
	h.t.Helper()

	h.token = ""
	pool := createJobPool(h, "ci")
	h.jobPool = true

	h.token = secret
	client := &session.Client{
		Server: publicURL, Transport: httpTransport{h: h}, Release: "0.0.1", Now: nil, StepUser: nil,
	}
	joined := joinPoolRunner(h, client, pool, "own-runner")
	h.runnerKey, h.runnerID = joined.key, joined.id
}

// planTokenOf starts a plan with the access token secret, and returns the job
// token that the server gives to the step of the plan.
func (h *rtHarness) planTokenOf(secret string) string {
	h.t.Helper()

	h.token = secret
	sess := h.jobSession()
	h.token = ""

	resp, err := sess.Post(h.t.Context(), protocol.PathSessionCredentials, protocol.CredentialsRequest{Step: "plan"})
	if err != nil || resp.Status != http.StatusOK {
		h.t.Fatalf("credentials = %d, %v; want 200", resp.Status, err)
	}

	var issued protocol.CredentialsResponse

	h.decode(string(resp.Body), &issued)

	return issued.Token
}

// wantDeniedGrantOfJob checks that the audit log of the namespace holds a
// refused entry of the two grant requests with the ID of the job.
func (h *rtHarness) wantDeniedGrantOfJob() {
	h.t.Helper()

	var trail auditTrail

	h.decode(h.call(http.MethodGet, "/api/audit/entries?organization=acme", "", http.StatusOK), &trail)

	for _, e := range trail.Entries {
		if e.Action == "caller:use-route" && e.JobID == h.jobID && h.jobID != "" {
			return
		}
	}

	h.t.Errorf("no audit entry of the refused grant names the job %q: %+v", h.jobID, trail.Entries)
}
