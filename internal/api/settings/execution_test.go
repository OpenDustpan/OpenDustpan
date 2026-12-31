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
)

const (
	executionPath = settingsPath + "/execution"
	fromProfile   = `{"execution":{"source":"profile","profile":"` + profileOne + `"}}`
	fromDefault   = `{"execution":{"source":"default"}}`
)

// executionAnswer decodes GET .../settings/execution.
type executionAnswer struct {
	Source         string         `json:"source"`
	Profile        string         `json:"profile"`
	Revision       int            `json:"revision"`
	RevisionOrigin string         `json:"revisionOrigin"`
	Digest         string         `json:"digest"`
	Refusal        *refusalAnswer `json:"refusal"`
	Block          *blockAnswer   `json:"block"`
	BlockWithheld  bool           `json:"blockWithheld"`
}

type refusalAnswer struct {
	Reason  string `json:"reason"`
	Message string `json:"message"`
}

type blockAnswer struct {
	Image           string                     `json:"image"`
	Commands        map[string]json.RawMessage `json:"commands"`
	TimeoutsSeconds map[string]int64           `json:"timeoutsSeconds"`
}

func readExecution(t *testing.T, rec *httptest.ResponseRecorder) executionAnswer {
	t.Helper()

	wantStatus(t, rec, http.StatusOK, "")

	var out executionAnswer
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}

	return out
}

// TestExecutionOfTheDefault reads a unit with no settings.
func TestExecutionOfTheDefault(t *testing.T) {
	t.Parallel()

	r := newRig(t, fullAccess()...)

	got := readExecution(t, r.call(t, http.MethodGet, executionPath, "", nil))
	if got.Source != "default" || got.Profile != "" || got.Revision != 0 || got.RevisionOrigin != "" ||
		got.Refusal != nil || got.Block != nil || got.BlockWithheld {
		t.Errorf("answer = %+v, want the default alone", got)
	}
}

// TestExecutionOfAProfile reads a unit that selects a profile. The answer has the revision,
// where it comes from and the block.
func TestExecutionOfAProfile(t *testing.T) {
	t.Parallel()

	r := newRig(t, fullAccess()...)
	wantStatus(t, r.call(t, http.MethodPut, settingsPath, fromProfile, ifMatch(`"0"`)), http.StatusOK, "")

	got := readExecution(t, r.call(t, http.MethodGet, executionPath, "", nil))
	if got.Source != "profile" || got.Profile != profileOne || got.Revision != 4 ||
		got.RevisionOrigin != "newest-revision" || !strings.HasPrefix(got.Digest, "sha256:") || got.Refusal != nil {
		t.Errorf("answer = %+v", got)
	}

	if got.Block == nil || len(got.Block.Commands) != 1 || got.Block.TimeoutsSeconds["plan"] != 5400 ||
		!strings.Contains(string(got.Block.Commands["plan"]), "SECRETARG") {
		t.Errorf("block = %+v", got.Block)
	}

	checkUnitOrigin(t, r)
}

// checkUnitOrigin checks that the settings of the unit give the source and the profile.
func checkUnitOrigin(t *testing.T, r *rig) {
	t.Helper()

	a := decode(t, r.call(t, http.MethodGet, settingsPath, "", nil))
	if a.Effective["executionSource"].Origin != "unit" || a.Effective["executionProfile"].Origin != "unit" {
		t.Errorf("effective = %+v", a.Effective)
	}
}

// TestExecutionWithholdsTheBlock reads the settings of a unit without profile:read. The
// answer has no content of the block, says so, and writes no denied entry.
func TestExecutionWithholdsTheBlock(t *testing.T) {
	t.Parallel()

	r := newRig(t, fullAccess()...)
	wantStatus(t, r.call(t, http.MethodPut, settingsPath, fromProfile, ifMatch(`"0"`)), http.StatusOK, "")
	r.authz.revoke("profile:read profile/acme/" + profileOne)

	rec := r.call(t, http.MethodGet, executionPath, "", nil)

	got := readExecution(t, rec)
	if got.Block != nil || !got.BlockWithheld || got.Revision != 4 || strings.Contains(rec.Body.String(), "SECRETARG") {
		t.Errorf("answer = %s, want no block", rec.Body)
	}

	if n := len(r.audit.denied()); n != 0 {
		t.Errorf("the read wrote %d denied entries", n)
	}
}

// TestExecutionShowsTheRefusal reads a unit whose start the server refuses.
func TestExecutionShowsTheRefusal(t *testing.T) {
	t.Parallel()

	r := newRig(t, append(fullAccess(), "profile:read profile/acme/"+profileImage)...)
	body := strings.Replace(fromProfile, profileOne, profileImage, 1)
	wantStatus(t, r.call(t, http.MethodPut, settingsPath, body, ifMatch(`"0"`)), http.StatusOK, "")

	got := readExecution(t, r.call(t, http.MethodGet, executionPath, "", nil))
	if got.Refusal == nil || got.Refusal.Reason != "image-unsupported" ||
		!strings.Contains(got.Refusal.Message, "remove the image") || got.Block == nil || got.Block.Image == "" {
		t.Errorf("answer = %+v, want the refusal and the block", got)
	}
}

// sourceWrite is a write that changes the source of the execution settings.
type sourceWrite struct {
	// before is the stored body, or empty for none.
	before, method, path, body string
	header                     map[string]string
	// needs are the checks beyond unit:manage.
	needs []string
}

func sourceWrites() map[string]sourceWrite {
	steps := "unit:define-steps " + netObject
	read := "profile:read profile/acme/" + profileOne
	bulk := func(version int, settings string) string {
		return fmt.Sprintf(`{"units":[{"id":%q,"version":%d}],"settings":%s}`, netID, version, settings)
	}
	bulkPath := "/api/dustpan/v1/namespaces/acme/unit-settings/bulk-put"

	return map[string]sourceWrite{
		"put":       {"", http.MethodPut, settingsPath, fromProfile, ifMatch(`"0"`), []string{steps, read}},
		"put back":  {fromProfile, http.MethodPut, settingsPath, fromDefault, ifMatch(`"1"`), []string{steps}},
		"delete":    {fromProfile, http.MethodDelete, settingsPath, "", ifMatch(`"1"`), []string{steps}},
		"bulk":      {"", http.MethodPost, bulkPath, bulk(0, fromProfile), nil, []string{steps, read}},
		"bulk back": {fromProfile, http.MethodPost, bulkPath, bulk(1, fromDefault), nil, []string{steps}},
		"keyed put": {
			"", http.MethodPut, settingsPath, fromProfile, keyedHeader("k-1", `"0"`), []string{steps, read},
		},
		"keyed delete": {
			fromProfile, http.MethodDelete, settingsPath, "", keyedHeader("k-1", `"1"`), []string{steps},
		},
		"keyed bulk": {
			"", http.MethodPost, bulkPath, bulk(0, fromProfile),
			map[string]string{"Idempotency-Key": "k-1"},
			[]string{steps, read},
		},
	}
}

// send stores the settings of w, takes check away with lose, and sends w.
func (w *sourceWrite) send(t *testing.T, r *rig, lose func()) *httptest.ResponseRecorder {
	t.Helper()

	if w.before != "" {
		wantStatus(t, r.call(t, http.MethodPut, settingsPath, w.before, ifMatch(`"0"`)), http.StatusOK, "")
	}

	lose()

	return r.call(t, w.method, w.path, w.body, w.header)
}

// checkRefused checks a refused write: its answer names the action, the store did not
// change, and one denied entry names the action and the caller.
func (w *sourceWrite) checkRefused(t *testing.T, r *rig, rec *httptest.ResponseRecorder, check string) {
	t.Helper()

	action, _, _ := strings.Cut(check, " ")

	status := rec.Code
	if strings.Contains(w.path, "bulk") && status == http.StatusOK &&
		strings.Contains(rec.Body.String(), `"code":403`) {
		status = http.StatusForbidden
	}

	if status != http.StatusForbidden || !strings.Contains(rec.Body.String(), action) {
		t.Errorf("without %s: answer = %d %s, want a 403 that names it", action, rec.Code, rec.Body)
	}

	want := 0
	if w.before != "" {
		want = 1
	}

	if got := r.store.written(); got != want {
		t.Errorf("without %s: %d writes, want %d", action, got, want)
	}

	denied := r.audit.denied()
	if len(denied) != 1 || denied[0].Action != action || denied[0].Outcome != audit.OutcomeDenied ||
		denied[0].Subject != ada {
		t.Errorf("without %s: denied entries = %+v, want one that names it", action, denied)
	}
}

// TestSettingsSourceActionsDeniedAudit takes one action away from the route, then from the
// service. Each layer refuses alone, and one entry tells it.
func TestSettingsSourceActionsDeniedAudit(t *testing.T) {
	t.Parallel()

	for name, w := range sourceWrites() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			r := newRig(t, fullAccess()...)
			if rec := w.send(t, r, func() {}); rec.Code >= http.StatusBadRequest ||
				strings.Contains(rec.Body.String(), `"status":"error"`) {
				t.Fatalf("with each action: %d %s", rec.Code, rec.Body)
			}

			for _, check := range w.needs {
				route := newRigFull(t, suggester{err: nil}, rigOptions{
					withoutReplayRecords: false,
					preMergeApply:        false,
					collection:           nil,
					withoutCollections:   false,
					withoutConnections:   false,
					serviceAuthorizer:    allowAll{},
				}, fullAccess()...)
				rec := w.send(t, route, func() { route.authz.revoke(check) })
				w.checkRefused(t, route, rec, check)

				inner := newAuthorizer(fullAccess()...)
				service := newRigFull(t, suggester{err: nil}, rigOptions{
					withoutReplayRecords: false,
					preMergeApply:        false,
					collection:           nil,
					withoutCollections:   false,
					withoutConnections:   false,
					serviceAuthorizer:    inner,
				}, fullAccess()...)
				rec = w.send(t, service, func() { inner.revoke(check) })
				w.checkRefused(t, service, rec, check)
			}
		})
	}
}

// TestKeyedReplayOfASourceNeedsTheActions repeats a keyed write after the caller lost an
// action. The stored answer stays on the server.
func TestKeyedReplayOfASourceNeedsTheActions(t *testing.T) {
	t.Parallel()

	w := sourceWrites()["keyed put"]

	for _, check := range w.needs {
		r := newRig(t, fullAccess()...)
		wantStatus(t, w.send(t, r, func() {}), http.StatusOK, "")
		r.authz.revoke(check)

		wantStatus(t, r.call(t, w.method, w.path, w.body, w.header), http.StatusForbidden, "")
	}
}

// TestPutRefusesABadSource sends sources that the API does not accept.
func TestPutRefusesABadSource(t *testing.T) {
	t.Parallel()

	source := func(fields string) string { return `{"execution":{` + fields + `}}` }

	for name, tc := range map[string]struct {
		body   string
		status int
		code   string
	}{
		"unknown source":       {source(`"source":"repository"`), http.StatusBadRequest, errcode.UnitSettingsInvalid},
		"no source":            {source(``), http.StatusBadRequest, errcode.UnitSettingsInvalid},
		"no profile":           {source(`"source":"profile"`), http.StatusBadRequest, errcode.UnitSettingsInvalid},
		"profile with default": {source(`"source":"default","profile":"` + profileOne + `"`), http.StatusBadRequest, errcode.UnitSettingsInvalid},
		"name of a profile":    {source(`"source":"profile","profile":"prod"`), http.StatusBadRequest, errcode.UnitSettingsInvalid},
		"hostile profile":      {source(`"source":"profile","profile":"prf-../../x"`), http.StatusBadRequest, errcode.UnitSettingsInvalid},
		"revision":             {source(`"source":"profile","profile":"` + profileOne + `","revision":3`), http.StatusBadRequest, errcode.RequestBodyInvalid},
		"rules source":         {`{"rulesSource":"repository"}`, http.StatusBadRequest, errcode.RequestBodyInvalid},
		"unknown profile":      {source(`"source":"profile","profile":"` + profileNone + `"`), http.StatusUnprocessableEntity, errcode.UnitSettingsProfileUnknown},
	} {
		r := newRig(t, fullAccess()...)
		rec := r.call(t, http.MethodPut, settingsPath, tc.body, ifMatch(`"0"`))

		if rec.Code != tc.status || errorCodeOf(t, rec) != tc.code || r.store.written() != 0 {
			t.Errorf("%s: answer = %d %s with %d writes, want %d %s", name, rec.Code, rec.Body, r.store.written(),
				tc.status, tc.code)
		}
	}
}

// TestPutWithNoSourceKeepsTheSource sends settings with no execution field to a unit that has
// a source, as a client that does not know the field does. The write fails.
func TestPutWithNoSourceKeepsTheSource(t *testing.T) {
	t.Parallel()

	r := newRig(t, fullAccess()...)
	wantStatus(t, r.call(t, http.MethodPut, settingsPath, fromProfile, ifMatch(`"0"`)), http.StatusOK, "")

	rec := r.call(t, http.MethodPut, settingsPath, validBody, ifMatch(`"1"`))
	wantStatus(t, rec, http.StatusBadRequest, errcode.UnitSettingsInvalid)

	if !strings.Contains(rec.Body.String(), "execution") {
		t.Errorf("answer = %s, want it to name the field", rec.Body)
	}

	if got := readExecution(t, r.call(t, http.MethodGet, executionPath, "", nil)); got.Source != "profile" {
		t.Errorf("source = %q after the refused write, want profile", got.Source)
	}
}

// TestHiddenProfileIsForbidden names a profile that the caller cannot read. The answer is
// the same whether the profile exists or not.
func TestHiddenProfileIsForbidden(t *testing.T) {
	t.Parallel()

	ids := []string{profileOther, "prf-0000000000000000000000000000000e"}
	answers := make([]string, 0, len(ids))

	for _, id := range ids {
		r := newRig(t, fullAccess()...)
		rec := r.call(t, http.MethodPut, settingsPath, strings.Replace(fromProfile, profileOne, id, 1), ifMatch(`"0"`))
		wantStatus(t, rec, http.StatusForbidden, "")

		answers = append(answers, strings.ReplaceAll(rec.Body.String(), id, "ID"))
	}

	if len(slices.Compact(answers)) != 1 {
		t.Errorf("answers differ: %q", answers)
	}
}
