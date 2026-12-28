package jobs_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/identity"
	coreinventory "opendustpan.org/opendustpan/pkg/inventory"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// namespaceHolds is a grant of job:read and job:cancel that covers the whole
// namespace acme.
func namespaceHolds() []string {
	return append(readsNamespace(), "job:read acme", "job:cancel acme")
}

// unitAnswer is the part of a cancel answer that names the unit.
type unitAnswer struct {
	ID    string       `json:"id"`
	State string       `json:"state"`
	Unit  answeredUnit `json:"unit"`
}

// answeredUnit is the unit of a cancel answer.
type answeredUnit struct {
	ID      string `json:"id"`
	Tool    string `json:"tool"`
	Name    string `json:"name"`
	Deleted bool   `json:"deleted"`
}

// TestCancelADamagedJobOfADeletedUnit is the hostile table of the route for a
// damaged job whose unit is deleted. Only a grant on the whole namespace
// passes: a grant on the unit under its old name, or on a new unit with the
// same name, never counts.
func TestCancelADamagedJobOfADeletedUnit(t *testing.T) {
	t.Parallel()

	sameName := unitsOf("unt-new")
	e := sameName["unt-new"]
	e.Name = "net-" + testUnit
	sameName["unt-new"] = e

	foreign := unitsOf(testUnit)
	e = foreign[testUnit]
	e.Namespace = "other"
	foreign[testUnit] = e

	onUnit := append(readsUnits(testUnit), "job:cancel opentofu:acme/net-"+testUnit)

	tests := []struct {
		name      string
		rowNs     namespace.Name
		units     coreinventory.Reader
		holds     []string
		wantCode  int
		wantCalls int
		wantDeny  int
	}{
		{"a grant on the namespace", "acme", unitsOf(), namespaceHolds(), http.StatusOK, 1, 0},
		{"a new unit has the name", "acme", sameName, namespaceHolds(), http.StatusOK, 1, 0},
		{"no grant", "acme", unitsOf(), []string{"nothing"}, http.StatusNotFound, 0, 0},
		{"a grant on the unit only", "acme", unitsOf(), onUnit, http.StatusNotFound, 0, 0},
		{"a grant on the new unit with the same name", "acme", sameName, onUnit, http.StatusNotFound, 0, 0},
		{
			"job:cancel on the unit only", "acme", unitsOf(), append(onUnit, "job:read acme"),
			http.StatusForbidden, 0, 1,
		},
		{"no job:read on the namespace", "acme", unitsOf(), []string{"job:cancel acme"}, http.StatusNotFound, 0, 0},
		{"the row is of another namespace", "other", unitsOf(), namespaceHolds(), http.StatusNotFound, 0, 0},
		{"the unit lives in another namespace", "acme", foreign, namespaceHolds(), http.StatusNotFound, 0, 0},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			h, svc, entries := damagedCancelRig(t, tc.rowNs, tc.units, tc.holds...)

			if got := cancelDamaged(t, h, cancelURL(string(testJob))); got != tc.wantCode {
				t.Errorf("status = %d, want %d", got, tc.wantCode)
			}

			if n := len(svc.called()); n != tc.wantCalls {
				t.Errorf("the service got %d cancels, want %d", n, tc.wantCalls)
			}

			if n := cancelDenials(entries); n != tc.wantDeny {
				t.Errorf("refusal entries for job:cancel = %d, want %d", n, tc.wantDeny)
			}
		})
	}
}

// TestCancelOfADeletedUnitSaysSo proves that the answer names the unit by its
// ID and says that it is deleted, with no name that a new unit can have.
func TestCancelOfADeletedUnitSaysSo(t *testing.T) {
	t.Parallel()

	live := runningJob(t, testJob).Spec.Unit

	tests := []struct {
		name string
		// units is what the route sees, and answered what the service cancels on.
		units    coreinventory.Reader
		answered identity.Object
		deleted  bool
	}{
		{"deleted for both", unitsOf(), identity.NamespaceObject("acme"), true},
		{"deleted after the route found it", unitsOf(testUnit), identity.NamespaceObject("acme"), true},
		{"restored after the route missed it", unitsOf(), live, false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			holds := append(namespaceHolds(), readsUnits(testUnit)...)
			h, svc, _ := damagedCancelRig(
				t,
				"acme",
				tc.units,
				append(holds, "job:cancel opentofu:acme/net-"+testUnit)...,
			)

			// The service answers only what the row proves.
			var bare job.Job

			svc.job = bare
			svc.job.ID, svc.job.State, svc.job.Spec.Unit = testJob, job.StateCanceled, tc.answered

			got := cancelAnswer(t, h)
			if got.State != "canceled" || got.Unit.Deleted != tc.deleted || (got.Unit.Name == "") != tc.deleted {
				t.Errorf("answer = %+v, want deleted %v", got, tc.deleted)
			}

			if tc.deleted && (got.Unit.ID != testUnit || got.Unit.Tool != "") {
				t.Errorf("unit = %+v, want only the ID %s", got.Unit, testUnit)
			}
		})
	}
}

// cancelAnswer cancels the damaged job and returns the answer.
func cancelAnswer(t *testing.T, h http.Handler) unitAnswer {
	t.Helper()

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, cancelURL(string(testJob)),
		strings.NewReader(`{"reason":"the row is damaged"}`))
	req.Header.Set("Authorization", "token "+testToken)

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	var got unitAnswer
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("cancel = %d %s, %v; want 200", rec.Code, rec.Body.String(), err)
	}

	return got
}

// TestDamagedJobOfADeletedUnitAnswers409 proves that each other route tells a
// reader of the namespace that the job is damaged, and tells a caller with a
// grant on the unit only nothing.
func TestDamagedJobOfADeletedUnitAnswers409(t *testing.T) {
	t.Parallel()

	reader := append(namespaceHolds(),
		"job:approve acme", "unit:redact acme", "job:read-logs acme", string(identity.ActionJobReadPlans)+" acme")

	for _, rt := range damagedReadRoutes() {
		t.Run(rt.name, func(t *testing.T) {
			t.Parallel()

			path := jobPath("acme", testJob) + rt.suffix

			h, _ := damagedReadRig(t, "acme", testUnit, unitsOf(), newAuthorizer(reader...))
			unit := `"unit":{"id":"` + testUnit + `","tool":"","name":"","deleted":true}`
			if rec := sendTo(t, h, rt.method, path); rec.Code != http.StatusConflict ||
				!strings.Contains(rec.Body.String(), unit) {
				t.Errorf("a reader of the namespace gets %d %s, want 409 with %s", rec.Code, rec.Body.String(), unit)
			}

			h, _ = damagedReadRig(t, "acme", testUnit, unitsOf(), newAuthorizer(readerHolds()...))
			if rec := sendTo(t, h, rt.method, path); rec.Code != http.StatusNotFound ||
				strings.Contains(rec.Body.String(), testUnit) {
				t.Errorf(
					"a caller with a grant on the unit gets %d %s, want 404 with no unit",
					rec.Code,
					rec.Body.String(),
				)
			}
		})
	}
}

// TestListShowsADamagedJobOfADeletedUnit proves that the job list shows such a
// row to a reader of the whole namespace, as a row of a deleted unit.
func TestListShowsADamagedJobOfADeletedUnit(t *testing.T) {
	t.Parallel()

	jobs := newFakeJobs()
	jobs.listed = func(job.Filter) job.Page {
		return job.Page{Jobs: nil, Damaged: []job.DamagedRow{{
			ID: testJob, UnitID: testUnit, Reason: "the body is not JSON", State: job.StateQueued, Version: 0,
		}}, After: ""}
	}

	h := newWorkerHandler(t, newAuthorizer(namespaceHolds()...), handlerDeps{
		jobs: jobs, units: unitsOf(), starter: nil, entries: nil, artifacts: nil, planReaders: nil, logs: nil,
		cursors: nil,
	}, nil)

	code, got := getList(t, h, "")
	if code != http.StatusOK || len(got.DamagedJobs.Rows) != 1 {
		t.Fatalf("list = %d with %d damaged rows, want 200 with 1", code, len(got.DamagedJobs.Rows))
	}

	if u := got.DamagedJobs.Rows[0].Unit; u.ID != testUnit || !u.Deleted || u.Name != "" {
		t.Errorf("unit = %+v, want the deleted unit %s with no name", u, testUnit)
	}
}
