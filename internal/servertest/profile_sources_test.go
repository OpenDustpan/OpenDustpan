package servertest_test

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/servertest"
	"opendustpan.org/opendustpan/pkg/profile"
)

const profileRoutes = "/api/dustpan/v1/namespaces/acme/profiles"

// TestProfileSourcesOverHTTP saves a block that reads the outputs of a
// workspace and of a stack through the routes of a server. The stored sources
// have the stable IDs of the inventory, and each refusal has its own code.
func TestProfileSourcesOverHTTP(t *testing.T) {
	t.Parallel()

	h := newRoundTripHarness(t, traceOff)
	h.createWorkspace("network")
	h.createStack("dev")

	body := func(name, source string) string {
		return `{"name":"` + name + `","document":"schemaVersion: 1\nproviders:\n  net:\n    use: outputs/opendustpan\n` +
			`    with:\n      units:\n        core: { unit: '` + source + `', outputs: [a] }\n"}`
	}

	want := map[string]string{"one": "opentofu:acme/network", "two": "pulumi:acme/web/dev"}
	for name, source := range want {
		h.call(http.MethodPost, profileRoutes, body(name, source), http.StatusCreated)
	}

	st := h.cluster.Store(t, 0)

	for name, source := range want {
		p, err := st.Profiles().Get(t.Context(), "acme", profile.RefByName(profile.Name(name)))
		if err != nil {
			t.Fatalf("get profile %s: %v", name, err)
		}

		r, err := st.Profiles().Revision(t.Context(), "acme", p.ID, profile.At{Number: 1, Tag: ""})
		if err != nil || len(r.Units) != 1 || r.Units[0].Unit.String() != source {
			t.Fatalf("sources of %s = %+v, %v, want %s", name, r.Units, err, source)
		}

		e, err := st.GetUnit(t.Context(), r.Units[0].Unit.UnitID())
		if err != nil || !strings.HasSuffix(source, "/"+e.Name) {
			t.Errorf("unit of the stored ID = %+v, %v, want %s", e, err, source)
		}
	}

	refusal := h.call(http.MethodPost, profileRoutes, body("three", "opentofu:acme/gone"), http.StatusNotFound)
	if !strings.Contains(refusal, `"errorCode":"profile.object-not-found"`) {
		t.Errorf("unknown source = %s, want profile.object-not-found", refusal)
	}

	refusal = h.call(http.MethodPost, profileRoutes, body("three", "opentofu:other/network"), http.StatusBadRequest)
	if !strings.Contains(refusal, `"errorCode":"profile.invalid"`) {
		t.Errorf("source of another namespace = %s, want profile.invalid", refusal)
	}
}

// TestProfileRollbackChecksADeletedSource rolls back to a revision that reads a
// workspace, as a person who cannot read its outputs and as an administrator. A
// delete of the workspace gives the person no way around the check, because a
// restore brings the workspace back with its ID.
func TestProfileRollbackChecksADeletedSource(t *testing.T) {
	t.Parallel()

	h := newRoundTripHarness(t, traceOff)
	h.createWorkspace("network")

	var role struct {
		ID string `json:"id"`
	}

	h.decode(h.call(http.MethodPost, "/api/server/roles",
		`{"name":"profiler","actions":["profile:read","profile:write","profile:open","namespace:read"]}`,
		http.StatusCreated), &role)

	person := h.storedTokensWithRole(role.ID)[0]

	h.call(http.MethodPost, profileRoutes, `{"name":"app","document":"schemaVersion: 1\nproviders:\n  net:\n`+
		`    use: outputs/opendustpan\n    with:\n      units:\n`+
		`        core: { unit: 'opentofu:acme/network', outputs: [a] }\n"}`, http.StatusCreated)

	const (
		back  = `{"revision":1}`
		place = "providers.net.with.units.core: you need the action unit:read-outputs on this stack or workspace"
	)

	h.postApp(servertest.Token,
		"/revisions",
		`{"document":"schemaVersion: 1\nvalues: {x: 1}\n"}`,
		http.StatusCreated,
	)

	for _, state := range []string{"live", "deleted"} {
		if state == "deleted" {
			status, answer := h.send(http.MethodDelete,
				h.cluster.URL(0)+"/api/v2/organizations/acme/workspaces/network", "Bearer "+servertest.Token, "")
			if status != http.StatusNoContent {
				t.Fatalf("delete the workspace = %d %s", status, answer)
			}
		}

		refusal := h.postApp(person, "/rollback", back, http.StatusForbidden)
		if !strings.Contains(refusal, `"errorCode":"access.denied"`) || !strings.Contains(refusal, place) ||
			!strings.Contains(refusal, `"errorArgs":{"action":"unit:read-outputs","objectKind":"unit"}`) {
			t.Errorf("rollback to a %s source = %s, want access.denied with the place and the action", state, refusal)
		}
	}

	h.postApp(servertest.Token, "/rollback", back, http.StatusCreated)
}

// postApp sends a write of the profile app on its newest revision.
func (h *rtHarness) postApp(token, path, body string, want int) string {
	t := h.t
	t.Helper()

	p, err := h.cluster.Store(t, 0).Profiles().Get(t.Context(), "acme", profile.RefByName("app"))
	if err != nil {
		t.Fatalf("get app: %v", err)
	}

	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, h.cluster.URL(0)+profileRoutes+"/app"+path,
		strings.NewReader(body))
	if err != nil {
		t.Fatalf("build the request: %v", err)
	}

	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("If-Match", p.ETag())

	resp, err := h.client.Do(req)
	if err != nil {
		t.Fatalf("POST %s: %v", path, err)
	}

	answer, err := io.ReadAll(resp.Body)
	if closeErr := resp.Body.Close(); closeErr != nil || err != nil {
		t.Fatalf("read the answer of %s: %v %v", path, err, closeErr)
	}

	if resp.StatusCode != want {
		t.Fatalf("POST %s = %d %s, want %d", path, resp.StatusCode, answer, want)
	}

	return string(answer)
}
