package changehold_test

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/stack"
)

type stackRelease struct {
	in     changehold.Release
	locked stack.Stack
	active stack.Update
	rows   []changehold.Row
}

func newStackRelease(t *testing.T) *stackRelease {
	t.Helper()

	f := new(stackRelease)
	f.in = releaseInput(t)
	unit, err := identity.UnitObject(stack.InventoryTool, f.in.Fence.Namespace, "web/prod")
	if err != nil {
		t.Fatal(err)
	}
	f.in.Unit = unit.WithUnitID("stk-1")
	f.locked.ID = "stk-1"
	f.locked.Ref = stack.Ref{Namespace: f.in.Fence.Namespace, Project: "web", Stack: "prod"}

	var a changehold.Row
	a.Hold = opened()
	a.Hold.UnitID = f.locked.ID.String()
	b := a
	b.Hold.Job, b.Hold.Operation, b.Hold.Token = "job-b", "op-b", 2
	f.in.Request.Jobs = append(f.in.Request.Jobs, b.Hold.Job)
	f.rows = []changehold.Row{b, a}

	u := &f.active
	u.Ref, u.ID, u.Kind, u.Status = f.locked.Ref, "update-1", stack.KindUpdate, stack.StatusRunning
	u.Revision, u.StartedAt, u.Lease.ExpiresAt = 2, at(1), at(8)
	u.JobID = a.Hold.Job
	u.JobClaim = stack.JobClaim{Operation: a.Hold.Operation, Token: a.Hold.Token, Fence: f.in.Fence.FailoverVersion}

	return f
}

func TestReleaseChecksExactStackUpdate(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name   string
		change func(u *stack.Update)
		want   error
	}{
		{"current lease", func(*stack.Update) {}, nil},
		{"expired lease", func(u *stack.Update) { u.Lease.ExpiresAt = at(4) }, nil},
		{"person", func(u *stack.Update) { u.JobID = "" }, stack.ErrUpdateConflict},
		{"other job", func(u *stack.Update) { u.JobID = "job-c" }, stack.ErrUpdateConflict},
		{"mixed claims", func(u *stack.Update) { u.JobID = "job-b" }, stack.ErrUpdateConflict},
		{"other phase", func(u *stack.Update) { u.JobClaim.Operation = "op-b" }, stack.ErrUpdateConflict},
		{"takeover", func(u *stack.Update) { u.JobClaim.Token++ }, stack.ErrUpdateConflict},
		{"no claim", func(u *stack.Update) { u.JobClaim.Token = 0 }, stack.ErrUpdateConflict},
		{"before restore", func(u *stack.Update) { u.JobClaim.Fence-- }, stack.ErrUpdateConflict},
		{"missing fence", func(u *stack.Update) { u.JobClaim.Fence = 0 }, stack.ErrUpdateConflict},
		{"different stack", func(u *stack.Update) { u.Ref.Stack = "dev" }, changehold.ErrInvalid},
		{"preview", func(u *stack.Update) { u.Kind = stack.KindPreview }, changehold.ErrInvalid},
		{"dry run", func(u *stack.Update) { u.DryRun = true }, changehold.ErrInvalid},
		{"terminal", func(u *stack.Update) { u.Status = stack.StatusCanceled }, changehold.ErrInvalid},
		{"bad kind", func(u *stack.Update) { u.Kind = "unknown" }, changehold.ErrInvalid},
		{"missing ID", func(u *stack.Update) { u.ID = "" }, changehold.ErrInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newStackRelease(t)
			tc.change(&f.active)
			before := f.active
			err := f.in.CheckStackUpdate(&f.locked, &f.active, f.rows, f.in.Fence, at(5))
			if !errors.Is(err, tc.want) || f.active != before {
				t.Fatalf("check = %v, want %v and no change to the update", err, tc.want)
			}
		})
	}
}

func TestReleaseChecksStackAndAllHolds(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name   string
		change func(f *stackRelease)
		want   error
	}{
		{"stale fence", func(f *stackRelease) { f.in.Fence.FailoverVersion-- }, namespace.ErrFenced},
		{"name reused", func(f *stackRelease) { f.locked.ID = "stk-replacement" }, stack.ErrNotFound},
		{"renamed", func(f *stackRelease) { f.locked.Ref.Stack = "other" }, stack.ErrNotFound},
		{"stale request", func(f *stackRelease) { f.in.Request.Jobs = []string{jobA} }, changehold.ErrChanged},
		{"damaged", func(f *stackRelease) { f.rows[0].Hold.OpenCode = "bad" }, changehold.ErrInvalid},
		{"live job", func(f *stackRelease) {
			f.rows[1].Hold = running()
			f.rows[1].Hold.UnitID = "stk-1"
			f.rows[1].Lease = changehold.Lease{Token: token, Until: at(6)}
		}, changehold.ErrJobRuns},
		{"missing opening", func(f *stackRelease) {
			f.rows[0].Hold = running()
			f.rows[0].Hold.UnitID, f.rows[0].Hold.Job = "stk-1", "job-b"
		}, changehold.ErrOpeningPending},
		{"ended job", func(f *stackRelease) {
			f.rows[1].Hold = released()
			f.rows[1].Hold.UnitID = "stk-1"
			f.in.Request.Jobs = []string{"job-b"}
		}, stack.ErrUpdateConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newStackRelease(t)
			current := f.in.Fence
			tc.change(f)
			err := f.in.CheckStackUpdate(&f.locked, &f.active, f.rows, current, at(5))
			if !errors.Is(err, tc.want) {
				t.Fatalf("check = %v, want %v", err, tc.want)
			}
		})
	}
}
