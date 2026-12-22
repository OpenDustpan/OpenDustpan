package jobs_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/plansummary"
	"opendustpan.org/opendustpan/internal/tofuplan"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/secret"
)

const planURL = "/api/dustpan/v1/namespaces/acme/jobs/" + testJob + "/plan/summary"

// planSecret is the sensitive value of the real plan of package tofuplan.
const planSecret = "made-up-password"

// fakePlans is an artifact reader that holds one plan part.
type fakePlans struct {
	data    string
	openErr error
	readErr error
	// entered and block hold an open part, when they are not nil.
	entered chan struct{}
	block   chan struct{}

	mu    sync.Mutex
	opens []string
}

func (f *fakePlans) OpenPlanPart(
	_ context.Context, ns namespace.Name, plan string, kind job.OutputKind,
) (io.ReadCloser, error) {
	f.mu.Lock()
	f.opens = append(f.opens, ns.String()+" "+plan+" "+string(kind))
	f.mu.Unlock()

	if f.block != nil {
		f.entered <- struct{}{}
		<-f.block
	}

	if f.openErr != nil {
		return nil, f.openErr
	}

	return &fakeLogReader{data: f.data, bad: "", err: f.readErr}, nil
}

func (*fakePlans) OpenLog(context.Context, namespace.Name, string) (io.ReadCloser, error) {
	return nil, errUnexpected
}

func plansOf(data string) *fakePlans {
	return &fakePlans{
		data: data, openErr: nil, readErr: nil, entered: nil, block: nil, mu: sync.Mutex{}, opens: nil,
	}
}

// errStoreText is an error of the store with a text that no answer may hold.
var errStoreText = errors.New(planSecret)

// failingPlans returns a reader that opens no part.
func failingPlans(err error) *fakePlans {
	f := plansOf("")
	f.openErr = err

	return f
}

// changedPlans returns a reader whose part fails its hash check at the end.
func changedPlans(data string) *fakePlans {
	f := plansOf(data)
	f.readErr = secret.ErrDecrypt

	return f
}

func realPlan(t *testing.T) string {
	t.Helper()

	data, err := os.ReadFile("../../tofuplan/testdata/summary/plan.json")
	if err != nil {
		t.Fatal(err)
	}

	return string(data)
}

// planHolds are the checks of a caller that can read the job and its plan.
func planHolds() []string {
	return append(holdsBoth(), string(identity.ActionJobReadPlans)+" opentofu:acme/net")
}

func planHandler(t *testing.T, holds []string, j *job.Job, plans *fakePlans) testHandler {
	t.Helper()

	return newWorkerHandler(t, newAuthorizer(holds...), handlerDeps{
		jobs: newFakeJobs(*j), units: nil, starter: nil, entries: nil, artifacts: plans,
		planReaders: []plansummary.PlanReader{tofuplan.SummaryReader{}}, logs: nil, cursors: nil,
	}, nil)
}

type planAnswer struct {
	PlanBinding    planAnswerBinding  `json:"planBinding"`
	Tool           string             `json:"tool"`
	Revealed       bool               `json:"revealed"`
	Counts         map[string]int     `json:"counts"`
	NeedsAttention int                `json:"needsAttention"`
	Changes        []planAnswerChange `json:"changes"`
	NextPageToken  string             `json:"nextPageToken"`
	ErrorCode      string             `json:"errorCode"`
}

type planAnswerBinding struct {
	Plan          string `json:"plan"`
	DisplaySHA256 string `json:"displaySha256"`
	ApplySHA256   string `json:"applySha256"`
	StateVersion  string `json:"stateVersion"`
}

type planAnswerChange struct {
	Address string `json:"address"`
	Kind    string `json:"kind"`
}

func getPlan(t *testing.T, h http.Handler, query string) (*httptest.ResponseRecorder, planAnswer) {
	t.Helper()

	rec := serve(t, h, request{method: http.MethodGet, path: planURL + query, token: testToken})

	var out planAnswer
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode %q: %v", rec.Body.String(), err)
	}

	if got := rec.Header().Get("Cache-Control"); got != "no-store" && rec.Code != http.StatusForbidden {
		t.Errorf("Cache-Control = %q, want no-store", got)
	}

	return rec, out
}

func TestPlanSummaryMasksARealPlan(t *testing.T) {
	t.Parallel()

	j := runningJob(t, testJob)
	plans := plansOf(realPlan(t))

	if !strings.Contains(plans.data, planSecret) {
		t.Fatal("the plan does not hold the secret, so this test proves nothing")
	}

	rec, got := getPlan(t, planHandler(t, planHolds(), &j, plans), "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d %s", rec.Code, rec.Body.String())
	}

	if strings.Contains(rec.Body.String(), planSecret) {
		t.Error("the answer holds the sensitive value")
	}

	if !strings.Contains(rec.Body.String(), `{"state":"masked","reason":"sensitive"}`) {
		t.Error("the answer marks no value as masked")
	}

	binding := planAnswerBinding{Plan: "pln-1", DisplaySHA256: "ab", ApplySHA256: "", StateVersion: "sv-1"}
	if got.PlanBinding != binding || got.Tool != "OpenTofu" || got.Revealed {
		t.Errorf("answer = %+v, want the masked plan pln-1", got)
	}

	wantCounts(t, &got)

	if want := []string{"acme pln-1 plan-display"}; !slices.Equal(plans.opens, want) {
		t.Errorf("opens = %q, want %q", plans.opens, want)
	}
}

// wantCounts checks the counts of an answer that holds the whole plan.
func wantCounts(t *testing.T, got *planAnswer) {
	t.Helper()

	total := 0
	for _, n := range got.Counts {
		total += n
	}

	if total != len(got.Changes) || total == 0 || got.Counts["delete"] == 0 || got.NeedsAttention == 0 {
		t.Errorf("counts = %v, attention = %d for %d changes", got.Counts, got.NeedsAttention, len(got.Changes))
	}
}

func TestPlanSummaryPages(t *testing.T) {
	t.Parallel()

	j := runningJob(t, testJob)
	h := planHandler(t, planHolds(), &j, plansOf(realPlan(t)))
	_, whole := getPlan(t, h, "")

	var (
		paged []planAnswerChange
		token string
	)

	for range len(whole.Changes) {
		_, page := getPlan(t, h, "?pageSize=2&pageToken="+token)
		if len(page.Changes) > 2 || page.Counts["delete"] != whole.Counts["delete"] ||
			page.NeedsAttention != whole.NeedsAttention {
			t.Errorf("page = %+v, want at most 2 changes and the counts of the plan", page)
		}

		paged = append(paged, page.Changes...)

		if token = page.NextPageToken; token == "" {
			break
		}
	}

	if !slices.Equal(paged, whole.Changes) {
		t.Errorf("pages = %v, want %v", paged, whole.Changes)
	}

	// A new plan refuses the token of the plan before.
	_, first := getPlan(t, h, "?pageSize=2")
	next := runningJob(t, testJob)
	next.Phases[0].Plan.ID = "pln-2"

	rec, got := getPlan(t, planHandler(t, planHolds(), &next, plansOf(realPlan(t))),
		"?pageSize=2&pageToken="+first.NextPageToken)
	if rec.Code != http.StatusBadRequest || got.ErrorCode != errcode.RequestPageTokenInvalid {
		t.Errorf("token of another plan = %d %s", rec.Code, rec.Body.String())
	}
}

func TestPlanSummaryRefusesABadQuery(t *testing.T) {
	t.Parallel()

	j := runningJob(t, testJob)
	plans := plansOf(realPlan(t))
	h := planHandler(t, planHolds(), &j, plans)

	for _, query := range []string{
		"?pageSize=0", "?pageSize=-1", "?pageSize=201", "?pageSize=x", "?pageToken=x", "?pageToken=e30",
		"?pageToken=eyJwIjoicGxuLTEiLCJmIjotMX0", "?pageToken=" + strings.Repeat("a", 9000), "?pageSize=%zz",
	} {
		if rec, _ := getPlan(t, h, query); rec.Code != http.StatusBadRequest {
			t.Errorf("%.40s = %d, want 400", query, rec.Code)
		}
	}

	if len(plans.opens) != 0 {
		t.Errorf("a bad query opened the plan: %q", plans.opens)
	}

	// The token is well formed, and the plan has no such change.
	rec, _ := getPlan(t, h, "?pageToken=eyJwIjoicGxuLTEiLCJmIjo5OTk5OTl9")
	if rec.Code != http.StatusBadRequest {
		t.Errorf("a token after the last change = %d, want 400", rec.Code)
	}
}

func TestPlanSummaryNeedsEachAction(t *testing.T) {
	t.Parallel()

	j := runningJob(t, testJob)

	for i, want := range []int{http.StatusNotFound, http.StatusNotFound, http.StatusForbidden} {
		plans := plansOf(realPlan(t))
		holds := slices.Delete(planHolds(), i, i+1)

		rec := serve(t, planHandler(t, holds, &j, plans),
			request{method: http.MethodGet, path: planURL, token: testToken})
		if rec.Code != want || strings.Contains(rec.Body.String(), "terraform_data") || len(plans.opens) != 0 {
			t.Errorf("without %s = %d %s, opens %q; want %d and no plan", planHolds()[i], rec.Code,
				rec.Body.String(), plans.opens, want)
		}
	}
}

func TestPlanSummaryErrors(t *testing.T) {
	t.Parallel()

	valid := realPlan(t)

	tests := []struct {
		name   string
		job    func(j *job.Job)
		plans  *fakePlans
		status int
		code   string
	}{
		{"no plan yet", func(j *job.Job) { j.Phases[0].Plan = nil }, plansOf(valid), 404, errcode.JobPlanNotAvailable},
		{"no phase", func(j *job.Job) { j.Phases = nil }, plansOf(valid), 404, errcode.JobPlanNotAvailable},
		{
			"no readable part", func(j *job.Job) { j.Phases[0].Plan.Parts = nil }, plansOf(valid), 404,
			errcode.JobPlanNotAvailable,
		},
		{
			"a new plan phase with no plan",
			func(j *job.Job) {
				again := j.Phases[0]
				again.Plan = nil
				j.Phases = append(j.Phases, again)
			}, plansOf(valid), 404, errcode.JobPlanNotAvailable,
		},
		// A tool can write a part of its plan and then fail.
		{
			"a failed plan phase",
			func(j *job.Job) { j.Current, j.State = 0, job.StateFailed },
			plansOf(valid), 404, errcode.JobPlanNotAvailable,
		},
		{
			"a plan phase that runs", func(j *job.Job) { j.Current = 0 }, plansOf(valid), 404,
			errcode.JobPlanNotAvailable,
		},
		{
			"redacted", func(j *job.Job) { j.Phases[0].Plan.RedactedAt = time.Now() }, plansOf(valid), 410,
			errcode.JobPlanRedacted,
		},
		{
			"shredded key", func(*job.Job) {}, failingPlans(secret.ErrShredded), 410, errcode.JobPlanRedacted,
		},
		{"deleted plan", func(*job.Job) {}, failingPlans(job.ErrNotFound), 410, errcode.JobPlanRedacted},
		{
			"over the size limit",
			func(j *job.Job) { j.Phases[0].Plan.Parts[0].Size = 64<<20 + 1 },
			plansOf(valid),
			422,
			errcode.JobPlanTooLarge,
		},
		{
			"no plan document", func(*job.Job) {}, plansOf(`{"token":"` + planSecret + `"}`), 422,
			errcode.JobPlanUnreadable,
		},
		{"empty part", func(*job.Job) {}, plansOf(""), 422, errcode.JobPlanUnreadable},
		// The hash of the part fails at its end, after the whole valid plan.
		{
			"another hash", func(*job.Job) {}, changedPlans(valid), 500,
			errcode.ServerInternal,
		},
		{
			"store failure", func(*job.Job) {}, failingPlans(errStoreText), 500,
			errcode.ServerInternal,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			j := runningJob(t, testJob)
			tc.job(&j)

			rec, got := getPlan(t, planHandler(t, planHolds(), &j, tc.plans), "")
			if rec.Code != tc.status || got.ErrorCode != tc.code {
				t.Errorf("answer = %d %s, want %d %s", rec.Code, rec.Body.String(), tc.status, tc.code)
			}

			if strings.Contains(rec.Body.String(), planSecret) ||
				strings.Contains(rec.Body.String(), "terraform_data") {
				t.Errorf("the error holds text of the plan: %s", rec.Body.String())
			}
		})
	}
}

// TestPlanSummaryOfAToolWithNoReader serves the plan of a tool that no reader
// knows. The answer is an error, and never an empty plan.
func TestPlanSummaryOfAToolWithNoReader(t *testing.T) {
	t.Parallel()

	j := runningJob(t, testJob)
	h := newWorkerHandler(t, newAuthorizer(planHolds()...), handlerDeps{
		jobs:      newFakeJobs(j),
		units:     nil,
		starter:   nil,
		entries:   nil,
		artifacts: plansOf(realPlan(t)),
		planReaders: []plansummary.PlanReader{
			otherTool{SummaryReader: tofuplan.SummaryReader{}},
		},
		logs:    nil,
		cursors: nil,
	}, nil)

	rec, got := getPlan(t, h, "")
	if rec.Code != http.StatusUnprocessableEntity || got.ErrorCode != errcode.JobPlanUnreadable {
		t.Errorf("answer = %d %s, want 422", rec.Code, rec.Body.String())
	}
}

type otherTool struct{ tofuplan.SummaryReader }

func (otherTool) Tool() string { return "pulumi" }

func TestPlanSummaryLimitsTheReads(t *testing.T) {
	t.Parallel()

	const limit = 2

	j := runningJob(t, testJob)
	plans := plansOf(realPlan(t))
	plans.entered, plans.block = make(chan struct{}), make(chan struct{})
	h := planHandler(t, planHolds(), &j, plans)

	codes := make(chan int, limit)
	for range limit {
		go func() {
			req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, planURL, http.NoBody)
			req.Header.Set("Authorization", "token "+testToken)

			rec := httptest.NewRecorder()
			h.Handler.ServeHTTP(rec, req)
			codes <- rec.Code
		}()

		<-plans.entered
	}

	rec, got := getPlan(t, h, "")
	if rec.Code != http.StatusTooManyRequests || got.ErrorCode != errcode.JobLimit {
		t.Errorf("read %s = %d %s, want 429", strconv.Itoa(limit+1), rec.Code, rec.Body.String())
	}

	close(plans.block)

	for range limit {
		if code := <-codes; code != http.StatusOK {
			t.Errorf("a read under the limit = %d, want 200", code)
		}
	}

	// The slots are free again.
	go func() { <-plans.entered }()

	if rec, _ = getPlan(t, h, ""); rec.Code != http.StatusOK {
		t.Errorf("a read after the others = %d, want 200", rec.Code)
	}
}

// slowWriter is a client that does not read: each write waits for release.
type slowWriter struct {
	*deadlineWriter

	entered chan struct{}
	release chan struct{}
}

func (w *slowWriter) Write(p []byte) (int, error) {
	w.entered <- struct{}{}
	<-w.release

	return w.deadlineWriter.Write(p)
}

// TestPlanSummaryLimitsTheWrites holds the answers of slow clients. Their
// number is above the limit of the reads, so a write holds no read. Each write
// has a time limit.
func TestPlanSummaryLimitsTheWrites(t *testing.T) {
	t.Parallel()

	const limit = 4

	j := runningJob(t, testJob)
	h := planHandler(t, planHolds(), &j, plansOf(realPlan(t)))
	entered, release, done := make(chan struct{}, limit), make(chan struct{}), make(chan struct{})
	writers := make([]*slowWriter, limit)
	before := time.Now()

	for i := range writers {
		writers[i] = &slowWriter{deadlineWriter: newDeadlineWriter(false), entered: entered, release: release}

		go func() {
			req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, planURL, http.NoBody)
			req.Header.Set("Authorization", "token "+testToken)
			h.Handler.ServeHTTP(writers[i], req)

			done <- struct{}{}
		}()

		<-entered
	}

	rec, got := getPlan(t, h, "")
	if rec.Code != http.StatusTooManyRequests || got.ErrorCode != errcode.JobLimit {
		t.Errorf("a read during %d slow writes = %d %s, want 429", limit, rec.Code, rec.Body.String())
	}

	close(release)

	for range limit {
		<-done
	}

	for _, w := range writers {
		if len(w.deadlines) != 2 || !w.deadlines[0].After(before) || !w.deadlines[1].IsZero() {
			t.Errorf("write deadlines = %v, want one ahead and then none", w.deadlines)
		}
	}
}

// TestPlanSummaryEndsALargePage reads a plan whose values are far above the
// size of one page. No change is lost between the pages.
func TestPlanSummaryEndsALargePage(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct{ key, value string }{
		// json.Marshal writes each "<" as six bytes. The answer must hold one.
		"large values": {"f", strings.Repeat("<", 4000)},
		// The answer writes each control character as six bytes.
		"keys of control characters": {strings.Repeat("\x01", 900), "a"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			readLargePages(t, tc.key, tc.value)
		})
	}
}

// readLargePages reads a plan whose changes have many fields with this key and
// value.
func readLargePages(t *testing.T, key, value string) {
	t.Helper()

	const (
		changes = 30
		pageTop = 5 << 20
	)

	fields := make(map[string]string, 40)

	for i := range 40 {
		fields[key+strconv.Itoa(i)] = value
	}

	after, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}

	items := make([]string, changes)
	for i := range items {
		items[i] = `{"address":"r.a` + strconv.Itoa(i) + `","type":"r","change":{"actions":["create"],"before":null,` +
			`"after":` + string(after) + `,"before_sensitive":false,"after_sensitive":{}}}`
	}

	j := runningJob(t, testJob)
	h := planHandler(t, planHolds(), &j, plansOf(`{"format_version":"1.2","planned_values":{},"resource_changes":[`+
		strings.Join(items, ",")+`]}`))

	seen, pages, token := 0, 0, ""

	for range changes {
		rec, page := getPlan(t, h, "?pageSize=200&pageToken="+token)
		if rec.Code != http.StatusOK || rec.Body.Len() > pageTop || len(page.Changes) == 0 {
			t.Fatalf("page = %d with %d bytes and %d changes", rec.Code, rec.Body.Len(), len(page.Changes))
		}

		seen, pages = seen+len(page.Changes), pages+1

		if token = page.NextPageToken; token == "" {
			break
		}
	}

	if seen != changes || pages < 2 {
		t.Errorf("read %d changes in %d pages, want %d in more than one", seen, pages, changes)
	}
}

// TestPlanSummaryOfAPlanThatNobodyCanRead names the plan with no readable part
// in the error, so that a person does not wait for a plan that never comes.
func TestPlanSummaryOfAPlanThatNobodyCanRead(t *testing.T) {
	t.Parallel()

	j := runningJob(t, testJob)
	j.Phases[0].Plan.Parts = nil

	rec, _ := getPlan(t, planHandler(t, planHolds(), &j, plansOf(realPlan(t))), "")
	if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), "stored no readable plan") {
		t.Errorf("answer = %d %s, want 404 that names the missing part", rec.Code, rec.Body.String())
	}
}
