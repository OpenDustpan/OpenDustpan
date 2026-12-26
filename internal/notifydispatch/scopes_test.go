package notifydispatch_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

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
			if !errors.Is(err, tt.wantErr) || !strings.Contains(err.Error(), "scope "+failed.scope.String()+":") {
				t.Fatalf("RunOnce = %v, want the error and the name of the failed scope", err)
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

// TestFailedScopeStopsNoOtherDelivery proves the same for the deliver round: in
// each scope one delivery is due and no notification waits for the route round.
//
// Removal test: end the deliver round at the first error of a scope, and one of
// the rows fails. Drop the error of the deliver round, and each row fails.
func TestFailedScopeStopsNoOtherDelivery(t *testing.T) {
	t.Parallel()

	for _, failsShop := range []bool{true, false} {
		t.Run(fmt.Sprintf("the namespace fails: %t", failsShop), func(t *testing.T) {
			t.Parallel()

			p := twoScopes(t)
			p.shop.moveCursorPast()
			p.shop.enqueue(p.shop.delivery("dlv-1", "sub-1", "snk-1"))
			p.server.moveCursorPast()

			dlv := p.server.delivery("dlv-2", "sub-2", "snk-2")
			dlv.Notification = "ntf-2"
			p.server.enqueue(dlv)

			failed, works := p.server, p.shop
			if failsShop {
				failed, works = p.shop, p.server
			}

			rec := newRecorder()
			works.senders = webhookSenders(fakeSender{err: nil, rec: rec})
			works.useBoth(p, failed.scope)

			if err := works.dispatcher().RunOnce(t.Context()); !errors.Is(err, errDown) {
				t.Fatalf("RunOnce = %v, want errDown", err)
			}

			if got := rec.all(); len(got) != 1 || got[0].Notification.Scope != works.scope {
				t.Fatalf("%d messages, want one of the other scope", len(got))
			}
		})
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

	if err := p.shop.dispatcher().RunOnce(ctx); err != nil {
		t.Fatalf("RunOnce = %v, want no error for a normal stop", err)
	}

	if calls != 1 || p.shop.cursor() != 0 || p.server.cursor() != 0 {
		t.Fatalf("%d scopes started, want 1 and no move of a cursor", calls)
	}
}

// listedScopes is a store that lists the given scopes for the route round.
type listedScopes struct {
	notifStore

	scopes []notify.Scope
}

func (l listedScopes) Scopes(context.Context, string) ([]notify.Scope, error) { return l.scopes, nil }

// stopLog runs a dispatcher over two scopes until the fence read of the second
// scope stops it, and returns its log. The fence read of the first scope gives
// first while the context still runs.
func stopLog(t *testing.T, first error) string {
	t.Helper()

	r := newRig(t)
	r.st = listedScopes{notifStore: r.st, scopes: []notify.Scope{notify.ServerScope(), r.scope}}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	calls := 0
	r.fencer = fencerFunc(func() (namespace.Fence, error) {
		calls++

		if calls == 1 {
			return namespace.Fence{}, first
		}

		cancel()

		return namespace.Fence{}, context.Canceled
	})

	var out bytes.Buffer

	r.log = slog.New(slog.NewTextHandler(&out, nil))
	r.dispatcher().Run(ctx)

	return out.String()
}

// TestStopHidesNoErrorOfAnotherScope proves that Run logs the error of a scope
// when the next scope ends with a cancel.
//
// Removal test: keep the cancel error of a scope in eachScope, and this test
// fails.
func TestStopHidesNoErrorOfAnotherScope(t *testing.T) {
	t.Parallel()

	got := stopLog(t, errDown)
	if !strings.Contains(got, errDown.Error()) || strings.Contains(got, context.Canceled.Error()) {
		t.Fatalf("log = %q, want the error of the first scope and no cancel", got)
	}
}

// TestRunLogsACancelErrorOfALiveRound proves that Run logs a cancel error that
// a scope gave while the context still ran.
//
// Removal test: skip each round error that is a cancel in Run, and this test
// fails.
func TestRunLogsACancelErrorOfALiveRound(t *testing.T) {
	t.Parallel()

	got := stopLog(t, context.Canceled)
	if strings.Count(got, context.Canceled.Error()) != 1 || !strings.Contains(got, "scope @server") {
		t.Fatalf("log = %q, want the cancel error of the first scope only", got)
	}
}

// TestStopKeepsARealError proves that a stop drops a cancel error only: another
// error of the scope where the round stops stays.
func TestStopKeepsARealError(t *testing.T) {
	t.Parallel()

	r := newRig(t)
	r.seed()

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	r.fencer = fencerFunc(func() (namespace.Fence, error) {
		cancel()

		return namespace.Fence{}, errDown
	})

	if err := r.dispatcher().RunOnce(ctx); !errors.Is(err, errDown) {
		t.Fatalf("RunOnce = %v, want errDown", err)
	}
}

// failedLists is a store that gives an error for the scope list of the route
// round, of the deliver round, or of both.
type failedLists struct {
	notifStore

	route, deliver error
}

func (f failedLists) Scopes(context.Context, string) ([]notify.Scope, error) { return nil, f.route }

func (f failedLists) DueScopes(context.Context, time.Time) ([]notify.Scope, error) {
	return nil, f.deliver
}

// TestFailedScopeListIsAnError proves that the error of each scope list reaches
// the caller, and that a cancel error after a stop does not.
func TestFailedScopeListIsAnError(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name           string
		route, deliver error
		stopped        bool
		want           error
	}{
		{"the route list fails", errDown, nil, false, errDown},
		{"the deliver list fails", nil, errDown, false, errDown},
		{"a cancel of the route list after a stop", context.Canceled, nil, true, nil},
		{"a cancel of the deliver list after a stop", nil, context.Canceled, true, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			r := newRig(t)
			r.st = failedLists{notifStore: r.st, route: tt.route, deliver: tt.deliver}

			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()

			if tt.stopped {
				cancel()
			}

			if err := r.dispatcher().RunOnce(ctx); !errors.Is(err, tt.want) {
				t.Fatalf("RunOnce = %v, want %v", err, tt.want)
			}
		})
	}
}

// TestCancelErrorOfALiveRoundIsAnError proves that a cancel error is not
// dropped while the context of the round still runs.
func TestCancelErrorOfALiveRoundIsAnError(t *testing.T) {
	t.Parallel()

	r := newRig(t)
	r.seed()
	r.fencer = fencerFunc(func() (namespace.Fence, error) { return namespace.Fence{}, context.Canceled })

	if err := r.dispatcher().RunOnce(t.Context()); !errors.Is(err, context.Canceled) {
		t.Fatalf("RunOnce = %v, want context.Canceled", err)
	}
}

// TestRoundNamesTheFirstFailedScopes proves that the error of a round has a
// limit: it names five scopes and counts the others.
func TestRoundNamesTheFirstFailedScopes(t *testing.T) {
	t.Parallel()

	scopes := make([]notify.Scope, 0, 8)
	for i := range 8 {
		scopes = append(
			scopes,
			notify.NewNamespaceScope(
				namespace.ID(fmt.Sprintf("ns-%d", i)), namespace.Name(fmt.Sprintf("team-%d", i)),
			),
		)
	}

	r := newRig(t)
	r.st = listedScopes{notifStore: r.st, scopes: scopes}
	r.fencer = fencerFunc(func() (namespace.Fence, error) { return namespace.Fence{}, errDown })

	err := r.dispatcher().RunOnce(t.Context())
	if err == nil {
		t.Fatal("RunOnce = nil, want an error")
	}

	if got := strings.Count(err.Error(), "scope team-"); got != 5 ||
		!strings.Contains(err.Error(), "more scopes failed: 3") {
		t.Fatalf("RunOnce = %v, want 5 names and the number 3", err)
	}
}

type fencerFunc func() (namespace.Fence, error)

func (f fencerFunc) Fence(context.Context, notify.Scope) (namespace.Fence, error) { return f() }

var _ notifydispatch.Fencer = fencerFunc(nil)
