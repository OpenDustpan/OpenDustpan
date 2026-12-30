package changehold_test

import (
	"errors"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/pkg/workspace"
)

func TestReleaseWorkspaceLock(t *testing.T) {
	t.Parallel()

	var first changehold.Row
	first.Hold = opened()
	second := first
	second.Hold.Job = "job-b"
	rows := []changehold.Row{first, second}
	req := changehold.ReleaseRequest{Jobs: []string{first.Hold.Job, second.Hold.Job}, Reason: "checked"}

	lock := workspace.Lock{
		LockedAt: at(1), ID: "lock-private", Holder: "user:omar", Reason: "private details",
		TokenID: "", JobID: jobA,
	}
	other := lock
	other.JobID = "job-c"
	person := lock
	person.JobID = ""
	bound := person
	bound.TokenID = jobA
	restore := workspace.NewRestoreLock(at(4), "restore-1", jobA)
	last := lock
	last.JobID = second.Hold.Job

	var unlocked workspace.Lock
	cases := []struct {
		name  string
		lock  workspace.Lock
		inUse bool
	}{
		{"unlocked", unlocked, false},
		{"first job", lock, false},
		{"second job", last, false},
		{"different job of same principal", other, true},
		{"personal lock", person, true},
		{"token named like a job", bound, true},
		{"restore mentions held job", restore, true},
	}
	for i := range cases {
		tc := &cases[i]
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var w workspace.Workspace
			w.ID, w.Lock = "unit-1", tc.lock
			err := req.CheckWorkspaceLock(&w, rows, at(5))
			if tc.inUse {
				checkLockConflict(t, err, &tc.lock)
			} else if err != nil {
				t.Fatal(err)
			}
			if w.Lock != tc.lock {
				t.Fatal("check changed the state lock")
			}
		})
	}
}

func checkLockConflict(t *testing.T, err error, lock *workspace.Lock) {
	t.Helper()

	var conflict *changehold.LockInUseError
	if !errors.Is(err, changehold.ErrInUse) || !errors.As(err, &conflict) ||
		conflict.Principal != lock.Holder || conflict.Job != lock.JobID {
		t.Fatalf("wrong lock conflict: %v", err)
	}

	message := err.Error()
	if !strings.Contains(message, lock.Holder) || !strings.Contains(message, "force-unlock") ||
		strings.Contains(message, lock.ID) || strings.Contains(message, lock.Reason) ||
		(lock.TokenID != "" && strings.Contains(message, lock.TokenID)) {
		t.Fatalf("wrong lock guidance: %s", message)
	}
}

func TestReleaseWorkspaceLockChecksStoredJobs(t *testing.T) {
	t.Parallel()

	var w workspace.Workspace
	w.ID, w.Lock.Holder, w.Lock.JobID = "unit-1", "user:omar", jobA
	req := changehold.ReleaseRequest{Jobs: []string{jobA}, Reason: "checked"}
	var row changehold.Row
	row.Hold = opened()
	row.Hold.Job = "job-c"
	if err := req.CheckWorkspaceLock(&w, []changehold.Row{row}, at(5)); !errors.Is(err, changehold.ErrChanged) {
		t.Fatalf("trusted submitted job without its hold: %v", err)
	}

	row.Hold = running()
	row.Lease = changehold.Lease{Token: token, Until: at(6)}
	if err := req.CheckWorkspaceLock(&w, []changehold.Row{row}, at(5)); !errors.Is(err, changehold.ErrJobRuns) {
		t.Fatalf("job still runs: %v", err)
	}

	w.ID = "unit-2"
	if err := req.CheckWorkspaceLock(&w, []changehold.Row{row}, at(5)); !errors.Is(err, changehold.ErrInvalid) {
		t.Fatalf("wrong workspace: %v", err)
	}
}
