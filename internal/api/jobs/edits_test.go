package jobs_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/writebacksvc"
	"opendustpan.org/opendustpan/pkg/forge"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/runner"
)

const (
	editValue     = "canary-of-the-edit"
	goodEdit      = `[{"path":"net.auto.tfvars.json","keys":{"size":"` + editValue + `","zone":null}}]`
	writeBackHold = "unit:write-back opentofu:acme/net"
)

// editStart returns a start body with the edits and the fields extra.
func editStart(edits, extra string) string {
	return `{"unit":{"tool":"opentofu","name":"net"},"operation":"apply","edits":` + edits + extra + `}`
}

func writesBack() []string { return append(readsNamespace(), writeBackHold) }

// editStarter is a starter whose job is the write-back of goodEdit.
func editStarter(t *testing.T, source job.SourceKind) *fakeStarter {
	t.Helper()

	s := newFakeStarter(t)
	s.started.Source = source
	s.started.Spec.Executor, s.started.Spec.Delivery = job.ExecutorWriteBack, job.DeliveryReviewRequest
	s.started.Spec.Edits = []job.FileEdit{{
		Path: "net.auto.tfvars.json",
		Keys: map[string][]byte{"zone": []byte("null"), "size": []byte(`"` + editValue + `"`)},
	}}

	return s
}

// TestStartWithEdits checks the request that the service gets, and the answer: it
// names each file and key and no value.
func TestStartWithEdits(t *testing.T) {
	t.Parallel()

	for source, chosenBy := range map[job.SourceKind]string{
		job.SourceAPI: "unit-settings", job.SourceSelfService: "request",
	} {
		starter := editStarter(t, source)
		h := newStartHandler(t, newAuthorizer(writesBack()...), newFakeJobs(), starter, nil)

		rec := post(t, h, testToken, editStart(goodEdit, ""))
		if rec.Code != http.StatusCreated {
			t.Fatalf("status = %d %s", rec.Code, rec.Body.String())
		}

		var got struct {
			Notice    string          `json:"notice"`
			WriteBack json.RawMessage `json:"writeBack"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}

		want := `{"delivery":"review-request","chosenBy":"` + chosenBy +
			`","files":[{"path":"net.auto.tfvars.json","keys":["size","zone"]}],"editsPath":"/api/dustpan/v1/namespaces/acme/jobs/` + string(testJob) + `/edits"}`
		if string(got.WriteBack) != want || !strings.Contains(got.Notice, "plain text") {
			t.Errorf("answer = %s", rec.Body.String())
		}

		if strings.Contains(rec.Body.String(), editValue) {
			t.Error("the answer has the value of an edit")
		}

		req := starter.requests[0]
		if req.Executor != job.ExecutorWriteBack || req.Delivery != "" || len(req.Edits) != 1 ||
			string(req.Edits[0].Keys["size"]) != `"`+editValue+`"` || string(req.Edits[0].Keys["zone"]) != "null" {
			t.Errorf("request = %+v", req)
		}
	}
}

// TestStartRefusesHostileEdits checks each field that the settings of the unit
// give, and each bad shape. No refusal reaches the service or repeats a value.
func TestStartRefusesHostileEdits(t *testing.T) {
	t.Parallel()

	many := "[" + strings.Repeat(`{"path":"a","keys":{"b":1}},`, job.MaxEdits) + `{"path":"a","keys":{"b":1}}]`
	twice := `[{"path":"a","keys":{"b":1,"b":"` + editValue + `"}}]`

	tests := []struct{ name, body, want string }{
		{"a delivery", editStart(goodEdit, `,"delivery":"direct-push"`), "delivery"},
		{"a null delivery", editStart(goodEdit, `,"delivery":null`), "delivery"},
		{"a delivery without edits", strings.Replace(goodBody, "{", `{"delivery":"direct-push",`, 1), "delivery"},
		{"a location", editStart(goodEdit, `,"location":{"repository":"evil/repo","ref":"main"}`), "field location"},
		{"an empty location", editStart(goodEdit, `,"location":{}`), "field location"},
		{"a pool", editStart(goodEdit, `,"pool":"ci"`), "field pool"},
		{"a label", editStart(goodEdit, `,"requiredLabels":{"a":"b"}`), "field requiredLabels"},
		{"an executor", editStart(goodEdit, `,"executor":"runner"`), ""},
		{"a plan", strings.Replace(editStart(goodEdit, ""), `"apply"`, `"plan"`, 1), "operation apply"},
		{"a destroy", strings.Replace(editStart(goodEdit, ""), `"apply"`, `"destroy"`, 1), "operation apply"},
		{"no edit", editStart(`[]`, ""), "edits"},
		{"too many edits", editStart(many, ""), "edits"},
		{"a key two times", editStart(twice, ""), "repeated key"},
		{"the edits two times", editStart(goodEdit, `,"edits":[]`), ""},
		{"the edits two times, then null", editStart(goodEdit, `,"edits":null`), "repeated key"},
		{"the edits in two cases", editStart(goodEdit, `,"Edits":null`), "exact names"},
		{"the edits in upper case", strings.Replace(editStart(goodEdit, ""), `"edits"`, `"EDITS"`, 1), "exact names"},
		{
			"the edits in a long s",
			strings.Replace(editStart(goodEdit, ""), `"edits"`, `"edit\u017f"`, 1),
			"exact names",
		},
		{"null edits", editStart(`null`, ""), "edits"},
		{"null edits in upper case", strings.Replace(goodBody, "{", `{"EDITS":null,`, 1), ""},
		{"null edits of a plan", strings.Replace(goodBody, "{", `{"edits":null,`, 1), ""},
		{
			"a path in two cases",
			editStart(`[{"path":"a","keys":{"b":1},"Path":"z","Keys":{"c":2}}]`, ""),
			"exact names",
		},
		{"an unknown field of an edit", editStart(`[{"path":"a","keys":{"b":1},"ref":"main"}]`, ""), ""},
		{"edits that are no list", editStart(`{"path":"a"}`, ""), ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			starter := editStarter(t, job.SourceAPI)
			// The caller holds every start action, so the shape alone gives the
			// refusal.
			grants := append(
				writesBack(),
				planHold,
				"unit:run-apply opentofu:acme/net",
				"unit:run-destroy opentofu:acme/net",
			)
			h := newStartHandler(t, newAuthorizer(grants...), newFakeJobs(), starter, nil)

			rec := post(t, h, testToken, tt.body)
			if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), tt.want) {
				t.Errorf("status = %d %s, want 400 with %q", rec.Code, rec.Body.String(), tt.want)
			}

			if strings.Contains(rec.Body.String(), editValue) || len(starter.requests) != 0 {
				t.Error("the refusal repeats a value, or the service got the request")
			}
		})
	}
}

// TestStartWithEditsNeedsTheWriteBackAction checks that the actions of a runner
// job do not start a write-back, that the action of a write-back starts no runner
// job, and that the denial names the action of the request.
func TestStartWithEditsNeedsTheWriteBackAction(t *testing.T) {
	t.Parallel()

	apply := strings.Replace(goodBody, `"plan"`, `"apply"`, 1)

	for _, tt := range []struct {
		name, body, action string
		grants             []string
	}{
		{
			"the apply action", editStart(goodEdit, ""), string(identity.ActionUnitWriteBack),
			append(startsPlan(), "unit:run-apply opentofu:acme/net"),
		},
		{"the write-back action", apply, string(identity.ActionUnitRunApply), writesBack()},
	} {
		starter := editStarter(t, job.SourceAPI)
		entries := &recordingAudit{Store: nil, mu: sync.Mutex{}, entries: nil}
		h := newStartHandler(t, newAuthorizer(tt.grants...), newFakeJobs(), starter, entries)

		rec := post(t, h, testToken, tt.body)
		if rec.Code != http.StatusForbidden || len(starter.requests) != 0 {
			t.Errorf("%s: status = %d %s", tt.name, rec.Code, rec.Body.String())
		}

		if len(entries.entries) != 1 || entries.entries[0].Action != tt.action {
			t.Errorf("%s: entries = %+v, want one denial of %s", tt.name, entries.entries, tt.action)
		}
	}
}

// TestStartMapsTheGitHost checks the answer to each error of the Git host. None
// repeats the text of the host.
func TestStartMapsTheGitHost(t *testing.T) {
	t.Parallel()

	const hostText = "text-of-the-host"

	for _, tt := range []struct {
		err    error
		status int
		code   string
	}{
		{forge.ErrUnavailable, http.StatusServiceUnavailable, "job.git-host-unavailable"},
		{fmt.Errorf("%w: %w", forge.ErrAuth, forge.ErrUnavailable), http.StatusServiceUnavailable, "job.git-host-unavailable"},
		{forge.ErrAuth, http.StatusConflict, "job.git-host-refused"},
		{forge.ErrRefused, http.StatusConflict, "job.git-host-refused"},
		{forge.ErrNotFound, http.StatusConflict, "job.git-host-refused"},
		{forge.ErrConnectionNotFound, http.StatusConflict, "job.git-host-refused"},
		{forge.ErrInvalid, http.StatusConflict, "job.git-host-refused"},
		{forge.ErrUnsupported, http.StatusConflict, "job.git-host-refused"},
		{forge.ErrTooLarge, http.StatusConflict, "job.git-host-refused"},
	} {
		starter := editStarter(t, job.SourceAPI)
		starter.err = fmt.Errorf("plan: %w: %s", tt.err, hostText)
		h := newStartHandler(t, newAuthorizer(writesBack()...), newFakeJobs(), starter, nil)

		rec := post(t, h, testToken, editStart(goodEdit, ""))
		if rec.Code != tt.status || strings.Contains(rec.Body.String(), hostText) {
			t.Errorf("%v: status = %d %s, want %d", tt.err, rec.Code, rec.Body.String(), tt.status)
		}

		checkErrorBody(t, rec.Body.String(), tt.code, "Git host")
	}
}

// TestStartWithEditsGivesTheWait checks that the answer names the limit of the app
// and gives the wait, at most one minute.
func TestStartWithEditsGivesTheWait(t *testing.T) {
	t.Parallel()

	spent := func(wait time.Duration) error {
		return fmt.Errorf("%w: %w", forge.ErrAppBudget, forge.Unavailable(wait, "hidden"))
	}

	for _, tt := range []struct {
		err  error
		code string
		text string
		wait string
	}{
		{spent(1500 * time.Millisecond), "git-host.app-budget-spent", "in 2 seconds", "2"},
		{spent(time.Hour), "git-host.app-budget-spent", "in 60 seconds", "60"},
		{spent(0), "git-host.app-budget-spent", "All namespaces of the app share the limit", ""},
		{forge.ErrAppBudget, "git-host.app-budget-spent", "Retry the request later", ""},
		{forge.Unavailable(7*time.Second, "hidden"), "job.git-host-unavailable", "did not answer", "7"},
	} {
		starter := editStarter(t, job.SourceAPI)
		starter.err = tt.err

		rec := post(t, newStartHandler(t, newAuthorizer(writesBack()...), newFakeJobs(), starter, nil), testToken,
			editStart(goodEdit, ""))
		if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Retry-After") != tt.wait ||
			strings.Contains(rec.Body.String(), "hidden") {
			t.Errorf("%v: %d %s %v, want the wait %q", tt.err, rec.Code, rec.Body.String(), rec.Header(), tt.wait)
		}

		checkErrorBody(t, rec.Body.String(), tt.code, tt.text)
	}
}

// TestStartWithEditsNamesItsActionInARefusal checks the audit entry of a refusal
// that names no action, for example of the policy.
func TestStartWithEditsNamesItsActionInARefusal(t *testing.T) {
	t.Parallel()

	starter := editStarter(t, job.SourceAPI)
	starter.err = fmt.Errorf("%w: no edits today", job.ErrPolicyDenied)
	entries := &recordingAudit{Store: nil, mu: sync.Mutex{}, entries: nil}
	h := newStartHandler(t, newAuthorizer(writesBack()...), newFakeJobs(), starter, entries)

	rec := post(t, h, testToken, editStart(goodEdit, ""))
	if rec.Code != http.StatusForbidden || len(entries.entries) != 1 ||
		entries.entries[0].Action != string(identity.ActionUnitWriteBack) {
		t.Fatalf("status = %d, entries = %+v", rec.Code, entries.entries)
	}
}

// TestEditRefusalsOfTheService checks the answer to each refusal that only a
// write-back has, and the audit entry, which names the person.
func TestEditRefusalsOfTheService(t *testing.T) {
	t.Parallel()

	const hidden = "text-of-the-host"

	for _, tt := range []struct {
		err    error
		status int
		text   string
		reason string
	}{
		{runner.ErrPoolRequired, http.StatusConflict, `"feature":"write-back"`, "runner.pool-required"},
		{
			writebacksvc.ErrTooManyStarts, http.StatusTooManyRequests, "job.too-many-edits",
			"too many edits for the Git host connection",
		},
		{forge.ErrAuth, http.StatusConflict, "job.git-host-refused", "the Git host refused the code location of the unit"},
		{forge.ErrUnavailable, http.StatusServiceUnavailable, "job.git-host-unavailable", ""},
	} {
		starter := editStarter(t, job.SourceAPI)
		starter.err = fmt.Errorf("%w: %s", tt.err, hidden)
		entries := &recordingAudit{Store: nil, mu: sync.Mutex{}, entries: nil}

		rec := post(t, newStartHandler(t, newAuthorizer(writesBack()...), newFakeJobs(), starter, entries), testToken,
			editStart(goodEdit, ""))
		if rec.Code != tt.status || !strings.Contains(rec.Body.String(), tt.text) ||
			strings.Contains(rec.Body.String(), hidden) {
			t.Errorf("%v: %d %s, want %d with %s", tt.err, rec.Code, rec.Body.String(), tt.status, tt.text)
		}

		if tt.reason == "" {
			if len(entries.entries) != 0 {
				t.Errorf("%v: entries = %+v, want none", tt.err, entries.entries)
			}

			continue
		}

		if len(entries.entries) != 1 || entries.entries[0].Subject != "ada" ||
			!strings.HasPrefix(entries.entries[0].Reason, tt.reason+" on POST ") ||
			entries.entries[0].Action != string(identity.ActionUnitWriteBack) {
			t.Errorf("%v: entries = %+v, want the reason %q", tt.err, entries.entries, tt.reason)
		}
	}
}

// TestEditRefusalOfAnotherNamespace gives a refusal that names an object of a
// different namespace. The entry names the unit and the action of the request.
func TestEditRefusalOfAnotherNamespace(t *testing.T) {
	t.Parallel()

	starter := editStarter(t, job.SourceAPI)
	starter.err = &job.DeniedError{
		Action: identity.ActionUnitRunDestroy, Object: unitOf(t, "other", testUnit), Err: identity.ErrDenied,
	}
	entries := &recordingAudit{Store: nil, mu: sync.Mutex{}, entries: nil}

	post(t, newStartHandler(t, newAuthorizer(writesBack()...), newFakeJobs(), starter, entries), testToken,
		editStart(goodEdit, ""))

	if len(entries.entries) != 1 || entries.entries[0].Object != "opentofu:acme/net" ||
		entries.entries[0].Action != string(identity.ActionUnitWriteBack) {
		t.Errorf("entries = %+v", entries.entries)
	}
}

// TestEditRefusalRecordedOnce gives a refusal of the Git host whose entry the
// service already wrote. The handler keeps the answer and writes no second entry.
func TestEditRefusalRecordedOnce(t *testing.T) {
	t.Parallel()

	starter := editStarter(t, job.SourceAPI)
	starter.err = &job.DenialRecordedError{Err: forge.ErrAuth}
	entries := &recordingAudit{Store: nil, mu: sync.Mutex{}, entries: nil}

	rec := post(t, newStartHandler(t, newAuthorizer(writesBack()...), newFakeJobs(), starter, entries), testToken,
		editStart(goodEdit, ""))
	if rec.Code != http.StatusConflict || len(entries.entries) != 0 {
		t.Errorf("status = %d, entries = %+v, want 409 and no entry", rec.Code, entries.entries)
	}
}
