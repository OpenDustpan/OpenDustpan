//go:build e2e

package e2e_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"opendustpan.org/opendustpan/e2e"
	"opendustpan.org/opendustpan/internal/token"
)

const mergeUploadPrefix = "/api/v2/state-uploads/"

var mergeVersionID = regexp.MustCompile(`^sv-[a-z0-9-]{1,61}$`)

// Check the route before the harness uses the returned path as its expectation.
func mergeUploadPath(raw, id string) (string, bool) {
	u, err := url.Parse(raw)
	if err != nil || !mergeVersionID.MatchString(id) || u.Fragment != "" || u.RequestURI() != u.Path {
		return "", false
	}
	capability, ok := strings.CutPrefix(u.Path, mergeUploadPrefix+id+"/")
	if !ok {
		return "", false
	}
	if _, err := token.Parse(capability); err != nil {
		return "", false
	}
	return u.Path, true
}

// Count the whole family before checking the target. An extra upload to
// another capability must fail even if the expected request follows it.
func mergeWrite(req *http.Request) bool {
	path := req.URL.Path
	switch req.Method {
	case http.MethodPut:
		return strings.HasPrefix(path, mergeUploadPrefix) || path == "/api/v2/state-uploads"
	case http.MethodPost:
		return strings.HasPrefix(path, "/api/v2/workspaces/") && strings.HasSuffix(path, "/state-versions")
	default:
		return false
	}
}

func observeMergeRequest(rec *e2e.Recorder, method, path string, auth []string) func() bool {
	var seen atomic.Int32
	var invalid atomic.Bool
	rec.BeforeRequest(func(req *http.Request) {
		if !mergeWrite(req) {
			return
		}
		seen.Add(1)
		if req.Method != method || req.RequestURI != path || !slices.Equal(req.Header.Values("Authorization"), auth) {
			invalid.Store(true)
		}
	})

	return func() bool { return seen.Load() == 1 && !invalid.Load() }
}

// Read both versions after the second commit. The first must still contain
// only the first change. The second must contain both changes.
func (m mergeRun) storedMerge(t *testing.T, id string, serial int64, names ...string) map[string]string {
	t.Helper()
	status, body, err := m.env.TFEStatusA(t.Context(), http.MethodGet, "/api/v2/state-versions/"+id+"/download", "")
	if err != nil || status != http.StatusOK {
		t.Fatalf("read stored merge returned %d", status)
	}
	var state struct {
		Serial int64 `json:"serial"`
	}
	if err := json.Unmarshal([]byte(body), &state); err != nil || state.Serial != serial {
		t.Fatalf("expected stored state with serial %d", serial)
	}
	return checkMergeResources(t, body, names...)
}

func (m mergeRun) currentSerial(t *testing.T, id string) int64 {
	t.Helper()
	path := "/api/v2/workspaces/" + m.ws + "/current-state-version"
	status, body, err := m.env.TFEStatusA(t.Context(), http.MethodGet, path, "")
	if err != nil || status != http.StatusOK {
		t.Fatalf("read current version returned %d", status)
	}
	var doc stateVersionReadDocument
	if err := json.Unmarshal([]byte(body), &doc); err != nil || doc.Data.ID != id ||
		doc.Data.Attributes.Status != "finalized" {
		t.Fatal("expected the published version to be current and finalized")
	}
	return doc.Data.Attributes.Serial
}

func TestMergeUploadPath(t *testing.T) {
	t.Parallel()
	const id = "sv-example"
	capability := strings.Repeat("a", 43)
	path := mergeUploadPrefix + id + "/" + capability
	if got, ok := mergeUploadPath(path, id); !ok || got != path {
		t.Fatal("rejected the expected upload route")
	}
	for name, raw := range map[string]string{
		"wrong route":        "/api/v2/json-state-uploads/" + id + "/" + capability,
		"wrong version":      mergeUploadPrefix + "sv-other/" + capability,
		"missing capability": mergeUploadPrefix + id + "/",
		"invalid capability": path + "x",
		"extra segment":      path + "/extra",
		"escaped separator":  mergeUploadPrefix + id + "%2F" + capability,
		"query":              path + "?unexpected",
		"empty query":        path + "?",
		"fragment":           path + "#unexpected",
	} {
		if _, ok := mergeUploadPath(raw, id); ok {
			t.Errorf("accepted %s", name)
		}
	}
	if _, ok := mergeUploadPath(mergeUploadPrefix+"sv-a/b/"+capability, "sv-a/b"); ok {
		t.Error("accepted a version ID with a separator")
	}
}

func TestObserveMergeRequest(t *testing.T) {
	t.Parallel()
	const create = "/api/v2/workspaces/ws-example/state-versions"
	const prefix = mergeUploadPrefix + "sv-example/"
	put := prefix + strings.Repeat("a", 43)
	other := prefix + strings.Repeat("b", 43)
	auth := []string{"Bearer synthetic-canary"}
	type call struct {
		method string
		path   string
		auth   []string
	}
	post := call{http.MethodPost, create, auth}
	upload := call{http.MethodPut, put, nil}
	wrong := call{http.MethodPut, other, nil}
	for _, tc := range []struct {
		name  string
		want  call
		calls []call
		valid bool
	}{
		{"create", post, []call{post}, true},
		{"another workspace", post, []call{{http.MethodPost, "/api/v2/workspaces/ws-other/state-versions", auth}, post}, false},
		{"wrong bearer", post, []call{{http.MethodPost, create, nil}}, false},
		{"early upload", post, []call{post, upload}, false},
		{"wrong capability", upload, []call{wrong}, false},
		{"wrong then correct", upload, []call{wrong, upload}, false},
		{"duplicate", upload, []call{upload, upload}, false},
		{"query", upload, []call{{http.MethodPut, put + "?unexpected", nil}}, false},
		{"empty query", upload, []call{{http.MethodPut, put + "?", nil}}, false},
		{"empty header", upload, []call{{http.MethodPut, put, []string{""}}}, false},
		{"bearer", upload, []call{{http.MethodPut, put, auth}}, false},
		{"background traffic", upload, []call{{http.MethodGet, create, auth}, {http.MethodPut, "/other", auth}, upload}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rec := new(e2e.Recorder)
			matches := observeMergeRequest(rec, tc.want.method, tc.want.path, tc.want.auth)
			handler := rec.Middleware(http.NotFoundHandler())
			for _, c := range tc.calls {
				req := httptest.NewRequestWithContext(t.Context(), c.method, c.path, nil)
				for _, value := range c.auth {
					req.Header.Add("Authorization", value)
				}
				handler.ServeHTTP(httptest.NewRecorder(), req)
			}
			if matches() != tc.valid {
				t.Errorf("expected request match to be %t", tc.valid)
			}
		})
	}
}
