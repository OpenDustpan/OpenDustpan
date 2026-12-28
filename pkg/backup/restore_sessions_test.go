package backup_test

import (
	"slices"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/backup"
)

func TestEndedSessionsEntry(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name              string
		restore           backup.RestoreID
		sessions, pending int64
		want              string
	}{
		{
			name: "one of each", restore: "rst-a", sessions: 1, pending: 1,
			want: "restore rst-a ended 1 console session and 1 pending sign-in",
		},
		{
			name: "no restore operation", restore: "", sessions: 3, pending: 0,
			want: "restore ended 3 console sessions and 0 pending sign-ins",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			e := backup.EndedSessionsEntry(tc.restore, tc.sessions, tc.pending, time.UnixMilli(1_700_000_000_000))
			if e.Object != tc.want || e.Action != backup.ActionEndedSessions || e.Namespace != audit.ServerScope {
				t.Fatalf("entry = %q %q in %q, want %q", e.Action, e.Object, e.Namespace, tc.want)
			}

			if err := e.Validate(); err != nil {
				t.Fatalf("Validate = %v, want nil", err)
			}
		})
	}
}

// TestNoBackupHoldsAnOpenStepOfASignIn proves that a restore leaves the tables
// of the open steps of a sign-in empty, so none of them gives a session after
// the restore: the second factor, a passkey ceremony, a reset code, the code
// of the first administrator and the keys that seal the cookies.
func TestNoBackupHoldsAnOpenStepOfASignIn(t *testing.T) {
	t.Parallel()

	for _, table := range []string{
		backup.TableMFAPendingSignIns, backup.TablePasskeyChallenges, backup.TableLocalUserResets,
		backup.TableFirstAdministratorCodes, backup.TableSessionKeys,
	} {
		if !slices.Contains(backup.EmptiedTables, table) {
			t.Errorf("EmptiedTables does not hold %q", table)
		}

		if slices.Contains(backup.Tables, table) || slices.Contains(backup.ControlTables, table) {
			t.Errorf("a restore copies the rows of %q, want none", table)
		}
	}
}
