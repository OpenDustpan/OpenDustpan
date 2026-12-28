package tfe_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/claimplan/claimplantest"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// strictDataBody returns the state of an apply of job-a that reads a data
// source.
func strictDataBody(e claimMergeEnv) string {
	return strings.Replace(e.body("a"), `"resources":[`,
		`"resources":[{"mode":"data","type":"aws_ami","name":"d","provider":"aws",`+
			`"instances":[{"attributes":{"id":"d"}}]},`, 1)
}

// wantHidden fails the test for each text of hidden that the answer holds.
func wantHidden(t *testing.T, answer string, hidden ...string) {
	t.Helper()

	for _, text := range hidden {
		if strings.Contains(answer, text) {
			t.Errorf("answer %s holds %q", answer, text)
		}
	}
}

// TestDirectWriteDuringStrictClaim sends each write that the live strict claim
// of job-a does not permit straight to the routes. Each writes one denial and
// no state version. The upload URL is the only credential of an upload, so the
// answer never holds the claim, its job or its case. The answer to a write that is
// not under the claim says that another job holds the workspace.
func TestDirectWriteDuringStrictClaim(t *testing.T) {
	t.Parallel()

	const locked = "state-version.whole-unit-locked"

	for name, tc := range map[string]struct {
		bearer  string
		content func(e claimMergeEnv) string
		status  int
		code    string
		held    bool
	}{
		"no job":              {"token-a", strictDataBody, http.StatusLocked, locked, true},
		"a job with no claim": {"token-job", strictDataBody, http.StatusLocked, locked, true},
		"another lineage": {"token-job-a", func(e claimMergeEnv) string {
			return strings.Replace(strictDataBody(e), "seed-lineage", "other-lineage", 1)
		}, http.StatusLocked, locked, false},
		"an instance outside the claim": {"token-job-a", func(e claimMergeEnv) string {
			return e.body("b")
		}, http.StatusUnprocessableEntity, "state-version.invalid", false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			e := newClaimEnv(t, claimplantest.DataSource, "a")
			before, denials := e.current(t), len(deniedEntriesWithReason(e.entries, ""))
			content := tc.content(e)

			rec := e.put(t, e.create(t, tc.bearer, content).Attributes.UploadURL, content)
			if rec.Code != tc.status || !strings.Contains(rec.Body.String(), tc.code) {
				t.Fatalf("answer = %d %s, want %d %s", rec.Code, rec.Body, tc.status, tc.code)
			}

			if got := strings.Contains(rec.Body.String(), "Another job holds the workspace"); got != tc.held {
				t.Fatalf("answer %s says that another job holds the workspace: %t, want %t", rec.Body, got, tc.held)
			}

			wantHidden(t, rec.Body.String(), "clm-", "job-a", "data-source")
			checkCaseDenials(t, deniedSince(e.entries, denials), "tester")

			if got := e.current(t); got != before {
				t.Fatalf("current = %s, want the unchanged version %s", got, before)
			}
		})
	}
}

// TestRestoreDuringStrictClaim proves that a restore during a strict claim is
// refused with the claim in the answer, and writes one denial.
func TestRestoreDuringStrictClaim(t *testing.T) {
	t.Parallel()

	e := newClaimEnv(t, claimplantest.DataSource, "a")
	before, denials := e.current(t), len(deniedEntriesWithReason(e.entries, ""))

	req := createStateRequest(t, "/api/v2/state-versions/"+e.base.ID+"/actions/restore", `{}`)
	req.Header.Set("Authorization", "Bearer token-a")

	rec := httptest.NewRecorder()
	e.handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusLocked || !strings.Contains(rec.Body.String(), "of job job-a holds the workspace") {
		t.Fatalf("restore = %d %s, want 423 with the claim", rec.Code, rec.Body)
	}

	checkCaseDenials(t, deniedSince(e.entries, denials), "tester")

	if got := e.current(t); got != before {
		t.Fatalf("current = %s, want the unchanged version %s", got, before)
	}
}

// TestStrictHistoryNamesCase uploads the state of a strict claim through the
// routes. The version holds the data resource, and the history names the case
// of that version alone.
func TestStrictHistoryNamesCase(t *testing.T) {
	t.Parallel()

	e := newClaimEnv(t, claimplantest.DataSource, "a")
	content := strictDataBody(e)

	created := e.create(t, "token-job-a", content)
	if rec := e.put(t, created.Attributes.UploadURL, content); rec.Code != http.StatusOK {
		t.Fatalf("upload = %d %s, want 200", rec.Code, rec.Body)
	}

	req := authenticatedGet(t, "/api/v2/state-versions/"+created.ID+"/download")
	req.Header.Set("Authorization", "Bearer token-a")

	rec := httptest.NewRecorder()
	e.handler.ServeHTTP(rec, req)

	if !strings.Contains(rec.Body.String(), `"aws_ami"`) {
		t.Fatalf("download = %d, want the data resource", rec.Code)
	}

	versions, err := e.store.VersionHistory(
		t.Context(),
		"acme",
		e.ws.String(),
		time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC),
	)
	if err != nil || len(versions) != 2 {
		t.Fatalf("history = %+v, %v, want two versions", versions, err)
	}

	if versions[0].VersionID != created.ID || versions[0].StrictCase != string(workspace.StrictDataSource) ||
		versions[1].StrictCase != "" {
		t.Fatalf("history = %+v, want the case on version %s alone", versions, created.ID)
	}
}
