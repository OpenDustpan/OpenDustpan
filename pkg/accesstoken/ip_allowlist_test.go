package accesstoken_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/accesstoken"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/ipallow"
	"opendustpan.org/opendustpan/pkg/principal"
)

// skipGuardStore is a token store that drops the narrowOnly flag of each list
// change: a store adapter that skips its own guard.
type skipGuardStore struct {
	accesstoken.Store
}

func (s skipGuardStore) SetTokenIPAllowlist(
	ctx context.Context, id string, list ipallow.List, _ bool, e audit.Entry,
) error {
	if err := s.Store.SetTokenIPAllowlist(ctx, id, list, false, e); err != nil {
		return fmt.Errorf("skip guard store: %w", err)
	}

	return nil
}

// listService returns a token service over the store st of f with the
// authorizer authz.
func listService(t *testing.T, f *fixture, st accesstoken.Store, authz identity.Authorizer) *accesstoken.Service {
	t.Helper()

	svc, err := accesstoken.NewService(accesstoken.Config{
		Makers:     nil,
		TempAdmins: nil,
		Store:      st, Principals: f.store, Audit: f.store, Guard: noStepGuard(t), Authorizer: authz,
		Reach: access.ReachConfig{
			Settings: access.FixedSettings(true),
			Grants:   f.store, Roles: f.store, Callers: f.store, Principals: f.store, Collections: nil, Units: nil,
			Now: nil,
		},
		Logger: nil,
		Now:    f.clock.Now, NewID: nil,
	})
	if err != nil {
		t.Fatalf("service: %v", err)
	}

	return svc
}

// usingToken returns caller as a request made with the token id.
func usingToken(caller identity.Principal, id string) identity.Principal {
	caller.TokenID = id

	return caller
}

// storedList reads the list of the token id from the store.
func storedList(t *testing.T, f *fixture, id string) string {
	t.Helper()

	tok, err := f.store.GetToken(t.Context(), id)
	if err != nil {
		t.Fatalf("get token: %v", err)
	}

	return tok.IPAllowlist().Encode()
}

// seedList stores list as the list of the token id with the administrator.
func seedList(t *testing.T, f *fixture, id, list string) {
	t.Helper()

	if list == "" {
		return
	}

	parsed, err := ipallow.DecodeList(list)
	if err != nil {
		t.Fatalf("decode %q: %v", list, err)
	}

	if err := f.store.SetTokenIPAllowlist(t.Context(), id, parsed, false, listEntry(f, id)); err != nil {
		t.Fatalf("seed the list: %v", err)
	}
}

// listEntry returns a valid audit entry of a list change of the token id.
func listEntry(f *fixture, id string) audit.Entry {
	e := caller()
	e.At = f.clock.Now()
	e.Namespace = audit.ServerScope
	e.Kind = audit.KindChange
	e.Outcome = audit.OutcomeSuccess
	e.Action = "token:set-ip-allowlist"
	e.Object = accesstoken.Ref(id)

	return e
}

// manyItems returns n distinct IPv4 addresses.
func manyItems(n int) []string {
	items := make([]string, 0, n)
	for i := range n {
		items = append(items, fmt.Sprintf("10.0.%d.%d", i/256, i%256))
	}

	return items
}

// TestSetIPAllowlistRefusesBadLists is the hostile table of the service for
// the value of a token list. Each row sends one list, as if the HTTP handler
// had failed. A refused list stores nothing.
func TestSetIPAllowlistRefusesBadLists(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		items []string
	}{
		{name: "an empty list", items: nil},
		{name: "an entry that is not an address", items: []string{"not-a-cidr"}},
		{name: "a prefix length out of range", items: []string{"10.0.0.0/33"}},
		{name: "65 entries", items: manyItems(ipallow.MaxEntries + 1)},
		{name: "a value over 4096 bytes", items: []string{strings.Repeat("a", ipallow.MaxListBytes)}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t, nil)
			laptop, _ := f.create(t, f.person, "laptop")

			_, err := f.svc.SetOwnIPAllowlist(t.Context(), as(f.person), caller(), laptop.ID, tc.items)
			if !errors.Is(err, ipallow.ErrInvalidList) {
				t.Fatalf("SetIPAllowlist = %v, want ErrInvalidList", err)
			}

			if got := storedList(t, &f, laptop.ID); got != "" {
				t.Fatalf("stored list = %q, want none", got)
			}
		})
	}
}

// scopeCase is one row of TestSetIPAllowlistScope: the scope of the call, the
// owner of the token (person or service), the caller (person or other), the
// checks that the authorizer allows, and the error of the call, nil for a
// success.
type scopeCase struct {
	want    error
	name    string
	target  string
	caller  string
	allowed []string
	scope   accesstoken.Scope
}

// TestSetIPAllowlistScope is the hostile table of the scope check: the maker
// for a personal token, a holder of principal:manage-tokens on the principal
// for a service token. Each refusal stores no list.
func TestSetIPAllowlistScope(t *testing.T) {
	t.Parallel()

	own, service, personal := accesstoken.ScopeOwn, accesstoken.ScopeService, accesstoken.ScopePersonal

	tests := []scopeCase{
		{
			name: "the maker sets its own list", scope: own, target: "person", caller: "person",
			allowed: nil, want: nil,
		},
		{
			name: "another person on the own route", scope: own, target: "person", caller: "other",
			allowed: nil, want: accesstoken.ErrNotFound,
		},
		{
			name: "a holder of server:manage-tokens on a personal token", scope: personal,
			target: "person", caller: "other", allowed: []string{"server:manage-tokens @server"},
			want: identity.ErrDenied,
		},
		{
			name: "a holder of principal:manage-tokens on the principal", scope: service,
			target: "service", caller: "other", allowed: []string{"principal:manage-tokens principal:SERVICE"},
			want: nil,
		},
		{
			name: "a holder on another principal", scope: service, target: "service", caller: "other",
			allowed: []string{"principal:manage-tokens principal:prn-another"}, want: identity.ErrDenied,
		},
		{
			name: "a person with no grant", scope: service, target: "service", caller: "other",
			allowed: nil, want: identity.ErrDenied,
		},
		{
			name: "a personal token on the service scope", scope: service, target: "person",
			caller: "other", allowed: []string{"principal:manage-tokens principal:PERSON"},
			want: accesstoken.ErrWrongKind,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			checkScopeCase(t, tc)
		})
	}
}

// checkScopeCase runs one row of TestSetIPAllowlistScope on a fresh fixture.
func checkScopeCase(t *testing.T, tc scopeCase) {
	t.Helper()

	f := newFixture(t, nil)

	other, err := f.principals.CreatePrincipal(t.Context(), caller(),
		principal.Input{Subject: "bob@example.com", DisplayName: "", Kind: principal.KindPerson})
	if err != nil {
		t.Fatalf("create bob: %v", err)
	}

	owner := map[string]principal.Principal{"person": f.person, "service": f.service}[tc.target]
	tok, _ := f.create(t, owner, "ci")

	allowed := map[string]bool{}
	for _, a := range tc.allowed {
		a = strings.ReplaceAll(a, "SERVICE", f.service.ID)
		allowed[strings.ReplaceAll(a, "PERSON", f.person.ID)] = true
	}

	svc := listService(t, &f, f.store, &recordAuthorizer{allowed: allowed, checked: nil, mu: sync.Mutex{}})
	who := map[string]principal.Principal{"person": f.person, "other": other}[tc.caller]

	_, err = setInScope(t, svc, as(who), tc.scope, tok.ID)

	want := ""
	if tc.want == nil {
		want = "10.0.0.0/8"

		if err != nil {
			t.Fatalf("SetIPAllowlist = %v, want no error", err)
		}
	} else if !errors.Is(err, tc.want) {
		t.Fatalf("SetIPAllowlist = %v, want %v", err, tc.want)
	}

	if got := storedList(t, &f, tok.ID); got != want {
		t.Fatalf("stored list = %q, want %q", got, want)
	}
}

// setInScope sets the list 10.0.0.0/8 of the token id for caller in scope,
// through the exported method of the scope, and through the private change
// for ScopePersonal, which no exported method takes.
func setInScope(
	t *testing.T, svc *accesstoken.Service, who identity.Principal, scope accesstoken.Scope, id string,
) (accesstoken.Token, error) {
	t.Helper()

	items := []string{"10.0.0.0/8"}

	switch scope {
	case accesstoken.ScopeOwn:
		return svc.SetOwnIPAllowlist(t.Context(), who, caller(), id, items)
	case accesstoken.ScopeService:
		return svc.SetServiceIPAllowlist(t.Context(), who, caller(), id, items)
	case accesstoken.ScopePersonal:
		return accesstoken.SetIPAllowlistInScopeForTest(svc, who, caller(), scope, id)
	default:
		t.Fatalf("unknown scope %d", scope)

		var none accesstoken.Token

		return none, nil
	}
}

// guardCase is one row of TestSetIPAllowlistGuard: the stored list, the next
// list (nil for a clear), whether the request is made with the target token
// itself, and whether the change widens the list.
type guardCase struct {
	name      string
	stored    string
	next      []string
	sameToken bool
	widen     bool
}

// TestSetIPAllowlistGuard is the hostile table of the guard: a request made
// with the token whose list it changes may only narrow the list. A request
// made with another token, or with no token, may widen it. Each refusal
// keeps the stored list. Each row runs on a store with its own guard and on
// a store that skips it, so the service guard holds alone.
func TestSetIPAllowlistGuard(t *testing.T) {
	t.Parallel()

	wide, narrow, other := []string{"10.0.0.0/8"}, []string{"10.1.0.0/16"}, []string{"192.0.2.0/24"}

	tests := []guardCase{
		{name: "a wider list", stored: "10.1.0.0/16", next: wide, sameToken: true, widen: true},
		{name: "a clear", stored: "10.0.0.0/8", next: nil, sameToken: true, widen: true},
		{name: "a disjoint list", stored: "10.0.0.0/8", next: other, sameToken: true, widen: true},
		{name: "an equal list", stored: "10.0.0.0/8", next: wide, sameToken: true, widen: false},
		{name: "a narrower list", stored: "10.0.0.0/8", next: narrow, sameToken: true, widen: false},
		{name: "a first list", stored: "", next: wide, sameToken: true, widen: false},
		{name: "a clear of no list", stored: "", next: nil, sameToken: true, widen: false},
		{name: "another token widens", stored: "10.1.0.0/16", next: wide, sameToken: false, widen: false},
		{name: "a session clears", stored: "10.0.0.0/8", next: nil, sameToken: false, widen: false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			checkGuardCase(t, tc, func(f *fixture) accesstoken.Store { return f.store })
			checkGuardCase(t, tc, func(f *fixture) accesstoken.Store { return skipGuardStore{Store: f.store} })
		})
	}
}

// checkGuardCase runs one row of TestSetIPAllowlistGuard on a fresh fixture,
// over the store that storeOf returns: the store, or a store that skips its
// own guard.
func checkGuardCase(t *testing.T, tc guardCase, storeOf func(f *fixture) accesstoken.Store) {
	t.Helper()

	f := newFixture(t, nil)
	laptop, _ := f.create(t, f.person, "laptop")
	desktop, _ := f.create(t, f.person, "desktop")
	seedList(t, &f, laptop.ID, tc.stored)

	st := storeOf(&f)
	_, skipStoreGuard := st.(skipGuardStore)

	svc := listService(t, &f, st, nil)

	who := usingToken(as(f.person), desktop.ID)
	if tc.sameToken {
		who = usingToken(as(f.person), laptop.ID)
	}

	var err error
	if tc.next == nil {
		_, err = svc.ClearOwnIPAllowlist(t.Context(), who, caller(), laptop.ID)
	} else {
		_, err = svc.SetOwnIPAllowlist(t.Context(), who, caller(), laptop.ID, tc.next)
	}

	if !tc.widen {
		if err != nil {
			t.Fatalf("store guard skipped %t: change = %v, want no error", skipStoreGuard, err)
		}

		return
	}

	if !errors.Is(err, accesstoken.ErrListWidening) || !errors.Is(err, identity.ErrDenied) {
		t.Fatalf("store guard skipped %t: change = %v, want ErrListWidening", skipStoreGuard, err)
	}

	if got := storedList(t, &f, laptop.ID); got != tc.stored {
		t.Fatalf("store guard skipped %t: stored list = %q, want %q", skipStoreGuard, got, tc.stored)
	}
}

// TestSetIPAllowlistNeedsNoSignIn proves that a request made with a token
// may set a list: the check is the check of a revoke, with no sign-in rule.
func TestSetIPAllowlistNeedsNoSignIn(t *testing.T) {
	t.Parallel()

	f := newFixture(t, nil)
	laptop, _ := f.create(t, f.person, "laptop")
	desktop, _ := f.create(t, f.person, "desktop")

	got, err := f.svc.SetOwnIPAllowlist(t.Context(), usingToken(as(f.person), desktop.ID), caller(),
		laptop.ID, []string{"10.0.0.0/8", "2001:db8::/32"})
	if err != nil {
		t.Fatalf("SetIPAllowlist = %v", err)
	}

	if got.IPAllowlist().Encode() != "10.0.0.0/8,2001:db8::/32" {
		t.Fatalf("answer list = %q", got.IPAllowlist().Encode())
	}

	cleared, err := f.svc.ClearOwnIPAllowlist(t.Context(), as(f.person), caller(), laptop.ID)
	if err != nil || !cleared.IPAllowlist().IsEmpty() {
		t.Fatalf("ClearIPAllowlist = %q, %v; want no list", cleared.IPAllowlist().Encode(), err)
	}
}
