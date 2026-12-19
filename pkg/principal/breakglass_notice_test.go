package principal_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/notify"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

type noticeSpy struct {
	principal.Store

	actorErr error
	writeErr error
	reads    int
	writes   int
}

func (s *noticeSpy) GetPrincipal(ctx context.Context, id string) (principal.Principal, error) {
	s.reads++
	return s.Store.GetPrincipal(ctx, id)
}

func (s *noticeSpy) GetPrincipalBySubject(ctx context.Context, subject string) (principal.Principal, error) {
	if s.actorErr != nil {
		return principal.Principal{}, s.actorErr
	}
	return s.Store.GetPrincipalBySubject(ctx, subject)
}

func (s *noticeSpy) DisableBreakGlassWithNotice(
	_ context.Context,
	_ string,
	_ audit.Entry,
	_ notify.Notification,
) error {
	s.writes++
	if s.writeErr != nil {
		return s.writeErr
	}
	return s.actorErr
}

func (s *noticeSpy) DeleteBreakGlassWithNotice(
	_ context.Context,
	_ string,
	_ audit.Entry,
	_ notify.Notification,
) error {
	s.writes++
	if s.writeErr != nil {
		return s.writeErr
	}
	return s.actorErr
}

func (s *noticeSpy) DeleteNamespaceBreakGlassWithNotice(
	_ context.Context, _ string, _ namespace.Fence, _ audit.Entry, _ notify.Notification,
) error {
	s.writes++
	if s.writeErr != nil {
		return s.writeErr
	}
	return s.actorErr
}

func (s *noticeSpy) DisablePrincipal(_ context.Context, _ string, _ audit.Entry) error {
	s.writes++
	return s.actorErr
}

func noticeService(t *testing.T, store principal.Store) *principal.Service {
	t.Helper()
	svc, err := principal.NewService(
		principal.Config{
			Store:      store,
			Guard:      principal.AdminOnlyGuard{},
			GroupReach: nil,
			TempAdmins: nil,
			Namespaces: nil,
			Tokens:     nil,
			Now:        breakGlassTestTime,
			NewID:      nil,
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	return svc
}

func TestDisableActorAndCapability(t *testing.T) {
	t.Parallel()
	st := openStore(t)
	storeBreakGlass(t, st, "prn-target", "target")
	storeBreakGlass(t, st, "prn-spare", "spare")
	var bootstrap identity.Principal
	bootstrap.Admin = true
	bootstrap.Subject = "admin"
	e := testEntry()
	ctx := t.Context()
	const id = "prn-target"
	spy := &noticeSpy{Store: st, actorErr: nil, writeErr: nil, reads: 0, writes: 0}
	svc := noticeService(t, spy)
	if !svc.WritesBreakGlassNotice() || svc.DisableBreakGlass(ctx, e, bootstrap, id) != nil || spy.writes != 1 {
		t.Fatal("valid bootstrap caller refused")
	}
	spy.writes = 0
	errGeneric := svc.DisablePrincipal(ctx, e, bootstrap, id)
	if !errors.Is(errGeneric, principal.ErrBreakGlassNeedsNotice) || spy.writes != 0 {
		t.Fatal("generic service reached the store write")
	}
	hidden := noticeService(t, struct{ principal.Store }{Store: spy})
	if hidden.WritesBreakGlassNotice() ||
		!errors.Is(hidden.DisableBreakGlass(ctx, e, bootstrap, id), principal.ErrBreakGlassNoticeUnavailable) {
		t.Fatal("service requires the notice port")
	}
	checkRejectedActors(t, spy, bootstrap)
}

func checkRejectedActors(t *testing.T, spy *noticeSpy, bootstrap identity.Principal) {
	t.Helper()
	ctx := t.Context()
	svc := noticeService(t, spy)
	e := testEntry()
	const id = "prn-target"
	for _, tc := range []struct {
		name   string
		change func(p *identity.Principal)
		want   error
	}{
		{"not admin", func(p *identity.Principal) { p.Admin = false }, principal.ErrBreakGlassActorRefused},
		{"token", func(p *identity.Principal) { p.TokenID = "tok-a" }, principal.ErrBreakGlassActorRefused},
		{"credential", func(p *identity.Principal) { p.Credential = identity.CredentialAccessToken }, principal.ErrBreakGlassActorRefused},
		{"job", func(p *identity.Principal) { p.JobID = "job-a" }, principal.ErrBreakGlassActorRefused},
		{"temporary", func(p *identity.Principal) { p.TemporaryAdministrator = true }, principal.ErrBreakGlassActorRefused},
		{"temporary expiry", func(p *identity.Principal) { p.TemporaryExpiresAt = breakGlassTestTime().Add(time.Hour) }, principal.ErrBreakGlassActorRefused},
		{"token expiry", func(p *identity.Principal) { p.TokenExpiresAt = breakGlassTestTime().Add(time.Hour) }, principal.ErrBreakGlassActorRefused},
		{"unknown kind", func(p *identity.Principal) { p.Kind = "robot" }, principal.ErrInvalid},
		{"missing actor", func(p *identity.Principal) { p.Kind = identity.KindPerson }, principal.ErrBreakGlassActorRefused},
		{"stored bootstrap", func(p *identity.Principal) { p.Subject = "spare" }, principal.ErrBreakGlassActorRefused},
		{"control", func(p *identity.Principal) { p.Subject = "private\n" }, principal.ErrInvalid},
	} {
		caller := bootstrap
		tc.change(&caller)
		entry := e
		entry.Subject = caller.Subject
		entry.TokenID = caller.TokenID
		if err := svc.DisableBreakGlass(ctx, entry, caller, id); !errors.Is(err, tc.want) || spy.writes != 0 {
			t.Errorf("%s: wrong error or store write", tc.name)
		}
	}
	spy.actorErr = context.Canceled
	if err := svc.DisableBreakGlass(ctx, e, bootstrap, id); !errors.Is(err, context.Canceled) || spy.writes != 0 {
		t.Fatal("failed actor read allowed a disable")
	}
}

// TestDisableBreakGlassServiceGuards sends hostile input to the service
// guards. The spy store accepts every write, so only the service can refuse.
func TestDisableBreakGlassServiceGuards(t *testing.T) {
	t.Parallel()
	st := openStore(t)
	storeBreakGlass(t, st, "prn-target", "target")
	storeBreakGlass(t, st, "prn-spare", "spare")
	plain := principal.Principal{
		CreatedAt: time.Unix(0, 0), UpdatedAt: time.Unix(0, 0), DisabledAt: time.Time{},
		ID: "prn-plain", Subject: "plain", DisplayName: "plain", Kind: principal.KindPerson,
		Source: principal.SourceLocal, Namespace: "", GroupCount: 0, BreakGlass: false,
	}
	if err := st.CreatePrincipal(t.Context(), plain, storetest.ServerChange(time.Unix(0, 0), "@server")); err != nil {
		t.Fatal(err)
	}
	actor := plain
	actor.ID, actor.Subject, actor.DisplayName = "prn-operator", "operator", "operator"
	if err := st.CreatePrincipal(t.Context(), actor, storetest.ServerChange(time.Unix(0, 0), "@server")); err != nil {
		t.Fatal(err)
	}
	spy := &noticeSpy{Store: st, actorErr: nil, writeErr: nil, reads: 0, writes: 0}
	svc := noticeService(t, spy)
	ctx := t.Context()
	var bootstrap identity.Principal
	bootstrap.Admin = true
	bootstrap.Subject = "admin"
	e := testEntry()
	if err := svc.DisableBreakGlass(ctx, e, bootstrap, "prn-plain"); !errors.Is(err, principal.ErrNotBreakGlass) ||
		spy.writes != 0 {
		t.Fatal("service sent a plain account to the notice store")
	}
	forged := e
	forged.Subject = "someone-else"
	err := svc.DisableBreakGlass(ctx, forged, bootstrap, "prn-target")
	if !errors.Is(err, principal.ErrBreakGlassActorRefused) || spy.writes != 0 {
		t.Fatal("service accepted an audit subject of another caller")
	}
	if err = st.DisablePrincipal(ctx, "prn-operator", storetest.ServerChange(time.Unix(10, 0), "@server")); err != nil {
		t.Fatal(err)
	}
	var operator identity.Principal
	operator.Admin = true
	operator.Subject = "operator"
	operator.Kind = identity.KindPerson
	op := e
	op.Subject = operator.Subject
	err = svc.DisableBreakGlass(ctx, op, operator, "prn-target")
	if !errors.Is(err, principal.ErrBreakGlassActorRefused) || spy.writes != 0 {
		t.Fatalf("service accepted a disabled actor: %v, writes %d", err, spy.writes)
	}
}

func TestDisableGrantBeforeLookup(t *testing.T) {
	t.Parallel()
	st := openStore(t)
	storeBreakGlass(t, st, "prn-target", "target")
	storeBreakGlass(t, st, "prn-spare", "spare")
	spy := &noticeSpy{Store: st, actorErr: nil, writeErr: nil, reads: 0, writes: 0}
	svc := noticeService(t, spy)
	var caller identity.Principal
	caller.Subject = "spare"
	caller.Kind = identity.KindPerson
	e := testEntry()
	e.Subject = caller.Subject
	ctx := t.Context()
	for _, id := range []string{"prn-target", "prn-absent"} {
		_, err := svc.DisableTarget(ctx, caller, id)
		if !errors.Is(err, identity.ErrDenied) ||
			!errors.Is(svc.DisableBreakGlass(ctx, e, caller, id), identity.ErrDenied) ||
			spy.reads != 0 ||
			spy.writes != 0 {
			t.Fatal("denied caller reached a protected operation")
		}
	}
	caller.Admin = true
	if err := svc.DisableBreakGlass(ctx, e, caller, "prn-target"); err != nil || spy.writes != 1 {
		t.Fatal("valid account refused")
	}
}

// TestDisableBreakGlassServiceBoundary sends hostile IDs and subjects to the
// boundary check of the service. The spy store accepts every write, so only
// the service can refuse.
func TestDisableBreakGlassServiceBoundary(t *testing.T) {
	t.Parallel()
	st := openStore(t)
	storeBreakGlass(t, st, "prn-target", "target")
	storeBreakGlass(t, st, "prn-spare", "spare")
	spy := &noticeSpy{Store: st, actorErr: nil, writeErr: nil, reads: 0, writes: 0}
	svc := noticeService(t, spy)
	var bootstrap identity.Principal
	bootstrap.Admin = true
	bootstrap.Subject = "admin"
	for _, tc := range []struct {
		name    string
		id      string
		subject string
	}{
		{"no prefix", "target", "admin"},
		{"slash", "prn-a/b", "admin"},
		{"65 bytes", "prn-" + strings.Repeat("a", 61), "admin"},
		{"empty subject", "prn-target", ""},
		{"CR subject", "prn-target", "admin\r"},
		{"LF subject", "prn-target", "admin\n"},
		{"257-byte subject", "prn-target", strings.Repeat("a", 257)},
		{"invalid UTF-8 subject", "prn-target", "admin\xff"},
	} {
		caller := bootstrap
		caller.Subject = tc.subject
		e := testEntry()
		e.Subject = tc.subject
		err := svc.DisableBreakGlass(t.Context(), e, caller, tc.id)
		if !errors.Is(err, principal.ErrInvalid) || spy.writes != 0 || spy.reads != 0 {
			t.Errorf("%s: error = %v, writes %d, reads %d; want ErrInvalid and no store call",
				tc.name, err, spy.writes, spy.reads)
		}
	}
}

// TestDisableBreakGlassPassThrough checks that the service returns the error
// of the store with each cause in its chain. The service cannot see a missing
// namespace row, so it must not hide that cause.
func TestDisableBreakGlassPassThrough(t *testing.T) {
	t.Parallel()
	st := openStore(t)
	storeBreakGlass(t, st, "prn-target", "target")
	storeBreakGlass(t, st, "prn-spare", "spare")
	spy := &noticeSpy{Store: st, actorErr: nil, writeErr: nil, reads: 0, writes: 0}
	spy.writeErr = fmt.Errorf("%w: %w", principal.ErrBreakGlassNoticeFailed, namespace.ErrNotFound)
	svc := noticeService(t, spy)
	var bootstrap identity.Principal
	bootstrap.Admin = true
	bootstrap.Subject = "admin"
	err := svc.DisableBreakGlass(t.Context(), testEntry(), bootstrap, "prn-target")
	if !errors.Is(err, principal.ErrBreakGlassNoticeFailed) || !errors.Is(err, namespace.ErrNotFound) ||
		spy.writes != 1 {
		t.Fatalf("disable error = %v, writes %d; want both causes and one write", err, spy.writes)
	}
}
