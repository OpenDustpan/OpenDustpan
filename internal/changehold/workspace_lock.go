package changehold

import (
	"fmt"
	"time"

	"opendustpan.org/opendustpan/pkg/workspace"
)

// LockInUseError names the holder of a competing state lock. Job is empty
// when no job took the lock.
type LockInUseError struct {
	Job       string
	Principal string
}

func (e *LockInUseError) Error() string {
	return fmt.Sprintf("%s: state lock of %q. If stale, use TFE force-unlock with a reason", ErrInUse, e.Principal)
}

// Is reports whether target is ErrInUse.
func (e *LockInUseError) Is(target error) bool {
	return target == ErrInUse
}

// CheckWorkspaceLock checks the holds and the state lock read in the release
// transaction. The caller must also authorize the person and check live apply
// claims. Neither the holder's name nor the lock reason proves job ownership.
func (r ReleaseRequest) CheckWorkspaceLock(w *workspace.Workspace, rows []Row, now time.Time) error {
	if w == nil || !KnownUnitID(w.ID.String()) {
		return ErrInvalid
	}

	u := Unit{
		Noun: "Workspace", Namespace: w.Ref.Namespace.String(), Name: w.Ref.Name.String(), ID: w.ID.String(),
	}
	if err := r.checkForRelease(rows, u, now); err != nil {
		return err
	}

	if !w.Lock.Locked() {
		return nil
	}

	for _, id := range r.Jobs {
		if w.Lock.TakenBy("", id) {
			return nil
		}
	}

	return &LockInUseError{Job: w.Lock.JobID, Principal: w.Lock.Holder}
}
