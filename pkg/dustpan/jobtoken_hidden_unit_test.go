package dustpan_test

import (
	"net/http"
	"strings"
	"testing"
)

// hiddenUnitCall is one request of a job token on a unit that is not the unit of its
// job. The path and the body name the namespace NS and the unit NAME.
type hiddenUnitCall struct{ name, method, path, auth, body string }

func hiddenUnitCalls() []hiddenUnitCall {
	const stack = "/api/stacks/NS/web/NAME"

	return []hiddenUnitCall{
		{"state read", http.MethodGet, "/tofu/state/NS/NAME", "Bearer ", ""},
		{"state write", http.MethodPost, "/tofu/state/NS/NAME", "Bearer ", `{"version":4,"serial":2,"lineage":"l1"}`},
		{"lock", "LOCK", "/tofu/state/NS/NAME", "Bearer ", `{"ID":"job-lock"}`},
		{"unlock", "UNLOCK", "/tofu/state/NS/NAME", "Bearer ", `{"ID":"job-lock"}`},
		{"workspace by name", http.MethodGet, "/api/v2/organizations/NS/workspaces/NAME", "Bearer ", ""},
		{"stack", http.MethodGet, stack, "token ", ""},
		{"stack export", http.MethodGet, stack + "/export", "token ", ""},
		{"stack import", http.MethodPost, stack + "/import", "token ", `{"version":3,"deployment":{}}`},
		{"stack update", http.MethodPost, stack + "/update", "token ", `{}`},
		{"stack preview", http.MethodPost, stack + "/preview", "token ", `{}`},
		{"stack decrypt", http.MethodPost, stack + "/decrypt", "token ", `{"ciphertext":"YQ=="}`},
		{"stack tags", http.MethodPatch, stack + "/tags", "token ", `{}`},
		{"stack delete", http.MethodDelete, stack, "token ", ""},
	}
}

// TestJobTokenDoesNotLearnWhichUnitsExist sends the same request for a unit that
// exists and for one that does not, in the namespace of the job and in a namespace
// that the starter of the job cannot read. The two answers are equal but for the name
// of the request, so the code of a job cannot find the names of units.
func TestJobTokenDoesNotLearnWhichUnitsExist(t *testing.T) {
	t.Parallel()

	s := newJobTokenServer(t)

	if status, answer := s.do(
		t, http.MethodPost, "/api/server/namespaces", "Bearer "+runnerAdminToken, `{"name":"hidden"}`,
	); status != http.StatusCreated {
		t.Fatalf("create namespace = %d %s, want 201", status, answer)
	}

	for _, ns := range []string{"acme", "hidden"} {
		s.placeRealUnits(t, ns)
	}

	s.putState(t, "network", `{"version":4,"serial":1,"lineage":"l0","outputs":{},"resources":[]}`)

	token, _ := s.issueJobToken(t)

	for _, call := range hiddenUnitCalls() {
		ask := func(ns, name string) (int, string) {
			t.Helper()

			path := strings.NewReplacer("NS", ns, "NAME", name).Replace(call.path)
			status, answer := s.do(t, call.method, path, call.auth+token, call.body)

			return status, strings.NewReplacer(ns, "NS", name, "NAME").Replace(answer)
		}

		for _, pair := range []struct{ ns, goneNS, gone string }{
			{"acme", "acme", "gone"}, {"hidden", "hidden", "gone"}, {"hidden", "nowhere", "real"},
		} {
			realStatus, realAnswer := ask(pair.ns, "real")
			goneStatus, goneAnswer := ask(pair.goneNS, pair.gone)

			if realStatus != goneStatus || realAnswer != goneAnswer {
				t.Errorf("%s in %s: a unit that exists answers %d %s, and %s/%s that does not exist answers %d %s",
					call.name, pair.ns, realStatus, realAnswer, pair.goneNS, pair.gone, goneStatus, goneAnswer)
			}

			if realStatus < http.StatusBadRequest {
				t.Errorf("%s in %s = %d, want a refusal", call.name, pair.ns, realStatus)
			}
		}
	}
}

// placeRealUnits makes the workspace real and the stack web/real in ns, and the rules
// that put them in a collection.
func (s *jobTokenServer) placeRealUnits(t *testing.T, ns string) {
	t.Helper()

	base := "/api/dustpan/v1/namespaces/" + ns

	must := func(path, auth, body string) string {
		t.Helper()

		status, answer := s.do(t, http.MethodPost, path, auth+runnerAdminToken, body)
		if status != http.StatusOK && status != http.StatusCreated {
			t.Fatalf("POST %s = %d %s, want 200 or 201", path, status, answer)
		}

		return answer
	}

	// The API gives a new namespace its rules. The store made acme without them.
	if ns == "acme" {
		var coll struct {
			ID string `json:"id"`
		}

		decodeJSON(t, must(base+"/collections", "Bearer ", `{"name":"infra"}`), &coll)

		for _, tool := range []string{"pulumi", "opentofu"} {
			must(base+"/placement-rules", "Bearer ",
				`{"tool":"`+tool+`","project":"*","stack":"*","collectionID":"`+coll.ID+`"}`)
		}
	}

	must("/api/stacks/"+ns+"/web", "token ", `{"stackName":"real"}`)
	must("/api/v2/organizations/"+ns+"/workspaces", "Bearer ",
		`{"data":{"type":"workspaces","attributes":{"name":"real"}}}`)
}
