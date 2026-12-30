package storetest

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
	"opendustpan.org/opendustpan/pkg/workspace/workspacetest"
)

// testHoldReleaseClaims checks only competing claims. A release must check
// the exact set of holds and that their jobs stopped separately.
func testHoldReleaseClaims(t *testing.T, newWorld ChangeHoldFactory) {
	t.Helper()

	own := holdClaim("clm-own", lostJob, "null_resource.a")
	other := holdClaim("clm-other", "job-other", "null_resource.b")
	strict := other
	strict.StrictCase, strict.Addresses = workspace.StrictWholeWorkspace, []string{}
	wrapper := holdClaim("clm-local", "", "null_resource.c")
	expired := wrapper
	expired.LeaseEndsAt = time.UnixMilli(2)

	for _, tc := range []struct {
		name   string
		claims []workspace.Claim
		want   *workspace.Claim
	}{
		{"own job", []workspace.Claim{own}, nil},
		{"disjoint job of same principal", []workspace.Claim{own, other}, &other},
		{"whole workspace", []workspace.Claim{strict}, &strict},
		{"live wrapper", []workspace.Claim{wrapper}, &wrapper},
		{"expired wrapper", []workspace.Claim{expired}, nil},
		{"job after expired wrapper", []workspace.Claim{expired, other}, &other},
	} {
		t.Run("release claims/"+tc.name, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t)
			ns, ws := holdWorkspace(t, w)
			for i := range tc.claims {
				insertHoldClaim(t, w, ns, ws.ID, tc.claims[i])
			}
			w.Exec(t, OpenHoldStatement(ws.ID.String()))
			checkHoldClaim(t, w, ns, ws.ID, tc.want)
		})
	}

	t.Run("release claims/other workspace and released hold", func(t *testing.T) {
		t.Parallel()
		w := newWorld(t)
		ns, ws := holdWorkspace(t, w)
		side := createTestWorkspace(t, w.Workspaces, ns, "side")
		insertHoldClaim(t, w, ns, ws.ID, own)
		w.Exec(t, OpenHoldStatement(side.ID.String()))
		released := holdRow("1", "'lease-ended'", "2", "'released', 'user:omar', 'checked'")
		w.Exec(t, fmt.Sprintf(released, ws.ID.String(), lostJob))
		w.Exec(t, openHoldOfJob(ws.ID.String(), "job-different"))
		checkHoldClaim(t, w, ns, ws.ID, &own)
		checkHoldClaim(t, w, ns, side.ID, nil)
	})

	t.Run("release claims/lost before sweep", func(t *testing.T) {
		t.Parallel()
		w := newWorld(t)
		ns, ws := holdWorkspace(t, w)
		insertHoldClaim(t, w, ns, ws.ID, own)
		for _, stmt := range liveHoldStatements(ws.ID.String(), lostJob, w.EmptyBytes, 1) {
			w.Exec(t, stmt)
		}
		checkHoldClaim(t, w, ns, ws.ID, &own)
		w.Exec(t, "UPDATE durable_operations SET claim_token = 2 WHERE id = 'op-lost'")
		checkHoldClaim(t, w, ns, ws.ID, nil)
	})

	t.Run("release claims/ended", func(t *testing.T) {
		t.Parallel()
		w := newWorld(t)
		ns, ws := holdWorkspace(t, w)
		insertHoldClaim(t, w, ns, ws.ID, other)
		w.Exec(t, "UPDATE workspace_claims SET state = 'ended', ended_at_ms = 2 WHERE id = 'clm-other'")
		w.Exec(t, OpenHoldStatement(ws.ID.String()))
		checkHoldClaim(t, w, ns, ws.ID, nil)
	})
}

func holdClaim(id, job, address string) workspace.Claim {
	c := workspace.Claim{
		NoState: false, StrictCase: "", RefusalCase: "", PlanID: "", LastClientSerial: nil,
		ID: id, WorkspaceID: "", Base: "sv-base", Addresses: []string{address}, Principal: "al",
		JobID: job, Trigger: "", State: workspace.ClaimAccepted, BlockerID: "", OverlapAddress: "",
		StartedAt: time.UnixMilli(1), EndedAt: time.Time{}, LeaseEndsAt: time.Time{}, RenewedAt: time.Time{},
	}
	if job == "" {
		c.LeaseEndsAt = time.UnixMilli(9_000_000_000_000)
	} else {
		c.PlanID = "plan-" + job
	}

	return c
}

func insertHoldClaim(t *testing.T, w ChangeHoldWorld, ns namespace.Namespace, id workspace.ID, c workspace.Claim) {
	t.Helper()
	c.WorkspaceID = id
	err := w.Claims.WithClaims(t.Context(), id, ns.Fence(), func(tx workspace.ClaimTx) error {
		return tx.Insert(t.Context(), c, workspacetest.AcceptEntry(ns.Fence()))
	})
	if err != nil {
		t.Fatalf("insert %s: %v", c.ID, err)
	}
}

func checkHoldClaim(t *testing.T, w ChangeHoldWorld, ns namespace.Namespace, id workspace.ID, want *workspace.Claim) {
	t.Helper()
	type guard interface {
		CheckHoldReleaseClaims(ctx context.Context) error
	}

	err := w.Claims.WithClaims(t.Context(), id, ns.Fence(), func(tx workspace.ClaimTx) error {
		g, ok := tx.(guard)
		if !ok {
			return fmt.Errorf("%w: no release guard on %T", changehold.ErrInvalid, tx)
		}

		return g.CheckHoldReleaseClaims(t.Context())
	})
	if want == nil {
		if err != nil {
			t.Fatalf("unexpected competing claim: %v", err)
		}

		return
	}

	var got *changehold.ClaimInUseError
	if !errors.Is(err, changehold.ErrInUse) || !errors.As(err, &got) ||
		got.Claim != want.ID || got.Job != want.JobID || got.Principal != want.Principal {
		t.Fatalf("competing claim = %v, want %s of %s (job %q)", err, want.ID, want.Principal, want.JobID)
	}
}
