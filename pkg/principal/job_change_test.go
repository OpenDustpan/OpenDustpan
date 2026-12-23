package principal_test

import (
	"testing"

	"opendustpan.org/opendustpan/internal/jobrefusaltest"
	"opendustpan.org/opendustpan/pkg/principal"
)

// TestEachChangeRefusesAJob calls each method that writes an audit entry as a
// job. The service has no store and no authorizer, so only its own check can
// refuse the call.
func TestEachChangeRefusesAJob(t *testing.T) {
	t.Parallel()

	jobrefusaltest.Changes(t, new(principal.Service), map[string]string{
		"SignInPrincipal":              "a sign-in has no job",
		"SeedDemoPerson":               "the start of a demo server has no job",
		"EndNamespacePrincipalForTest": "it exists in tests only",
	})
}
