package servertest_test

import (
	"net/http"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/profile"
)

// TestProfileSourcesOverHTTP saves a block that reads the outputs of a
// workspace and of a stack through the routes of a server. The stored sources
// have the stable IDs of the inventory, and each refusal has its own code.
func TestProfileSourcesOverHTTP(t *testing.T) {
	t.Parallel()

	h := newRoundTripHarness(t, traceOff)
	h.createWorkspace("network")
	h.createStack("dev")

	const profiles = "/api/dustpan/v1/namespaces/acme/profiles"

	body := func(name, source string) string {
		return `{"name":"` + name + `","document":"schemaVersion: 1\nproviders:\n  net:\n    use: outputs/opendustpan\n` +
			`    with:\n      units:\n        core: { unit: '` + source + `', outputs: [a] }\n"}`
	}

	want := map[string]string{"one": "opentofu:acme/network", "two": "pulumi:acme/web/dev"}
	for name, source := range want {
		h.call(http.MethodPost, profiles, body(name, source), http.StatusCreated)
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

	refusal := h.call(http.MethodPost, profiles, body("three", "opentofu:acme/gone"), http.StatusNotFound)
	if !strings.Contains(refusal, `"errorCode":"profile.object-not-found"`) {
		t.Errorf("unknown source = %s, want profile.object-not-found", refusal)
	}

	refusal = h.call(http.MethodPost, profiles, body("three", "opentofu:other/network"), http.StatusBadRequest)
	if !strings.Contains(refusal, `"errorCode":"profile.invalid"`) {
		t.Errorf("source of another namespace = %s, want profile.invalid", refusal)
	}
}
