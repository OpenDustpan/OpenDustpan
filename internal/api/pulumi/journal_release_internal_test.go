package pulumi

import "testing"

// TestReleaseBuildAnswersJournalVersionTwo checks that every build answers
// journal version 2, so a supported Pulumi CLI journals in production.
func TestReleaseBuildAnswersJournalVersionTwo(t *testing.T) {
	t.Parallel()

	if maxSupportedJournalVersion != 2 {
		t.Fatalf("release build answers journal version %d, want 2", maxSupportedJournalVersion)
	}
}
