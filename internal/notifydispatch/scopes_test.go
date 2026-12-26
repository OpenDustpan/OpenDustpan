package notifydispatch_test

import (
	"context"
	"errors"
	"testing"

	"opendustpan.org/opendustpan/internal/notifydispatch"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/notify"
)

// scopeFencer gives each scope its own fence, and an error for the scope that
// fails.
type scopeFencer struct {
	fences map[notify.Scope]namespace.Fence
	failed notify.Scope
}

func (f scopeFencer) Fence(_ context.Context, scope notify.Scope) (namespace.Fence, error) {
	if scope == f.failed {
		return namespace.Fence{}, errDown
	}

	return f.fences[scope], nil
}

// scopeReader cannot decide in one scope and allows alice in each other one.
type scopeReader struct {
	testReader

	undecided notify.Scope
}

func (r scopeReader) CanRead(ctx context.Context, id string, n notify.Notification) (bool, error) {
	if n.Scope == r.undecided {
		return false, errCannotDecide
	}

	return r.testReader.CanRead(ctx, id, n)
}

// scopePair is a rig of a namespace and a rig of the server scope.
type scopePair struct{ shop, server *rig }

// twoScopes returns a rig of the namespace and a rig of the server scope over
// one store, in this order. Each scope has a sink, a subscription and one new notification.
func twoScopes(t *testing.T) scopePair {
	t.Helper()

	shop := newRig(t)
	other := *shop
	server := &other
	server.useServer()

	shop.seed()
	server.addSink("snk-2")
	server.putSub(server.sub("sub-2", "snk-2"))

	n := server.note("ntf-2")
	n.Object, n.ObjectID = "", ""
	server.append(n)

	return scopePair{shop: shop, server: server}
}

// useBoth gives r the fences of both scopes, and an error for the scope failed.
func (r *rig) useBoth(p scopePair, failed notify.Scope) {
	r.fencer = scopeFencer{
		fences: map[notify.Scope]namespace.Fence{
			p.shop.scope:   p.shop.fence,
			p.server.scope: p.server.fence,
		},
		failed: failed,
	}
}

// TestFailedScopeStopsNoOtherScope proves that a failure in one scope ends the
// work of that scope only. Each scope fails one time, so the test does not
// depend on the order of the scopes.
//
// Removal test: end the round at the first error of a scope, and one of the
// rows fails.
func TestFailedScopeStopsNoOtherScope(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name      string
		fail      func(r, failed *rig, p scopePair)
		wantErr   error
		failsShop bool
	}{
		{"an undecided check in the namespace", failCheck, errCannotDecide, true},
		{"an undecided check in the server scope", failCheck, errCannotDecide, false},
		{"no fence of the namespace", failFence, errDown, true},
		{"no fence of the server scope", failFence, errDown, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			p := twoScopes(t)
			failed, works := p.server, p.shop

			if tt.failsShop {
				failed, works = p.shop, p.server
			}

			rec := newRecorder()
			works.senders = webhookSenders(fakeSender{err: nil, rec: rec})
			tt.fail(works, failed, p)

			err := works.dispatcher().RunOnce(t.Context())
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("RunOnce = %v, want the error of the failed scope", err)
			}

			checkOnlyScope(t, failed, works, rec)
		})
	}
}

// checkOnlyScope checks that the scope of works moved its cursor and sent its
// one message, and that the scope of failed did not move.
func checkOnlyScope(t *testing.T, failed, works *rig, rec *recorder) {
	t.Helper()

	if got := failed.cursor(); got != 0 {
		t.Errorf("the cursor of the failed scope = %d, want 0", got)
	}

	if got := works.cursor(); got == 0 {
		t.Error("the cursor of the other scope did not move")
	}

	if got := rec.all(); len(got) != 1 || got[0].Notification.Scope != works.scope {
		t.Errorf("%d messages, want one of the other scope", len(got))
	}
}

func failCheck(r, failed *rig, p scopePair) {
	var none notify.Scope

	r.reader = scopeReader{testReader: allowAlice(), undecided: failed.scope}
	r.useBoth(p, none)
}

func failFence(r, failed *rig, p scopePair) { r.useBoth(p, failed.scope) }

// TestFailedRouteRoundSendsTheDueDeliveries proves that a route round with an
// error does not stop a delivery that is due already, in the same scope.
//
// Removal test: return from RunOnce after the error of the route round, and
// this test fails.
func TestFailedRouteRoundSendsTheDueDeliveries(t *testing.T) {
	t.Parallel()

	r := newRig(t)
	r.seed()
	r.moveCursorPast()
	r.enqueue(r.delivery("dlv-1", "sub-1", "snk-1"))
	r.append(r.note("ntf-2"))

	rec := newRecorder()
	r.senders = webhookSenders(fakeSender{err: nil, rec: rec})
	r.reader = undecidedOn{testReader: allowAlice(), id: "ntf-2"}

	if err := r.dispatcher().RunOnce(t.Context()); !errors.Is(err, errCannotDecide) {
		t.Fatalf("RunOnce = %v, want errCannotDecide", err)
	}

	if got := rec.all(); len(got) != 1 || got[0].Notification.ID != "ntf-1" {
		t.Fatalf("%d messages, want one of ntf-1", len(got))
	}
}

// undecidedOn cannot decide on the notification id.
type undecidedOn struct {
	testReader

	id string
}

func (u undecidedOn) CanRead(ctx context.Context, who string, n notify.Notification) (bool, error) {
	if n.ID == u.id {
		return false, errCannotDecide
	}

	return u.testReader.CanRead(ctx, who, n)
}

// TestCanceledRoundStartsNoScope proves that a round that ends early starts no
// more work: a fence that cancels the context is the last call.
func TestCanceledRoundStartsNoScope(t *testing.T) {
	t.Parallel()

	p := twoScopes(t)
	ctx, cancel := context.WithCancel(t.Context())

	defer cancel()

	calls := 0
	p.shop.fencer = fencerFunc(func() (namespace.Fence, error) {
		calls++

		cancel()

		return namespace.Fence{}, context.Canceled
	})

	if err := p.shop.dispatcher().RunOnce(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("RunOnce = %v, want context.Canceled", err)
	}

	if calls != 1 || p.shop.cursor() != 0 || p.server.cursor() != 0 {
		t.Fatalf("%d scopes started, want 1 and no move of a cursor", calls)
	}
}

type fencerFunc func() (namespace.Fence, error)

func (f fencerFunc) Fence(context.Context, notify.Scope) (namespace.Fence, error) { return f() }

var _ notifydispatch.Fencer = fencerFunc(nil)
