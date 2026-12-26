package jobs_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	jobsapi "opendustpan.org/opendustpan/internal/api/jobs"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
)

const ownJobPath = "/api/dustpan/v1/namespaces/{namespace}/jobs/{job_id}"

// jobPrincipals are a job token of job-1 and the callers with one mark of it only.
func jobPrincipals() map[string]identity.Principal {
	var token identity.Principal

	token.Subject, token.Credential, token.JobID = "ada", identity.CredentialJobToken, "job-1"

	onlyJob, onlyCredential := token, token
	onlyJob.Credential, onlyCredential.JobID = "", ""

	return map[string]identity.Principal{
		"job token": token, "job ID only": onlyJob, "credential only": onlyCredential,
	}
}

// jobRequest is a request that names the job id in its path.
func jobRequest(t *testing.T, method, id string) *http.Request {
	t.Helper()

	r := httptest.NewRequestWithContext(t.Context(), method, "/", nil)
	r.SetPathValue("namespace", "acme")
	r.SetPathValue("job_id", id)

	return r
}

// TestOwnJobCheckAlone sends each hostile request directly to the check, as if the
// server had no list of routes. Only the read of the own job passes, and only for a
// complete job token.
func TestOwnJobCheckAlone(t *testing.T) {
	t.Parallel()

	h := newHandler(t, newAuthorizer(), newFakeJobs()).Handler

	for name, p := range jobPrincipals() {
		for _, tc := range []struct {
			method, path, id string
			own              bool
		}{
			{http.MethodGet, ownJobPath, "job-1", true},
			{http.MethodGet, ownJobPath, "job-2", false},
			{http.MethodGet, ownJobPath, "", false},
			{http.MethodPost, ownJobPath, "job-1", false},
			{http.MethodGet, ownJobPath + "/logs/{phase}", "job-1", false},
			{http.MethodPost, ownJobPath + "/cancel", "job-1", false},
		} {
			pass := tc.own && name == "job token"

			err := jobsapi.CheckOwnJob(h, jobRequest(t, tc.method, tc.id), p, tc.path)
			if pass != (err == nil) {
				t.Errorf("%s: %s %s of %q = %v, want pass %t", name, tc.method, tc.path, tc.id, err, pass)
			}
		}
	}

	var person identity.Principal

	person.Subject = "ada"

	if err := jobsapi.CheckOwnJob(h, jobRequest(t, http.MethodGet, "job-2"), person, ownJobPath); err != nil {
		t.Errorf("a person = %v, want pass", err)
	}
}

// TestServeJobAlone gives the handler a job that the lookup should not have found.
// Only the job token of that job gets an answer, and the answer has no login.
func TestServeJobAlone(t *testing.T) {
	t.Parallel()

	h := newHandler(t, newAuthorizer(), newFakeJobs()).Handler

	serve := func(p identity.Principal, id job.ID) (int, string) {
		var j job.Job

		j.ID, j.StartedBy = id, "person-a"
		rec := httptest.NewRecorder()
		jobsapi.ServeJob(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil), h, p, &j)

		return rec.Code, rec.Body.String()
	}

	for name, p := range jobPrincipals() {
		if status, body := serve(p, "job-2"); status != http.StatusNotFound {
			t.Errorf("%s: another job = %d %s, want 404", name, status, body)
		}

		if status, body := serve(p, "job-1"); strings.Contains(body, "person-a") ||
			(status == http.StatusOK) != (name == "job token") {
			t.Errorf("%s: own job = %d %s, want no login", name, status, body)
		}
	}

	var person identity.Principal

	if status, body := serve(person, "job-2"); status != http.StatusOK || !strings.Contains(body, "person-a") {
		t.Errorf("a person = %d %s, want the starter", status, body)
	}
}

// TestJobTokenNeedsJobRead asks for the own job when the starter lost job:read.
func TestJobTokenNeedsJobRead(t *testing.T) {
	t.Parallel()

	unit, err := identity.UnitObject("opentofu", "acme", "web")
	if err != nil {
		t.Fatalf("unit: %v", err)
	}

	held := string(identity.ActionJobRead) + " " + unit.String()
	r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil)

	for name, p := range jobPrincipals() {
		if jobsapi.AuthorizeJobRead(newHandler(t, newAuthorizer(), newFakeJobs()).Handler, r, p, unit) == nil {
			t.Errorf("%s without job:read passes", name)
		}

		holder := newHandler(t, newAuthorizer(held), newFakeJobs()).Handler
		if readErr := jobsapi.AuthorizeJobRead(holder, r, p, unit); readErr != nil {
			t.Errorf("%s with job:read = %v, want pass", name, readErr)
		}
	}
}
