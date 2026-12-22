package tfe_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/workspace"
)

// staleSerialCode is the code of a state serial that is too low.
const staleSerialCode = "state-version.stale-serial"

// TestClaimMergeAdapter_OverlappingAppliesSameSerial sends the uploads of two
// jobs that applied from one base through the routes. Both send the client
// serial 5, and the second create comes after the first commit. The server
// gives the merged versions the serials 5 and 6.
func TestClaimMergeAdapter_OverlappingAppliesSameSerial(t *testing.T) {
	t.Parallel()

	e := newClaimMergeEnv(t)

	for _, job := range []struct{ token, name string }{{"token-job-a", "a"}, {"token-job", "b"}} {
		created := e.createAs(t, job.token, e.body(job.name))
		if created.Code != http.StatusCreated {
			t.Fatalf("create of job %s = %d %s, want 201", job.name, created.Code, created.Body)
		}

		target := decodeCreateDoc(t, created).Data.Attributes.UploadURL
		if rec := e.put(t, target, e.body(job.name)); rec.Code != http.StatusOK {
			t.Fatalf("upload of job %s = %d %s, want 200", job.name, rec.Code, rec.Body)
		}
	}

	checkMergedInstances(t, e.svc, e.ws)
}

// TestClaimMergeAdapter_StaleClientSerial sends a client serial that a claim
// used before to each of the two routes: the create answers 422, and so does
// the upload of a version that was created before the first commit. The upload
// refusal writes one denial of the holder. Neither changes the state.
func TestClaimMergeAdapter_StaleClientSerial(t *testing.T) {
	t.Parallel()

	e := newClaimMergeEnv(t)
	first, second := e.create(t, "token-job-a", e.body("a")), e.create(t, "token-job-a", e.body("a"))

	if rec := e.put(t, first.Attributes.UploadURL, e.body("a")); rec.Code != http.StatusOK {
		t.Fatalf("first upload = %d %s", rec.Code, rec.Body)
	}

	merged := e.current(t)
	before := len(deniedEntriesWithReason(e.entries, ""))
	wantStale := func(route string, rec *httptest.ResponseRecorder) {
		t.Helper()

		if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), staleSerialCode) {
			t.Fatalf("%s = %d %s, want 422 %s", route, rec.Code, rec.Body, staleSerialCode)
		}

		if got := e.current(t); got != merged {
			t.Fatalf("%s changed the current version to %s", route, got)
		}
	}

	wantStale("upload", e.put(t, second.Attributes.UploadURL, e.body("a")))
	checkCaseDenials(t, deniedSince(e.entries, before), "tester")
	wantStale("create", e.createAs(t, "token-job-a", e.body("a")))

	stored, err := e.store.GetStateVersion(t.Context(), workspace.StateVersionID(second.ID))
	if err != nil || stored.Status != workspace.StatusPending {
		t.Fatalf("refused version = %s, %v; want pending", stored.Status, err)
	}
}
