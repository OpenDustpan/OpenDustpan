package service_test

import (
	"context"
	"errors"
	"log/slog"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/denylimit"
	"opendustpan.org/opendustpan/internal/registry/service"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/registry"
)

var errGrantsDown = errors.New("the grant store is down")

// fakeGrants says that the subject intruder holds a grant in acme.
type fakeGrants struct{ err error }

func (f fakeGrants) HoldsGrantIn(_ context.Context, p identity.Principal, ns namespace.Name) (bool, error) {
	return p.Subject == intruder && ns == acme, f.err
}

// scopedService returns a service that refuses each action of intruder and of
// other, with grants, a limiter that reads *clock, and its audit store.
func scopedService(t *testing.T, grants service.GrantHolders, clock *time.Time) (*service.Service, *memAudit) {
	t.Helper()

	at := fixtureNow()
	aud := newMemAudit()
	ns := nsStub{
		acme: namespaceOf(acme, namespace.NewID(), at), beta: namespaceOf(beta, namespace.NewID(), at),
	}
	cfg := configAudit(newMemStore(), refBlobs{Store: nil, data: nil, gets: nil}, ns, at, auditSinks{
		aud: aud, logger: slog.New(slog.DiscardHandler), onFail: func() {},
	})
	cfg.Grants = grants
	cfg.Authorizer = testAuthz{deny: map[string]bool{intruder: true, "other": true}}
	cfg.DenialLimiter = denylimit.New(denylimit.Config{
		Window: time.Minute, MaxKeys: 0, MaxFlush: 0, MaxKeysPerPrincipal: 0,
		Now: func() time.Time { return *clock },
	})

	svc, err := service.New(cfg)
	if err != nil {
		t.Fatalf("new service: %v", err)
	}

	return svc, aud
}

// scopedCall is a call of the service in ns that the service refuses.
type scopedCall func(ctx context.Context, s *service.Service, c *service.Caller, ns namespace.Name) error

// scopedCalls are the refused calls: by the authorizer, and for a request that
// is not valid.
func scopedCalls() map[string]scopedCall {
	return map[string]scopedCall{
		"read a plugin": func(ctx context.Context, s *service.Service, c *service.Caller, ns namespace.Name) error {
			_, err := s.ResolvePluginArchive(ctx, c, dlRequest(ns))

			return err
		},
		"read a plugin name that is not valid": func(
			ctx context.Context, s *service.Service, c *service.Caller, ns namespace.Name,
		) error {
			req := dlRequest(ns)
			req.Name = "../x"

			_, err := s.ResolvePluginArchive(ctx, c, req)

			return err
		},
		"list the releases": func(ctx context.Context, s *service.Service, c *service.Caller, ns namespace.Name) error {
			_, err := s.ListReleases(ctx, c, ns, service.ListOptions{Include: true})

			return err
		},
		"revoke a version": func(ctx context.Context, s *service.Service, c *service.Caller, ns namespace.Name) error {
			return s.ChangeState(ctx, c, registry.Move{
				Address: registry.Address{Namespace: ns, Kind: registry.KindProvider, Name: "payments", System: ""},
				Version: "1.0.0", Target: registry.Revoked,
			}, "bad release")
		},
	}
}

// TestRefusalScopeFollowsTheGrant checks the log of an authorization refusal of
// the service: the log of the namespace for a caller that holds a grant there,
// and the installation scope in each other case.
func TestRefusalScopeFollowsTheGrant(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name    string
		grants  service.GrantHolders
		subject string
		ns      namespace.Name
		want    namespace.Name
	}{
		{"a holder of a grant", fakeGrants{err: nil}, intruder, acme, acme},
		{"a caller with no grant", fakeGrants{err: nil}, "other", acme, audit.ServerScope},
		{"a grant in another namespace", fakeGrants{err: nil}, intruder, beta, audit.ServerScope},
		{"a failed read of the grants", fakeGrants{err: errGrantsDown}, intruder, acme, audit.ServerScope},
		{"no holders", nil, intruder, acme, audit.ServerScope},
	}

	for name, call := range scopedCalls() {
		for _, tc := range cases {
			t.Run(name+"/"+tc.name, func(t *testing.T) {
				t.Parallel()

				clock := fixtureNow()
				svc, aud := scopedService(t, tc.grants, &clock)

				if err := call(t.Context(), svc, callerOf(tc.subject), tc.ns); err == nil {
					t.Fatal("the call succeeded, want a refusal")
				}

				got := append(namespaceEntries(aud), aud.serverEntries()...)
				if len(got) != 1 || got[0].Namespace != tc.want || got[0].Outcome != audit.OutcomeDenied ||
					got[0].Subject != tc.subject {
					t.Fatalf("entries = %+v, want one denied entry of %s in %q", got, tc.subject, tc.want)
				}
			})
		}
	}
}

// TestFlushScopeFollowsTheGrant lets the window of a flood end, and checks that
// the entry with the count goes to the same log as the refusal.
func TestFlushScopeFollowsTheGrant(t *testing.T) {
	t.Parallel()

	for subject, want := range map[string]namespace.Name{intruder: acme, "other": audit.ServerScope} {
		t.Run(subject, func(t *testing.T) {
			t.Parallel()

			clock := fixtureNow()
			svc, aud := scopedService(t, fakeGrants{err: nil}, &clock)

			for range 3 {
				if _, err := svc.ResolvePluginArchive(t.Context(), callerOf(subject), dlRequest(acme)); !errors.Is(
					err, registry.ErrNotFound,
				) {
					t.Fatalf("read by %s = %v, want ErrNotFound", subject, err)
				}
			}

			clock = clock.Add(2 * time.Minute)

			// The refusal of another request ends the window.
			refuseRequest(t, svc)

			var counts []audit.Entry

			for _, e := range append(namespaceEntries(aud), aud.serverEntries()...) {
				if e.Reason == flushReason {
					counts = append(counts, e)
				}
			}

			if len(counts) != 1 || counts[0].Namespace != want || counts[0].Subject != subject {
				t.Fatalf("count entries = %+v, want one of %s in %q", counts, subject, want)
			}
		})
	}
}
