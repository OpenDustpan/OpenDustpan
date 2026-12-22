package pulumi

import (
	"testing"

	"opendustpan.org/opendustpan/pkg/identity"
)

// TestJobStartupAnswerKnowsOnlyItsPaths proves that a route that gets the scope
// ScopeStartupRead by mistake has no answer for a job token.
func TestJobStartupAnswerKnowsOnlyItsPaths(t *testing.T) {
	t.Parallel()

	var p identity.Principal
	p.JobID = "job-a"

	for _, path := range []string{"", "/api/user/", "/api/user/stacks", "/api/user/organizations"} {
		if answer, item := jobStartupAnswer(path, p, "acme"); item != "" || answer != nil {
			t.Errorf("jobStartupAnswer(%q) = %v, %q, want no answer", path, answer, item)
		}
	}
}
