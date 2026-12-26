package localusersvc_test

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/internal/localusersvc"
	"opendustpan.org/opendustpan/pkg/identity"
)

// TestCreateUserRefusesAJob creates a local user as a job, with input that is
// valid. An administrator can make the same user after it, so only the check of
// the job can refuse the first call, and that call stored nothing.
//
// Removal test: remove the check of the job from CreateUser.
func TestCreateUserRefusesAJob(t *testing.T) {
	t.Parallel()

	f := newFixture(t)

	a := admin()
	a.Entry.JobID = "job-1"

	in := localusersvc.CreateInput{UserName: "ada", DisplayName: "Ada", Reason: "a new person"}

	if _, err := f.svc.CreateUser(t.Context(), a, in); !errors.Is(err, identity.ErrJobTokenPhase) {
		t.Fatalf("CreateUser as a job = %v, want ErrJobTokenPhase", err)
	}

	if _, err := f.svc.CreateUser(t.Context(), admin(), in); err != nil {
		t.Fatalf("CreateUser as an administrator = %v, want nil", err)
	}
}
