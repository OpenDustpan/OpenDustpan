package changehold_test

import (
	"context"
	"testing"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/workspace"
)

func TestRemoveOtherLockRequiresUnrestrictedPerson(t *testing.T) {
	t.Parallel()
	var w workspace.Workspace
	w.ID, w.Ref.Namespace, w.Lock.Holder = "unit-1", "acme", "other"
	var entry audit.Entry
	entry.Subject, entry.PrincipalKind, entry.Channel = "alice", "person", audit.ChannelAPI
	entry.Namespace, entry.ObjectID, entry.Action = w.Ref.Namespace, w.ID.String(), string(
		identity.ActionUnitWriteForced,
	)
	entry.Reason = "checked the interrupted update"
	var row changehold.Row
	row.Hold = opened()
	allowed := func(ctx context.Context, by *audit.Entry) bool {
		return changehold.CanRemoveOtherLock(ctx, &w, []changehold.Row{row}, at(5), by)
	}
	ctx := t.Context()
	if !allowed(ctx, &entry) {
		t.Fatal("unrestricted authorized person refused")
	}
	for name, restricted := range map[string]context.Context{
		"restricted": changehold.RestrictHeldUnlock(ctx),
		"job":        workspace.WithJob(ctx, jobA),
		"agent":      changehold.RestrictHeldUnlock(audit.WithChannel(ctx, audit.ChannelMCPProxy)),
	} {
		if allowed(restricted, &entry) {
			t.Errorf("%s context allowed", name)
		}
	}
	for name, alter := range map[string]func(*audit.Entry){
		"unit":      func(e *audit.Entry) { e.ObjectID = "unit-2" },
		"namespace": func(e *audit.Entry) { e.Namespace = "elsewhere" },
		"action":    func(e *audit.Entry) { e.Action = string(identity.ActionUnitWrite) },
		"subject":   func(e *audit.Entry) { e.Subject = "" },
		"service":   func(e *audit.Entry) { e.PrincipalKind = "service" },
		"agent":     func(e *audit.Entry) { e.Channel = audit.ChannelAgent },
		"job":       func(e *audit.Entry) { e.JobID = jobA },
	} {
		by := entry
		alter(&by)
		if allowed(ctx, &by) {
			t.Errorf("allowed mismatched %s", name)
		}
	}
	w.Lock.JobID = jobA
	if allowed(ctx, &entry) {
		t.Fatal("ordinary unlock could release the held job's own lock")
	}
}
