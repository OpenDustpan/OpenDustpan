package triggers_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/api/refusal"
	"opendustpan.org/opendustpan/internal/api/refusal/refusaltest"
	"opendustpan.org/opendustpan/internal/fakecred"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/profile"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/trigger"
)

// unitRef is the reference to a unit in an answer.
type unitRef struct {
	ID, Tool, Name string
}

// frequencyAnswer is the frequency of a schedule trigger in an answer.
type frequencyAnswer struct {
	Preset     string `json:"preset"`
	Cron       string `json:"cron"`
	Expression string `json:"expression"`
}

// answer is the part of a trigger document that the tests read.
type answer struct {
	ID           string           `json:"id"`
	Namespace    string           `json:"namespace"`
	Unit         unitRef          `json:"unit"`
	Kind         string           `json:"kind"`
	Frequency    *frequencyAnswer `json:"frequency"`
	Source       *unitRef         `json:"source"`
	Enabled      bool             `json:"enabled"`
	LastSaver    string           `json:"lastSaver"`
	NeedsNewSave bool             `json:"needsNewSave"`
}

type errAnswer struct {
	Message   string    `json:"message"`
	Code      int       `json:"code"`
	ErrorCode string    `json:"errorCode"`
	Units     []unitRef `json:"units"`
}

// triggerList is the list document of a unit.
type triggerList struct {
	Triggers []answer `json:"triggers"`
}

// jobRef is the reference to a job in the answer of a fire.
type jobRef struct {
	ID string `json:"id"`
}

// fireAnswer is the answer of a fire.
type fireAnswer struct {
	Job jobRef `json:"job"`
}

// errDatabaseDown is an internal error with a text that no answer may repeat.
var errDatabaseDown = errors.New("database is down: password=x")

func decode[T any](t *testing.T, body string) T {
	t.Helper()

	var v T
	if err := json.Unmarshal([]byte(body), &v); err != nil {
		t.Fatalf("answer %q is not the expected JSON: %v", body, err)
	}

	return v
}

func fullRig(t *testing.T) *rig {
	t.Helper()

	return newRig(t, newAuthorizer(holdsAll()...))
}

func do(t *testing.T, r *rig, method, path, body string) (int, string, http.Header) {
	t.Helper()

	rec := serve(t, r.h, request{method: method, path: path, token: testToken, body: body, header: nil})

	return rec.Code, rec.Body.String(), rec.Header()
}

// createKind is one kind of trigger to create, with the check of its answer.
type createKind struct {
	name string
	body string
	want func(t *testing.T, a answer)
}

func wantSchedulePreset(t *testing.T, a answer) {
	t.Helper()

	if a.Kind != "schedule" || a.Frequency == nil || a.Frequency.Preset != "every-6-hours" || a.Source != nil {
		t.Errorf("answer = %+v", a)
	}
}

func wantScheduleCron(t *testing.T, a answer) {
	t.Helper()

	if a.Frequency == nil || a.Frequency.Cron != "30 4 * * 1-5" || a.Enabled {
		t.Errorf("answer = %+v", a)
	}
}

func wantFollows(t *testing.T, a answer) {
	t.Helper()

	if a.Source == nil || a.Source.ID != appID || a.Source.Tool != "Pulumi" || a.Source.Name != "app" ||
		a.Frequency != nil || !a.Enabled {
		t.Errorf("answer = %+v", a)
	}
}

func wantReviewRequestPush(t *testing.T, a answer) {
	t.Helper()

	if a.Kind != "review-request-push" || a.Frequency != nil || a.Source != nil {
		t.Errorf("answer = %+v", a)
	}
}

// checkCreated checks the parts of a created trigger that every kind shares.
func checkCreated(t *testing.T, r *rig, a answer, header http.Header) {
	t.Helper()

	if a.ID != "trg-1" || a.Namespace != "acme" || a.Unit.ID != netID || a.Unit.Tool != "OpenTofu" ||
		a.Unit.Name != "net" || a.LastSaver != ada || a.NeedsNewSave {
		t.Errorf("answer = %+v, want trg-1 on unit net, saved by %s", a, ada)
	}

	if got := header.Get("Location"); got != basePath+"/trg-1" {
		t.Errorf("Location = %q, want %q", got, basePath+"/trg-1")
	}

	if stored := r.store.triggers["trg-1"]; stored.LastSaver != ada || stored.Unit != unitNet() {
		t.Errorf("stored = %+v", stored)
	}
}

func TestCreateEachKind(t *testing.T) {
	t.Parallel()

	tests := []createKind{
		{
			"a schedule trigger with a preset",
			`{"kind":"schedule","frequency":{"preset":"every-6-hours"}}`,
			wantSchedulePreset,
		},
		{
			"a schedule trigger with a cron expression",
			`{"kind":"schedule","frequency":{"cron":"30 4 * * 1-5"},"enabled":false}`,
			wantScheduleCron,
		},
		{"a follows trigger", `{"kind":"follows","source":{"id":"` + appID + `"}}`, wantFollows},
		{"a review-request-push trigger", `{"kind":"review-request-push"}`, wantReviewRequestPush},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			r := fullRig(t)

			code, body, header := do(t, r, http.MethodPost, basePath, tt.body)
			if code != http.StatusCreated {
				t.Fatalf("status = %d %s, want 201", code, body)
			}

			a := decode[answer](t, body)

			checkCreated(t, r, a, header)
			tt.want(t, a)
		})
	}
}

func TestCreateRefusals(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		body      string
		setup     func(r *rig)
		status    int
		errorCode string
	}{
		{"an empty body", ``, nil, http.StatusBadRequest, "request.body-invalid"},
		{"a body that is not JSON", `kind=schedule`, nil, http.StatusBadRequest, "request.body-invalid"},
		{"an array", `[]`, nil, http.StatusBadRequest, "request.body-invalid"},
		{"data after the document", scheduleDoc + ` {}`, nil, http.StatusBadRequest, "request.body-invalid"},
		{
			"a body above the limit",
			`{"kind":"schedule","x":"` + strings.Repeat("a", 33<<10) + `"}`,
			nil,
			http.StatusBadRequest,
			"request.body-invalid",
		},
		{
			"the last saver in the body",
			`{"kind":"schedule","frequency":{"preset":"daily"},"lastSaver":"user:root"}`,
			nil,
			http.StatusBadRequest,
			"request.body-invalid",
		},
		{
			"the unit in the body",
			`{"kind":"schedule","frequency":{"preset":"daily"},"unit":{"id":"` + appID + `"}}`,
			nil,
			http.StatusBadRequest,
			"request.body-invalid",
		},
		{
			"an unknown field of the frequency",
			`{"kind":"schedule","frequency":{"preset":"daily","zone":"x"}}`,
			nil,
			http.StatusBadRequest,
			"request.body-invalid",
		},
		{
			"an enabled flag that is not a flag",
			`{"kind":"schedule","frequency":{"preset":"daily"},"enabled":"yes"}`,
			nil,
			http.StatusBadRequest,
			"request.body-invalid",
		},
		{"no kind", `{"frequency":{"preset":"daily"}}`, nil, http.StatusBadRequest, "trigger.invalid"},
		{"an unknown kind", `{"kind":"manual"}`, nil, http.StatusBadRequest, "trigger.invalid"},
		{
			"a kind in other case",
			`{"kind":"Schedule","frequency":{"preset":"daily"}}`,
			nil,
			http.StatusBadRequest,
			"trigger.invalid",
		},
		{"a schedule with no frequency", `{"kind":"schedule"}`, nil, http.StatusBadRequest, "trigger.invalid"},
		{
			"a schedule with a preset and a cron",
			`{"kind":"schedule","frequency":{"preset":"daily","cron":"0 0 * * *"}}`,
			nil,
			http.StatusBadRequest,
			"trigger.invalid",
		},
		{
			"a schedule with an unknown preset",
			`{"kind":"schedule","frequency":{"preset":"yearly"}}`,
			nil,
			http.StatusBadRequest,
			"trigger.invalid",
		},
		{
			"a schedule that runs every minute",
			`{"kind":"schedule","frequency":{"cron":"* * * * *"}}`,
			nil,
			http.StatusBadRequest,
			"trigger.invalid",
		},
		{
			"a cron with a line break",
			"{\"kind\":\"schedule\",\"frequency\":{\"cron\":\"0 0 * * *\\n\"}}",
			nil,
			http.StatusBadRequest,
			"trigger.invalid",
		},
		{"a follows trigger with no source", `{"kind":"follows"}`, nil, http.StatusBadRequest, "trigger.invalid"},
		{
			"a follows trigger with an empty source",
			`{"kind":"follows","source":{"id":""}}`,
			nil,
			http.StatusBadRequest,
			"trigger.invalid",
		},
		{
			"a schedule trigger with a source",
			`{"kind":"schedule","frequency":{"preset":"daily"},"source":{"id":"` + appID + `"}}`,
			nil,
			http.StatusBadRequest,
			"trigger.invalid",
		},
		{
			"a review trigger with a frequency",
			`{"kind":"review-request-push","frequency":{"preset":"daily"}}`,
			nil,
			http.StatusBadRequest,
			"trigger.invalid",
		},
		{
			"a unit that follows itself",
			`{"kind":"follows","source":{"id":"` + netID + `"}}`,
			nil,
			http.StatusConflict,
			"trigger.cycle",
		},
		{
			"a source in another namespace",
			`{"kind":"follows","source":{"id":"` + otherID + `"}}`,
			nil,
			http.StatusForbidden,
			"access.denied",
		},
		{
			"a source that does not exist", `{"kind":"follows","source":{"id":"ws-none"}}`, nil, http.StatusForbidden,
			"access.denied",
		},
		{
			"a last saver that a start would refuse", scheduleDoc,
			func(r *rig) { r.savers.err = trigger.ErrSaverDenied }, http.StatusForbidden, "trigger.saver-denied",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			r := fullRig(t)
			if tt.setup != nil {
				tt.setup(r)
			}

			code, body, _ := do(t, r, http.MethodPost, basePath, tt.body)
			if code != tt.status {
				t.Fatalf("status = %d %s, want %d", code, body, tt.status)
			}

			got := decode[errAnswer](t, body)
			if got.ErrorCode != tt.errorCode || got.Code != tt.status || got.Message == "" {
				t.Errorf("answer = %+v, want code %q", got, tt.errorCode)
			}

			if r.store.written() != 0 {
				t.Errorf("a refused save wrote %d times", r.store.written())
			}
		})
	}
}

// checkCyclePath checks that the path starts and ends with the same unit and
// uses the names and tool labels of the tools.
func checkCyclePath(t *testing.T, units []unitRef) {
	t.Helper()

	first, last := units[0], units[len(units)-1]
	if first != last || first.ID != appID || first.Name != "app" || first.Tool != "Pulumi" ||
		units[1].ID != netID || units[1].Name != "net" || units[1].Tool != "OpenTofu" {
		t.Errorf("units = %+v", units)
	}
}

func TestCreateCycleNamesTheUnits(t *testing.T) {
	t.Parallel()

	r := fullRig(t)

	// app follows net.
	code, body, _ := do(t, r, http.MethodPost, "/api/dustpan/v1/namespaces/acme/units/"+appID+"/triggers",
		`{"kind":"follows","source":{"id":"`+netID+`"}}`)
	if code != http.StatusCreated {
		t.Fatalf("status = %d %s, want 201", code, body)
	}

	// net follows app: a loop.
	code, body, _ = do(t, r, http.MethodPost, basePath, `{"kind":"follows","source":{"id":"`+appID+`"}}`)
	if code != http.StatusConflict {
		t.Fatalf("status = %d %s, want 409", code, body)
	}

	got := decode[errAnswer](t, body)
	if got.ErrorCode != "trigger.cycle" || len(got.Units) != 3 {
		t.Fatalf("answer = %+v, want the cycle code and three units in the path", got)
	}

	checkCyclePath(t, got.Units)

	if !strings.Contains(got.Message, "app -> net -> app") {
		t.Errorf("message = %q, want the path by name", got.Message)
	}
}

func TestReplaceGetListDelete(t *testing.T) {
	t.Parallel()

	r := fullRig(t)

	if code, body, _ := do(t, r, http.MethodPost, basePath, scheduleDoc); code != http.StatusCreated {
		t.Fatalf("create = %d %s", code, body)
	}

	path := basePath + "/trg-1"

	checkReplace(t, r, path)
	checkGetAndList(t, r, path)
	checkDelete(t, r, path)
}

func checkReplace(t *testing.T, r *rig, path string) {
	t.Helper()

	code, body, _ := do(t, r, http.MethodPut, path,
		`{"kind":"schedule","frequency":{"cron":"0 6 * * *"},"enabled":false}`)

	a := decode[answer](t, body)
	if code != http.StatusOK || a.Enabled || a.Frequency == nil || a.Frequency.Cron != "0 6 * * *" {
		t.Fatalf("replace = %d %s", code, body)
	}

	// Replace with another kind.
	code, body, _ = do(t, r, http.MethodPut, path, `{"kind":"review-request-push"}`)

	got := decode[errAnswer](t, body)
	if code != http.StatusBadRequest || got.ErrorCode != "trigger.invalid" {
		t.Fatalf("replace with another kind = %d %s, want 400", code, body)
	}
}

func checkGetAndList(t *testing.T, r *rig, path string) {
	t.Helper()

	code, body, _ := do(t, r, http.MethodGet, path, "")

	a := decode[answer](t, body)
	if code != http.StatusOK || a.ID != "trg-1" || a.Enabled {
		t.Fatalf("get = %d %s", code, body)
	}

	code, body, _ = do(t, r, http.MethodGet, basePath, "")

	list := decode[triggerList](t, body)
	if code != http.StatusOK || len(list.Triggers) != 1 || list.Triggers[0].ID != "trg-1" {
		t.Fatalf("list = %d %s", code, body)
	}

	// The list of a unit with no trigger is empty and not null.
	code, body, _ = do(t, r, http.MethodGet, "/api/dustpan/v1/namespaces/acme/units/"+appID+"/triggers", "")
	if code != http.StatusOK || !strings.Contains(body, `"triggers":[]`) {
		t.Fatalf("list of an empty unit = %d %s, want an empty array", code, body)
	}
}

// checkDelete checks that a delete removes the trigger, and a second delete
// answers 404.
func checkDelete(t *testing.T, r *rig, path string) {
	t.Helper()

	if code, body, _ := do(t, r, http.MethodDelete, path, ""); code != http.StatusNoContent || body != "" {
		t.Fatalf("delete = %d %q", code, body)
	}

	if code, _, _ := do(t, r, http.MethodGet, path, ""); code != http.StatusNotFound {
		t.Fatalf("get after delete = %d, want 404", code)
	}

	if code, _, _ := do(t, r, http.MethodDelete, path, ""); code != http.StatusNotFound {
		t.Fatalf("second delete = %d, want 404", code)
	}
}

func TestNeedsNewSave(t *testing.T) {
	t.Parallel()

	r := fullRig(t)
	seed(r)

	_, body, _ := do(t, r, http.MethodGet, basePath+"/trg-seed", "")
	if decode[answer](t, body).NeedsNewSave {
		t.Fatalf("a saver that holds the actions needs a new save: %s", body)
	}

	r.savers.err = trigger.ErrSaverDenied

	_, body, _ = do(t, r, http.MethodGet, basePath+"/trg-seed", "")
	if !decode[answer](t, body).NeedsNewSave {
		t.Fatalf("a saver that lost access does not need a new save: %s", body)
	}

	_, body, _ = do(t, r, http.MethodGet, basePath, "")
	list := decode[triggerList](t, body)
	if len(list.Triggers) != 1 || !list.Triggers[0].NeedsNewSave {
		t.Fatalf("list = %s, want a trigger that needs a new save", body)
	}
}

// fireCase is one fire of the trigger trg-seed.
type fireCase struct {
	name      string
	body      string
	setup     func(r *rig)
	status    int
	errorCode string
	reason    string
}

// fireCases returns the cases of TestFire.
func fireCases() []fireCase {
	return []fireCase{
		{"no body", ``, nil, http.StatusCreated, "", ""},
		{"a reason", `{"reason":"test run"}`, nil, http.StatusCreated, "", "test run"},
		{"an empty object", `{}`, nil, http.StatusCreated, "", ""},
		{
			"a location", `{"reason":"x","location":{"repository":"acme/infra","ref":"main","directory":"net"}}`, nil,
			http.StatusCreated, "", "x",
		},
		{
			"a location with no ref", `{"location":{"repository":"acme/infra"}}`, nil, http.StatusBadRequest,
			"trigger.invalid", "",
		},
		{
			"a directory above the checkout",
			`{"location":{"repository":"acme/infra","ref":"main","directory":"../net"}}`, nil, http.StatusBadRequest,
			"trigger.invalid", "",
		},
		{
			"an unknown field of the location",
			`{"location":{"repository":"a","ref":"b","path":"c"}}`,
			nil,
			http.StatusBadRequest,
			"request.body-invalid",
			"",
		},
		{
			"a second fire with another request",
			``,
			func(r *rig) { r.disp.err = job.ErrKeyConflict },
			http.StatusConflict,
			"trigger.fire-conflict",
			"",
		},
		{
			"an unknown field",
			`{"reason":"x","executor":"write-back"}`,
			nil,
			http.StatusBadRequest,
			"request.body-invalid",
			"",
		},
		{"data after the document", `{} {}`, nil, http.StatusBadRequest, "request.body-invalid", ""},
		{
			"a reason that is too long",
			`{"reason":"` + strings.Repeat("x", 201) + `"}`,
			nil,
			http.StatusBadRequest,
			"trigger.invalid",
			"",
		},
		{
			"a trigger that is off", ``, func(r *rig) { r.disp.err = trigger.ErrDisabled }, http.StatusConflict,
			"trigger.disabled", "",
		},
		{
			"a saver that lost access", ``, func(r *rig) { r.disp.err = trigger.ErrSaverDenied }, http.StatusForbidden,
			"trigger.saver-denied", "",
		},
		{"a freeze", ``, func(r *rig) { r.disp.err = job.ErrFrozen }, http.StatusConflict, "job.frozen", ""},
		{"a limit", ``, func(r *rig) { r.disp.err = job.ErrLimit }, http.StatusTooManyRequests, "job.limit", ""},
		{
			"a ref that does not exist",
			``,
			func(r *rig) { r.disp.err = &job.RefNotFoundError{Repository: "acme/infra", Ref: "gone"} },
			http.StatusUnprocessableEntity,
			"job.ref-not-found",
			"",
		},
		{
			"a Git host that gives no answer",
			``,
			func(r *rig) { r.disp.err = &job.SourceUnavailableError{After: 0} },
			http.StatusServiceUnavailable,
			"job.source-unavailable",
			"",
		},
		{
			"an unreadable source filter",
			``,
			func(r *rig) { r.disp.err = job.ErrSourceFilterUnavailable },
			http.StatusServiceUnavailable,
			"job.source-filter-unavailable",
			"",
		},
		{
			"too many starts with no job",
			``,
			func(r *rig) { r.disp.err = &job.SourceLimitError{After: time.Minute} },
			http.StatusTooManyRequests,
			"job.source-limit",
			"",
		},
		{
			"a unit outside the fence with driver text",
			``,
			func(r *rig) {
				r.disp.err = fmt.Errorf("read the unit: %w: %w: password=hunter2 owned by namespace beta",
					job.ErrInvalid, job.ErrUnitOutsideFence)
			},
			http.StatusBadRequest,
			"job.invalid",
			"",
		},
		{
			"a failed read of the unit with driver text",
			``,
			func(r *rig) {
				r.disp.err = fmt.Errorf("read the unit: %w: %w: %w: password=hunter2 owned by namespace beta",
					job.ErrInvalid, job.ErrUnitOutsideFence, job.ErrCheckUnavailable)
			},
			http.StatusServiceUnavailable,
			"job.check-unavailable",
			"",
		},
		{
			"a failed read of the gates",
			``,
			func(r *rig) { r.disp.err = fmt.Errorf("%w: %w", job.ErrGateEnforced, job.ErrCheckUnavailable) },
			http.StatusForbidden,
			"job.gate-enforced",
			"",
		},
		{
			"a policy",
			``,
			func(r *rig) { r.disp.err = job.ErrPolicyDenied },
			http.StatusForbidden,
			"job.policy-denied",
			"",
		},
		{
			"an enforced gate",
			``,
			func(r *rig) { r.disp.err = job.ErrGateEnforced },
			http.StatusForbidden,
			"job.gate-enforced",
			"",
		},
		{
			"execution settings with no source",
			``,
			func(r *rig) {
				r.disp.err = &job.ExecutionRefusedError{
					Reason: job.ExecutionSourceMissing, Source: job.SourceProfile, Version: "", Detail: "no profile",
				}
			},
			http.StatusConflict,
			"execution.source-missing",
			"",
		},
		{
			"no job pool", ``, func(r *rig) { r.disp.err = runner.ErrPoolRequired }, http.StatusConflict,
			"runner.pool-required", "",
		},
		{
			"a withheld profile", ``, func(r *rig) { r.disp.err = job.ErrSecretsWithheld }, http.StatusConflict,
			"job.secrets-withheld", "",
		},
		{
			"a secret variable", ``, func(r *rig) { r.disp.err = profile.ErrSecretVariable },
			http.StatusUnprocessableEntity, "profile.secret-variable", "",
		},
		{
			"an attachment authority", ``, func(r *rig) { r.disp.err = profile.ErrAttachmentAuthority },
			http.StatusForbidden, "profile.attachment-authority", "",
		},
		{
			"an unsupported operation",
			``,
			func(r *rig) { r.disp.err = job.ErrUnsupported },
			http.StatusUnprocessableEntity,
			"job.unsupported",
			"",
		},
		{
			"a denied action", ``, func(r *rig) { r.disp.err = identity.ErrDenied }, http.StatusForbidden,
			"access.denied", "",
		},
		{
			"a failure of the server",
			``,
			func(r *rig) { r.disp.err = errDatabaseDown },
			http.StatusInternalServerError,
			"server.internal",
			"",
		},
	}
}

// fireEntries fires the seeded trigger, whose start fails with err, and returns
// the denied audit entries of the route.
func fireEntries(t *testing.T, err error) []audit.Entry {
	t.Helper()

	store := &recordingAudit{Store: nil, mu: sync.Mutex{}, entries: nil}
	r := newRigGuarded(t, newAuthorizer(holdsAll()...), slog.New(slog.DiscardHandler), nil,
		guardOptions{records: store, limiter: writingLimiter()})
	seed(r)
	r.disp.err = err

	do(t, r, http.MethodPost, basePath+"/trg-seed/fire", "")

	return store.denied()
}

func fireUnit(t *testing.T) identity.Object {
	t.Helper()

	obj, err := identity.UnitObject("opentofu", "acme", "net")
	if err != nil {
		t.Fatal(err)
	}

	return obj.WithUnitID(netID)
}

// TestFireRecordsEachRefusedStart proves that a refused fire writes the entry
// that the other routes write for the same refusal.
func TestFireRecordsEachRefusedStart(t *testing.T) {
	t.Parallel()

	refusaltest.RunStart(t, fireUnit(t), fireEntries)
}

// TestFireRecordsARefusedRepository proves that a fire with a repository that no
// start takes writes the entry of the other routes, and that the entry does not
// hold the repository.
func TestFireRecordsARefusedRepository(t *testing.T) {
	t.Parallel()

	for _, repo := range []string{
		"https://127.0.0.1/a/b", fakecred.URL("https", "ada", "hunter2", "git.example.com", "/a/b"), "http://git.example.com/a/b", "git@host:a/b",
	} {
		store := &recordingAudit{Store: nil, mu: sync.Mutex{}, entries: nil}
		r := newRigGuarded(t, newAuthorizer(holdsAll()...), slog.New(slog.DiscardHandler), nil,
			guardOptions{records: store, limiter: writingLimiter()})
		seed(r)

		status, _, _ := do(
			t,
			r,
			http.MethodPost,
			basePath+"/trg-seed/fire",
			`{"location":{"repository":"`+repo+`","ref":"main"}}`,
		)
		if status != http.StatusBadRequest {
			t.Errorf("%s: status = %d, want 400", repo, status)
		}

		got := store.denied()
		if len(got) != 1 || got[0].Action != string(trigger.StartAction) || got[0].ObjectID != netID ||
			!strings.HasPrefix(got[0].Reason, "the repository of the code location is not valid on POST ") ||
			strings.Contains(got[0].Reason, repo) {
			t.Errorf("%s: entries = %+v, want one for the repository", repo, got)
		}
	}
}

// TestFireStartDenial proves the entries of the refusals of the manager and the
// dispatcher: one for the manager, and none for what the dispatcher recorded.
func TestFireStartDenial(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		err  error
		want int
	}{
		{
			"the manager", &trigger.DeniedError{
				Action: trigger.StartAction, Object: fireUnit(t), Cause: runner.ErrPoolRequired,
			}, 1,
		},
		{
			"the manager, for another action", &trigger.DeniedError{
				Action: identity.ActionUnitManage, Object: fireUnit(t), Cause: identity.ErrDenied,
			}, 1,
		},
		{"the saver", fmt.Errorf("%w: %w", trigger.ErrSaverDenied, identity.ErrDenied), 0},
		{"the binding", fmt.Errorf("%w: %w", trigger.ErrRunAs, identity.ErrDenied), 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got := fireEntries(t, tc.err)
			if len(got) != tc.want {
				t.Fatalf("entries = %+v, want %d", got, tc.want)
			}

			denied, _ := errors.AsType[*trigger.DeniedError](tc.err)
			if tc.want == 1 && (got[0].Action != string(denied.Action) || got[0].ObjectID != netID ||
				!strings.HasPrefix(got[0].Reason, refusal.ReasonPolicy+" on POST ")) {
				t.Fatalf("entry = %+v, want the refused action", got[0])
			}
		})
	}
}

func TestFire(t *testing.T) {
	t.Parallel()

	for _, tt := range fireCases() {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			r := fullRig(t)
			seed(r)

			if tt.setup != nil {
				tt.setup(r)
			}

			code, body, header := do(t, r, http.MethodPost, basePath+"/trg-seed/fire", tt.body)
			if code != tt.status {
				t.Fatalf("status = %d %s, want %d", code, body, tt.status)
			}

			if code != http.StatusCreated {
				checkFireRefused(t, body, tt.errorCode)

				return
			}

			checkFired(t, r, body, header, &tt)
		})
	}
}

// checkFireRefused checks the error answer of a fire that failed.
func checkFireRefused(t *testing.T, body, errorCode string) {
	t.Helper()

	got := decode[errAnswer](t, body)
	if got.ErrorCode != errorCode {
		t.Errorf("error code = %q, want %q", got.ErrorCode, errorCode)
	}

	if strings.Contains(body, "namespace beta") {
		t.Errorf("the answer names the namespace that owns the unit: %s", body)
	}

	if strings.Contains(body, "password") {
		t.Errorf("the answer repeats the text of an internal error: %s", body)
	}
}

// checkFired checks the answer of a fire that started a job, and the call that
// reached the dispatcher.
func checkFired(t *testing.T, r *rig, body string, header http.Header, tt *fireCase) {
	t.Helper()

	var res fireAnswer
	if err := json.Unmarshal([]byte(body), &res); err != nil || res.Job.ID != "job-abc" {
		t.Fatalf("answer = %s, want the job job-abc", body)
	}

	if got := header.Get("Location"); got != "/api/dustpan/v1/namespaces/acme/jobs/job-abc" {
		t.Errorf("Location = %q", got)
	}

	if len(r.disp.reqs) != 1 || r.disp.subjs[0] != ada || r.disp.reqs[0].Trigger != "trg-seed" ||
		r.disp.reqs[0].Namespace != "acme" || r.disp.reqs[0].Reason != tt.reason {
		t.Errorf("dispatcher calls = %+v by %v", r.disp.reqs, r.disp.subjs)
	}

	hasLocation := strings.Contains(tt.body, `"repository"`)
	if hasLocation != !r.disp.reqs[0].Location.IsZero() {
		t.Errorf("location = %+v for the body %q", r.disp.reqs[0].Location, tt.body)
	}
}

func TestFollowsFireRefusedWithoutRunnerPool(t *testing.T) {
	t.Parallel()
	r := fullRig(t)
	path := strings.Replace(basePath, netID, appID, 1)
	code, body, _ := do(t, r, http.MethodPost, path, `{"kind":"follows","source":{"id":"`+netID+`"}}`)
	if code != http.StatusCreated {
		t.Fatalf("create: %d %s", code, body)
	}
	id := decode[answer](t, body).ID
	r.disp.err = runner.ErrPoolRequired
	code, body, header := do(t, r, http.MethodPost, path+"/"+id+"/fire", "")
	if code != http.StatusConflict {
		t.Fatalf("fire: %d %s", code, body)
	}
	if len(r.disp.reqs) != 1 || r.disp.reqs[0].Trigger != trigger.ID(id) {
		t.Errorf("dispatcher calls = %+v, want one call for %s", r.disp.reqs, id)
	}
	if got := header.Get("Location"); got != "" {
		t.Errorf("Location = %q, want none", got)
	}
	checkFireRefused(t, body, "runner.pool-required")
	got := decode[struct {
		Args map[string]string `json:"errorArgs"`
	}](t, body)
	if got.Args["purpose"] != "jobs" || got.Args["feature"] != "run-triggers" {
		t.Fatalf("pool arguments: %s", body)
	}
}
