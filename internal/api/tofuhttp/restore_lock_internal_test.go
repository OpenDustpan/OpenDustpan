package tofuhttp

import (
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// TestNobodyHoldsTheLockOfARestore calls each check of the handler alone, with
// a caller that has the reserved subject and is the job that the lock names. No
// check takes it as the holder, and the check of the binding refuses it, also
// for a lock that names no job.
func TestNobodyHoldsTheLockOfARestore(t *testing.T) {
	t.Parallel()

	for _, jobID := range []string{"job-a", ""} {
		var (
			ws workspace.Workspace
			p  identity.Principal
		)

		// A restore stores no job in its lock. The planted job shows that the
		// check of the holder does not rely on it.
		ws.Lock = workspace.NewRestoreLock(time.UnixMilli(1), "rst-1", jobID)
		ws.Lock.JobID = jobID
		p.Subject, p.JobID, p.Credential = workspace.RestoreLockHolder, jobID, identity.CredentialJobToken

		if holdsNamedLock(ws, ws.Lock.ID, p.Subject) {
			t.Errorf("job %q: the caller holds the lock of a restore, want that nobody holds it", jobID)
		}

		if !lockTakenByOtherToken(ws, p) {
			t.Errorf("job %q: the check of the binding passes, want a refusal", jobID)
		}
	}
}
