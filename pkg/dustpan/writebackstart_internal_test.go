package dustpan

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/writebacksvc"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/forge"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/maintenance"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/unitsettings"
)

const (
	jobsPath   = "/api/dustpan/v1/namespaces/acme/jobs"
	editCanary = "canary-value-of-the-edit"
)

// editAnswer is the part of a job answer that the tests of a start read.
type editAnswer struct {
	ID        string       `json:"id"`
	State     string       `json:"state"`
	Reason    string       `json:"reason"`
	Executor  string       `json:"executor"`
	Notice    string       `json:"notice"`
	WriteBack editPlan     `json:"writeBack"`
	Delivery  editDelivery `json:"delivery"`
}

type editPlan struct {
	Delivery string       `json:"delivery"`
	ChosenBy string       `json:"chosenBy"`
	Files    []editedFile `json:"files"`
}

type editedFile struct {
	Path string   `json:"path"`
	Keys []string `json:"keys"`
}

type editDelivery struct {
	Commit        string `json:"commit"`
	Branch        string `json:"branch"`
	ReviewRequest string `json:"reviewRequest"`
}

// newEditWorld returns a server that runs write-backs, with the settings of the
// unit and one runner pool for jobs.
func newEditWorld(t *testing.T, d job.Delivery, opts ...Option) *abandonWorld {
	t.Helper()

	return newEditWorldOf(t, d, func(*Server) {}, opts...)
}

// newEditWorldOf is newEditWorld after the changes of set.
func newEditWorldOf(t *testing.T, d job.Delivery, set func(srv *Server), opts ...Option) *abandonWorld {
	t.Helper()

	w := newWriteBackWorld(t, set, opts...)
	w.addPool(t)

	var s unitsettings.Settings

	s.Unit, s.WriteBack.Delivery = w.unit, d
	s.CodeLocation.Connection, s.CodeLocation.Repository, s.CodeLocation.Ref = w.conn, abandonRepo, "main"

	_, err := w.cfg.unitSettingsStore.Put(t.Context(), &s, 0, w.fence, abandonEntry("acme", "test", w.unit.String()))
	if err != nil {
		t.Fatalf("store the settings: %v", err)
	}

	return w
}

func (w *abandonWorld) addPool(t *testing.T) {
	t.Helper()

	p := testPool("rpl-1", "acme", "ci", runner.PurposeJobs)
	p.Lease, p.Concurrency = time.Minute, 1
	p.CreatedAt, p.UpdatedAt = time.UnixMilli(1).UTC(), time.UnixMilli(1).UTC()

	if _, err := w.cfg.runners.CreatePool(t.Context(), p, w.fence, nil); err != nil {
		t.Fatalf("create the pool: %v", err)
	}
}

// editBody returns a start with the value of the key size, and the fields extra.
func editBody(value, extra string) string {
	return fmt.Sprintf(`{"unit":{"tool":"opentofu","name":"net"},"operation":"apply",`+
		`"edits":[{"path":%q,"keys":{"size":%q}}]%s}`, abandonFile, value, extra)
}

func (w *abandonWorld) start(t *testing.T, body string) editAnswer {
	t.Helper()

	raw := w.request(t, http.MethodPost, jobsPath, body, http.StatusCreated)
	if strings.Contains(string(raw), editCanary) {
		t.Errorf("the answer has the value of the edit: %s", raw)
	}

	return decodeEdit(t, raw)
}

func decodeEdit(t *testing.T, raw []byte) editAnswer {
	t.Helper()

	var got editAnswer
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("decode the job: %v", err)
	}

	return got
}

// delivered reads the job until it waits for the state of the unit.
func (w *abandonWorld) delivered(t *testing.T, id string) editAnswer {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), abandonWait)
	defer cancel()

	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()

	for {
		got := decodeEdit(t, w.request(t, http.MethodGet, jobsPath+"/"+id, "", http.StatusOK))
		if got.State == string(job.StateAwaitingState) {
			return got
		}

		select {
		case <-ctx.Done():
			t.Fatalf("the job is %s (%s), want %s", got.State, got.Reason, job.StateAwaitingState)
		case <-tick.C:
		}
	}
}

// fileAt returns the file of the edits at the commit or branch ref.
func (w *abandonWorld) fileAt(t *testing.T, ref string) string {
	t.Helper()

	host, err := w.forges.Open(t.Context(), abandonEntry("acme", "test", "acme"), "acme", w.conn)
	if err != nil {
		t.Fatalf("open the connection: %v", err)
	}

	f, err := host.ReadFile(t.Context(), abandonRepo, ref, abandonFile, 1<<10)
	if err != nil {
		t.Fatalf("read the file: %v", err)
	}

	return string(f.Content)
}

// checkStarted checks the answer to the start of an edit of one key.
func checkStarted(t *testing.T, started *editAnswer) {
	t.Helper()

	wb := started.WriteBack
	if started.Executor != "write-back" || wb.Delivery != "review-request" || wb.ChosenBy != "unit-settings" ||
		len(wb.Files) != 1 || wb.Files[0].Path != abandonFile || !slices.Equal(wb.Files[0].Keys, []string{"size"}) ||
		!strings.Contains(started.Notice, "plain text") {
		t.Fatalf("start = %+v", *started)
	}
}

// TestEditThroughTheServer sends an edit to the API: the server commits it to a
// new branch and opens a review request, and no answer and no audit entry has the
// value.
func TestEditThroughTheServer(t *testing.T) {
	t.Parallel()

	w := newEditWorld(t, "")
	started := w.start(t, editBody(editCanary, ""))

	checkStarted(t, &started)

	got := w.delivered(t, started.ID)
	if got.Delivery.Branch != "dustpan/"+started.ID || got.Delivery.ReviewRequest == "" || got.Notice != "" {
		t.Fatalf("delivered job = %+v", got)
	}

	if file := w.fileAt(t, got.Delivery.Commit); !strings.Contains(file, editCanary) {
		t.Fatalf("the file at the commit = %s", file)
	}

	head, err := w.fake.Head(abandonRepo, "main")
	if err != nil || head.ID == got.Delivery.Commit {
		t.Fatalf("main = %+v, %v; want no commit of the job", head, err)
	}

	edits := string(w.request(t, http.MethodGet, jobsPath+"/"+started.ID+"/edits", "", http.StatusOK))
	if !strings.Contains(edits, `"before":1,"after":"`+editCanary+`"`) || !strings.Contains(edits, head.ID) {
		t.Fatalf("edits = %s", edits)
	}

	log := string(w.request(t, http.MethodGet, "/api/audit/entries?organization=acme", "", http.StatusOK))
	if strings.Contains(log, editCanary) || !strings.Contains(log, abandonFile) ||
		!strings.Contains(log, "job:view-edits") {
		t.Fatal("the audit log has the value of the edit, or does not name its file")
	}
}

// TestEditValuesKeepTheAccessLimits sets an access limit after the start of an
// edit. The grants of the caller still allow a view, and the limit refuses it.
func TestEditValuesKeepTheAccessLimits(t *testing.T) {
	t.Parallel()

	w := newEditWorld(t, "")
	started := w.start(t, editBody(editCanary, ""))
	path := jobsPath + "/" + started.ID + "/edits"

	w.request(t, http.MethodGet, path, "", http.StatusOK)

	limits, ok := w.cfg.namespaceStore.(gate.Store)
	if !ok {
		t.Fatal("the store keeps no access limits")
	}

	_, err := limits.AccessLimits().Put(t.Context(), gate.AccessLimit{
		Scope: gate.NamespaceScope("acme"), ID: "no-values", Version: 0,
		Policy: `forbid (principal, action in [` +
			`OpenDustpan::Action::"unit:write-back", OpenDustpan::Action::"job:approve"], resource);`,
	}, 0, w.fence, abandonEntry("acme", "namespace:manage-gates", "acme"))
	if err != nil {
		t.Fatalf("store the access limit: %v", err)
	}

	if got := string(w.request(t, http.MethodGet, path, "", http.StatusForbidden)); strings.Contains(got, editCanary) {
		t.Errorf("a refused view = %s", got)
	}

	log := string(w.request(t, http.MethodGet, "/api/audit/entries?organization=acme", "", http.StatusOK))
	if !strings.Contains(log, `"denied"`) {
		t.Errorf("the audit log has no denial of the view: %s", log)
	}
}

// TestEditCostsOfTheApp counts the signed calls of the starts and the views of one
// connection, with no delivery. They fit in 20 calls, and no answer is 503.
func TestEditCostsOfTheApp(t *testing.T) {
	t.Parallel()

	const starts, views = 5, 5

	limits := forge.DefaultCheckLimits()
	limits.PerApp = 2*starts + 2*views

	w := newEditWorldOf(t, "", func(srv *Server) { srv.writeBackExecutor = nil }, WithGitHostCheckLimits(limits))

	for i := range starts {
		started := w.start(t, editBody(fmt.Sprintf("size-%d", i), ""))

		// Many reads of one job cost one read of the Git host.
		for range 10 {
			w.request(t, http.MethodGet, jobsPath+"/"+started.ID+"/edits", "", http.StatusOK)
		}
	}

	w.request(t, http.MethodPost, jobsPath, editBody("more", ""), http.StatusTooManyRequests)
}

// TestDeliveryCostsOfTheApp counts the signed calls of one delivery. With one call
// less, the job waits in the queue and tells why. A delivery signs fewer calls when the
// connection still has the tokens of the start.
func TestDeliveryCostsOfTheApp(t *testing.T) {
	t.Parallel()

	const start = 2

	done := waitAnswer{State: string(job.StateAwaitingState), Wait: ""}
	waits := waitAnswer{State: string(job.StateDispatched), Wait: string(job.WaitGitHostBudget)}

	for _, tt := range []struct {
		name     string
		delivery job.Delivery
		before   func(t *testing.T, w *abandonWorld)
		cost     int
	}{
		{"a direct push at the first use", job.DeliveryDirectPush, changeAssignments, 3},
		{"a direct push with the tokens of the start", job.DeliveryDirectPush, keepTokens, 1},
		{"a review request at the first use", job.DeliveryReviewRequest, changeAssignments, 4},
		{"a review request with the tokens of the start", job.DeliveryReviewRequest, keepTokens, 2},
	} {
		if got := deliverWith(t, tt.delivery, start+tt.cost, tt.before); got != done {
			t.Errorf("%s: job = %+v, want %+v", tt.name, got, done)
		}

		if got := deliverWith(t, tt.delivery, start+tt.cost-1, tt.before); got != waits {
			t.Errorf("%s with one call less: job = %+v, want %+v", tt.name, got, waits)
		}
	}
}

// waitAnswer is the part of a job that tells whether it waits.
type waitAnswer struct {
	State string `json:"state"`
	Wait  string `json:"wait"`
}

// deliverWith starts one edit with the delivery d, runs its deliver phase one
// time and returns the job. The app has calls signed calls for both. The
// function before runs between the start and the delivery.
func deliverWith(
	t *testing.T, d job.Delivery, calls int, before func(t *testing.T, w *abandonWorld),
) waitAnswer {
	t.Helper()

	var executor *writebacksvc.Service

	limits := forge.DefaultCheckLimits()
	limits.PerApp = calls

	w := newEditWorldOf(t, d, func(srv *Server) {
		executor, srv.writeBackExecutor = srv.writeBackExecutor, nil
	}, WithGitHostCheckLimits(limits))
	id := w.start(t, editBody("large", "")).ID

	if executor == nil {
		t.Fatal("the server has no executor")
	}

	before(t, w)

	if err := executor.RunOnce(t.Context()); err != nil {
		t.Fatalf("%s: RunOnce = %v", d, err)
	}

	var got waitAnswer

	raw := w.request(t, http.MethodGet, jobsPath+"/"+id, "", http.StatusOK)
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("decode the job: %v", err)
	}

	return got
}

// keepTokens changes nothing, so the delivery uses the tokens of the start.
func keepTokens(*testing.T, *abandonWorld) {}

// changeAssignments stores each assignment again with a new version. The server then
// uses no token that it got before.
func changeAssignments(t *testing.T, w *abandonWorld) {
	t.Helper()

	all, err := w.cfg.gitHost.store.ListAssignments(t.Context())
	if err != nil || len(all) == 0 {
		t.Fatalf("list the assignments = %d, %v; want at least one", len(all), err)
	}

	for i := range all {
		entry := abandonEntry(audit.ServerScope, "test", all[i].InstallationID)
		if _, err := w.cfg.gitHost.store.PutAssignment(t.Context(), all[i], all[i].Version, entry); err != nil {
			t.Fatalf("store the assignment: %v", err)
		}
	}
}

// TestEditPushesDirectly sets the option of the unit: the commit goes to the
// branch of the code location.
func TestEditPushesDirectly(t *testing.T) {
	t.Parallel()

	w := newEditWorld(t, job.DeliveryDirectPush)
	got := w.delivered(t, w.start(t, editBody("large", "")).ID)

	head, err := w.fake.Head(abandonRepo, "main")
	if err != nil || head.ID != got.Delivery.Commit || got.Delivery.ReviewRequest != "" {
		t.Fatalf("main = %+v, %v; job = %+v", head, err, got)
	}

	if got.WriteBack.Delivery != "direct-push" || got.WriteBack.ChosenBy != "unit-settings" {
		t.Fatalf("writeBack = %+v", got.WriteBack)
	}
}

// TestEditRefusals checks that a refused edit makes no job and no commit.
func TestEditRefusals(t *testing.T) {
	t.Parallel()

	w := newEditWorld(t, "")
	main, err := w.fake.Head(abandonRepo, "main")
	if err != nil {
		t.Fatal(err)
	}

	unit := `{"unit":{"tool":"opentofu","name":"net"},"operation":"apply","edits":`

	for name, tt := range map[string]struct {
		body string
		code int
		text string
		// calls says that the server may call the Git host.
		calls bool
	}{
		"a delivery": {editBody("a", `,"delivery":"direct-push"`), http.StatusBadRequest, "delivery", false},
		"a location": {
			editBody("a", `,"location":{"connection":"","repository":"acme-org/other","ref":"main"}`),
			http.StatusBadRequest, "location", false,
		},
		"a pool":  {editBody("a", `,"pool":"ci"`), http.StatusBadRequest, "pool", false},
		"a label": {editBody("a", `,"requiredLabels":{"a":"b"}`), http.StatusBadRequest, "requiredLabels", false},
		"a plan": {
			strings.Replace(editBody("a", ""), "apply", "plan", 1), http.StatusBadRequest, "operation", false,
		},
		"no edits": {unit + `[]}`, http.StatusBadRequest, "edits", false},
		"a key two times": {
			unit + `[{"path":"net.auto.tfvars.json","keys":{"size":1,"size":2}}]}`, http.StatusBadRequest, "repeated",
			false,
		},
		"a path out of the directory": {
			unit + `[{"path":"../net.auto.tfvars.json","keys":{"size":1}}]}`, http.StatusBadRequest, "writeBack.files",
			false,
		},
		"the file of a different unit": {
			unit + `[{"path":"prod.auto.tfvars.json","keys":{"size":1}}]}`, http.StatusBadRequest, "writeBack.files",
			false,
		},
		"an edit that changes nothing": {
			unit + `[{"path":"net.auto.tfvars.json","keys":{"size":1}}]}`, http.StatusBadRequest, "", true,
		},
	} {
		w.fake.ResetRequests()

		got := string(w.request(t, http.MethodPost, jobsPath, tt.body, tt.code))
		if !strings.Contains(got, tt.text) {
			t.Errorf("%s: the answer %s does not name %q", name, got, tt.text)
		}

		if !tt.calls && w.fake.Calls() != 0 {
			t.Errorf("%s: a refused edit called the Git host", name)
		}
	}

	jobs := string(w.request(t, http.MethodGet, jobsPath, "", http.StatusOK))
	if strings.Contains(jobs, `"write-back"`) {
		t.Errorf("a refused edit made a job: %s", jobs)
	}

	if head, err := w.fake.Head(abandonRepo, "main"); err != nil || head.ID != main.ID {
		t.Errorf("main moved: %+v, %v", head, err)
	}
}

// TestEditNeedsAPool checks the namespace with no runner pool: the start gives
// the code of the pool, and makes no call to the Git host.
func TestEditNeedsAPool(t *testing.T) {
	t.Parallel()

	w := newWriteBackWorld(t, func(*Server) {})
	w.fake.ResetRequests()

	got := string(w.request(t, http.MethodPost, jobsPath, editBody("a", ""), http.StatusConflict))
	if !strings.Contains(got, "runner.pool-required") || !strings.Contains(got, `"feature":"write-back"`) ||
		w.fake.Calls() != 0 {
		t.Fatalf("a start with no pool = %s, %d calls", got, w.fake.Calls())
	}
}

// TestEditWhileTheGitHostIsDown checks the answer to a new start and to a retry
// of an earlier start.
func TestEditWhileTheGitHostIsDown(t *testing.T) {
	t.Parallel()

	w := newEditWorld(t, "")

	w.key = "k-1"
	first := w.start(t, editBody("b", ""))
	w.delivered(t, first.ID)

	restore := w.fake.Unavailable(time.Second)

	if again := w.start(t, editBody("b", "")); again.ID != first.ID {
		t.Fatalf("a retry while the Git host is down gave the job %s, want %s", again.ID, first.ID)
	}

	w.key = ""

	got := string(w.request(t, http.MethodPost, jobsPath, editBody("a", ""), http.StatusServiceUnavailable))
	if !strings.Contains(got, "job.git-host-unavailable") {
		t.Fatalf("a start while the Git host is down = %s", got)
	}

	restore()
	w.delivered(t, w.start(t, editBody("a", "")).ID)
}

// TestEditOverTheLimitOfTheApp checks that the answer names the limit of the app
// when a start needs more signed calls than the app may make in one minute.
func TestEditOverTheLimitOfTheApp(t *testing.T) {
	t.Parallel()

	limits := forge.DefaultCheckLimits()
	limits.PerApp = 1

	w := newEditWorld(t, "", WithGitHostCheckLimits(limits))

	got := string(w.request(t, http.MethodPost, jobsPath, editBody("a", ""), http.StatusServiceUnavailable))
	if !strings.Contains(got, "git-host.app-budget-spent") || !strings.Contains(got, "Retry the request in ") {
		t.Fatalf("a start over the limit of the app = %s", got)
	}
}

// TestWriteBackWaitsInMaintenance checks that the executor asks for the state of
// the installation, and that it then finds no work.
func TestWriteBackWaitsInMaintenance(t *testing.T) {
	t.Parallel()

	var executor *writebacksvc.Service

	w := newWriteBackWorld(t, func(srv *Server) { executor, srv.writeBackExecutor = srv.writeBackExecutor, nil })

	state, ok := w.cfg.namespaceStore.(maintenance.Store)
	if !ok || executor == nil {
		t.Fatal("the server has no installation state or no executor")
	}

	if err := executor.RunOnce(t.Context()); !errors.Is(err, durable.ErrNoWork) ||
		errors.Is(err, maintenance.ErrInMaintenance) {
		t.Fatalf("RunOnce = %v, want ErrNoWork", err)
	}

	if err := state.SetState(t.Context(), maintenance.StateMaintenance); err != nil {
		t.Fatal(err)
	}

	if err := executor.RunOnce(t.Context()); !errors.Is(err, durable.ErrNoWork) ||
		!errors.Is(err, maintenance.ErrInMaintenance) {
		t.Fatalf("RunOnce in maintenance = %v, want ErrNoWork and ErrInMaintenance", err)
	}
}
