package accesstoken_test

import (
	"testing"

	"opendustpan.org/opendustpan/internal/jobrefusaltest"
	"opendustpan.org/opendustpan/pkg/accesstoken"
)

// TestEachChangeRefusesAJob calls each method that writes an audit entry as a
// job. The service has no store and no authorizer, so only its own check can
// refuse the call.
func TestEachChangeRefusesAJob(t *testing.T) {
	t.Parallel()

	jobrefusaltest.Changes(
		t,
		new(accesstoken.Service),
		map[string]string{"SweepInactive": "a sweep of the server has no job"},
	)
}
