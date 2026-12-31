package storetest

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/pkg/idempotency"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// checkReleaseKey loses the reservation just before the write. A retry
// can only release the same holds if the entire first write rolled back.
func checkReleaseKey(t *testing.T, keys idempotency.Store, commit func(context.Context) error) {
	t.Helper()
	now := time.Now()
	ref := idempotency.Ref{
		Principal: releaseActor,
		Method:    http.MethodPost,
		Path:      "/change-hold/release",
		Key:       "key-release",
	}
	begin := func() idempotency.Result {
		t.Helper()
		r, err := keys.Begin(t.Context(), ref, []byte(ref.Key), now)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	first := begin()
	if first.Outcome != idempotency.Started {
		t.Fatal("missing initial reservation")
	}
	lost := idempotency.NewCompletion(ref, first.Token, releaseAnswer)
	if err := keys.Abandon(t.Context(), ref, first.Token); err != nil {
		t.Fatal(err)
	}
	err := commit(idempotency.WithCompletion(t.Context(), lost))
	if !errors.Is(err, idempotency.ErrLost) || lost.Stored() {
		t.Fatalf("release after losing the key: %v, stored %t", err, lost.Stored())
	}
	second := begin()
	if second.Outcome != idempotency.Started {
		t.Fatal("missing retry reservation")
	}
	live := idempotency.NewCompletion(ref, second.Token, releaseAnswer)
	err = commit(idempotency.WithCompletion(t.Context(), live))
	if err != nil || !live.Stored() {
		t.Fatalf("release with the new key: %v, stored %t", err, live.Stored())
	}
	r := begin()
	if r.Outcome != idempotency.Replayed || r.Answer.Status != http.StatusNoContent ||
		len(r.Answer.Body) != 0 {
		t.Fatal("missing empty 204 replay")
	}
}

// KeyedWorkspace is the live workspace fixture of the SQL adapters.
type KeyedWorkspace interface {
	GetWorkspace(ctx context.Context, ref workspace.Ref) (workspace.Workspace, error)
	CommitWithoutStateForTest(ctx context.Context, in *changehold.Release, before workspace.Workspace) error
}

// CheckKeyedWorkspaceRelease verifies the final transaction shared by the
// workspace release paths, using a workspace without a state version.
func CheckKeyedWorkspaceRelease(t *testing.T, s KeyedWorkspace, keys idempotency.Store, exec func(string)) {
	t.Helper()
	w, err := s.GetWorkspace(t.Context(), workspace.Ref{Namespace: releaseNS, Name: "net"})
	if err != nil {
		t.Fatal(err)
	}
	exec(strings.ReplaceAll(OpenHoldsForRelease, "ws-a", w.ID.String()))
	exec("UPDATE change_holds SET namespace_id = (SELECT id FROM namespaces WHERE name = 'acme')")
	exec("UPDATE change_holds SET opened_at_ms = 5, open_code = 'lease-ended' WHERE phase = 3")
	unit, err := identity.UnitObject(workspace.InventoryTool, releaseNS, "net")
	if err != nil {
		t.Fatal(err)
	}
	in := stackReleaseInput(t)
	in.Unit = unit.WithUnitID(w.ID.String())
	checkReleaseKey(t, keys, func(ctx context.Context) error { return s.CommitWithoutStateForTest(ctx, &in, w) })
}

func releaseAnswer(result any) (idempotency.Answer, error) {
	if result != nil {
		return idempotency.Answer{}, idempotency.ErrInvalid
	}
	return idempotency.Answer{Status: http.StatusNoContent, Headers: nil, Body: nil}, nil
}

// CheckKeyedDeletedStack exercises the independent tombstone transaction.
func CheckKeyedDeletedStack(
	t *testing.T,
	f StackHoldFixture,
	commit func(context.Context, *changehold.Release, namespace.ID, time.Time) error,
) {
	t.Helper()
	in := SeedIdleStack(t, f.Seed)
	f.Seed("DELETE FROM updates WHERE stack_id = 'stk-a'")
	f.Seed("DELETE FROM inventory WHERE unit_id = 'stk-a'")
	f.Seed("UPDATE stacks SET deleted_at_ms = 9, deleted_name = 'prod', name = 'deleted:stk-a' WHERE id = 'stk-a'")
	f.Seed(`INSERT INTO inventory_deleted(namespace,tool,unit_id,name,deleted_at_ms,purge_after_ms)
VALUES ('acme','pulumi','stk-a','web/prod',9,9999999999999)`)
	checkReleaseKey(
		t,
		f.Keys,
		func(ctx context.Context) error { return commit(ctx, in, "ns-a", time.UnixMilli(releaseMs)) },
	)
}
