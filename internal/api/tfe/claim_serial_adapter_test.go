package tfe_test

import (
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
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
// the upload of a version that was created before the first commit. Each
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

	before = len(deniedEntriesWithReason(e.entries, ""))

	wantStale("create", e.createAs(t, "token-job-a", e.body("a")))
	checkCaseDenials(t, deniedSince(e.entries, before), "tester")

	stored, err := e.store.GetStateVersion(t.Context(), workspace.StateVersionID(second.ID))
	if err != nil || stored.Status != workspace.StatusPending {
		t.Fatalf("refused version = %s, %v; want pending", stored.Status, err)
	}
}

// TestClaimMergeAdapter_DocumentSerialDiffers uploads a document of serial 4
// for a version that a job declared with serial 5 under its claim. The answer
// is 422 and names both serials, one denial of the holder is written, and
// nothing changes.
func TestClaimMergeAdapter_DocumentSerialDiffers(t *testing.T) {
	t.Parallel()

	e := newClaimMergeEnv(t)
	content := strings.Replace(e.body("a"), `"serial":5`, `"serial":4`, 1)
	created := e.create(t, "token-job-a", content)
	current := e.current(t)
	before := len(deniedEntriesWithReason(e.entries, ""))

	rec := e.put(t, created.Attributes.UploadURL, content)
	for _, want := range []string{"state-version.invalid", "document 4, declared 5"} {
		if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), want) {
			t.Fatalf("upload = %d %s, want 422 with %q", rec.Code, rec.Body, want)
		}
	}

	checkCaseDenials(t, deniedSince(e.entries, before), "tester")

	if got := e.current(t); got != current {
		t.Fatalf("the refused upload changed the current version to %s", got)
	}
}

// TestClaimMergeAdapter_SerialMismatchHasItsOwnEntry sends an upload outside
// the claim of its job and then a document whose serial is not the declared
// one, for one holder in one window of the denial limiter. Each cause writes
// its own entry, although both answer with the same code.
func TestClaimMergeAdapter_SerialMismatchHasItsOwnEntry(t *testing.T) {
	t.Parallel()

	e := newClaimMergeEnv(t)
	before := len(deniedEntriesWithReason(e.entries, ""))

	outside := e.create(t, "token-job", e.body("a"))
	mismatch := strings.Replace(e.body("a"), `"serial":5`, `"serial":4`, 1)
	declared := e.create(t, "token-job-a", mismatch)

	for _, upload := range []struct{ target, content string }{
		{outside.Attributes.UploadURL, e.body("a")},
		{declared.Attributes.UploadURL, mismatch},
	} {
		rec := e.put(t, upload.target, upload.content)
		if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "state-version.invalid") {
			t.Fatalf("upload = %d %s, want 422 state-version.invalid", rec.Code, rec.Body)
		}
	}

	denied := deniedSince(e.entries, before)
	if len(denied) != 2 {
		t.Fatalf("denials = %+v, want one for each cause", denied)
	}

	for i, want := range []struct{ version, reason string }{
		{outside.ID, "outside its claim"}, {declared.ID, "document 4, declared 5"},
	} {
		if denied[i].Subject != "tester" || denied[i].Version != want.version ||
			!strings.Contains(denied[i].Reason, want.reason) {
			t.Fatalf("denial %d = %+v, want version %s and reason %q", i, denied[i], want.version, want.reason)
		}
	}
}

// TestCreateStateClaimSerialDenials proves that a create that the service
// refuses for its client serial, or for a missing base of the claim, writes one
// denied unit:write entry, and answers 500 when that entry is lost. A stale
// serial with no claim writes no entry.
func TestCreateStateClaimSerialDenials(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name   string
		refuse error
		reason string
		status int
		lost   int
	}{
		{
			name: "stale client serial", status: http.StatusUnprocessableEntity, lost: http.StatusInternalServerError,
			refuse: &workspace.StaleClientSerialError{ClaimID: "clm-1", Serial: 5, Last: 5, FromBase: false},
			reason: "clm-1",
		},
		{
			name: "missing base", status: http.StatusConflict, lost: http.StatusInternalServerError,
			refuse: fmt.Errorf("%w: claim clm-1", workspace.ErrBaseSuperseded), reason: "state-version.base-superseded",
		},
		{
			name: "stale serial with no claim", status: http.StatusUnprocessableEntity,
			lost: http.StatusUnprocessableEntity, refuse: workspace.ErrStaleSerial, reason: "",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			create := func(store *memAuditStore) int {
				handler := newRefusingHandler(t, tc.refuse, nil, store, slog.DiscardHandler)
				rec := httptest.NewRecorder()
				handler.ServeHTTP(rec, createStateRequest(
					t, "/api/v2/workspaces/ws-test123/state-versions", sealedCreateBody(stateWithOutputs("{}")),
				))

				return rec.Code
			}

			store := &memAuditStore{entries: nil, err: nil, mu: sync.Mutex{}}
			if got := create(store); got != tc.status {
				t.Fatalf("create = %d, want %d", got, tc.status)
			}

			checkCreateDenial(t, store, tc.reason)

			if got := create(&memAuditStore{entries: nil, err: errAuditBoom, mu: sync.Mutex{}}); got != tc.lost {
				t.Fatalf("create with a lost entry = %d, want %d", got, tc.lost)
			}
		})
	}
}

// checkCreateDenial checks that store has one denied unit:write entry whose
// reason holds reason, or no entry when reason is empty.
func checkCreateDenial(t *testing.T, store *memAuditStore, reason string) {
	t.Helper()

	listing, err := store.List(t.Context(), "acme", audit.Page{Size: 0, Before: 0})
	if err != nil {
		t.Fatalf("list: %v", err)
	}

	if reason == "" {
		if len(listing.Entries) != 0 {
			t.Fatalf("entries = %+v, want none", listing.Entries)
		}

		return
	}

	if len(listing.Entries) != 1 {
		t.Fatalf("entries = %+v, want one denial", listing.Entries)
	}

	got := listing.Entries[0]
	if got.Outcome != audit.OutcomeDenied || got.Action != string(identity.ActionUnitWrite) ||
		got.Subject == "" || !strings.Contains(got.Reason, reason) {
		t.Fatalf("entry = %+v, want a unit:write denial that holds %q", got, reason)
	}
}
