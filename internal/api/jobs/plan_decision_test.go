package jobs_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	jobsapi "opendustpan.org/opendustpan/internal/api/jobs"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// TestGetJobShowsThePlanDecision proves that a phase names the decision record of
// its plan, the result and the time, and that a phase with none has no field.
func TestGetJobShowsThePlanDecision(t *testing.T) {
	t.Parallel()

	stored := runningJob(t, testJob)
	handler := newHandler(t, newAuthorizer(holdsBoth()...), newFakeJobs(stored))
	get := request{method: http.MethodGet, path: jobPath("acme", testJob), token: testToken}

	if rec := serve(t, handler, get); rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), `"decision"`) {
		t.Fatalf("answer = %d %s, want no decision", rec.Code, rec.Body.String())
	}

	const record = "gdr-abcdefghijklmnopqrst"

	for _, tc := range []struct {
		record gate.RecordID
		result gate.Result
		want   string
	}{
		{record, gate.ResultWarn, `"decision":{"record":"` + record + `","result":"warn","at":"1970-01-01T00:00:01Z"}`},
		{
			record, gate.ResultError,
			`"at":"1970-01-01T00:00:01Z","nextEvaluationAt":"1970-01-01T00:10:01Z"}`,
		},
		// A restored row can hold any text. The answer never shows it.
		{"<script>", gate.ResultWarn, ""},
		{record, "<script>", ""},
	} {
		var d job.PlanDecision

		d.Record, d.Result, d.At, d.Plan.Plan = tc.record, tc.result, time.Unix(1, 0).UTC(), "pln-1"
		stored.Phases[0].Decision = &d
		handler = newHandler(t, newAuthorizer(holdsBoth()...), newFakeJobs(stored))

		rec := serve(t, handler, get)
		body := rec.Body.String()

		if rec.Code != http.StatusOK || !strings.Contains(body, tc.want) ||
			strings.Contains(body, `"decision"`) != (tc.want != "") {
			t.Fatalf("%s %s: answer = %d %s, want %q", tc.record, tc.result, rec.Code, body, tc.want)
		}
	}
}

// fakeRecords is a jobsapi.DecisionRecords with one record.
type fakeRecords struct {
	rec gate.Record
	err error
}

func (f fakeRecords) Get(context.Context, namespace.Name, gate.RecordID) (gate.Record, error) {
	return f.rec, f.err
}

// gateResult returns the result of the gate id of the namespace acme.
func gateResult(id gate.ID, mode gate.Mode, matched, failed, skipped bool) gate.PolicyResult {
	return gate.PolicyResult{
		Policy: gate.PolicyID{Scope: gate.NamespaceScope("acme"), ID: id}, Version: 3, Mode: mode,
		Outcome: gate.OutcomeDeny, Matched: matched, Error: failed, Diagnostic: "secret-diagnostic",
		Final: false, Unanswered: false, Skipped: skipped, BrokenBy: "", Message: "message of " + string(id), Note: "",
	}
}

// recordOfJob returns the decision record of testJob.
func recordOfJob() gate.Record {
	var (
		rec  gate.Record
		unit gate.UnitResult
	)

	unit.Gates = []gate.PolicyResult{
		gateResult("matched", gate.ModeEnforce, true, false, false),
		gateResult("failed", gate.ModeEnforce, false, true, false),
		gateResult("only-evaluated", gate.ModeEvaluate, true, false, false),
		gateResult("skipped", gate.ModeEnforce, false, true, true),
		gateResult("no-match", gate.ModeEnforce, false, false, false),
	}
	unit.Gates[2].Note, unit.Gates[4].Note = "note of evaluate", "note of no-match"
	rec.Namespace, rec.Units = "acme", []gate.UnitResult{unit}
	rec.Change = gate.ChangeRef{Kind: gate.ChangeJob, ID: testJob}

	return rec
}

// decisionAnswer is the part of the job document that the tests read.
type decisionAnswer struct {
	Phases []decisionPhase `json:"phases"`
}

type decisionPhase struct {
	Decision decisionDoc `json:"decision"`
}

type decisionDoc struct {
	Record string         `json:"record"`
	Cause  string         `json:"cause"`
	Gates  []decisionGate `json:"gates"`
	// Unchecked holds the gates that could not check facts.
	Unchecked []uncheckedGate `json:"unchecked"`
}

type uncheckedGate struct {
	ID      string `json:"id"`
	Policy  string `json:"policy"`
	Version int64  `json:"version"`
	Note    string `json:"note"`
}

type decisionGate struct {
	ID      string `json:"id"`
	Policy  string `json:"policy"`
	Version int64  `json:"version"`
	Outcome string `json:"outcome"`
	Failed  bool   `json:"failed"`
	Message string `json:"message"`
}

// getDecision reads testJob with a denied plan, from a server with records.
func getDecision(t *testing.T, records jobsapi.DecisionRecords, holds ...string) (decisionAnswer, string) {
	t.Helper()

	var (
		d   job.PlanDecision
		out decisionAnswer
	)

	stored := runningJob(t, testJob)
	d.Record, d.Result, d.At, d.Plan.Plan = "gdr-abcdefghijklmnopqrst", gate.ResultDeny, time.Unix(1, 0).UTC(), "pln-1"
	stored.Phases[0].Decision = &d

	cfg := handlerConfig(t, newAuthorizer(holds...), handlerDeps{
		jobs: newFakeJobs(stored), units: nil, starter: nil, entries: nil, artifacts: nil, planReaders: nil,
		logs: nil, cursors: nil,
	})
	cfg.Decisions = records

	rec := serve(t, serveConfig(t, cfg), request{
		method: http.MethodGet, path: jobPath("acme", testJob), token: testToken,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d %s, want 200", rec.Code, rec.Body.String())
	}

	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode: %v", err)
	}

	if len(out.Phases) == 0 || out.Phases[0].Decision.Record != "gdr-abcdefghijklmnopqrst" {
		t.Fatalf("answer = %s, want the record ID for each caller", rec.Body.String())
	}

	return out, rec.Body.String()
}

// readGates is the check of a caller who may read the gates of acme.
func readGates() string {
	return string(identity.ActionNamespaceReadGates) + " " + identity.NamespaceObject("acme").String()
}

// TestGetJobNamesTheGatesOfTheDecision proves that the answer names each gate
// that gave the result, and no gate that changed nothing.
func TestGetJobNamesTheGatesOfTheDecision(t *testing.T) {
	t.Parallel()

	doc, body := getDecision(t, fakeRecords{rec: recordOfJob(), err: nil}, append(holdsBoth(), readGates())...)

	unchecked := []uncheckedGate{
		{ID: "no-match", Policy: "namespace/acme/no-match", Version: 3, Note: "note of no-match"},
	}
	if got := doc.Phases[0].Decision.Unchecked; !slices.Equal(got, unchecked) {
		t.Errorf("unchecked = %+v, want %+v", got, unchecked)
	}

	gates := doc.Phases[0].Decision.Gates
	if len(gates) != 2 || gates[0].ID != "matched" || gates[0].Failed || gates[1].ID != "failed" ||
		!gates[1].Failed {
		t.Fatalf("gates = %+v, want the matched one and the failed one", gates)
	}

	if g := gates[0]; g.Policy != "namespace/acme/matched" || g.Version != 3 || g.Outcome != "deny" ||
		g.Message != "message of matched" {
		t.Fatalf("gate = %+v", g)
	}

	if strings.Contains(body, "secret-diagnostic") {
		t.Fatalf("the answer has the text of the engine: %s", body)
	}
}

// TestGetJobSaysThatNoGateMatched proves that a caller who may read the gates gets an
// empty list, and the cause, when no gate matched. A missing list says something else.
func TestGetJobSaysThatNoGateMatched(t *testing.T) {
	t.Parallel()

	rec := recordOfJob()
	rec.Units[0].Gates, rec.Units[0].Cause = nil, gate.CauseNoProducer

	doc, _ := getDecision(t, fakeRecords{rec: rec, err: nil}, append(holdsBoth(), readGates())...)
	if doc.Phases[0].Decision.Cause != string(gate.CauseNoProducer) {
		t.Fatalf("cause = %q, want %q", doc.Phases[0].Decision.Cause, gate.CauseNoProducer)
	}

	if got := doc.Phases[0].Decision.Gates; got == nil || len(got) != 0 {
		t.Fatalf("gates = %#v, want an empty list and not a missing one", got)
	}
}

// TestGetJobHidesTheGates proves that a caller who may not read the gates, and a
// record that is not the one of the job, give an answer with no list of gates.
func TestGetJobHidesTheGates(t *testing.T) {
	t.Parallel()

	foreign, otherSpace, order := recordOfJob(), recordOfJob(), recordOfJob()
	foreign.Change.ID, otherSpace.Namespace, order.Change.Kind = "job-other", "other", gate.ChangeChangeOrder

	reader := append(holdsBoth(), readGates())

	for name, tc := range map[string]struct {
		records jobsapi.DecisionRecords
		holds   []string
	}{
		"no action":                {fakeRecords{rec: recordOfJob(), err: nil}, holdsBoth()},
		"record of another job":    {fakeRecords{rec: foreign, err: nil}, reader},
		"record of another space":  {fakeRecords{rec: otherSpace, err: nil}, reader},
		"record of a change order": {fakeRecords{rec: order, err: nil}, reader},
		"no record":                {fakeRecords{rec: recordOfJob(), err: gate.ErrNotFound}, reader},
		"read failed":              {fakeRecords{rec: recordOfJob(), err: errStore}, reader},
		"no store":                 {nil, reader},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			doc, body := getDecision(t, tc.records, tc.holds...)
			if d := doc.Phases[0].Decision; d.Gates != nil || d.Cause != "" || d.Unchecked != nil ||
				strings.Contains(body, "message of") ||
				strings.Contains(body, "note of") {
				t.Fatalf("answer = %s, want no list of gates", body)
			}
		})
	}
}

// TestGetJobHasTheProxyRecordsNextToTheDecision proves that the read of one job fills
// both parts of a phase that the stored job does not hold as such.
func TestGetJobHasTheProxyRecordsNextToTheDecision(t *testing.T) {
	t.Parallel()

	var (
		d   job.PlanDecision
		log job.ProxyLog
	)

	d.Record, d.Result, d.At, d.Plan.Plan = "gdr-abcdefghijklmnopqrst", gate.ResultWarn, time.Unix(1, 0).UTC(), "pln-1"

	stored := runningJob(t, testJob)
	stored.Phases[0].Decision, stored.Phases[0].ProxyLogs = &d, []job.ProxyLog{log}

	rec := serve(t, newHandler(t, newAuthorizer(holdsBoth()...), newFakeJobs(stored)),
		request{method: http.MethodGet, path: jobPath("acme", testJob), token: testToken})

	body := rec.Body.String()
	if rec.Code != http.StatusOK || !strings.Contains(body, `"proxyRecords":{`) ||
		!strings.Contains(body, `"decision":{`) {
		t.Fatalf("answer = %d %s, want the proxy records and the decision", rec.Code, body)
	}
}

// noDecisionRead fails the test if a job token reaches the record store.
type noDecisionRead struct{ t *testing.T }

func (r noDecisionRead) Get(context.Context, namespace.Name, gate.RecordID) (gate.Record, error) {
	r.t.Error("a job token read a decision record")

	return gate.Record{}, gate.ErrNotFound
}

// TestJobTokenGetsNoPlanDecision checks the separate read of the job by its
// step even when the authorizer would allow the starter to read the gates.
func TestJobTokenGetsNoPlanDecision(t *testing.T) {
	t.Parallel()

	var d job.PlanDecision

	d.Record, d.Result, d.At, d.Plan.Plan = "gdr-abcdefghijklmnopqrst", gate.ResultDeny, time.Unix(1, 0).UTC(), "pln-1"
	stored := runningJob(t, testJob)
	stored.Phases[0].Decision = &d

	cfg := handlerConfig(t, newAuthorizer(append(holdsBoth(), readGates())...), handlerDeps{
		jobs: newFakeJobs(stored), units: nil, starter: nil, entries: nil, artifacts: nil, planReaders: nil,
		logs: nil, cursors: nil,
	})
	cfg.Decisions = noDecisionRead{t: t}
	token := jobPrincipals()["job token"]
	token.JobID = testJob
	rec := httptest.NewRecorder()
	jobsapi.ServeJob(rec, jobRequest(t, http.MethodGet, testJob), serveConfig(t, cfg).Handler, token, &stored)

	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), `"decision"`) {
		t.Fatalf("answer = %d %s, want the job without the plan decision", rec.Code, rec.Body.String())
	}
}
