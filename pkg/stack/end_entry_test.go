package stack_test

import (
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/stack"
)

// TestCheckEndEntryRefusesHostileEntries sends each hostile entry and update
// straight to the check of the store.
func TestCheckEndEntryRefusesHostileEntries(t *testing.T) {
	t.Parallel()

	const stackID = stack.ID("stk-one")

	fixture := func() (stack.Update, audit.Entry) {
		var u stack.Update

		u.ID, u.Kind, u.Status, u.EndReason = "upd-1", stack.KindUpdate, stack.StatusCanceled, "refused by a gate"

		e := restoreTemplate(stack.Ref{Namespace: "acme", Project: "web", Stack: "prod"})
		e.ObjectID = stackID.String()
		e.Changes = []audit.Change{{Key: stack.EndChangeUpdate, Old: nil, New: "upd-1", Layer: "", TakesEffect: ""}}

		return u, e
	}

	if u, e := fixture(); stack.CheckEndEntry(u, stackID, e) != nil {
		t.Fatalf("check of the entry of the end: %v", stack.CheckEndEntry(u, stackID, e))
	}

	for name, edit := range map[string]func(*stack.Update, *audit.Entry){
		"no reason":              func(u *stack.Update, _ *audit.Entry) { u.EndReason = "" },
		"an update that started": func(u *stack.Update, _ *audit.Entry) { u.StartedAt = time.Unix(1, 0) },
		"another status":         func(u *stack.Update, _ *audit.Entry) { u.Status = stack.StatusFailed },
		"another kind of entry":  func(_ *stack.Update, e *audit.Entry) { e.Kind = audit.KindReveal },
		"a denied entry":         func(_ *stack.Update, e *audit.Entry) { e.Outcome = audit.OutcomeDenied },
		"another stack":          func(_ *stack.Update, e *audit.Entry) { e.ObjectID = "stk-other" },
		"another update":         func(_ *stack.Update, e *audit.Entry) { e.Changes[0].New = "upd-2" },
		"no update":              func(_ *stack.Update, e *audit.Entry) { e.Changes = nil },
	} {
		u, e := fixture()
		edit(&u, &e)

		if err := stack.CheckEndEntry(u, stackID, e); !errors.Is(err, audit.ErrInvalidEntry) {
			t.Errorf("%s: err = %v, want audit.ErrInvalidEntry", name, err)
		}
	}
}
