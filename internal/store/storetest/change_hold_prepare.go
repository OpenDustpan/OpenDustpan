package storetest

import (
	"context"
	"errors"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// PrepareWorkspaceRelease calls the private preparation of one locked workspace.
type PrepareWorkspaceRelease func(
	ctx context.Context, tx workspace.ClaimTx, in *changehold.Release,
) ([]changehold.Hold, audit.Entry, error)

// CheckWorkspaceRelease runs against acme/net, a live workspace with ID ws-net.
func CheckWorkspaceRelease(
	t *testing.T, claims workspace.ClaimStore, exec func(string), prepare PrepareWorkspaceRelease,
) {
	t.Helper()

	const ns = "acme"
	unit, err := identity.UnitObject(workspace.InventoryTool, ns, "net")
	if err != nil {
		t.Fatal(err)
	}
	fence := namespace.Fence{Namespace: ns, FailoverVersion: 1}
	var in changehold.Release
	in.Unit, in.Fence = unit.WithUnitID("ws-net"), fence
	in.Principal.Kind, in.Principal.Subject = identity.KindPerson, "user:ann"
	in.By.Channel = audit.ChannelAPI
	in.Request = changehold.ReleaseRequest{Jobs: []string{"job-a"}, Reason: "checked resources"}

	check := func(want error) {
		t.Helper()
		err := claims.WithClaims(t.Context(), "ws-net", fence, func(tx workspace.ClaimTx) error {
			ends, entry, err := prepare(t.Context(), tx, &in)
			if err != nil {
				if ends != nil || entry.Subject != "" {
					t.Fatal("refusal returned a partial release")
				}
				return err
			}
			checkPreparedWorkspace(t, ends, &entry)
			return nil
		})
		if !errors.Is(err, want) {
			t.Fatalf("release preparation: got %v, want %v", err, want)
		}
	}

	exec(strings.ReplaceAll(OpenHoldsForRelease, "ws-a", "ws-net"))
	check(changehold.ErrOpeningPending)
	exec("UPDATE change_holds SET opened_at_ms = 5, open_code = 'lease-ended' WHERE phase = 3")
	in.Fence.FailoverVersion++
	check(namespace.ErrFenced)
	in.Fence = fence
	in.Principal.Kind = identity.KindService
	check(identity.ErrDenied)
	in.Principal.Kind = identity.KindPerson
	check(nil)
	// A second preparation sees every open phase again.
	check(nil)
	exec("UPDATE workspaces SET lock_holder = 'user:other', lock_id = 'lock-a', locked_at_ms = 1 WHERE id = 'ws-net'")
	check(changehold.ErrInUse)
}

func checkPreparedWorkspace(t *testing.T, ends []changehold.Hold, entry *audit.Entry) {
	t.Helper()
	const phases = 3
	if len(ends) != phases || entry.ObjectID != "ws-net" || entry.Subject != "user:ann" ||
		entry.Reason != "checked resources" || entry.Outcome != audit.OutcomeSuccess {
		t.Fatalf("got %d ends and entry %+v", len(ends), entry)
	}
	for i := range ends {
		h := &ends[i]
		if h.Phase != i+1 || h.ValidateRelease() != nil || h.EndedBy != entry.Subject ||
			h.EndReason != entry.Reason || !h.EndedAt.Equal(entry.At) {
			t.Fatalf("phase %d disagrees with the release entry", h.Phase)
		}
	}
}
