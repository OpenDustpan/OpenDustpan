package tfe_test

import (
	"net/http"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// TestClaimMergeAdapter_SnapshotsOfOneApply uploads the state of one apply two
// times through the routes. Both uploads change the claimed instance, and the
// stored versions name the attempt of the job token.
func TestClaimMergeAdapter_SnapshotsOfOneApply(t *testing.T) {
	t.Parallel()

	e := newClaimMergeEnv(t)

	for i, id := range []string{"first", "second"} {
		body := strings.Replace(e.body("a"), `"id":"a"`, `"id":"`+id+`"`, 1)
		if i > 0 {
			body = strings.Replace(body, `"serial":5`, `"serial":6`, 1)
		}

		created := e.create(t, "token-job-a", body)
		if rec := e.put(t, created.Attributes.UploadURL, body); rec.Code != http.StatusOK {
			t.Fatalf("snapshot %s = %d %s, want 200", id, rec.Code, rec.Body)
		}

		sv, err := e.store.GetStateVersion(t.Context(), workspace.StateVersionID(created.ID))
		if err != nil || sv.ID != e.current(t) || sv.Origin.Attempt() != identity.NewJobAttempt("op-job-a", 1) {
			t.Fatalf("snapshot %s = %s of attempt %q, %v, want the current version", id, sv.ID, sv.Origin.Attempt(), err)
		}
	}
}
