package server

import (
	"encoding/json"
	"testing"

	"opendustpan.org/opendustpan/pkg/backup"
)

// TestRestoreAnswerNamesTheRetractions proves that the answer of a restore names
// the profile revisions that somebody retracted after the backup, and that a
// restore with none has no such field.
func TestRestoreAnswerNamesTheRetractions(t *testing.T) {
	t.Parallel()

	var record backup.RestoreRecord

	if got := retractionChangesOf(record); got != nil {
		t.Fatalf("retractions of a row with no report = %+v, want nil", got)
	}

	var report backup.DevStripReport

	report.Retractions = &backup.RetractionChanges{
		Kept: 1, ChangedReplacements: 1, RefusedTags: 1, OtherDocuments: 0,
		Revisions: []backup.RetractionChange{
			{
				Namespace:          "acme",
				ProfileID:          "prf-a1",
				Profile:            "team/app",
				Revision:           2,
				RevisionBefore:     4,
				Retracted:          true,
				Newest:             true,
				Replacement:        0,
				ReplacementChanged: true,
				ReplacementBefore:  3,
				Tags:               []string{"stable"},
			},
		},
	}
	record.DevReport = &report

	got, err := json.Marshal(retractionChangesOf(record))
	if err != nil {
		t.Fatalf("encode the retractions: %v", err)
	}

	const want = `{"kept":1,"changedReplacements":1,"refusedTags":1,"otherDocuments":0,"revisions":[{` +
		`"namespace":"acme","profile":"prf-a1","profileName":"team/app","revision":2,"revisionBefore":4,"retracted":true,"newest":true,` +
		`"replacementChanged":true,"replacementBefore":3,"tags":["stable"]}]}`
	if string(got) != want {
		t.Errorf("retractions = %s, want %s", got, want)
	}
}
