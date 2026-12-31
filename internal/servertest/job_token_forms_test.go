package servertest_test

import (
	"encoding/base64"
	"io"
	"net/http"
	"testing"

	"opendustpan.org/opendustpan/pkg/dustpan"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// TestEachCredentialFormKeepsTheJob reads a unit that is not the unit of the job,
// through each adapter and with each form of the Authorization header. The
// person who started the job is an administrator and can read it. A form that
// loses the job of a job token makes a person of it, and the read then answers
// 200.
func TestEachCredentialFormKeepsTheJob(t *testing.T) {
	t.Parallel()

	h := newRoundTripHarness(t, traceOff, dustpan.WithPublicURL(publicURL))
	h.workspace = h.createWorkspace("web")
	other := h.createWorkspace("other")
	h.createStack("dev")
	h.call(http.MethodPut, "/api/inventory/unit-lock?unit=opentofu:acme/other", `{"reason":"control"}`, http.StatusOK)

	alice := h.servicePrincipal("alice", "/api/server/namespaces/acme/grants", "admin")
	token := h.planTokenOf(alice.secret)

	for name, path := range map[string]string{
		"server":    "/api/server/namespaces/acme/unit-grants?tool=opentofu&unit=other",
		"tfe":       "/api/v2/organizations/acme/workspaces/other",
		"pulumi":    "/api/stacks/acme/web/dev",
		"inventory": "/api/inventory/unit-lock?unit=opentofu:acme/other",
		"jobs":      "/api/dustpan/v1/namespaces/acme/jobs",
		"claims":    "/runner/v1/workspaces/" + other + "/claims",
		"audit":     "/api/audit/entries?organization=acme",
	} {
		read := false

		for form, header := range credentialForms() {
			status, answer := h.readAs(path, header(token))
			switch status {
			case http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound:
			default:
				t.Errorf("%s with the job token as %s = %d %s, want a refusal", name, form, status, answer)
			}

			status, _ = h.readAs(path, header(alice.secret))
			read = read || status == http.StatusOK
		}

		// The control: a wrong path would refuse everyone.
		if !read {
			t.Errorf("%s: the person who started the job cannot read %s in any form", name, path)
		}
	}
}

// readAs sends a GET request with the Authorization header auth and the release
// that the runner API needs, and returns the status and the body.
func (h *rtHarness) readAs(path, auth string) (int, string) {
	h.t.Helper()

	req, err := http.NewRequestWithContext(h.t.Context(), http.MethodGet, h.cluster.URL(0)+path, http.NoBody)
	if err != nil {
		h.t.Fatalf("new request: %v", err)
	}

	req.Header.Set("Authorization", auth)
	req.Header.Set(protocol.HeaderRelease, "0.0.1")

	resp, err := h.client.Do(req)
	if err != nil {
		h.t.Fatalf("GET %s: %v", path, err)
	}

	data, readErr := io.ReadAll(resp.Body)
	if closeErr := resp.Body.Close(); closeErr != nil || readErr != nil {
		h.t.Fatalf("read answer of GET %s: %v %v", path, readErr, closeErr)
	}

	return resp.StatusCode, string(data)
}

// credentialForms returns each form of the Authorization header that an adapter
// of the server reads.
func credentialForms() map[string]func(secret string) string {
	basic := func(user string) func(string) string {
		return func(secret string) string {
			return "Basic " + base64.StdEncoding.EncodeToString([]byte(user+":"+secret))
		}
	}

	return map[string]func(string) string{
		"Bearer":                   func(secret string) string { return "Bearer " + secret },
		"token":                    func(secret string) string { return "token " + secret },
		"Basic with the user job":  basic("job"),
		"Basic with another user":  basic("alice"),
		"Basic with an empty user": basic(""),
	}
}
