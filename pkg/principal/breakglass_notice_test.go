package principal_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/notify"
	"opendustpan.org/opendustpan/pkg/principal"
)

type noticeSpy struct {
	principal.Store

	actorErr error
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
	spy := &noticeSpy{Store: st, actorErr: nil, reads: 0, writes: 0}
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

func TestDisableGrantBeforeLookup(t *testing.T) {
	t.Parallel()
	st := openStore(t)
	storeBreakGlass(t, st, "prn-target", "target")
	storeBreakGlass(t, st, "prn-spare", "spare")
	spy := &noticeSpy{Store: st, actorErr: nil, reads: 0, writes: 0}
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
