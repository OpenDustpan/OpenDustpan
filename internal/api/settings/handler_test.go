package settings_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// ifMatch returns the header map of a write over version v.
func ifMatch(v string) map[string]string { return map[string]string{"If-Match": v} }

// errorCodeOf returns the errorCode of an error answer.
func errorCodeOf(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()

	var body struct {
		ErrorCode string `json:"errorCode"`
	}

	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("answer is not JSON: %v: %s", err, rec.Body.String())
	}

	return body.ErrorCode
}

func wantStatus(t *testing.T, rec *httptest.ResponseRecorder, status int, code string) {
	t.Helper()

	if rec.Code != status {
		t.Fatalf("status = %d, want %d: %s", rec.Code, status, rec.Body.String())
	}

	if code != "" {
		if got := errorCodeOf(t, rec); got != code {
			t.Fatalf("errorCode = %q, want %q", got, code)
		}
	}
}

// locationOf is the code location of an answer.
type locationOf struct {
	Connection string `json:"connection"`
	Repository string `json:"repository"`
	Directory  string `json:"directory"`
}

// fieldsOf is the settings of an answer.
type fieldsOf struct {
	Executor     string     `json:"executor"`
	Pool         string     `json:"pool"`
	CodeLocation locationOf `json:"codeLocation"`
}

// effectiveOf is the effective value of one field of an answer.
type effectiveOf struct {
	Value  any    `json:"value"`
	Origin string `json:"origin"`
}

// answerOf decodes the settings answer.
type answerOf struct {
	UnitID    string                 `json:"unitID"`
	Version   int64                  `json:"version"`
	UpdatedAt string                 `json:"updatedAt"`
	Settings  fieldsOf               `json:"settings"`
	Effective map[string]effectiveOf `json:"effective"`
}

func decode(t *testing.T, rec *httptest.ResponseRecorder) answerOf {
	t.Helper()

	var a answerOf
	if err := json.Unmarshal(rec.Body.Bytes(), &a); err != nil {
		t.Fatalf("answer is not JSON: %v: %s", err, rec.Body.String())
	}

	return a
}

const validBody = `{"pool":"` + poolJobs + `","codeLocation":{"repository":"acme/infra","ref":"main","directory":"stacks/net"}}`

func TestGetOfAUnitWithNoRecordAnswersVersionZeroAndOrigins(t *testing.T) {
	t.Parallel()

	r := newRig(t, fullAccess()...)

	rec := r.call(t, http.MethodGet, settingsPath, "", nil)
	wantStatus(t, rec, http.StatusOK, "")

	if rec.Header().Get("ETag") != `"0"` {
		t.Fatalf("ETag = %q, want \"0\"", rec.Header().Get("ETag"))
	}

	a := decode(t, rec)
	if a.UnitID != netID || a.Version != 0 || a.UpdatedAt != "" {
		t.Fatalf("answer = %+v", a)
	}

	for field, want := range map[string]string{
		"connection": "namespace-default", "executor": "built-in-default", "directory": "built-in-default",
		"pool": "built-in-default",
	} {
		if got := a.Effective[field].Origin; got != want {
			t.Errorf("origin of %s = %q, want %q", field, got, want)
		}
	}

	if a.Effective["connection"].Value != connRW {
		t.Errorf("effective connection = %v, want the default", a.Effective["connection"].Value)
	}
}

func TestPutThenGetShowsTheRecordAndItsOrigin(t *testing.T) {
	t.Parallel()

	r := newRig(t, fullAccess()...)

	rec := r.call(t, http.MethodPut, settingsPath, validBody, ifMatch(`"0"`))
	wantStatus(t, rec, http.StatusOK, "")

	if rec.Header().Get("ETag") != `"1"` {
		t.Fatalf("ETag = %q, want \"1\"", rec.Header().Get("ETag"))
	}

	a := decode(t, r.call(t, http.MethodGet, settingsPath, "", nil))
	if a.Version != 1 || a.Settings.CodeLocation.Repository != "acme/infra" || a.Effective["pool"].Origin != "unit" ||
		a.Effective["repository"].Origin != "unit" || a.Effective["pool"].Value != poolJobs {
		t.Fatalf("answer = %+v", a)
	}

	if len(r.store.entries) != 1 || r.store.entries[0].Subject != ada || r.store.entries[0].Object != netObject {
		t.Fatalf("store entries = %+v, want one entry of ada on the unit", r.store.entries)
	}
}

func TestWriteNeedsTheVersionThatTheCallerRead(t *testing.T) {
	t.Parallel()

	r := newRig(t, fullAccess()...)

	cases := []struct {
		name   string
		header map[string]string
		status int
		code   string
	}{
		{"no If-Match", nil, http.StatusPreconditionRequired, errcode.RequestPreconditionRequired},
		{"unquoted version", ifMatch("0"), http.StatusBadRequest, errcode.RequestIfMatchInvalid},
		{"wildcard", ifMatch("*"), http.StatusBadRequest, errcode.RequestIfMatchInvalid},
		{"negative version", ifMatch(`"-1"`), http.StatusBadRequest, errcode.RequestIfMatchInvalid},
		{"stale version", ifMatch(`"3"`), http.StatusPreconditionFailed, errcode.RequestPreconditionFailed},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			rec := r.call(t, http.MethodPut, settingsPath, validBody, tc.header)
			wantStatus(t, rec, tc.status, tc.code)

			if r.store.written() != 0 {
				t.Fatalf("a refused write wrote %d records", r.store.written())
			}
		})
	}
}

// TestIfMatchMustBeOneStoredVersion checks that a write cannot use another
// spelling of the current ETag or hide a second version in another header.
func TestIfMatchMustBeOneStoredVersion(t *testing.T) {
	t.Parallel()

	const defaultsBody = `{"pool":"` + poolJobs + `"}`

	for _, tc := range []struct {
		name, method, path, body string
		values                   []string
	}{
		{"plus zero", http.MethodPut, settingsPath, validBody, []string{`"+0"`}},
		{"minus zero", http.MethodPut, settingsPath, validBody, []string{`"-0"`}},
		{"leading zero", http.MethodPut, settingsPath, validBody, []string{`"00"`}},
		{"empty header", http.MethodPut, settingsPath, validBody, []string{""}},
		{"same version twice", http.MethodPut, settingsPath, validBody, []string{`"0"`, `"0"`}},
		{"two defaults versions", http.MethodPut, defaultsPath, defaultsBody, []string{`"0"`, `"1"`}},
		{"two delete versions", http.MethodDelete, settingsPath, "", []string{`"1"`, `"2"`}},
		{"delete with leading zero", http.MethodDelete, settingsPath, "", []string{`"01"`}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			r := newRig(t, fullAccess()...)
			if tc.method == http.MethodDelete {
				wantStatus(t, r.call(t, http.MethodPut, settingsPath, validBody, ifMatch(`"0"`)), http.StatusOK, "")
			}

			before := r.store.written()
			req := httptest.NewRequestWithContext(t.Context(), tc.method, tc.path, strings.NewReader(tc.body))
			req.Header.Set("Authorization", "token "+testToken)
			for _, value := range tc.values {
				req.Header.Add("If-Match", value)
			}

			rec := httptest.NewRecorder()
			r.h.ServeHTTP(rec, req)
			if after := r.store.written(); after != before {
				t.Errorf("writes went from %d to %d on a bad If-Match", before, after)
			}
			wantStatus(t, rec, http.StatusBadRequest, errcode.RequestIfMatchInvalid)
		})
	}
}

func TestPutNamingAConnectionNeedsTheUseAction(t *testing.T) {
	t.Parallel()

	without := []string{}

	for _, h := range fullAccess() {
		if h != "namespace:use-git-host-connection acme" {
			without = append(without, h)
		}
	}

	r := newRig(t, without...)
	body := `{"codeLocation":{"connection":"` + connRW + `","repository":"acme/infra","ref":"main"}}`

	wantStatus(t, r.call(t, http.MethodPut, settingsPath, body, ifMatch(`"0"`)), http.StatusForbidden, "")

	if r.store.written() != 0 {
		t.Fatal("a refused write changed the store")
	}

	if got := r.audit.denied(); len(got) == 0 || !strings.Contains(got[len(got)-1].Action, "use-git-host-connection") {
		t.Fatalf("audit entries = %+v, want the denial of the use action", got)
	}

	// A write that names no connection and no repository needs no such action.
	pool := `{"pool":"` + poolJobs + `"}`
	wantStatus(t, r.call(t, http.MethodPut, settingsPath, pool, ifMatch(`"0"`)), http.StatusOK, "")
}

// TestPutOfARepositoryNeedsTheUseAction proves that a caller without the use
// action cannot choose what the default connection reads: with and without a
// key, and in a bulk call.
func TestPutOfARepositoryNeedsTheUseAction(t *testing.T) {
	t.Parallel()

	const body = `{"codeLocation":{"repository":"acme/secrets"}}`

	for _, tc := range []struct {
		name, method, path, body string
		header                   map[string]string
		status                   int
	}{
		{"with no key", http.MethodPut, settingsPath, body, ifMatch(`"0"`), http.StatusForbidden},
		{"with a key", http.MethodPut, settingsPath, body, keyedHeader("repo-1", `"0"`), http.StatusForbidden},
		{"in a bulk call", http.MethodPost, bulkPath, bulkBody(body), nil, http.StatusOK},
		{
			"in a bulk call with a key", http.MethodPost, bulkPath, bulkBody(body),
			map[string]string{"Idempotency-Key": "repo-2"},
			http.StatusOK,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			r := newRig(t, slices.DeleteFunc(fullAccess(), func(h string) bool {
				return h == "namespace:use-git-host-connection acme"
			})...)

			wantStatus(t, r.call(t, tc.method, tc.path, tc.body, tc.header), tc.status, "")

			if r.store.written() != 0 {
				t.Fatal("a refused write changed the store")
			}

			got := r.audit.denied()
			if len(got) == 0 {
				t.Fatal("no denial entry")
			}

			for i := range got {
				if got[i].Action != string(identity.ActionNamespaceUseGitHostConnection) {
					t.Errorf("entry %d = %+v, want the denial of the use action", i, got[i])
				}
			}
		})
	}
}

// TestRefusedRepositoryNamesWhoCanGrant proves that the refusal names the
// missing action and the action of a person who can grant it, for one unit and
// for an item of a bulk call. It names no namespace. The refusal of another
// action keeps the shared text.
func TestRefusedRepositoryNamesWhoCanGrant(t *testing.T) {
	t.Parallel()

	const (
		repository = `{"codeLocation":{"repository":"acme/secrets"}}`
		missing    = "you need the action namespace:use-git-host-connection on this namespace"
		help       = "ask a person with the action namespace:manage-access on the namespace"
	)

	for name, tc := range map[string]struct {
		method, path, body, held string
		header                   map[string]string
		help                     bool
	}{
		"one unit": {
			http.MethodPut, settingsPath, repository, "namespace:use-git-host-connection acme", ifMatch(`"0"`), true,
		},
		"a bulk call": {
			http.MethodPost, bulkPath, bulkBody(repository), "namespace:use-git-host-connection acme", nil, true,
		},
		"another action": {
			http.MethodPut, settingsPath, stepsBody, "unit:define-steps " + netObject,
			ifMatch(`"0"`), false,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			r := newRig(t, slices.DeleteFunc(fullAccess(), func(h string) bool { return h == tc.held })...)
			got := r.call(t, tc.method, tc.path, tc.body, tc.header).Body.String()

			if !strings.Contains(got, "access.denied") {
				t.Fatalf("answer = %s, want a denial", got)
			}

			if strings.Contains(got, missing) != tc.help || strings.Contains(got, help) != tc.help {
				t.Errorf("answer = %s, want the help: %t", got, tc.help)
			}

			if strings.Contains(got, `namespace:acme`) {
				t.Errorf("answer = %s, want no name of the object", got)
			}
		})
	}
}

// TestPutThatKeepsTheRepositoryNeedsNoUseAction proves that a caller without
// the use action can change other settings of a unit that has a repository.
func TestPutThatKeepsTheRepositoryNeedsNoUseAction(t *testing.T) {
	t.Parallel()

	r := newRig(t, fullAccess()...)
	first := `{"codeLocation":{"repository":"acme/infra"}}`
	wantStatus(t, r.call(t, http.MethodPut, settingsPath, first, ifMatch(`"0"`)), http.StatusOK, "")

	r.authz.revoke("namespace:use-git-host-connection acme")

	kept := `{"pool":"` + poolJobs + `","codeLocation":{"repository":"acme/infra"}}`
	wantStatus(t, r.call(t, http.MethodPut, settingsPath, kept, ifMatch(`"1"`)), http.StatusOK, "")

	moved := `{"codeLocation":{"repository":"acme/secrets"}}`
	wantStatus(t, r.call(t, http.MethodPut, settingsPath, moved, ifMatch(`"2"`)), http.StatusForbidden, "")
}

func TestPutChangingTheStepsNeedsDefineSteps(t *testing.T) {
	t.Parallel()

	without := []string{}

	for _, h := range fullAccess() {
		if !strings.HasPrefix(h, "unit:define-steps") {
			without = append(without, h)
		}
	}

	r := newRig(t, without...)
	body := `{"steps":[{"name":"plan","role":"tool","phase":"plan","args":["tofu","plan"]}]}`

	wantStatus(t, r.call(t, http.MethodPut, settingsPath, body, ifMatch(`"0"`)), http.StatusForbidden, "")

	if r.store.written() != 0 {
		t.Fatal("a refused write changed the store")
	}
}

func TestPutRefusesHostileValues(t *testing.T) {
	t.Parallel()

	cases := map[string]string{
		"directory in the parent":      `{"codeLocation":{"directory":"../x"}}`,
		"absolute directory":           `{"codeLocation":{"directory":"/etc"}}`,
		"directory in CI config":       `{"codeLocation":{"directory":"a/.github/b"}}`,
		"ref with a leading dash":      `{"codeLocation":{"ref":"--upload-pack=x"}}`,
		"ref with a control char":      `{"codeLocation":{"ref":"main\u0000"}}`,
		"repository as an scp address": `{"codeLocation":{"repository":"git@host:a/b"}}`,
		"file outside the directory":   `{"writeBack":{"files":["../other.yaml"]}}`,
		"file in CI config":            `{"writeBack":{"files":[".github/workflows/x.yml"]}}`,
		"unknown executor":             `{"executor":"shell"}`,
		"step with a reserved env":     `{"steps":[{"name":"a","role":"tool","phase":"plan","args":["x"],"env":{"TF_CLI_CONFIG_FILE":"x"}}]}`,
		"timeout that would wrap":      `{"steps":[{"name":"a","role":"tool","phase":"plan","args":["x"],"timeoutSeconds":9223372036}]}`,
		"pool that is not an ID":       `{"pool":"x; drop"}`,
	}

	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			r := newRig(t, fullAccess()...)
			rec := r.call(t, http.MethodPut, settingsPath, body, ifMatch(`"0"`))
			wantStatus(t, rec, http.StatusBadRequest, errcode.UnitSettingsInvalid)

			if r.store.written() != 0 {
				t.Fatal("a refused write changed the store")
			}
		})
	}
}

func TestPutRefusesBadBodies(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name   string
		body   string
		status int
		code   string
	}{
		{"empty", "", http.StatusBadRequest, errcode.RequestBodyInvalid},
		{"unknown field", `{"unit":"x"}`, http.StatusBadRequest, errcode.RequestBodyInvalid},
		{"two documents", `{} {}`, http.StatusBadRequest, errcode.RequestBodyInvalid},
		{"null", `null`, http.StatusBadRequest, errcode.RequestBodyInvalid},
		{"an array", `[]`, http.StatusBadRequest, errcode.RequestBodyInvalid},
		{
			"a repeated key", `{"executor":"runner","executor":"write-back"}`, http.StatusBadRequest,
			errcode.RequestBodyInvalid,
		},
		{
			"a repeated key in an inner object", `{"codeLocation":{"ref":"main","ref":"release"}}`,
			http.StatusBadRequest, errcode.RequestBodyInvalid,
		},
		{"invalid UTF-8", "{\"pool\":\"\xff\"}", http.StatusBadRequest, errcode.RequestBodyInvalid},
		{
			"too large", `{"pool":"` + strings.Repeat("a", 300<<10) + `"}`, http.StatusRequestEntityTooLarge,
			errcode.RequestBodyTooLarge,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			r := newRig(t, fullAccess()...)
			wantStatus(t, r.call(t, http.MethodPut, settingsPath, tc.body, ifMatch(`"0"`)), tc.status, tc.code)
		})
	}
}

func TestPutRefusesReferencesThatDoNotExist(t *testing.T) {
	t.Parallel()

	r := newRig(t, fullAccess()...)

	rec := r.call(t, http.MethodPut, settingsPath, `{"pool":"rp-nope"}`, ifMatch(`"0"`))
	wantStatus(t, rec, http.StatusUnprocessableEntity, errcode.UnitSettingsPoolUnknown)

	body := `{"codeLocation":{"connection":"gitconn-0000000000000000000000000000ffff"}}`
	wantStatus(t, r.call(t, http.MethodPut, settingsPath, body, ifMatch(`"0"`)), http.StatusUnprocessableEntity,
		errcode.UnitSettingsConnectionUnknown)
}

func TestPutFailsClosedOnAFencedWrite(t *testing.T) {
	t.Parallel()

	r := newRig(t, fullAccess()...)
	r.store.failWith = namespace.ErrFenced

	wantStatus(t, r.call(t, http.MethodPut, settingsPath, validBody, ifMatch(`"0"`)), http.StatusConflict,
		errcode.NamespaceFenced)
}

func TestDeleteResetsTheRecord(t *testing.T) {
	t.Parallel()

	r := newRig(t, fullAccess()...)

	wantStatus(t, r.call(t, http.MethodDelete, settingsPath, "", ifMatch(`"1"`)), http.StatusNotFound,
		errcode.UnitSettingsNotFound)

	wantStatus(t, r.call(t, http.MethodPut, settingsPath, validBody, ifMatch(`"0"`)), http.StatusOK, "")
	wantStatus(t, r.call(t, http.MethodDelete, settingsPath, "", nil), http.StatusPreconditionRequired, "")
	wantStatus(t, r.call(t, http.MethodDelete, settingsPath, "", ifMatch(`"9"`)), http.StatusPreconditionFailed, "")
	wantStatus(t, r.call(t, http.MethodDelete, settingsPath, "", ifMatch(`"1"`)), http.StatusNoContent, "")

	if a := decode(t, r.call(t, http.MethodGet, settingsPath, "", nil)); a.Version != 0 {
		t.Fatalf("version after reset = %d, want 0", a.Version)
	}
}

func TestReadsAnswerNotFoundForWhatTheCallerCannotRead(t *testing.T) {
	t.Parallel()

	r := newRig(t, "namespace:read acme")

	wantStatus(t, r.call(t, http.MethodGet, settingsPath, "", nil), http.StatusNotFound, errcode.UnitSettingsNotFound)

	// A unit of another namespace answers like an unknown unit.
	other := "/api/dustpan/v1/namespaces/acme/units/" + otherID + "/settings"
	wantStatus(t, newRig(t, fullAccess()...).call(t, http.MethodGet, other, "", nil), http.StatusNotFound,
		errcode.UnitSettingsNotFound)

	absent := "/api/dustpan/v1/namespaces/absent/units/" + netID + "/settings"
	wantStatus(t, newRig(t, fullAccess()...).call(t, http.MethodGet, absent, "", nil), http.StatusNotFound,
		errcode.UnitSettingsNotFound)
}

func TestWriteWithoutManageIsForbiddenAndAudited(t *testing.T) {
	t.Parallel()

	r := newRig(t, "namespace:read acme", "unit:read "+netObject)

	wantStatus(t, r.call(t, http.MethodPut, settingsPath, validBody, ifMatch(`"0"`)), http.StatusForbidden, "")

	if got := r.audit.denied(); len(got) != 1 || got[0].Action != "unit:manage" {
		t.Fatalf("audit entries = %+v, want the denial of unit:manage", got)
	}
}

// suggestionOf is one suggestion of an answer.
type suggestionOf struct {
	Repository string `json:"repository"`
	Commit     string `json:"commit"`
	Source     string `json:"source"`
}

// suggestionsOut is the suggestion answer.
type suggestionsOut struct {
	Suggestions []suggestionOf `json:"suggestions"`
}

func TestSuggestionsNeverSetAField(t *testing.T) {
	t.Parallel()

	r := newRig(t, fullAccess()...)

	rec := r.call(t, http.MethodGet, suggestionsPath, "", nil)
	wantStatus(t, rec, http.StatusOK, "")

	var out suggestionsOut
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || len(out.Suggestions) != 1 ||
		out.Suggestions[0].Repository != "acme/infra" {
		t.Fatalf("answer = %s, %v", rec.Body.String(), err)
	}

	if r.store.written() != 0 {
		t.Fatal("the suggestion route wrote")
	}

	// No source gives an empty list, never null.
	empty := newRigWith(t, nil, fullAccess()...)
	body := empty.call(t, http.MethodGet, suggestionsPath, "", nil).Body.String()
	if !strings.Contains(body, `"suggestions":[]`) {
		t.Fatalf("answer without a source = %s", body)
	}

	failing := newRigWith(t, suggester{err: errNoList}, fullAccess()...)
	wantStatus(t, failing.call(t, http.MethodGet, suggestionsPath, "", nil), http.StatusInternalServerError, "")
}

func TestUnitDefaults(t *testing.T) {
	t.Parallel()

	r := newRig(t, fullAccess()...)

	rec := r.call(t, http.MethodGet, defaultsPath, "", nil)
	wantStatus(t, rec, http.StatusOK, "")

	if rec.Header().Get("ETag") != `"0"` {
		t.Fatalf("ETag = %q", rec.Header().Get("ETag"))
	}

	wantStatus(
		t,
		r.call(t, http.MethodPut, defaultsPath, `{"pool":"`+poolJobs+`"}`, nil),
		http.StatusPreconditionRequired,
		"",
	)
	wantStatus(t, r.call(t, http.MethodPut, defaultsPath, `{"pool":"rp-nope"}`, ifMatch(`"0"`)),
		http.StatusUnprocessableEntity, errcode.UnitSettingsPoolUnknown)
	wantStatus(t, r.call(t, http.MethodPut, defaultsPath, `{"pool":"`+poolJobs+`"}`, ifMatch(`"0"`)), http.StatusOK, "")
	wantStatus(
		t,
		r.call(t, http.MethodPut, defaultsPath, `{"pool":""}`, ifMatch(`"0"`)),
		http.StatusPreconditionFailed,
		"",
	)

	// The unit now takes the pool from the namespace and says so.
	a := decode(t, r.call(t, http.MethodGet, settingsPath, "", nil))
	if a.Effective["pool"].Origin != "namespace-default" {
		t.Fatalf("origin of the pool = %q, want namespace-default", a.Effective["pool"].Origin)
	}
}

func TestDefaultsWritesNeedNamespaceAdmin(t *testing.T) {
	t.Parallel()

	r := newRig(t, "namespace:read acme")

	wantStatus(t, r.call(t, http.MethodGet, defaultsPath, "", nil), http.StatusOK, "")
	wantStatus(t, r.call(t, http.MethodPut, defaultsPath, `{"pool":""}`, ifMatch(`"0"`)), http.StatusForbidden, "")
}

// bulkErrorOf is the error of one item of a bulk answer.
type bulkErrorOf struct {
	Code      int    `json:"code"`
	ErrorCode string `json:"errorCode"`
}

// bulkItemOf is one result of a bulk answer.
type bulkItemOf struct {
	ID      string       `json:"id"`
	Status  string       `json:"status"`
	Version int64        `json:"version"`
	Error   *bulkErrorOf `json:"error"`
}

type bulkOut struct {
	Results []bulkItemOf `json:"results"`
}

// bulkWant is the result that a test expects for one item.
type bulkWant struct {
	id, status string
	code       int
}

func checkBulkItem(t *testing.T, i int, got *bulkItemOf, want bulkWant) {
	t.Helper()

	if got.ID != want.id || got.Status != want.status {
		t.Errorf("result %d = %+v, want %+v", i, got, want)

		return
	}

	if want.code != 0 && (got.Error == nil || got.Error.Code != want.code) {
		t.Errorf("result %d has error %+v, want status %d", i, got.Error, want.code)
	}
}

func TestBulkAppliesEachItemOnItsOwn(t *testing.T) {
	t.Parallel()

	// The caller manages net but only reads app.
	r := newRig(t, "namespace:read acme", "unit:read "+netObject, "unit:manage "+netObject,
		"unit:read "+appObject, "namespace:use-git-host-connection acme")

	body := fmt.Sprintf(
		`{"units":[{"id":%q,"version":0},{"id":%q,"version":0},{"id":%q,"version":0},{"id":"nope","version":0},{"id":%q,"version":4}],"settings":%s}`,
		netID,
		appID,
		otherID,
		netID,
		validBody,
	)

	rec := r.call(t, http.MethodPost, bulkPath, body, nil)
	wantStatus(t, rec, http.StatusOK, "")

	var out bulkOut
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || len(out.Results) != 5 {
		t.Fatalf("answer = %s, %v", rec.Body.String(), err)
	}

	want := []bulkWant{
		{netID, "ok", 0},
		{appID, "error", http.StatusForbidden},
		{otherID, "error", http.StatusNotFound},
		{"nope", "error", http.StatusNotFound},
		{netID, "error", http.StatusPreconditionFailed},
	}

	for i := range want {
		checkBulkItem(t, i, &out.Results[i], want[i])
	}

	if out.Results[0].Version != 1 || r.store.written() != 1 {
		t.Fatalf("version %d with %d writes, want 1 and 1", out.Results[0].Version, r.store.written())
	}

	if got := r.audit.denied(); len(got) != 1 || got[0].Action != "unit:manage" {
		t.Fatalf("denial entries = %+v, want one for the unit that the caller cannot manage", got)
	}
}

func TestBulkRefusesASizeOutsideTheLimit(t *testing.T) {
	t.Parallel()

	r := newRig(t, fullAccess()...)

	units := make([]string, 101)
	for i := range units {
		units[i] = fmt.Sprintf(`{"id":"ws-%d","version":0}`, i)
	}

	for name, body := range map[string]string{
		"no unit":       `{"units":[],"settings":` + validBody + `}`,
		"too many":      `{"units":[` + strings.Join(units, ",") + `],"settings":` + validBody + `}`,
		"missing units": `{"settings":` + validBody + `}`,
	} {
		wantStatus(
			t,
			r.call(t, http.MethodPost, bulkPath, body, nil),
			http.StatusBadRequest,
			errcode.UnitSettingsBulkSize,
		)

		_ = name
	}

	wantStatus(t, r.call(t, http.MethodPost, bulkPath, `{"units":[{"id":"`+netID+`","version":0}]}`, nil),
		http.StatusBadRequest, errcode.RequestBodyInvalid)
}

func TestBulkRefusesAnInvalidBodyForEachUnit(t *testing.T) {
	t.Parallel()

	r := newRig(t, fullAccess()...)
	body := `{"units":[{"id":"` + netID + `","version":0}],"settings":{"codeLocation":{"directory":"../x"}}}`

	rec := r.call(t, http.MethodPost, bulkPath, body, nil)
	wantStatus(t, rec, http.StatusOK, "")

	var out bulkOut
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || out.Results[0].Error == nil ||
		out.Results[0].Error.ErrorCode != errcode.UnitSettingsInvalid {
		t.Fatalf("answer = %s, %v", rec.Body.String(), err)
	}
}
