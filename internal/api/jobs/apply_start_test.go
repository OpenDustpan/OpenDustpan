package jobs_test

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/errcode/errcodetest"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
)

const (
	warnRecord     = "gdr-abcdefghijklmnopqrst"
	goodApplyStart = `{"decision":"` + warnRecord + `"}`
)

func applyStartURL() string { return jobPath("acme", testJob) + "/apply-starts" }

func TestApplyStartIsDeclared(t *testing.T) {
	t.Parallel()

	rt := routeWithSuffix(newActionsRig(t).h.Routes(), "/apply-starts")
	if rt == nil || !slices.Equal(rt.Reads, []identity.Action{identity.ActionJobRead}) ||
		!slices.Contains(rt.Writes, identity.ActionUnitRunApply) || !rt.ETag || rt.IdempotencyKey {
		t.Fatalf("route = %+v, want a POST that needs job:read and declares the run actions", rt)
	}
}

// TestApplyStart proves that the service gets the caller, the job of the path and
// the decision, and no agent.
func TestApplyStart(t *testing.T) {
	t.Parallel()

	r := newActionsRig(t, holdsBoth()...)

	rec := r.post(t, applyStartURL(), goodApplyStart)
	if rec.Code != http.StatusCreated || rec.Header().Get("ETag") == "" {
		t.Fatalf("answer = %d %s, want 201 with an ETag", rec.Code, rec.Body.String())
	}

	if len(r.svc.starts) != 1 || r.svc.starts[0].id != testJob || r.svc.starts[0].record != warnRecord ||
		r.svc.starts[0].actor.Agent != "" || r.svc.starts[0].actor.Principal.Subject == "" {
		t.Fatalf("starts = %+v", r.svc.starts)
	}
}

// TestApplyStartRefusesTheRequest proves that a hostile body never reaches the
// service, and that the answer does not repeat it.
func TestApplyStartRefusesTheRequest(t *testing.T) {
	t.Parallel()

	for name, body := range map[string]string{
		"no decision":   `{}`,
		"not an ID":     `{"decision":"<script>"}`,
		"other kind":    `{"decision":"job-abcdefghijklmnopqrst"}`,
		"unknown field": `{"decision":"` + warnRecord + `","subject":"<script>"}`,
		"too long":      `{"decision":"` + strings.Repeat("<script>", 1<<10) + `"}`,
		"not JSON":      `decision`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			r := newActionsRig(t, holdsBoth()...)

			rec := r.post(t, applyStartURL(), body)
			if rec.Code < http.StatusBadRequest || rec.Code >= http.StatusInternalServerError ||
				len(r.svc.starts) != 0 || strings.Contains(rec.Body.String(), "<script>") {
				t.Fatalf("answer = %d %s with %d starts", rec.Code, rec.Body.String(), len(r.svc.starts))
			}
		})
	}
}

// TestApplyStartNeedsReadOfTheJob proves that a caller with no job:read learns
// nothing about the job.
func TestApplyStartNeedsReadOfTheJob(t *testing.T) {
	t.Parallel()

	r := newActionsRig(t, readsNamespace()...)
	if rec := r.post(t, applyStartURL(), goodApplyStart); rec.Code != http.StatusNotFound || len(r.svc.starts) != 0 {
		t.Fatalf("answer = %d with %d starts, want 404", rec.Code, len(r.svc.starts))
	}
}

func TestApplyStartMapsTheErrorsOfTheService(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		err    error
		status int
		code   string
		audit  bool
	}{
		{job.ErrPersonNeeded, http.StatusForbidden, errcode.JobPersonNeeded, true},
		{fmt.Errorf("%w: unit", identity.ErrDenied), http.StatusForbidden, errcode.AccessDenied, true},
		{job.ErrPlanChanged, http.StatusConflict, errcode.JobPlanChanged, true},
		{job.ErrPlanStale, http.StatusConflict, errcode.JobPlanStale, true},
		{job.ErrTransition, http.StatusConflict, errcode.JobWrongState, false},
		{job.ErrFinished, http.StatusConflict, errcode.JobWrongState, false},
		{fmt.Errorf("check: %w", job.ErrUnitGone), http.StatusConflict, errcode.JobWrongState, false},
		{job.ErrConflict, http.StatusConflict, errcode.JobConflict, false},
		{errDriver, http.StatusInternalServerError, errcode.ServerInternal, false},
	} {
		t.Run(tc.err.Error(), func(t *testing.T) {
			t.Parallel()

			r := newActionsRig(t, holdsBoth()...)
			r.svc.err = tc.err

			rec := r.post(t, applyStartURL(), goodApplyStart)
			if rec.Code != tc.status {
				t.Fatalf("status = %d %s, want %d", rec.Code, rec.Body.String(), tc.status)
			}

			errcodetest.CheckAnswer(t, errcodetest.ShapeCamelCase, rec.Code, rec.Body.Bytes(),
				errcodetest.Want{Code: tc.code, Args: nil, RequestBody: nil})

			if tc.audit {
				checkConfirmDenied(t, r)
			} else if len(r.entries.entries) != 0 {
				t.Fatalf("audit entries = %d, want none", len(r.entries.entries))
			}
		})
	}
}

// TestApplyStartRefusesAnotherJob proves that the answer of the service for
// another job or another namespace never leaves the server.
func TestApplyStartRefusesAnotherJob(t *testing.T) {
	t.Parallel()

	other := unitOf(t, "other", testUnit)

	for name, mod := range map[string]func(*job.Job){
		"another ID":        func(j *job.Job) { j.ID = "job-other" },
		"another namespace": func(j *job.Job) { j.Spec.Unit = other },
	} {
		r := newActionsRig(t, holdsBoth()...)
		mod(&r.svc.job)

		rec := r.post(t, applyStartURL(), goodApplyStart)
		if rec.Code < http.StatusInternalServerError || strings.Contains(rec.Body.String(), "job-other") {
			t.Errorf("%s: answer = %d %s", name, rec.Code, rec.Body.String())
		}
	}
}

// TestGetJobShowsWhoCanStartTheApply proves that the document names the action
// while the job waits for a person after a warn, and then the person.
func TestGetJobShowsWhoCanStartTheApply(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		result gate.Result
		start  *job.PlanStart
		want   string
	}{
		"warn":  {gate.ResultWarn, nil, `"startAction":"unit:run-apply"`},
		"error": {gate.ResultError, nil, ""},
		"started": {
			gate.ResultWarn,
			&job.PlanStart{Decision: warnRecord, Subject: "carol", PrincipalID: "prn-carol", At: time.Unix(1, 0).UTC()},
			`"start":{"subject":"carol","principalID":"prn-carol","at":"1970-01-01T00:00:01Z"}`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			r := newActionsRigOf(t, func(j *job.Job) { waitAfter(j, tc.result, tc.start) }, holdsBoth()...)

			rec := serve(t, r.h, request{method: http.MethodGet, path: jobPath("acme", testJob), token: testToken})
			body := rec.Body.String()

			if rec.Code != http.StatusOK || !strings.Contains(body, tc.want) ||
				strings.Contains(body, `"startAction"`) != strings.Contains(tc.want, `"startAction"`) {
				t.Fatalf("answer = %d %s, want %s", rec.Code, body, tc.want)
			}
		})
	}
}

// waitAfter makes j a queued job whose stored plan got result.
func waitAfter(j *job.Job, result gate.Result, start *job.PlanStart) {
	var plan job.PlanRef

	plan.ID = "pln-1"
	apply := j.Phases[0]
	apply.Kind = job.PhaseApply
	apply.Decision = &job.PlanDecision{
		Record: warnRecord, Result: result, Plan: plan.Binding(), At: time.Unix(1, 0).UTC(), Start: start,
	}
	j.Phases = []job.Phase{j.Phases[0], apply}
	j.Phases[0].Kind, j.Phases[0].Plan = job.PhasePlan, &plan
	j.State, j.Wait, j.Current = job.StateQueued, job.WaitPlanGates, 1
}
