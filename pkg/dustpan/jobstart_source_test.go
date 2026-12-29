package dustpan_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/source"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/job"
)

const (
	jobsPath = "/api/dustpan/v1/namespaces/acme/jobs"
	// goneRef and unknownCommit are texts of a caller that the Git host does not find.
	goneRef       = "gone-branch"
	unknownCommit = "abababababababababababababababababababab"
)

// startOn starts a plan of the unit network on the location with ref and revision
// through the jobs API.
func (w *fetchWorld) startOn(t *testing.T, ref, revision string) (int, string) {
	t.Helper()

	body, err := json.Marshal(map[string]any{
		"unit": map[string]string{"tool": "opentofu", "name": "network"}, "operation": "plan",
		"location": map[string]string{
			"connection": w.connection, "repository": fetchRepo, "ref": ref, "revision": revision,
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	return w.admin(t, http.MethodPost, jobsPath, string(body))
}

// TestJobStartFetchesSource proves the path of a start through the API: the
// server reads the commit of the branch from the Git host, links the job to one
// snapshot, and the worker gets the pack.
func TestJobStartFetchesSource(t *testing.T) {
	t.Parallel()

	w := newFetchWorld(t)
	w.runWorker(t)

	commit := w.push(t, map[string]string{"main.tf": "\n"})
	if err := w.fake.PushID(fetchRepo, "main", commit); err != nil {
		t.Fatal(err)
	}

	first, second := w.startedJob(t, "main", ""), w.startedJob(t, "main", commit)
	if first.Spec.Location.Revision != commit || first.Spec.RevisionSource() != job.RevisionBranch {
		t.Errorf("the job has the commit %q from %q, want %s from branch", first.Spec.Location.Revision,
			first.Spec.RevisionSource(), commit)
	}

	if second.Spec.RevisionSource() != job.RevisionRequest {
		t.Errorf("a named commit has the source %q, want request", second.Spec.RevisionSource())
	}

	s, err := w.st.SourceSnapshots().OfJob(t.Context(), "acme", string(first.ID))
	if err != nil {
		t.Fatalf("the snapshot of the job: %v", err)
	}

	other, err := w.st.SourceSnapshots().OfJob(t.Context(), "acme", string(second.ID))
	if err != nil || other.ID != s.ID {
		t.Errorf("the second job has the snapshot %q, %v; want %q", other.ID, err, s.ID)
	}

	// Start gives the operation of a key that exists.
	op, created, err := w.st.DurableOperations().Start(t.Context(), durable.StartRequest{
		Key: source.FetchKey(s.ID), Kind: source.KindFetch, Version: source.FetchVersion, Input: nil,
	})
	if err != nil || created {
		t.Fatalf("the operation of the fetch = created %v, %v; want the one of the start", created, err)
	}

	if got := w.wait(t, s.ID, op.ID); !got.Ready {
		t.Errorf("the snapshot = %+v, want a ready one", got)
	}
}

// TestJobStartRefusals proves the answer to a start that gets no commit, that no
// job exists, and that each refusal writes one denied entry. No entry holds the ref
// or the commit of the caller, and no answer and no entry holds a token of the
// connection.
func TestJobStartRefusals(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name, ref, revision, code string
		fault                     func(w *fetchWorld) func()
		status                    int
	}{
		{"an unknown ref", goneRef, "", "job.ref-not-found", nil, http.StatusUnprocessableEntity},
		{
			"an unknown commit", "main", unknownCommit, "job.ref-not-found", nil,
			http.StatusUnprocessableEntity,
		},
		{
			"a refused connection", "main", "", "access.denied",
			func(w *fetchWorld) func() { return w.fake.Refuse() }, http.StatusForbidden,
		},
		{
			"no answer", "main", "", "job.source-unavailable",
			func(w *fetchWorld) func() { return w.fake.Unavailable(time.Minute) }, http.StatusServiceUnavailable,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			w := newFetchWorld(t)
			if tt.fault != nil {
				defer tt.fault(w)()
			}

			status, body := w.startOn(t, tt.ref, tt.revision)
			if status != tt.status || !strings.Contains(body, `"`+tt.code+`"`) {
				t.Errorf("start = %d %s, want %d %s", status, body, tt.status, tt.code)
			}

			w.wantOneJob(t)

			w.checkDenied(t, body, 1)
		})
	}
}

// TestJobStartLimit proves the answer to a caller over the limit of the starts that
// make no job, and its records: one entry for the unknown ref and one for the
// limit, whatever the number of the refusals.
func TestJobStartLimit(t *testing.T) {
	t.Parallel()

	w := newFetchWorld(t)

	for range job.MaxFailedSourceStartsPerPrincipal {
		if status, body := w.startOn(t, goneRef, ""); status != http.StatusUnprocessableEntity {
			t.Fatalf("start = %d %s, want 422", status, body)
		}
	}

	for range 3 {
		status, body := w.startOn(t, "main", "")
		if status != http.StatusTooManyRequests || !strings.Contains(body, `"job.source-limit"`) {
			t.Errorf("start = %d %s, want 429 job.source-limit", status, body)
		}

		w.checkDenied(t, body, 2)
	}

	w.wantOneJob(t)
}

// checkDenied checks the number of the denied starts in the audit log, and that
// neither the answer nor the log holds a token of the connection.
func (w *fetchWorld) checkDenied(t *testing.T, answer string, want int) {
	t.Helper()

	page, err := w.st.List(t.Context(), "acme", audit.Page{Size: 100, Before: 0})
	if err != nil {
		t.Fatal(err)
	}

	denied := 0

	for i := range page.Entries {
		e := &page.Entries[i]
		if e.Outcome != audit.OutcomeDenied || e.Action != string(job.ActionUnitRunPlan) {
			continue
		}

		denied++

		if text := fmt.Sprintf("%+v", *e); strings.Contains(text, goneRef) || strings.Contains(text, unknownCommit) {
			t.Errorf("the entry %s holds a text of the caller", text)
		}
	}

	if denied != want {
		t.Errorf("the start wrote %d denied entries, want %d", denied, want)
	}

	text := fmt.Sprintf("%s %+v", answer, page.Entries)
	for _, token := range w.fake.IssuedTokens() {
		if strings.Contains(text, token) {
			t.Error("an answer or an audit entry holds a token of the connection")
		}
	}
}

// wantOneJob checks that the start made no job beside the one of the world.
func (w *fetchWorld) wantOneJob(t *testing.T) {
	t.Helper()

	var f job.Filter

	f.Namespace, f.Limit = "acme", 10

	page, err := w.st.Jobs().List(t.Context(), f)
	if err != nil || len(page.Jobs) != 1 {
		t.Errorf("the namespace has %d jobs, %v; want one", len(page.Jobs), err)
	}
}

// startedJob starts a job and reads it from the store.
func (w *fetchWorld) startedJob(t *testing.T, ref, revision string) job.Job {
	t.Helper()

	status, body := w.startOn(t, ref, revision)
	if status != http.StatusCreated {
		t.Fatalf("start = %d %s, want 201", status, body)
	}

	var answer struct {
		ID job.ID `json:"id"`
	}

	if err := json.Unmarshal([]byte(body), &answer); err != nil {
		t.Fatal(err)
	}

	j, err := w.st.Jobs().Get(t.Context(), answer.ID)
	if err != nil {
		t.Fatalf("get the job %q: %v", answer.ID, err)
	}

	return j
}
