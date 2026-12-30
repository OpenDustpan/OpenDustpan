package changeholdsvc_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/internal/changeholdsvc"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
)

type unlockTx struct {
	w      workspace.Workspace
	claims error
}

func (tx *unlockTx) Workspace(context.Context) (workspace.Workspace, error) { return tx.w, nil }
func (tx *unlockTx) CheckHoldReleaseClaims(context.Context) error           { return tx.claims }

func TestAuthorizeHeldUnlock(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		change func(*changehold.Release)
		want   error
	}{
		{"service", func(in *changehold.Release) { in.Principal.Kind = identity.KindService }, identity.ErrDenied},
		{"job", func(in *changehold.Release) { in.Principal.JobID = "job-a" }, identity.ErrDenied},
		{"agent", func(in *changehold.Release) { in.By.Channel = audit.ChannelMCP }, identity.ErrDenied},
		{"no grant", func(in *changehold.Release) { in.Principal.Subject = "user:b" }, identity.ErrDenied},
		{"blank reason", func(in *changehold.Release) { in.Request.Reason = "  " }, changehold.ErrInvalidRelease},
		{"empty list", func(in *changehold.Release) { in.Request.Jobs = []string{} }, changehold.ErrInvalidRelease},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			in := releaseInput(t)
			in.Request.Jobs = nil
			tc.change(&in)
			var log logStore
			guard := service(in.Unit, nil, &log).Guard
			var expect workspace.Lock
			plan, err := guard.AuthorizeHeldUnlock(t.Context(), &in, expect)
			if plan != nil || !errors.Is(err, tc.want) {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
			checkDenial(t, &in, &log)
		})
	}
}

func TestHeldUnlockChecksLockedWorkspaceAndClaims(t *testing.T) {
	t.Parallel()
	for _, job := range []string{"job-a", "job-other"} {
		t.Run(job, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			in := releaseInput(t)
			want := changehold.ReleaseHolds
			in.Request.Jobs = []string{"job-a"}
			if job != "job-a" {
				in.Request.Jobs = nil
				want = changehold.RemoveOtherLock
			}
			var tx unlockTx
			tx.w.ID, tx.w.Ref.Namespace, tx.w.Ref.Name = "ws-1", "acme", "network"
			tx.w.Lock.Holder, tx.w.Lock.ID, tx.w.Lock.JobID = "runner", "lock-1", job
			var log logStore
			guard := service(in.Unit, nil, &log).Guard
			plan, err := guard.AuthorizeHeldUnlock(ctx, &in, tx.w.Lock)
			if err != nil {
				t.Fatal(err)
			}
			if in.Request.Jobs != nil {
				in.Request.Jobs[0] = "job-forged"
			}
			now := heldUnlockTime()
			var row changehold.Row
			h := &row.Hold
			h.UnitID, h.Cause, h.Job = "ws-1", changehold.CauseEndNotConfirmed, "job-a"
			h.Operation, h.Token, h.StartedAt = "op", 1, now.Add(-time.Hour)
			h.OpenCode, h.OpenedAt = changehold.OpenLeaseEnded, now.Add(-time.Minute)
			rows := []changehold.Row{row}
			got, err := plan.Decide(ctx, &tx, in.Fence, rows, now)
			if got != want || err != nil {
				t.Fatalf("got %d, %v, want %d", got, err, want)
			}
			checkUnlockRefusals(t, &tx, plan, in.Fence, rows)
		})
	}
}

func heldUnlockTime() time.Time {
	return time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
}

func checkUnlockRefusals(
	t *testing.T,
	tx *unlockTx,
	plan *changeholdsvc.HeldUnlock,
	fence namespace.Fence,
	rows []changehold.Row,
) {
	t.Helper()
	check := func(want error) {
		t.Helper()
		got, err := plan.Decide(t.Context(), tx, fence, rows, heldUnlockTime())
		if got != changehold.NoUnlock || !errors.Is(err, want) {
			t.Fatalf("got %d, %v, want refusal %v", got, err, want)
		}
	}
	tx.claims = &changehold.ClaimInUseError{Job: "job-other", Claim: "claim-1", Principal: "runner"}
	check(changehold.ErrInUse)
	tx.claims = context.DeadlineExceeded
	check(context.DeadlineExceeded)
	tx.claims = nil
	fence.FailoverVersion++
	check(namespace.ErrFenced)
	fence.FailoverVersion--
	tx.w.Lock.ID = "new-lock"
	check(workspace.ErrLockMismatch)
	tx.w.Ref.Name = "renamed"
	check(workspace.ErrNotFound)
}
