package jobs_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	jobsapi "opendustpan.org/opendustpan/internal/api/jobs"
	"opendustpan.org/opendustpan/internal/writebacksvc"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/forge"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
)

const (
	editsURL    = jobsURL + "/" + testJob + "/edits"
	approveHold = "job:approve opentofu:acme/net"
	readHold    = "job:read opentofu:acme/net"
)

// fakeViewer shows one key to every caller.
type fakeViewer struct {
	requests []writebacksvc.ViewRequest
	err      error
}

func (v *fakeViewer) View(_ context.Context, req *writebacksvc.ViewRequest) (writebacksvc.View, error) {
	v.requests = append(v.requests, *req)

	return writebacksvc.View{BaseCommit: "base", Values: []writebacksvc.EditValue{
		{Path: "a.tfvars.json", Key: "size", Before: []byte("2"), Secret: false, After: []byte(`"` + editValue + `"`)},
		{Path: "a.tfvars.json", Key: "token", Before: nil, Secret: true, After: nil},
	}}, v.err
}

func getEdits(
	t *testing.T, authz identity.Authorizer, viewer jobsapi.EditViewer, entries *recordingAudit, token string,
) *httptest.ResponseRecorder {
	t.Helper()

	return getEditsOf(t, authz, viewDeps(newFakeJobs(editStarter(t, job.SourceAPI).started), entries), viewer, token)
}

func viewDeps(jobs *fakeJobs, entries *recordingAudit) handlerDeps {
	return handlerDeps{
		jobs: jobs, units: unitsOf(testUnit), starter: nil, entries: entries,
		artifacts: nil, planReaders: nil, logs: nil, cursors: nil,
	}
}

func getEditsOf(
	t *testing.T, authz identity.Authorizer, deps handlerDeps, viewer jobsapi.EditViewer, token string,
) *httptest.ResponseRecorder {
	t.Helper()

	cfg := handlerConfig(t, authz, deps)
	cfg.Edits = viewer
	h := serveConfig(t, cfg)

	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, editsURL, nil)
	if token != "" {
		req.Header.Set("Authorization", "token "+token)
	}

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	return rec
}

func noEntries() *recordingAudit { return &recordingAudit{Store: nil, mu: sync.Mutex{}, entries: nil} }

func TestEditsRoute(t *testing.T) {
	t.Parallel()

	for _, hold := range []string{approveHold, writeBackHold} {
		viewer := &fakeViewer{requests: nil, err: nil}

		rec := getEdits(t, newAuthorizer(append(readsNamespace(), readHold, hold)...), viewer, noEntries(), testToken)
		want := `{"baseCommit":"base","edits":[{"path":"a.tfvars.json","key":"size","before":2,"after":"` + editValue +
			`"},{"path":"a.tfvars.json","key":"token","secret":true}]}`

		if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != want ||
			rec.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("with %s: %d %s %v", hold, rec.Code, rec.Body.String(), rec.Header())
		}

		if len(viewer.requests) != 1 || viewer.requests[0].Principal.Subject != "ada" ||
			viewer.requests[0].Entry.Subject != "ada" || viewer.requests[0].Job.ID != testJob {
			t.Errorf("requests = %+v", viewer.requests)
		}
	}
}

// TestEditsRouteRefuses checks that a caller without one of the actions gets no
// value, also when the viewer would give it.
func TestEditsRouteRefuses(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name   string
		token  string
		holds  []string
		status int
		denied int
	}{
		{"no sign-in", "", append(readsNamespace(), readHold, approveHold), http.StatusUnauthorized, 0},
		{"no read of the job", testToken, append(readsNamespace(), approveHold), http.StatusNotFound, 1},
		{"no read of the namespace", testToken, []string{readHold, approveHold}, http.StatusNotFound, 1},
		{"a reader of the job", testToken, append(readsNamespace(), readHold), http.StatusForbidden, 1},
		{
			"a planner", testToken, append(startsPlan(), readHold, "unit:run-apply opentofu:acme/net"),
			http.StatusForbidden, 1,
		},
		{
			"an approver of a different unit", testToken,
			append(readsNamespace(), readHold, "job:approve opentofu:acme/other"), http.StatusForbidden, 1,
		},
	} {
		viewer := &fakeViewer{requests: nil, err: nil}
		entries := noEntries()

		rec := getEdits(t, newAuthorizer(tt.holds...), viewer, entries, tt.token)
		if rec.Code != tt.status || strings.Contains(rec.Body.String(), editValue) || len(viewer.requests) != 0 {
			t.Errorf("%s: %d %s, want %d and no view", tt.name, rec.Code, rec.Body.String(), tt.status)
		}

		if len(entries.entries) != tt.denied {
			t.Errorf("%s: %d entries, want %d", tt.name, len(entries.entries), tt.denied)
		}
	}
}

// TestEditsRouteRecordsADenialOfTheViewer checks a caller that only the viewer
// refuses, for example because of an access limit.
func TestEditsRouteRecordsADenialOfTheViewer(t *testing.T) {
	t.Parallel()

	viewer := &fakeViewer{requests: nil, err: fmt.Errorf("%w: a limit", identity.ErrDenied)}
	entries := noEntries()

	rec := getEdits(t, newAuthorizer(append(readsNamespace(), readHold, approveHold)...), viewer, entries, testToken)
	if rec.Code != http.StatusForbidden || strings.Contains(rec.Body.String(), editValue) {
		t.Errorf("edits = %d %s", rec.Code, rec.Body.String())
	}

	if len(entries.entries) != 1 || entries.entries[0].Outcome != audit.OutcomeDenied ||
		entries.entries[0].Object != "opentofu:acme/net" {
		t.Errorf("entries = %+v, want one denial", entries.entries)
	}
}

// TestEditsRouteOfADamagedJob checks that the route shows no value of a job that
// the store cannot read.
func TestEditsRouteOfADamagedJob(t *testing.T) {
	t.Parallel()

	store := newFakeJobs()
	store.damaged = map[job.ID]fakeDamaged{testJob: {
		row: job.DamagedRow{ID: testJob, UnitID: testUnit, Reason: "the body is not JSON", State: "", Version: 0},
		ns:  "acme",
	}}
	viewer := &fakeViewer{requests: nil, err: nil}

	holds := append(readsUnits(testUnit), "job:approve opentofu:acme/net-"+testUnit)

	rec := getEditsOf(t, newAuthorizer(holds...), viewDeps(store, noEntries()), viewer, testToken)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "job.damaged") ||
		len(viewer.requests) != 0 {
		t.Errorf("edits of a damaged job = %d %s", rec.Code, rec.Body.String())
	}
}

// TestEditsRouteOfAnUnreadableFile checks the answer when the server cannot read
// a file at the base commit.
func TestEditsRouteOfAnUnreadableFile(t *testing.T) {
	t.Parallel()

	viewer := &fakeViewer{requests: nil, err: fmt.Errorf("%w: file %q", job.ErrInvalid, "a.tfvars.json")}

	rec := getEdits(
		t, newAuthorizer(append(readsNamespace(), readHold, approveHold)...), viewer, noEntries(), testToken,
	)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "job.invalid") ||
		strings.Contains(rec.Body.String(), editValue) {
		t.Errorf("edits = %d %s", rec.Code, rec.Body.String())
	}
}

// TestEditsRouteErrors checks the answer to each error of the viewer.
func TestEditsRouteErrors(t *testing.T) {
	t.Parallel()

	const hidden = "text-of-the-host"

	for _, tt := range []struct {
		err    error
		status int
		code   string
	}{
		{job.ErrNotFound, http.StatusNotFound, "job.not-found"},
		{writebacksvc.ErrBaseGone, http.StatusConflict, "job.base-commit-gone"},
		{writebacksvc.ErrTooManyViews, http.StatusTooManyRequests, "job.too-many-edits"},
		{forge.ErrUnavailable, http.StatusServiceUnavailable, "job.git-host-unavailable"},
		{forge.ErrAuth, http.StatusConflict, "job.git-host-refused"},
		{errDriver, http.StatusInternalServerError, ""},
	} {
		viewer := &fakeViewer{requests: nil, err: fmt.Errorf("%w: %s", tt.err, hidden)}

		rec := getEdits(
			t,
			newAuthorizer(append(readsNamespace(), readHold, approveHold)...),
			viewer,
			noEntries(),
			testToken,
		)
		if rec.Code != tt.status || strings.Contains(rec.Body.String(), hidden) ||
			strings.Contains(rec.Body.String(), editValue) || !strings.Contains(rec.Body.String(), tt.code) ||
			rec.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("%v: %d %s, want %d %s", tt.err, rec.Code, rec.Body.String(), tt.status, tt.code)
		}
	}
}
