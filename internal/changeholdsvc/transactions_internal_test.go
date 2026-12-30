package changeholdsvc

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/stack"
	"opendustpan.org/opendustpan/pkg/workspace"
)

type testCommitter struct {
	CommitStore

	calls int
	err   error
}

func (s *testCommitter) CommitWorkspaceHolds(_ context.Context, a *Authorization, _ *WorkspaceFence) error {
	in, err := a.Take()
	if err != nil {
		return err
	}
	if in == nil || in.Principal.Subject != "user:al" || in.Request.Reason != "checked" {
		return identity.ErrDenied
	}
	s.calls++
	return s.err
}

func TestBoundTransaction(t *testing.T) {
	t.Parallel()
	var in changehold.Release
	in.Principal.Subject = "user:al"
	in.Request.Jobs = []string{"job-1"}
	in.Request.Reason = "checked"
	in.By.RequestID = "one"
	var req workspace.HoldRelease
	req.Principal, req.Jobs, req.Reason, req.By = in.Principal, []string{"job-1"}, in.Request.Reason, in.By
	var p atomic.Pointer[changehold.Release]
	p.Store(&in)
	var store testCommitter
	store.err = context.DeadlineExceeded
	var states authorizedStates
	states.grant, states.store = &Authorization{request: &p, writer: nil}, &store
	for _, change := range []func(*workspace.HoldRelease){
		func(r *workspace.HoldRelease) { r.Jobs = []string{"job-2"} },
		func(r *workspace.HoldRelease) { r.Reason = "other" },
		func(r *workspace.HoldRelease) { r.By.RequestID = "two" },
		func(r *workspace.HoldRelease) { r.Principal.Admin = true },
		func(r *workspace.HoldRelease) { r.Fence.FailoverVersion++ },
	} {
		modified := req
		change(&modified)
		got, denied := states.AuthorizeHoldRelease(t.Context(), &modified)
		if got != nil || !errors.Is(denied, identity.ErrDenied) {
			t.Fatalf("modified request accepted: %v", denied)
		}
	}
	fn, err := states.AuthorizeHoldRelease(t.Context(), &req)
	if err != nil || fn == nil {
		t.Fatalf("matching request: %v", err)
	}
	second, issueErr := states.AuthorizeHoldRelease(t.Context(), &req)
	if second != nil || !errors.Is(issueErr, identity.ErrDenied) {
		t.Fatal("issued two transactions")
	}
	var w workspace.Workspace
	var sv workspace.StateVersion
	if refused, commitErr := fn(t.Context(), w, w, sv, ""); refused || !errors.Is(commitErr, context.DeadlineExceeded) {
		t.Fatalf("unknown result treated as refusal: %v", commitErr)
	}
	if _, again := fn(t.Context(), w, w, sv, ""); !errors.Is(again, identity.ErrDenied) || store.calls != 1 {
		t.Fatal("transaction reused")
	}
}

func TestGrantCanOnlyBeConsumedOnce(t *testing.T) {
	t.Parallel()
	var empty Authorization
	if _, err := empty.Take(); !errors.Is(err, identity.ErrDenied) {
		t.Fatal("zero authorization accepted")
	}
	var request atomic.Pointer[changehold.Release]
	request.Store(new(changehold.Release))
	a := Authorization{request: &request, writer: nil}
	done := make(chan error, 2)
	for range 2 {
		go func(copyOfGrant Authorization) { _, err := copyOfGrant.Take(); done <- err }(a)
	}
	first, second := <-done, <-done
	if first != nil {
		first, second = second, first
	}
	if first != nil || !errors.Is(second, identity.ErrDenied) {
		t.Fatalf("concurrent takes: %v and %v", first, second)
	}
}

func TestStackGrantSingleUse(t *testing.T) {
	t.Parallel()
	unit, err := identity.UnitObject(stack.InventoryTool, "acme", "web/prod")
	if err != nil {
		t.Fatal(err)
	}
	var in changehold.Release
	in.Unit = unit.WithUnitID("stk-a")
	var request atomic.Pointer[changehold.Release]
	request.Store(&in)
	var writer stack.UpdatesConfig
	grant := Authorization{request: &request, writer: &writer}
	other := grant
	got, cfg, err := grant.TakeStack()
	if err != nil || got != &in || cfg == nil || cfg == &writer {
		t.Fatalf("take stack grant: %v", err)
	}
	if _, _, again := other.TakeStack(); !errors.Is(again, identity.ErrDenied) {
		t.Fatalf("stack grant reused: %v", again)
	}
	if _, again := other.Take(); !errors.Is(again, identity.ErrDenied) {
		t.Fatalf("grant reused: %v", again)
	}
}
