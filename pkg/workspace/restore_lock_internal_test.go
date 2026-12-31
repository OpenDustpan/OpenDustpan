package workspace

import (
	"errors"
	"testing"
	"time"
)

// TestStreamCheckRefusesTheLockOfARestore calls the check of a streamed write
// directly with the ID of the lock of a restore, as if the check of the holder
// failed. The check refuses the write alone.
func TestStreamCheckRefusesTheLockOfARestore(t *testing.T) {
	t.Parallel()

	var w Workspace

	w.Lock = NewRestoreLock(time.UnixMilli(1), "rst-1", "job-1")

	for _, lockID := range []string{w.Lock.ID, "", "old-lock"} {
		if err := checkStreamLock(w, lockID); !errors.Is(err, ErrLocked) {
			t.Errorf("write that names lock %q = %v, want ErrLocked", lockID, err)
		}
	}
}
