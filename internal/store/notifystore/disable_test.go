package notifystore_test

import (
	"errors"
	"maps"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/notifystore"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/maintenance"
	"opendustpan.org/opendustpan/pkg/notify"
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

// TestCheckActorHostile sends hostile actors straight to the check that the
// write transaction runs, as if the service had passed each of them.
func TestCheckActorHostile(t *testing.T) {
	t.Parallel()
	const target = "prn-target"
	at := time.Unix(100, 0)
	boot, err := principal.BreakGlassDisableNotice(
		target, principal.NoticeActorBootstrap, principal.NoticeActorBootstrap, at,
	)
	if err != nil {
		t.Fatal(err)
	}
	person, err := principal.BreakGlassDisableNotice(target, "person", "prn-actor", at)
	if err != nil {
		t.Fatal(err)
	}
	var stored principal.Principal
	stored.ID, stored.Subject, stored.Kind = "prn-actor", "operator", principal.KindPerson
	bootEntry := func() audit.Entry {
		var e audit.Entry
		e.Subject = "admin"
		return e
	}
	for _, tc := range []struct {
		name   string
		entry  func(e *audit.Entry)
		notice notify.Notification
		row    func() *principal.Principal
		ok     bool
	}{
		{"bootstrap", nil, boot, nil, true},
		{"numbered bootstrap", func(e *audit.Entry) { e.Subject = "admin-2" }, boot, nil, true},
		{"stored person", func(e *audit.Entry) { e.Subject = "operator" }, person, func() *principal.Principal { p := stored; return &p }, true},
		{"lookalike subject", func(e *audit.Entry) { e.Subject = "administrator" }, boot, nil, false},
		{"unknown subject", func(e *audit.Entry) { e.Subject = "nobody" }, boot, nil, false},
		{"bootstrap with token", func(e *audit.Entry) { e.TokenID = "tok-a" }, boot, nil, false},
		{"bootstrap with job", func(e *audit.Entry) { e.JobID = "job-a" }, boot, nil, false},
		{"bootstrap with kind", func(e *audit.Entry) { e.PrincipalKind = "person" }, boot, nil, false},
		{"bootstrap with IdP subject", func(e *audit.Entry) { e.IDPSubject = "idp-a" }, boot, nil, false},
		{"bootstrap kind, other actor", nil, withActor(boot, principal.NoticeActorBootstrap, "prn-actor"), nil, false},
		{"person without a row", func(e *audit.Entry) { e.Subject = "operator" }, person, nil, false},
		{"bootstrap with a row", nil, boot, func() *principal.Principal { p := stored; p.Subject = "admin"; return &p }, false},
		{"other subject", func(e *audit.Entry) { e.Subject = "someone" }, person, func() *principal.Principal { p := stored; return &p }, false},
		{"other ID", func(e *audit.Entry) { e.Subject = "operator" }, withActor(person, "person", "prn-other"), func() *principal.Principal { p := stored; return &p }, false},
		{"other kind", func(e *audit.Entry) { e.Subject = "operator" }, withActor(person, "service", "prn-actor"), func() *principal.Principal { p := stored; return &p }, false},
		{"disabled row", func(e *audit.Entry) { e.Subject = "operator" }, person, func() *principal.Principal { p := stored; p.DisabledAt = at; return &p }, false},
	} {
		e := bootEntry()
		if tc.entry != nil {
			tc.entry(&e)
		}
		var row *principal.Principal
		if tc.row != nil {
			row = tc.row()
		}
		err := notifystore.CheckActor(e, tc.notice, row)
		if tc.ok != (err == nil) || (!tc.ok && !errors.Is(err, principal.ErrBreakGlassActorRefused)) {
			t.Errorf("%s: check error = %v, want ok %t", tc.name, err, tc.ok)
		}
	}
}

func withActor(n notify.Notification, kind, actor string) notify.Notification {
	n.Attributes = maps.Clone(n.Attributes)
	n.Attributes[principal.NoticeAttrActorKind] = kind
	n.Attributes[principal.NoticeAttrActorID] = actor
	return n
}
