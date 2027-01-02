package changeordersvc_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/changeordersvc"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/changeorder"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

const expirySubject = "housekeeping:changeorder-expiry"

type expiryNamespaces struct {
	mu   sync.Mutex
	list []namespace.Namespace
	err  error
}

func (n *expiryNamespaces) List(context.Context) ([]namespace.Namespace, error) {
	n.mu.Lock()
	defer n.mu.Unlock()

	return slices.Clone(n.list), n.err
}

type expiryEntries struct {
	mu      sync.Mutex
	entries []audit.Entry
	err     error
}

func (l *expiryEntries) Append(_ context.Context, fence namespace.Fence, e audit.Entry) (audit.Entry, error) {
	l.mu.Lock()
	defer l.mu.Unlock()

	if l.err != nil {
		return audit.Entry{}, l.err
	}

	fenced := changeorder.Fenced{Fence: fence, Entries: []audit.Entry{e}}
	if err := changeorder.CheckWrite(fence.Namespace, fenced); err != nil {
		return audit.Entry{}, err
	}

	l.entries = append(l.entries, e)

	return e, nil
}

func (l *expiryEntries) list() []audit.Entry {
	l.mu.Lock()
	defer l.mu.Unlock()

	return slices.Clone(l.entries)
}

type expiryAuthorizer struct {
	base   *fakeAuthz
	denied namespace.Name
	err    error
}

func (a *expiryAuthorizer) Authorize(
	ctx context.Context, p identity.Principal, action identity.Action, obj identity.Object,
) error {
	if action == identity.ActionChangeOrderExpire && a.denied != "" && obj.Namespace() == a.denied {
		return a.err
	}

	return a.base.Authorize(ctx, p, action, obj)
}

func (a *expiryAuthorizer) ListObjects(
	ctx context.Context, p identity.Principal, action identity.Action,
) (identity.Scope, error) {
	return a.base.ListObjects(ctx, p, action)
}

type expiryStore struct {
	*fakeStore

	mu          sync.Mutex
	failList    map[namespace.Name]error
	listAll     bool
	foreign     int
	afterExpire func(changeorder.ID, changeorder.Order)
}

func (s *expiryStore) ListChangeOrders(_ context.Context, q changeorder.Filter) (changeorder.Page, error) {
	size, err := q.Check()
	if err != nil {
		return changeorder.Page{}, err
	}

	s.mu.Lock()
	listErr := s.failList[q.Namespace]
	listAll := s.listAll
	s.mu.Unlock()

	if listErr != nil {
		return changeorder.Page{}, listErr
	}

	s.fakeStore.mu.Lock()
	defer s.fakeStore.mu.Unlock()

	start, err := expiryPageStart(s.order, q.PageToken)
	if err != nil {
		return changeorder.Page{}, err
	}

	if listAll {
		q.Namespace = ""
	}

	orders := make([]changeorder.Order, 0, size)
	for i := start; i < len(s.order); i++ {
		o := s.orders[s.order[i]]
		if keepExpiryOrder(q, o) {
			orders = append(orders, o)
		}
	}

	return newExpiryPage(orders, size), nil
}

func expiryPageStart(ids []changeorder.ID, token string) (int, error) {
	if token == "" {
		return 0, nil
	}
	for i, id := range ids {
		if id.String() == token {
			return i + 1, nil
		}
	}

	return 0, fmt.Errorf("%w: bad expiry test page token", changeorder.ErrInvalid)
}

func keepExpiryOrder(q changeorder.Filter, o changeorder.Order) bool {
	if q.Namespace != "" && o.Namespace() != q.Namespace {
		return false
	}
	if len(q.States) > 0 && !slices.Contains(q.States, o.State()) {
		return false
	}
	if q.Unit != "" && !slices.ContainsFunc(o.Current().Units(), func(u identity.Object) bool {
		return u.UnitID() == q.Unit
	}) {
		return false
	}
	if q.Author != "" && o.Creator().PrincipalID != q.Author {
		return false
	}

	return true
}

func newExpiryPage(orders []changeorder.Order, size int) changeorder.Page {
	end := min(size, len(orders))
	page := changeorder.Page{Orders: slices.Clone(orders[:end]), NextPageToken: ""}
	if end < len(orders) && end > 0 {
		page.NextPageToken = orders[end-1].ID().String()
	}

	return page
}

func (s *expiryStore) ExpireChangeOrder(
	ctx context.Context, id changeorder.ID, now time.Time, w changeorder.Fenced,
) (changeorder.Order, error) {
	s.fakeStore.mu.Lock()
	o, ok := s.orders[id]
	s.fakeStore.mu.Unlock()

	s.mu.Lock()
	if ok && o.Namespace() != w.Fence.Namespace {
		s.foreign++
	}
	hook := s.afterExpire
	s.mu.Unlock()

	out, err := s.fakeStore.ExpireChangeOrder(ctx, id, now, w)
	if err == nil && hook != nil {
		hook(id, out)
	}

	return out, err
}

func (s *expiryStore) foreignEnds() int {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.foreign
}

type expiryRig struct {
	svcEnv     *env
	store      *expiryStore
	namespaces *expiryNamespaces
	entries    *expiryEntries
	authorizer *expiryAuthorizer
}

func newExpiryRig(t *testing.T) *expiryRig {
	t.Helper()

	e := newEnv(t)
	r := &expiryRig{
		svcEnv: e,
		store: &expiryStore{
			fakeStore: e.store, mu: sync.Mutex{}, failList: map[namespace.Name]error{},
			listAll: false, foreign: 0, afterExpire: nil,
		},
		namespaces: &expiryNamespaces{
			mu:   sync.Mutex{},
			list: []namespace.Namespace{namespaceOf("acme"), namespaceOf("other")},
			err:  nil,
		},
		entries:    &expiryEntries{mu: sync.Mutex{}, entries: nil, err: nil},
		authorizer: &expiryAuthorizer{base: e.authz, denied: "", err: nil},
	}
	e.authz.grant(expirySubject, identity.ActionChangeOrderExpire,
		identity.NamespaceObject("acme"), identity.NamespaceObject("other"))

	return r
}

func (r *expiryRig) expirer(t *testing.T) *changeordersvc.Expirer {
	t.Helper()

	s, err := changeordersvc.NewExpirer(changeordersvc.ExpirerConfig{
		Store: r.store, Namespaces: r.namespaces, Entries: r.entries,
		Housekeeping: expiryPrincipal(), Authorizer: r.authorizer,
		Now: r.svcEnv.now.Now, Logger: slog.New(slog.DiscardHandler),
	})
	if err != nil {
		t.Fatalf("NewExpirer: %v", err)
	}

	return s
}

func expiryPrincipal() identity.Principal {
	return identity.Principal{
		Subject: expirySubject, DisplayName: expirySubject, Admin: false, TokenID: "", TokenExpiresAt: time.Time{},
		TemporaryAdministrator: false, TemporaryExpiresAt: time.Time{}, Kind: identity.KindService,
		Credential: identity.CredentialServer, JobID: "",
	}
}

func (r *expiryRig) create(t *testing.T, ns namespace.Name, unit string) changeorder.Order {
	t.Helper()

	o, err := r.svcEnv.svc.Create(t.Context(), person("alice"), ns, changeordersvc.CreateInput{
		Title: "Rotate keys", Description: "Rotate the keys.", Units: []string{unit},
	})
	if err != nil {
		t.Fatalf("Create in %s: %v", ns, err)
	}

	return o
}

func (r *expiryRig) state(t *testing.T, id changeorder.ID) changeorder.State {
	t.Helper()

	o, err := r.store.GetChangeOrder(t.Context(), id)
	if err != nil {
		t.Fatalf("GetChangeOrder(%s): %v", id, err)
	}

	return o.State()
}

func (r *expiryRig) setState(t *testing.T, id changeorder.ID, state changeorder.State) {
	t.Helper()

	r.store.fakeStore.mu.Lock()
	defer r.store.fakeStore.mu.Unlock()

	o := r.store.orders[id]
	record := o.Record()
	record.State = state
	next, err := changeorder.Restore(record)
	if err != nil {
		t.Fatalf("Restore(%s): %v", state, err)
	}
	r.store.orders[id] = next
}

func (r *expiryRig) successEntries() []audit.Entry {
	all := r.store.auditEntries()
	out := make([]audit.Entry, 0, len(all))
	for i := range all {
		e := all[i]
		if e.Action == string(identity.ActionChangeOrderExpire) {
			out = append(out, e)
		}
	}

	return out
}

func TestExpireIdleHostile(t *testing.T) {
	t.Parallel()

	r := newExpiryRig(t)
	oldAcme := r.create(t, "acme", "ws-0")
	oldOther := r.create(t, "other", "ws-x")
	applying := r.create(t, "acme", "ws-1")
	r.setState(t, applying.ID(), changeorder.StateApplying)

	r.svcEnv.now.set(t0().Add(2 * 24 * time.Hour))
	recent := r.create(t, "acme", "ws-2")
	now := t0().Add(31 * 24 * time.Hour)

	res, err := r.expirer(t).ExpireIdle(t.Context(), now)
	if err != nil {
		t.Fatalf("ExpireIdle: %v", err)
	}
	if res.Expired != 2 || res.Kept != 2 || res.Denied != 0 || res.Failed != 0 {
		t.Fatalf("result = %+v, want 2 expired and 2 kept", res)
	}

	checkExpiryStates(t, r, map[changeorder.ID]changeorder.State{
		oldAcme.ID(): changeorder.StateExpired, oldOther.ID(): changeorder.StateExpired,
		recent.ID(): changeorder.StatePlanning, applying.ID(): changeorder.StateApplying,
	})
	checkHostileExpiryEntries(t, r)
}

func checkExpiryStates(t *testing.T, r *expiryRig, states map[changeorder.ID]changeorder.State) {
	t.Helper()

	for id, want := range states {
		if got := r.state(t, id); got != want {
			t.Errorf("state of %s = %s, want %s", id, got, want)
		}
	}
}

func checkHostileExpiryEntries(t *testing.T, r *expiryRig) {
	t.Helper()

	entries := r.successEntries()
	if len(entries) != 2 || len(r.entries.list()) != 0 {
		t.Fatalf("success entries = %d, denial entries = %d, want 2 and 0", len(entries), len(r.entries.list()))
	}
	for i := range entries {
		e := entries[i]
		if e.Subject != expirySubject || e.PrincipalKind != audit.PrincipalKindService ||
			e.Outcome != audit.OutcomeSuccess || e.ObjectID == "" || e.Validate() != nil {
			t.Errorf("expiry entry = %+v", e)
		}
		if !slices.ContainsFunc(e.Changes, func(c audit.Change) bool { return c.Key == "idleDays" && c.New == "31" }) {
			t.Errorf("expiry entry of %s has changes %+v, want idleDays 31", e.ObjectID, e.Changes)
		}
	}
}

func TestExpireIdleAudit(t *testing.T) {
	t.Parallel()

	r := newExpiryRig(t)
	order := r.create(t, "acme", "ws-0")
	now := t0().Add(31 * 24 * time.Hour)
	res, err := r.expirer(t).ExpireIdle(t.Context(), now)
	if err != nil {
		t.Fatalf("ExpireIdle: %v", err)
	}
	if res.Expired != 1 {
		t.Fatalf("expired = %d, want 1", res.Expired)
	}
	entries := r.successEntries()
	if len(entries) != 1 {
		t.Fatalf("success entries = %d, want 1", len(entries))
	}
	checkExpiryAuditEntry(t, entries[0], order, now)
}

func checkExpiryAuditEntry(t *testing.T, e audit.Entry, order changeorder.Order, now time.Time) {
	t.Helper()

	checks := []struct {
		name string
		ok   bool
	}{
		{name: "action", ok: e.Action == string(identity.ActionChangeOrderExpire)},
		{name: "object", ok: e.Object == identity.NamespaceObject("acme").String()},
		{name: "object ID", ok: e.ObjectID == order.ID().String()},
		{name: "subject", ok: e.Subject == expirySubject},
		{name: "principal kind", ok: e.PrincipalKind == audit.PrincipalKindService},
		{name: "outcome", ok: e.Outcome == audit.OutcomeSuccess},
		{name: "reason", ok: e.Reason == "idle timeout ended"},
		{name: "kind", ok: e.Kind == audit.KindChange},
		{name: "channel", ok: e.Channel == audit.ChannelAPI},
		{name: "time", ok: e.At.Equal(now.UTC().Truncate(time.Millisecond))},
		{name: "token", ok: e.TokenID == ""},
		{name: "job", ok: e.JobID == ""},
		{name: "valid", ok: e.Validate() == nil},
		{name: "change count", ok: len(e.Changes) == 3},
		{name: "change order", ok: slices.ContainsFunc(e.Changes, func(c audit.Change) bool {
			return c.Key == "changeOrder" && c.New == order.ID().String()
		})},
		{name: "revision", ok: slices.ContainsFunc(e.Changes, func(c audit.Change) bool {
			return c.Key == "revision" && c.New == "1"
		})},
		{name: "idle days", ok: slices.ContainsFunc(e.Changes, func(c audit.Change) bool {
			return c.Key == "idleDays" && c.New == "31"
		})},
	}
	for _, check := range checks {
		if !check.ok {
			t.Errorf("expiry audit %s is wrong: %+v", check.name, e)
		}
	}
}

type expiryDenialCase struct {
	name       string
	err        error
	wantReason string
}

func TestExpireIdleDeniesNamespace(t *testing.T) {
	t.Parallel()

	for _, tc := range []expiryDenialCase{
		{name: "refusal", err: identity.ErrDenied, wantReason: "may not changeorder:expire"},
		{name: "undecided", err: errStore, wantReason: "could not decide"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			runExpiryDenialCase(t, tc)
		})
	}
}

func runExpiryDenialCase(t *testing.T, tc expiryDenialCase) {
	t.Helper()

	r := newExpiryRig(t)
	first := r.create(t, "acme", "ws-0")
	second := r.create(t, "acme", "ws-1")
	other := r.create(t, "other", "ws-x")
	r.authorizer.denied = "acme"
	r.authorizer.err = tc.err

	res, err := r.expirer(t).ExpireIdle(t.Context(), t0().Add(31*24*time.Hour))
	if err != nil {
		t.Fatalf("ExpireIdle: %v", err)
	}
	if res.Expired != 1 || res.Denied != 1 || res.Failed != 0 {
		t.Fatalf("result = %+v, want 1 expired and 1 denied", res)
	}
	checkDeniedNamespaceStates(t, r, first, second, other)
	checkDeniedNamespaceEntry(t, r, first, tc.wantReason)
}

func checkDeniedNamespaceStates(
	t *testing.T, r *expiryRig, first, second, other changeorder.Order,
) {
	t.Helper()

	if r.state(t, first.ID()) != changeorder.StatePlanning {
		t.Error("the first denied order changed")
	}
	if r.state(t, second.ID()) != changeorder.StatePlanning {
		t.Error("the later denied order changed")
	}
	if r.state(t, other.ID()) != changeorder.StateExpired {
		t.Error("the other namespace did not expire")
	}
}

func checkDeniedNamespaceEntry(t *testing.T, r *expiryRig, first changeorder.Order, wantReason string) {
	t.Helper()

	entries := r.entries.list()
	if len(entries) != 1 {
		t.Fatalf("denial entries = %d, want 1", len(entries))
	}
	e := entries[0]
	checks := []struct {
		name string
		ok   bool
	}{
		{name: "outcome", ok: e.Outcome == audit.OutcomeDenied},
		{name: "subject", ok: e.Subject == expirySubject},
		{name: "action", ok: e.Action == string(identity.ActionChangeOrderExpire)},
		{name: "namespace", ok: e.Namespace == "acme"},
		{name: "object", ok: e.Object == identity.NamespaceObject("acme").String()},
		{name: "object ID", ok: e.ObjectID == first.ID().String()},
		{name: "principal kind", ok: e.PrincipalKind == audit.PrincipalKindService},
		{name: "changes", ok: len(e.Changes) == 0},
		{name: "reason", ok: strings.Contains(e.Reason, wantReason)},
		{name: "driver error", ok: !strings.Contains(e.Reason, errStore.Error())},
		{name: "valid", ok: e.Validate() == nil},
	}
	for _, check := range checks {
		if !check.ok {
			t.Errorf("denial %s is wrong: %+v", check.name, e)
		}
	}
}

func TestExpireIdleChecksEachOrder(t *testing.T) {
	t.Parallel()

	r := newExpiryRig(t)
	first := r.create(t, "acme", "ws-0")
	second := r.create(t, "acme", "ws-1")
	other := r.create(t, "other", "ws-x")
	r.store.afterExpire = func(id changeorder.ID, _ changeorder.Order) {
		if id == first.ID() {
			r.svcEnv.authz.revoke(expirySubject, identity.ActionChangeOrderExpire, identity.NamespaceObject("acme"))
		}
	}

	res, err := r.expirer(t).ExpireIdle(t.Context(), t0().Add(31*24*time.Hour))
	if err != nil {
		t.Fatalf("ExpireIdle: %v", err)
	}
	if res.Expired != 2 || res.Denied != 1 || r.state(t, first.ID()) != changeorder.StateExpired ||
		r.state(t, second.ID()) != changeorder.StatePlanning || r.state(t, other.ID()) != changeorder.StateExpired {
		t.Fatalf("result = %+v, states = %s, %s, %s; want the revoke to stop only later acme orders",
			res, r.state(t, first.ID()), r.state(t, second.ID()), r.state(t, other.ID()))
	}
	if len(r.entries.list()) != 1 || r.entries.list()[0].ObjectID != second.ID().String() {
		t.Fatalf("denial entries = %+v, want one for %s", r.entries.list(), second.ID())
	}
}

func TestExpireIdleRefusesForeignOrder(t *testing.T) {
	t.Parallel()

	r := newExpiryRig(t)
	acme := r.create(t, "acme", "ws-0")
	other := r.create(t, "other", "ws-x")
	r.store.listAll = true

	res, err := r.expirer(t).ExpireIdle(t.Context(), t0().Add(31*24*time.Hour))
	if err != nil {
		t.Fatalf("ExpireIdle: %v", err)
	}
	if res.Expired != 2 || res.Failed == 0 || r.store.foreignEnds() != 0 {
		t.Fatalf("result = %+v, foreign writes = %d, want 2 expired, a failed listing and no foreign write",
			res, r.store.foreignEnds())
	}
	if r.state(t, acme.ID()) != changeorder.StateExpired || r.state(t, other.ID()) != changeorder.StateExpired {
		t.Fatal("each order did not expire under its own namespace")
	}
}

func TestExpireIdleReportsDenialAppendFailure(t *testing.T) {
	t.Parallel()

	r := newExpiryRig(t)
	order := r.create(t, "acme", "ws-0")
	r.authorizer.denied = "acme"
	r.authorizer.err = identity.ErrDenied
	r.entries.err = errStore

	res, err := r.expirer(t).ExpireIdle(t.Context(), t0().Add(31*24*time.Hour))
	if err != nil {
		t.Fatalf("ExpireIdle: %v", err)
	}
	if res.Denied != 1 || res.Failed != 1 || r.state(t, order.ID()) != changeorder.StatePlanning {
		t.Fatalf("result = %+v, state = %s, want a denied and failed namespace and no expiry",
			res, r.state(t, order.ID()))
	}
}

func TestExpireIdleListFailures(t *testing.T) {
	t.Parallel()

	t.Run("namespaces", func(t *testing.T) {
		t.Parallel()
		r := newExpiryRig(t)
		r.namespaces.err = errStore
		if _, err := r.expirer(t).ExpireIdle(t.Context(), t0()); !errors.Is(err, errStore) {
			t.Fatalf("ExpireIdle error = %v, want %v", err, errStore)
		}
	})

	t.Run("one namespace", func(t *testing.T) {
		t.Parallel()
		r := newExpiryRig(t)
		r.create(t, "acme", "ws-0")
		other := r.create(t, "other", "ws-x")
		r.store.failList["acme"] = errStore
		res, err := r.expirer(t).ExpireIdle(t.Context(), t0().Add(31*24*time.Hour))
		if err != nil || res.Failed != 1 || res.Expired != 1 || r.state(t, other.ID()) != changeorder.StateExpired {
			t.Fatalf("result = %+v, err = %v, want one failed namespace and one expiry", res, err)
		}
	})

	t.Run("context", func(t *testing.T) {
		t.Parallel()
		r := newExpiryRig(t)
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if _, err := r.expirer(t).ExpireIdle(ctx, t0()); !errors.Is(err, context.Canceled) {
			t.Fatalf("ExpireIdle error = %v, want context canceled", err)
		}
	})
}

func TestExpireIdlePages(t *testing.T) {
	t.Parallel()

	r := newExpiryRig(t)
	r.namespaces.list = []namespace.Namespace{namespaceOf("acme")}
	for i := range changeorder.MaxPageSize + 1 {
		r.create(t, "acme", fmt.Sprintf("ws-%d", i%100))
	}

	res, err := r.expirer(t).ExpireIdle(t.Context(), t0().Add(31*24*time.Hour))
	if err != nil || res.Expired != changeorder.MaxPageSize+1 || res.Failed != 0 {
		t.Fatalf("result = %+v, err = %v, want %d expiries across pages", res, err, changeorder.MaxPageSize+1)
	}
	if got := len(r.successEntries()); got != changeorder.MaxPageSize+1 {
		t.Fatalf("success entries = %d, want %d", got, changeorder.MaxPageSize+1)
	}
}

func TestNewExpirerRefusesMissingDependencies(t *testing.T) {
	t.Parallel()

	valid := func() changeordersvc.ExpirerConfig {
		return changeordersvc.ExpirerConfig{
			Store: struct{ changeorder.Store }{Store: nil}, Namespaces: new(expiryNamespaces),
			Entries: new(expiryEntries), Housekeeping: expiryPrincipal(),
			Authorizer: &expiryAuthorizer{base: new(fakeAuthz), denied: "", err: nil},
			Now:        nil, Logger: nil,
		}
	}

	for name, change := range map[string]func(*changeordersvc.ExpirerConfig){
		"store":      func(c *changeordersvc.ExpirerConfig) { c.Store = nil },
		"namespaces": func(c *changeordersvc.ExpirerConfig) { c.Namespaces = nil },
		"entries":    func(c *changeordersvc.ExpirerConfig) { c.Entries = nil },
		"authorizer": func(c *changeordersvc.ExpirerConfig) { c.Authorizer = nil },
		"empty principal": func(c *changeordersvc.ExpirerConfig) {
			var empty identity.Principal
			c.Housekeeping = empty
		},
		"person": func(c *changeordersvc.ExpirerConfig) {
			c.Housekeeping = expiryPrincipal()
			c.Housekeeping.Kind = identity.KindPerson
		},
		"server subject": func(c *changeordersvc.ExpirerConfig) {
			c.Housekeeping = expiryPrincipal()
			c.Housekeeping.Subject = "@server"
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cfg := valid()
			change(&cfg)
			if _, err := changeordersvc.NewExpirer(cfg); !errors.Is(err, changeordersvc.ErrMissingDependency) {
				t.Fatalf("NewExpirer error = %v, want ErrMissingDependency", err)
			}
		})
	}

	cfg := valid()
	cfg.Now = t0
	cfg.Logger = slog.New(slog.DiscardHandler)
	if _, err := changeordersvc.NewExpirer(cfg); err != nil {
		t.Fatalf("NewExpirer with valid dependencies: %v", err)
	}
}

func TestReconcileConstants(t *testing.T) {
	t.Parallel()

	if changeordersvc.ReconcileName != "changeorder.reconcile" || changeordersvc.ReconcileVersion != 1 ||
		changeordersvc.ReconcileInterval != time.Hour {
		t.Fatalf("reconcile = %q, %d, %s", changeordersvc.ReconcileName,
			changeordersvc.ReconcileVersion, changeordersvc.ReconcileInterval)
	}
}
