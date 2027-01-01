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
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// ifMatch returns the header map of a write over version v.
func ifMatch(v string) map[string]string { return map[string]string{"If-Match": v} }

// withoutUse returns the checks of fullAccess without the use action on the
// Git host connections of acme.
func withoutUse() []string {
	return slices.DeleteFunc(slices.Clone(fullAccess()), func(h string) bool {
		return h == "namespace:use-git-host-connection acme"
	})
}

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

	read := r.call(t, http.MethodGet, settingsPath, "", nil)
	for _, response := range []*httptest.ResponseRecorder{rec, read} {
		if !strings.Contains(response.Body.String(), `"approvalNotice":""`) {
			t.Errorf("settings without profiles = %s, want no approval notice", response.Body.String())
		}
	}

	a := decode(t, read)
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

	defaultsBody := poolDefaults(poolJobs)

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

	// A write that names no connection, repository or branch needs no such
	// action.
	pool := `{"pool":"` + poolJobs + `"}`
	wantStatus(t, r.call(t, http.MethodPut, settingsPath, pool, ifMatch(`"0"`)), http.StatusOK, "")
}

// putUseRefusalCase is one write of the repository that needs the use action.
type putUseRefusalCase struct {
	name, method, path, body string
	header                   map[string]string
	status                   int
}

// TestPutOfARepositoryNeedsTheUseAction proves that a caller without the use
// action cannot choose what the default connection reads: with and without a
// key, and in a bulk call.
func TestPutOfARepositoryNeedsTheUseAction(t *testing.T) {
	t.Parallel()

	const body = `{"codeLocation":{"repository":"acme/secrets"}}`

	cases := []putUseRefusalCase{
		{"with no key", http.MethodPut, settingsPath, body, ifMatch(`"0"`), http.StatusForbidden},
		{"with a key", http.MethodPut, settingsPath, body, keyedHeader("repo-1", `"0"`), http.StatusForbidden},
		{"in a bulk call", http.MethodPost, bulkPath, bulkBody(body), nil, http.StatusOK},
		{
			"in a bulk call with a key", http.MethodPost, bulkPath, bulkBody(body),
			map[string]string{"Idempotency-Key": "repo-2"},
			http.StatusOK,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			runPutUseRefusal(t, tc)
		})
	}
}

// runPutUseRefusal sends one write without the use action and checks the
// refusal, the denial entry and that the store did not change.
func runPutUseRefusal(t *testing.T, tc putUseRefusalCase) {
	t.Helper()

	r := newRig(t, slices.DeleteFunc(fullAccess(), func(h string) bool {
		return h == "namespace:use-git-host-connection acme"
	})...)

	rec := r.call(t, tc.method, tc.path, tc.body, tc.header)
	if tc.method == http.MethodPost {
		checkBulkUseRefusal(t, rec, []string{netID, appID}, "for the field codeLocation.repository")
	} else {
		wantStatus(t, rec, tc.status, "")
	}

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
}

// checkBulkUseRefusal checks the per-item answer of a bulk call whose items are
// refused for the use action. Each item has status error, code 403,
// access.denied and a message that names field, the missing action and who can
// grant it, and names no namespace.
func checkBulkUseRefusal(t *testing.T, rec *httptest.ResponseRecorder, ids []string, field string) {
	t.Helper()

	wantStatus(t, rec, http.StatusOK, "")

	var out bulkOut
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || len(out.Results) != len(ids) {
		t.Fatalf("bulk answer = %s, %v; want %d results", rec.Body.String(), err, len(ids))
	}

	for i, id := range ids {
		got := out.Results[i]
		checkBulkItem(t, i, &got, bulkWant{id, "error", http.StatusForbidden})

		if got.Error == nil || got.Error.ErrorCode != errcode.AccessDenied {
			t.Errorf("result %d = %+v, want access.denied", i, got)

			continue
		}

		for _, want := range []string{
			"you need the action namespace:use-git-host-connection on this namespace",
			field, "ask a person with the action namespace:manage-access on the namespace",
		} {
			if !strings.Contains(got.Error.Message, want) {
				t.Errorf("result %d (%s): message = %q, want %q", i, id, got.Error.Message, want)
			}
		}

		if strings.Contains(got.Error.Message, `namespace:acme`) {
			t.Errorf("result %d (%s): message = %q, want no name of the object", i, id, got.Error.Message)
		}
	}
}

// TestBulkRefusesOnlyTheItemThatChangesTheCodeLocation proves the per-item
// contract of a bulk call: an item that keeps the repository answers ok at 200,
// and an item that changes it answers 403 with access.denied and writes nothing.
func TestBulkRefusesOnlyTheItemThatChangesTheCodeLocation(t *testing.T) {
	t.Parallel()

	r := newRig(t, fullAccess()...)
	const kept = `{"codeLocation":{"repository":"acme/infra"}}`
	wantStatus(t, r.call(t, http.MethodPut, settingsPath, kept, ifMatch(`"0"`)), http.StatusOK, "")
	r.authz.revoke("namespace:use-git-host-connection acme")
	before := r.store.written()

	body := `{"units":[{"id":"` + netID + `","version":1},{"id":"` + appID +
		`","version":0}],"settings":` + kept + `}`
	rec := r.call(t, http.MethodPost, bulkPath, body, nil)
	wantStatus(t, rec, http.StatusOK, "")

	var out bulkOut
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || len(out.Results) != 2 {
		t.Fatalf("bulk answer = %s, %v", rec.Body.String(), err)
	}

	checkBulkItem(t, 0, &out.Results[0], bulkWant{netID, "ok", 0})
	if out.Results[0].Version != 2 || out.Results[0].Error != nil {
		t.Fatalf("result 0 = %+v, want ok at version 2", out.Results[0])
	}

	checkBulkItem(t, 1, &out.Results[1], bulkWant{appID, "error", http.StatusForbidden})
	if out.Results[1].Error == nil || out.Results[1].Error.ErrorCode != errcode.AccessDenied ||
		!strings.Contains(out.Results[1].Error.Message, "for the field codeLocation.repository") {
		t.Fatalf("result 1 = %+v, want 403 access.denied with the repository field", out.Results[1])
	}

	if r.store.written() != before+1 {
		t.Fatalf("the bulk call wrote %d times, want 1", r.store.written()-before)
	}

	got := r.audit.denied()
	if len(got) != 1 || got[0].Action != string(identity.ActionNamespaceUseGitHostConnection) {
		t.Fatalf("denial entries = %+v, want one for the refused item", got)
	}
}

// TestRefusedCodeLocationNamesWhoCanGrant proves that the refusal names the
// missing action, the field that triggered it and the action of a person who
// can grant it, for one unit and for an item of a bulk call, for each of the
// three code location fields. It names no namespace. The refusal of another
// action keeps the shared text.
func TestRefusedCodeLocationNamesWhoCanGrant(t *testing.T) {
	t.Parallel()

	const (
		repository = `{"codeLocation":{"repository":"acme/secrets"}}`
		connection = `{"codeLocation":{"connection":"` + connRW + `"}}`
		branch     = `{"codeLocation":{"ref":"release"}}`
		repoField  = "for the field codeLocation.repository"
		connField  = "for the field codeLocation.connection"
		refField   = "for the field codeLocation.ref"
	)

	for name, tc := range map[string]struct {
		method, path, body, held string
		header                   map[string]string
		field                    string
	}{
		"a repository": {
			http.MethodPut, settingsPath, repository, "namespace:use-git-host-connection acme",
			ifMatch(`"0"`), repoField,
		},
		"a connection": {
			http.MethodPut, settingsPath, connection, "namespace:use-git-host-connection acme",
			ifMatch(`"0"`), connField,
		},
		"a branch-only change": {
			http.MethodPut, settingsPath, branch, "namespace:use-git-host-connection acme",
			ifMatch(`"0"`), refField,
		},
		"a bulk call of a repository": {
			http.MethodPost, bulkPath, bulkBody(repository), "namespace:use-git-host-connection acme",
			nil, repoField,
		},
		"a bulk call of a connection": {
			http.MethodPost, bulkPath, bulkBody(connection), "namespace:use-git-host-connection acme",
			nil, connField,
		},
		"a bulk call of a branch": {
			http.MethodPost, bulkPath, bulkBody(branch), "namespace:use-git-host-connection acme",
			nil, refField,
		},
		"another action": {
			http.MethodPut, settingsPath, stepsBody, "unit:define-steps " + netObject,
			ifMatch(`"0"`), "",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			r := newRig(t, slices.DeleteFunc(fullAccess(), func(h string) bool { return h == tc.held })...)
			rec := r.call(t, tc.method, tc.path, tc.body, tc.header)
			if tc.method == http.MethodPost {
				checkBulkUseRefusal(t, rec, []string{netID, appID}, tc.field)
				return
			}

			checkRefusalAnswer(t, rec.Body.String(), tc.field)
		})
	}
}

// checkRefusalAnswer checks the text of a refusal of the use action or of
// another action. field is empty for another action.
func checkRefusalAnswer(t *testing.T, got, field string) {
	t.Helper()

	const (
		missing = "you need the action namespace:use-git-host-connection on this namespace"
		grant   = "ask a person with the action namespace:manage-access on the namespace"
	)

	help := field != ""

	if !strings.Contains(got, "access.denied") {
		t.Fatalf("answer = %s, want a denial", got)
	}

	if strings.Contains(got, missing) != help || strings.Contains(got, grant) != help {
		t.Errorf("answer = %s, want the help: %t", got, help)
	}

	if field != "" && !strings.Contains(got, field) {
		t.Errorf("answer = %s, want the field %q", got, field)
	}

	if !help && strings.Contains(got, "for the field ") {
		t.Errorf("answer = %s, want no field of the connection", got)
	}

	if strings.Contains(got, `namespace:acme`) {
		t.Errorf("answer = %s, want no name of the object", got)
	}
}

// codeLocationRefusal is one refusal of a code location change at the route.
type codeLocationRefusal struct {
	name               string
	withoutConnections bool
	setupBody          string
	body               string
	key                string
	fields             string
}

// codeLocationRefusalCases holds every mutation of the code location that needs
// the use action: each of the three fields, set, change and clear, a namespace
// with no default connection, and a body with a key.
func codeLocationRefusalCases() []codeLocationRefusal {
	const (
		unavailable = "gitconn-0000000000000000000000000000ffff"
		connBody    = `{"codeLocation":{"connection":"` + connRW + `"}}`
		repoBody    = `{"codeLocation":{"repository":"acme/secrets"}}`
		refBody     = `{"codeLocation":{"ref":"release"}}`
		full        = `{"codeLocation":{"connection":"` + connRW + `","repository":"acme/infra","ref":"main"}}`
		branch      = `{"codeLocation":{"repository":"acme/infra","ref":"main"}}`
	)

	return []codeLocationRefusal{
		{
			name: "repository with no default connection", withoutConnections: true, setupBody: "",
			body: repoBody, key: "", fields: "for the field codeLocation.repository",
		},
		{
			name: "sets a repository", withoutConnections: false, setupBody: "", body: repoBody,
			key: "", fields: "for the field codeLocation.repository",
		},
		{
			name: "changes the repository", withoutConnections: false,
			setupBody: `{"codeLocation":{"repository":"acme/infra"}}`, body: repoBody,
			key: "", fields: "for the field codeLocation.repository",
		},
		{
			name: "clears the repository", withoutConnections: false,
			setupBody: `{"codeLocation":{"repository":"acme/infra"}}`, body: `{}`,
			key: "", fields: "for the field codeLocation.repository",
		},
		{
			name: "sets a connection", withoutConnections: false, setupBody: "", body: connBody,
			key: "", fields: "for the field codeLocation.connection",
		},
		{
			name: "changes to an unavailable connection", withoutConnections: false, setupBody: full,
			body: `{"codeLocation":{"connection":"` + unavailable + `","repository":"acme/infra","ref":"main"}}`,
			key:  "", fields: "for the field codeLocation.connection",
		},
		{
			name: "clears the connection", withoutConnections: false, setupBody: full,
			body: `{"codeLocation":{"repository":"acme/infra","ref":"main"}}`,
			key:  "", fields: "for the field codeLocation.connection",
		},
		{
			name: "changes only the branch", withoutConnections: false, setupBody: branch,
			body: `{"codeLocation":{"repository":"acme/infra","ref":"release"}}`,
			key:  "", fields: "for the field codeLocation.ref",
		},
		{
			name: "clears the branch", withoutConnections: false, setupBody: branch,
			body: `{"codeLocation":{"repository":"acme/infra"}}`,
			key:  "", fields: "for the field codeLocation.ref",
		},
		{
			name: "changes the repository and the branch", withoutConnections: false, setupBody: branch,
			body: `{"codeLocation":{"repository":"acme/secrets","ref":"release"}}`,
			key:  "", fields: "for the fields codeLocation.repository, codeLocation.ref",
		},
		{
			name: "changes the repository and clears the branch", withoutConnections: false, setupBody: branch,
			body: `{"codeLocation":{"repository":"acme/secrets"}}`,
			key:  "", fields: "for the fields codeLocation.repository, codeLocation.ref",
		},
		{
			name: "with a key names a repository", withoutConnections: false, setupBody: "", body: repoBody,
			key: "handler-repo", fields: "for the field codeLocation.repository",
		},
		{
			name: "with a key names a connection", withoutConnections: false, setupBody: "", body: connBody,
			key: "handler-conn", fields: "for the field codeLocation.connection",
		},
		{
			name: "with a key names a branch", withoutConnections: false, setupBody: "", body: refBody,
			key: "handler-ref", fields: "for the field codeLocation.ref",
		},
	}
}

// newCodeLocationRig returns the rig of the route tests with the authorizer of
// the service controlled by serviceAuthorizer.
func newCodeLocationRig(
	t *testing.T, withoutConnections bool, serviceAuthorizer identity.Authorizer,
) *rig {
	t.Helper()

	return newRigFull(t, suggester{err: nil}, rigOptions{
		withoutReplayRecords: false, serviceAuthorizer: serviceAuthorizer, preMergeApply: false,
		collection: nil, withoutCollections: false, withoutConnections: withoutConnections,
	}, fullAccess()...)
}

// checkUseRefusal checks the answer of a refusal of the use action.
func checkUseRefusal(t *testing.T, rec *httptest.ResponseRecorder, fields, unavailable string) {
	t.Helper()

	wantStatus(t, rec, http.StatusForbidden, "")

	got := rec.Body.String()
	for _, want := range []string{
		"access.denied", "you need the action namespace:use-git-host-connection on this namespace",
		fields, "ask a person with the action namespace:manage-access on the namespace",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("answer = %s, want %q", got, want)
		}
	}

	if unavailable != "" && strings.Contains(got, unavailable) {
		t.Errorf("answer = %s, want no connection name", got)
	}

	if strings.Contains(got, `namespace:acme`) {
		t.Errorf("answer = %s, want no name of the object", got)
	}
}

// checkUseDenialEntries checks the audit entries of a refusal of the use action
// and that none names the unavailable connection.
func checkUseDenialEntries(t *testing.T, entries []audit.Entry, unavailable string) {
	t.Helper()

	if len(entries) == 0 {
		t.Fatal("no denial entry")
	}

	for i := range entries {
		if entries[i].Action != string(identity.ActionNamespaceUseGitHostConnection) {
			t.Errorf("entry %d = %+v, want the denial of the use action", i, entries[i])
		}

		if unavailable != "" && strings.Contains(fmt.Sprintf("%+v", entries[i]), unavailable) {
			t.Errorf("entry %d names the connection: %+v", i, entries[i])
		}
	}
}

// TestHandlerRefusesCodeLocationChangesWithoutTheUseAction proves the layer of
// the route: with the service allowed, the route refuses each change of the
// repository, the connection or the branch and writes nothing. It names the
// field that triggered the refusal and the action that helps, and never names
// the unavailable connection of the body.
//
// Removal test: remove the call of authorizeExtra in replace, and the write
// reaches the store and answers 200.
func TestHandlerRefusesCodeLocationChangesWithoutTheUseAction(t *testing.T) {
	t.Parallel()

	const unavailable = "gitconn-0000000000000000000000000000ffff"

	for _, tc := range codeLocationRefusalCases() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			r := newCodeLocationRig(t, tc.withoutConnections, allowAll{})

			version := `"0"`
			if tc.setupBody != "" {
				wantStatus(t, r.call(t, http.MethodPut, settingsPath, tc.setupBody, ifMatch(version)),
					http.StatusOK, "")
				version = `"1"`
			}

			r.authz.revoke("namespace:use-git-host-connection acme")
			before := r.store.written()

			header := ifMatch(version)
			if tc.key != "" {
				header = keyedHeader(tc.key, version)
			}

			rec := r.call(t, http.MethodPut, settingsPath, tc.body, header)
			checkUseRefusal(t, rec, tc.fields, unavailable)

			if r.store.written() != before {
				t.Fatalf("a refused write changed the store: %d writes, want %d", r.store.written(), before)
			}

			checkUseDenialEntries(t, r.audit.denied(), unavailable)
		})
	}
}

// TestHandlerKeepsCodeLocationNeedsNoUseAction proves the layer of the route:
// with the service allowed and the use action revoked, a write that keeps the
// connection, repository and branch succeeds.
func TestHandlerKeepsCodeLocationNeedsNoUseAction(t *testing.T) {
	t.Parallel()

	const first = `{"codeLocation":{"connection":"` + connRW + `","repository":"acme/infra","ref":"main"}}`

	r := newCodeLocationRig(t, false, allowAll{})

	wantStatus(t, r.call(t, http.MethodPut, settingsPath, first, ifMatch(`"0"`)), http.StatusOK, "")
	r.authz.revoke("namespace:use-git-host-connection acme")

	kept := `{"pool":"` + poolJobs + `","codeLocation":{"connection":"` + connRW +
		`","repository":"acme/infra","ref":"main","directory":"stacks/net"}}`
	wantStatus(t, r.call(t, http.MethodPut, settingsPath, kept, ifMatch(`"1"`)), http.StatusOK, "")
	wantStatus(t, r.call(t, http.MethodPut, settingsPath, kept, ifMatch(`"2"`)), http.StatusOK, "")

	// With a key, a body that names none of the three fields needs no action.
	fresh := newRig(t, withoutUse()...)
	wantStatus(t, fresh.call(t, http.MethodPut, settingsPath, `{"pool":"`+poolJobs+`"}`,
		keyedHeader("pool-only", `"0"`)), http.StatusOK, "")
}

// TestUnavailableConnectionNameIsNotDisclosed proves that a refusal of the use
// action and the refusal of a connection that does not exist never name the
// connection ID of the body. The first runs the guard of the route, the second
// runs the guard of the service; the last holds the action and reaches the
// check of the reference.
func TestUnavailableConnectionNameIsNotDisclosed(t *testing.T) {
	t.Parallel()

	const unavailable = "gitconn-0000000000000000000000000000ffff"
	body := `{"codeLocation":{"connection":"` + unavailable + `"}}`

	t.Run("route guard", func(t *testing.T) {
		t.Parallel()
		testUnavailableRouteGuard(t, body, unavailable)
	})

	t.Run("service guard", func(t *testing.T) {
		t.Parallel()
		testUnavailableServiceGuard(t, body, unavailable)
	})

	t.Run("with the action", func(t *testing.T) {
		t.Parallel()
		testUnavailableWithTheAction(t, body, unavailable)
	})
}

// testUnavailableRouteGuard sends the unavailable connection without the use
// action, so the guard of the route refuses it.
func testUnavailableRouteGuard(t *testing.T, body, unavailable string) {
	t.Helper()

	r := newCodeLocationRig(t, false, allowAll{})
	r.authz.revoke("namespace:use-git-host-connection acme")

	rec := r.call(t, http.MethodPut, settingsPath, body, ifMatch(`"0"`))
	checkUseRefusal(t, rec, "for the field codeLocation.connection", unavailable)

	if r.store.written() != 0 {
		t.Fatal("a refused write changed the store")
	}
}

// testUnavailableServiceGuard lets the route pass and makes the guard of the
// service refuse the unavailable connection.
func testUnavailableServiceGuard(t *testing.T, body, unavailable string) {
	t.Helper()

	r := newCodeLocationRig(t, false, newAuthorizer(withoutUse()...))

	rec := r.call(t, http.MethodPut, settingsPath, body, ifMatch(`"0"`))
	checkUseRefusal(t, rec, "for the field codeLocation.connection", unavailable)

	if len(r.audit.denied()) == 0 {
		t.Fatal("no denial entry for the refusal of the service")
	}

	if r.store.written() != 0 {
		t.Fatal("a refused write changed the store")
	}
}

// testUnavailableWithTheAction holds the use action, so the check of the
// reference refuses the unavailable connection and names no connection.
func testUnavailableWithTheAction(t *testing.T, body, unavailable string) {
	t.Helper()

	r := newRig(t, fullAccess()...)
	rec := r.call(t, http.MethodPut, settingsPath, body, ifMatch(`"0"`))
	wantStatus(t, rec, http.StatusUnprocessableEntity, errcode.UnitSettingsConnectionUnknown)

	if strings.Contains(rec.Body.String(), unavailable) {
		t.Fatalf("answer = %s, want no connection name", rec.Body)
	}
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

// TestHandlerRefusesResetOfCustomCodeLocationWithoutTheUseAction proves the
// route layer of reset: with the service allowed, the route refuses a DELETE of
// a record that names a connection, a repository or a branch, names the fields
// and keeps the record. A keyed DELETE takes the same path.
//
// Removal test: remove the call of authorizeExtra in resetSettings, and the
// record is deleted.
func TestHandlerRefusesResetOfCustomCodeLocationWithoutTheUseAction(t *testing.T) {
	t.Parallel()

	const (
		connBody = `{"codeLocation":{"connection":"` + connRW + `"}}`
		allBody  = `{"codeLocation":{"connection":"` + connRW + `","repository":"acme/infra","ref":"main"}}`
	)

	cases := []struct {
		name      string
		setupBody string
		fields    string
		key       string
	}{
		{
			name: "connection", setupBody: connBody,
			fields: "for the field codeLocation.connection", key: "",
		},
		{
			name: "repository and branch", setupBody: validBody,
			fields: "for the fields codeLocation.repository, codeLocation.ref", key: "",
		},
		{
			name: "all three", setupBody: allBody,
			fields: "for the fields codeLocation.connection, codeLocation.repository, codeLocation.ref", key: "",
		},
		{
			name: "with a key", setupBody: validBody,
			fields: "for the fields codeLocation.repository, codeLocation.ref", key: "reset-custom",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			r := newCodeLocationRig(t, false, allowAll{})
			wantStatus(t, r.call(t, http.MethodPut, settingsPath, tc.setupBody, ifMatch(`"0"`)), http.StatusOK, "")
			r.authz.revoke("namespace:use-git-host-connection acme")
			before := r.store.written()

			header := ifMatch(`"1"`)
			if tc.key != "" {
				header = keyedHeader(tc.key, `"1"`)
			}

			rec := r.call(t, http.MethodDelete, settingsPath, "", header)
			checkUseRefusal(t, rec, tc.fields, connRW)

			if r.store.written() != before {
				t.Fatalf("a refused reset changed the store: %d writes, want %d", r.store.written(), before)
			}

			checkUseDenialEntries(t, r.audit.denied(), connRW)
		})
	}
}

// TestHandlerResetUsesTheServiceGuard proves the service layer through the
// route: when the route allows the caller, the service refuses the reset of a
// record with a custom connection, repository or branch and writes nothing.
func TestHandlerResetUsesTheServiceGuard(t *testing.T) {
	t.Parallel()

	serviceAuthz := newAuthorizer(fullAccess()...)
	r := newCodeLocationRig(t, false, serviceAuthz)

	body := `{"codeLocation":{"connection":"` + connRW + `","repository":"acme/infra","ref":"main"}}`
	wantStatus(t, r.call(t, http.MethodPut, settingsPath, body, ifMatch(`"0"`)), http.StatusOK, "")
	serviceAuthz.revoke("namespace:use-git-host-connection acme")
	before := r.store.written()

	rec := r.call(t, http.MethodDelete, settingsPath, "", ifMatch(`"1"`))
	checkUseRefusal(t, rec,
		"for the fields codeLocation.connection, codeLocation.repository, codeLocation.ref", connRW)

	if r.store.written() != before {
		t.Fatalf("a refused reset changed the store: %d writes, want %d", r.store.written(), before)
	}

	checkUseDenialEntries(t, r.audit.denied(), connRW)
}

// TestHandlerAllowsResetWithoutCustomCodeLocation proves the route layer: with
// the service allowed and the use action revoked, a DELETE of a record that
// names no connection, repository or branch succeeds.
func TestHandlerAllowsResetWithoutCustomCodeLocation(t *testing.T) {
	t.Parallel()

	r := newCodeLocationRig(t, false, allowAll{})
	body := `{"pool":"` + poolJobs + `","codeLocation":{"directory":"stacks/net"}}`
	wantStatus(t, r.call(t, http.MethodPut, settingsPath, body, ifMatch(`"0"`)), http.StatusOK, "")
	r.authz.revoke("namespace:use-git-host-connection acme")

	wantStatus(t, r.call(t, http.MethodDelete, settingsPath, "", ifMatch(`"1"`)), http.StatusNoContent, "")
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

// poolDefaults is a body of the unit defaults with a pool and no apply timing.
func poolDefaults(pool string) string {
	return `{"pool":"` + pool + `","applyTiming":{"value":"","allowOverride":true}}`
}

// TestUnitDefaultsNeedEachDefault sends bodies that would clear a default without notice.
func TestUnitDefaultsNeedEachDefault(t *testing.T) {
	t.Parallel()

	r := newRig(t, fullAccess()...)

	set := `{"pool":"` + poolJobs + `","applyTiming":{"value":"post-merge","allowOverride":false}}`
	wantStatus(t, r.call(t, http.MethodPut, defaultsPath, set, ifMatch(`"0"`)), http.StatusOK, "")

	for _, body := range []string{
		`{}`,
		`{"pool":""}`,
		`{"applyTiming":{"value":"","allowOverride":true}}`,
		`{"pool":"","applyTiming":{}}`,
		`{"pool":"","applyTiming":null}`,
		`{"pool":"","applyTiming":{"value":null,"allowOverride":true}}`,
		`{"pool":"","applyTiming":{"value":""}}`,
		`{"pool":"","applyTiming":{"value":"","allowOverride":null}}`,
		`{"pool":"","applyTiming":{"allowOverride":true}}`,
		`{"pool":null,"applyTiming":{"value":"","allowOverride":true}}`,
	} {
		rec := r.call(t, http.MethodPut, defaultsPath, body, ifMatch(`"1"`))
		wantStatus(t, rec, http.StatusBadRequest, errcode.UnitSettingsInvalid)

		if !strings.Contains(rec.Body.String(), "send pool, applyTiming.value and applyTiming.allowOverride") {
			t.Fatalf("refusal of %s = %s, want the names of the fields", body, rec.Body.String())
		}
	}

	wrongType := `{"pool":"","applyTiming":{"value":"","allowOverride":"no"}}`
	wantStatus(t, r.call(t, http.MethodPut, defaultsPath, wrongType, ifMatch(`"1"`)), http.StatusBadRequest,
		errcode.RequestBodyInvalid)

	kept := r.call(t, http.MethodGet, defaultsPath, "", nil).Body.String()
	if !strings.Contains(kept, `"applyTiming":{"value":"post-merge","allowOverride":false}`) ||
		!strings.Contains(kept, poolJobs) {
		t.Fatalf("defaults after the refusals = %s, want no change", kept)
	}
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
		r.call(t, http.MethodPut, defaultsPath, poolDefaults(poolJobs), nil),
		http.StatusPreconditionRequired,
		"",
	)
	wantStatus(t, r.call(t, http.MethodPut, defaultsPath, poolDefaults("rp-nope"), ifMatch(`"0"`)),
		http.StatusUnprocessableEntity, errcode.UnitSettingsPoolUnknown)
	wantStatus(t, r.call(t, http.MethodPut, defaultsPath, poolDefaults(poolJobs), ifMatch(`"0"`)), http.StatusOK, "")
	wantStatus(
		t,
		r.call(t, http.MethodPut, defaultsPath, poolDefaults(""), ifMatch(`"0"`)),
		http.StatusPreconditionFailed,
		"",
	)

	// The unit now takes the pool from the namespace and says so.
	a := decode(t, r.call(t, http.MethodGet, settingsPath, "", nil))
	if a.Effective["pool"].Origin != "namespace-default" {
		t.Fatalf("origin of the pool = %q, want namespace-default", a.Effective["pool"].Origin)
	}
}

// TestApplyTiming sets the timing of the namespace, overrides it in a unit, and then
// forbids overrides. The server of this test can apply before the merge.
func TestApplyTiming(t *testing.T) {
	t.Parallel()

	const (
		open      = `{"pool":"","applyTiming":{"value":"post-merge","allowOverride":true}}`
		forbidden = `{"pool":"","applyTiming":{"value":"post-merge","allowOverride":false}}`
		early     = `{"applyTiming":"pre-merge"}`
	)

	r := newRigFull(
		t,
		suggester{err: nil},
		rigOptions{
			withoutReplayRecords: false,
			serviceAuthorizer:    nil,
			preMergeApply:        true,
			collection:           nil,
			withoutCollections:   false,
			withoutConnections:   false,
		},
		fullAccess()...,
	)

	timing := func(want, origin string) {
		t.Helper()

		got := decode(t, r.call(t, http.MethodGet, settingsPath, "", nil)).Effective["applyTiming"]
		if got.Value != want || got.Origin != origin {
			t.Fatalf("effective apply timing = %+v, want %s from %s", got, want, origin)
		}
	}

	timing("post-merge", "built-in-default")

	for _, bad := range []string{
		`{"pool":"","applyTiming":{"value":"later","allowOverride":true}}`,
		`{"pool":"","applyTiming":{"value":"","allowOverride":false}}`,
	} {
		wantStatus(t, r.call(t, http.MethodPut, defaultsPath, bad, ifMatch(`"0"`)), http.StatusBadRequest,
			errcode.UnitSettingsInvalid)
	}

	wantStatus(t, r.call(t, http.MethodPut, settingsPath, `{"applyTiming":"later"}`, ifMatch(`"0"`)),
		http.StatusBadRequest, errcode.UnitSettingsInvalid)

	rec := r.call(t, http.MethodPut, defaultsPath, open, ifMatch(`"0"`))
	wantStatus(t, rec, http.StatusOK, "")

	if body := rec.Body.String(); !strings.Contains(body, `"applyTiming":{"value":"post-merge","allowOverride":true}`) {
		t.Fatalf("answer = %s, want the effective flag", body)
	}

	timing("post-merge", "namespace-default")
	wantStatus(t, r.call(t, http.MethodPut, settingsPath, early, ifMatch(`"0"`)), http.StatusOK, "")
	timing("pre-merge", "unit")

	wantStatus(t, r.call(t, http.MethodPut, defaultsPath, forbidden, ifMatch(`"1"`)), http.StatusOK, "")
	timing("post-merge", "namespace-default")

	// The record keeps its value, the answer shows it, and a write of another field can
	// keep it. After the record has no value, a new value that differs is refused.
	stored := func() {
		t.Helper()

		body := r.call(t, http.MethodGet, settingsPath, "", nil).Body.String()
		if !strings.Contains(body, `"applyTiming":"pre-merge"`) {
			t.Fatalf("settings = %s, want the stored apply timing of the unit", body)
		}
	}

	stored()
	wantStatus(t, r.call(t, http.MethodPut, settingsPath,
		`{"applyTiming":"pre-merge","reviewRequests":{"enabled":true}}`, ifMatch(`"1"`)), http.StatusOK, "")
	stored()
	wantStatus(t, r.call(t, http.MethodPut, settingsPath, `{}`, ifMatch(`"2"`)), http.StatusOK, "")

	refused := r.call(t, http.MethodPut, settingsPath, early, ifMatch(`"3"`))
	wantStatus(t, refused, http.StatusConflict, errcode.UnitSettingsApplyTimingForbidden)

	if !strings.Contains(refused.Body.String(), "namespace-default") {
		t.Fatalf("refusal = %s, want the level that forbids", refused.Body.String())
	}
}

// TestApplyTimingThatHasNoEffectIsRefused checks each write on a server that cannot
// apply before the merge. A refused write changes nothing.
func TestApplyTimingThatHasNoEffectIsRefused(t *testing.T) {
	t.Parallel()

	r := newRig(t, fullAccess()...)

	wantStatus(t, r.call(t, http.MethodPut, settingsPath, `{"applyTiming":"pre-merge"}`, ifMatch(`"0"`)),
		http.StatusUnprocessableEntity, errcode.UnitSettingsApplyTimingUnavailable)
	wantStatus(t, r.call(
		t,
		http.MethodPut,
		defaultsPath,
		`{"pool":"","applyTiming":{"value":"pre-merge","allowOverride":true}}`,
		ifMatch(`"0"`),
	), http.StatusUnprocessableEntity,
		errcode.UnitSettingsApplyTimingUnavailable)

	read := decode(t, r.call(t, http.MethodGet, settingsPath, "", nil))
	if got := read.Effective["applyTiming"]; got.Value != "post-merge" || got.Origin != "built-in-default" {
		t.Fatalf("effective apply timing after the refusals = %+v, want the built-in post-merge", got)
	}

	// The write of the default value passes at version 0, so no refused write was stored.
	wantStatus(t, r.call(t, http.MethodPut, defaultsPath,
		`{"pool":"","applyTiming":{"value":"post-merge","allowOverride":true}}`, ifMatch(`"0"`)), http.StatusOK, "")
	wantStatus(t, r.call(t, http.MethodPut, settingsPath, `{"applyTiming":"post-merge"}`, ifMatch(`"0"`)),
		http.StatusOK, "")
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
	Message   string `json:"message"`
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
