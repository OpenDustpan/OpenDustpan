package notifystore_test

import (
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/notifystore"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/maintenance"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/tempadmin"
)

func TestReplayDisableIdentity(t *testing.T) {
	t.Parallel()
	const target = "prn-target"
	id := backup.MintRestoreID()
	r := maintenance.Revocation{
		ID:        1,
		Kind:      maintenance.RevokedPrincipal,
		Target:    target,
		EndReason: "",
		Actor:     "private",
		Object:    principal.Ref(target),
		At:        time.Unix(100, 0),
	}
	checkReplayIdentity(t, r, id)
	r.Kind = maintenance.RevokedTempAdmin
	r.Object = tempadmin.Ref(target)
	checkReplayIdentity(t, r, id)
}

// TestCheckDisableRefusesReplayActor sends a well-formed restore-replay
// notice to the live disable check, which must refuse it.
func TestCheckDisableRefusesReplayActor(t *testing.T) {
	t.Parallel()
	const target = "prn-target"
	var e audit.Entry
	e.At = time.Unix(100, 0)
	e.Subject = "operator"
	e.Object = principal.Ref(target)
	e.Action = string(identity.ActionServerManagePrincipals)
	e.Outcome = audit.OutcomeSuccess
	e.Kind = audit.KindChange
	const actor = principal.NoticeActorRestoreReplay
	n, err := principal.BreakGlassDisableNotice(target, actor, actor, e.At)
	if err != nil {
		t.Fatal(err)
	}
	if err = notifystore.CheckDisable(target, e, n); !errors.Is(err, principal.ErrBreakGlassActorRefused) {
		t.Fatalf("check error = %v, want ErrBreakGlassActorRefused", err)
	}
	valid, err := principal.BreakGlassDisableNotice(target, "person", "prn-actor", e.At)
	if err != nil {
		t.Fatal(err)
	}
	if err = notifystore.CheckDisable(target, e, valid); err != nil {
		t.Fatalf("valid notice refused: %v", err)
	}
}

func checkReplayIdentity(t *testing.T, r maintenance.Revocation, id backup.RestoreID) {
	t.Helper()
	n, err := notifystore.ReplayDisable(r, id)
	if err != nil || n.Attributes[principal.NoticeAttrRestoreID] != string(id) ||
		n.Attributes[principal.NoticeAttrActorID] != principal.NoticeActorRestoreReplay {
		t.Fatal("valid replay identity refused")
	}
	for _, tc := range []struct {
		name    string
		restore backup.RestoreID
		object  string
		journal int64
	}{
		{"missing restore", "", r.Object, r.ID},
		{"invalid restore", "malformed", r.Object, r.ID},
		{"wrong object", id, principal.Ref("prn-other"), r.ID},
		{"missing journal", id, r.Object, 0},
		{"different kind", id, "token:" + r.Target, r.ID},
	} {
		row := r
		row.Object = tc.object
		row.ID = tc.journal
		got, replayErr := notifystore.ReplayDisable(row, tc.restore)
		if !errors.Is(replayErr, principal.ErrBreakGlassNoticeFailed) || got.ID != "" || len(got.Attributes) != 0 {
			t.Errorf("%s: expected a refusal without a notice", tc.name)
		}
	}
}
