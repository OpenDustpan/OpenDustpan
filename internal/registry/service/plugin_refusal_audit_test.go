package service_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/denylimit"
	"opendustpan.org/opendustpan/internal/registry/service"
	"opendustpan.org/opendustpan/pkg/audit"
	blobfs "opendustpan.org/opendustpan/pkg/blob/fs"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/registry"
)

// refusalCase is one refusal of the plugin read path that no release is behind.
type refusalCase struct {
	name string
	// run sends the hostile input to the service and returns its error.
	run func(t *testing.T, e *dlEnv) error
	// wantErr is the error that the caller gets.
	wantErr error
	// scope is the audit scope of the entry.
	scope namespace.Name
	// reason is the fixed reason of the entry.
	reason  string
	subject string
	// hostile is a text of the request that the entry must not hold.
	hostile string
}

// resolveBy returns a refusal run that resolves the request for ns as c.
func resolveBy(c *service.Caller, ns namespace.Name) func(*testing.T, *dlEnv) error {
	return func(t *testing.T, e *dlEnv) error {
		t.Helper()

		_, err := e.svc.ResolvePluginArchive(t.Context(), c, dlRequest(ns))

		return err
	}
}

// streamZeroRef returns a refusal run that streams the zero reference as c.
func streamZeroRef(c *service.Caller) func(*testing.T, *dlEnv) error {
	return func(t *testing.T, e *dlEnv) error {
		t.Helper()

		_, err := e.svc.StreamPluginArchive(t.Context(), c, service.PluginRef{})

		return err
	}
}

// streamMisroutedRef streams a reference whose download is in acme and whose
// request names beta.
func streamMisroutedRef(t *testing.T, e *dlEnv) error {
	t.Helper()

	rel := dlSeed(t, e, registry.KindPlugin, []byte("bytes"))
	rec := namespaceOf(acme, e.ids[acme], e.now)

	ref, err := service.MisroutedPluginRef(rec, rel, dlRequest(acme), dlRequest(beta))
	if err != nil {
		return fmt.Errorf("build the reference: %w", err)
	}

	_, err = e.svc.StreamPluginArchive(t.Context(), e.caller, ref)

	return err
}

func refusalCases() []refusalCase {
	return []refusalCase{
		{
			name: "resolve: a name that ParseName refuses", run: resolveBy(callerOf(subject), "../Be ta"),
			wantErr: registry.ErrNotFound, scope: audit.ServerScope, reason: "invalid-request",
			subject: subject, hostile: "Be ta",
		},
		{
			name: "resolve: an unknown namespace", run: resolveBy(callerOf(subject), "nowhere"),
			wantErr: registry.ErrNotFound, scope: audit.ServerScope, reason: "not-found",
			subject: subject, hostile: "nowhere",
		},
		{
			name: "stream: a nil download record", run: streamZeroRef(callerOf(subject)),
			wantErr: registry.ErrNotFound, scope: audit.ServerScope, reason: "not-found",
			subject: subject, hostile: "",
		},
		{
			name: "stream: a download record of another namespace", run: streamMisroutedRef,
			wantErr: registry.ErrNotFound, scope: audit.ServerScope, reason: "not-found", subject: subject,
			hostile: beta.String(),
		},
	}
}

// TestPluginRead_EarlyRefusalsWriteAuditEntry sends each refusal of the plugin
// read path that names no release straight to the service. Each writes one
// denied entry with a fixed reason, in the installation scope when no namespace
// record is known, and the entry holds no text of the request. It fails when
// the entry of a branch is removed.
func TestPluginRead_EarlyRefusalsWriteAuditEntry(t *testing.T) {
	t.Parallel()

	for _, tc := range refusalCases() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			e := dlNew(t, nil)

			got := tc.run(t, e)
			if !errors.Is(got, tc.wantErr) {
				t.Fatalf("refusal = %v, want %v", got, tc.wantErr)
			}

			checkRefusalEntry(t, e, &tc)
		})
	}
}

// TestPluginRead_AnonymousCallerWritesNoEntry sends a nil caller and a caller
// with no subject straight to the plugin read path. Each gets the denial
// identity.ErrUnauthenticated and writes no entry in any scope: the route
// refuses such a request with 401 first, so an entry from the service would let
// an unauthenticated caller grow the audit log. It fails when c.check() is
// removed (the nil caller panics, the caller with no subject reaches the
// store).
func TestPluginRead_AnonymousCallerWritesNoEntry(t *testing.T) {
	t.Parallel()

	runs := map[string]func(*testing.T, *dlEnv) error{
		"resolve: nil caller":             resolveBy(nil, acme),
		"resolve: caller with no subject": resolveBy(callerOf(""), acme),
		"stream: nil caller":              streamZeroRef(nil),
		"stream: caller with no subject":  streamZeroRef(callerOf("")),
	}

	for name, run := range runs {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			e := dlNew(t, nil)
			dlSeed(t, e, registry.KindPlugin, []byte("bytes"))

			if got := run(t, e); !errors.Is(got, identity.ErrUnauthenticated) {
				t.Fatalf("refusal = %v, want ErrUnauthenticated", got)
			}

			if n, m := len(dlEntries(e)), len(e.aud.serverEntries()); n != 0 || m != 0 {
				t.Fatalf("entries in the namespace = %d, in the installation scope = %d, want 0 and 0", n, m)
			}

			if n := e.store.gets.Load(); n != 0 {
				t.Fatalf("store reads = %d, want 0", n)
			}
		})
	}
}

// limitedRefusal is one refusal of the plugin read path that a caller can
// repeat in the installation scope.
type limitedRefusal struct {
	name   string
	run    func(ctx context.Context, svc *service.Service) error
	reason string
}

func limitedRefusals() []limitedRefusal {
	resolve := func(ns namespace.Name) func(context.Context, *service.Service) error {
		return func(ctx context.Context, svc *service.Service) error {
			_, err := svc.ResolvePluginArchive(ctx, callerOf(subject), dlRequest(ns))

			return err
		}
	}

	return []limitedRefusal{
		{name: "a name that ParseName refuses", run: resolve("../Be ta"), reason: "invalid-request"},
		{name: "an unknown namespace", run: resolve("nowhere"), reason: "not-found"},
		{name: "a caller without the read action", run: resolve(acme), reason: "read-denied"},
		{name: "a nil download record", run: func(ctx context.Context, svc *service.Service) error {
			_, err := svc.StreamPluginArchive(ctx, callerOf(subject), service.PluginRef{})

			return err
		}, reason: "not-found"},
	}
}

// limitedEnv returns a service whose denial limiter reads *clock, and the
// audit store of its entries. A nil clock gives a service with no limiter in
// its config, so that the service takes its default limiter.
func limitedEnv(t *testing.T, clock *time.Time) (*service.Service, *memAudit) {
	t.Helper()

	dir, err := blobfs.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open blobs: %v", err)
	}

	t.Cleanup(func() { closeQuietly(dir) })

	at := fixtureNow()
	aud := newMemAudit()
	ns := nsStub{acme: namespaceOf(acme, namespace.NewID(), at)}
	cfg := configAudit(newMemStore(), dir, ns, at, auditSinks{
		aud: aud, logger: slog.New(slog.DiscardHandler), onFail: func() {},
	})
	// The caller has no read action in acme, so a read of acme is a denial that
	// the caller can repeat. The other refusals stop before the authorizer.
	cfg.Authorizer = testAuthz{deny: map[string]bool{subject: true}}

	if clock != nil {
		cfg.DenialLimiter = denylimit.New(denylimit.Config{
			Window: time.Minute, MaxKeys: 0, MaxFlush: 0, MaxKeysPerPrincipal: 0,
			Now: func() time.Time { return *clock },
		})
	}

	svc, err := service.New(cfg)
	if err != nil {
		t.Fatalf("new service: %v", err)
	}

	return svc, aud
}

// repeatRefusal sends the refusal run to svc n times. Each must give
// registry.ErrNotFound.
func repeatRefusal(t *testing.T, svc *service.Service, run func(context.Context, *service.Service) error, n int) {
	t.Helper()

	for range n {
		if err := run(t.Context(), svc); !errors.Is(err, registry.ErrNotFound) {
			t.Fatalf("refusal = %v, want ErrNotFound", err)
		}
	}
}

// TestPluginRead_RepeatedRefusalWritesOneEntry repeats each refusal of the
// plugin read path that a caller can repeat in the installation scope, three
// times in one window. The first refusal writes the entry and the next two
// write nothing, with the limiter of the config and with the default limiter.
// It fails when the denial limiter is removed (three entries).
func TestPluginRead_RepeatedRefusalWritesOneEntry(t *testing.T) {
	t.Parallel()

	for _, tc := range limitedRefusals() {
		for _, shared := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s (limiter of the config: %t)", tc.name, shared), func(t *testing.T) {
				t.Parallel()

				clock := fixtureNow()

				var limiterClock *time.Time
				if shared {
					limiterClock = &clock
				}

				checkOneEntryInWindow(t, tc, limiterClock)
			})
		}
	}
}

// checkOneEntryInWindow sends the refusal of tc three times in one window and
// checks that it wrote one entry. A nil clock leaves the default limiter of the
// service; see limitedEnv.
func checkOneEntryInWindow(t *testing.T, tc limitedRefusal, clock *time.Time) {
	t.Helper()

	svc, aud := limitedEnv(t, clock)
	repeatRefusal(t, svc, tc.run, 3)

	got := aud.serverEntries()
	if len(got) != 1 {
		t.Fatalf("entries after 3 refusals in one window = %d, want 1", len(got))
	}

	if got[0].Reason != tc.reason || got[0].Outcome != audit.OutcomeDenied || got[0].Subject != subject {
		t.Fatalf("entry = %+v, want a denied entry of %s with the reason %q", got[0], subject, tc.reason)
	}
}

// TestPluginRead_NextEntryCarriesCount repeats each refusal three times in one
// window and once in the next window. The entry of the next window carries the
// count of the two refusals that wrote nothing. It fails when the denial limiter
// is removed, and when the count is not written.
func TestPluginRead_NextEntryCarriesCount(t *testing.T) {
	t.Parallel()

	for _, tc := range limitedRefusals() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			clock := fixtureNow()
			svc, aud := limitedEnv(t, &clock)
			repeatRefusal(t, svc, tc.run, 3)

			clock = clock.Add(2 * time.Minute)

			repeatRefusal(t, svc, tc.run, 1)

			got := aud.serverEntries()
			if len(got) != 2 {
				t.Fatalf("entries = %d, want 2 (one for each window)", len(got))
			}

			want := tc.reason + "; 2 further refusals since the last entry"
			if got[1].Reason != want || got[1].Outcome != audit.OutcomeDenied || got[1].Subject != subject {
				t.Fatalf("entry of the next window = %+v, want a denied entry with the reason %q", got[1], want)
			}
		})
	}
}

// TestPluginRead_FailedAppendKeepsCount sends each refusal twice in one window.
// The audit append of the first refusal fails, so the limiter keeps that
// refusal, and the second refusal of the same key writes the entry with the
// count of the first. It fails when the limiter does not get back the write of
// a failed append (no entry in the window).
func TestPluginRead_FailedAppendKeepsCount(t *testing.T) {
	t.Parallel()

	for _, tc := range limitedRefusals() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			clock := fixtureNow()
			svc, aud := limitedEnv(t, &clock)

			setAuditErr(aud, errAuditDown)
			repeatRefusal(t, svc, tc.run, 1)
			setAuditErr(aud, nil)

			if got := aud.serverEntries(); len(got) != 0 {
				t.Fatalf("entries after the failed append = %d, want 0", len(got))
			}

			repeatRefusal(t, svc, tc.run, 1)

			got := aud.serverEntries()
			if len(got) != 1 {
				t.Fatalf("entries after the second refusal in the window = %d, want 1", len(got))
			}

			want := tc.reason + "; 1 further refusals since the last entry"
			if got[0].Reason != want || got[0].Outcome != audit.OutcomeDenied || got[0].Subject != subject {
				t.Fatalf("entry = %+v, want a denied entry of %s with the reason %q", got[0], subject, want)
			}
		})
	}
}

// setAuditErr makes each later append of aud fail with err; nil ends that.
func setAuditErr(aud *memAudit, err error) {
	aud.mu.Lock()
	defer aud.mu.Unlock()

	aud.err = err
}

// checkRefusalEntry checks that the refusal wrote exactly one entry, in the
// scope of tc, and none in the other scope.
func checkRefusalEntry(t *testing.T, e *dlEnv, tc *refusalCase) {
	t.Helper()

	var got, other []audit.Entry

	if tc.scope == audit.ServerScope {
		got, other = e.aud.serverEntries(), dlEntries(e)
	} else {
		got, other = dlEntries(e), e.aud.serverEntries()
	}

	if len(got) != 1 || len(other) != 0 {
		t.Fatalf("entries in %s = %d, in the other scope = %d, want 1 and 0", tc.scope, len(got), len(other))
	}

	en := got[0]
	if en.Outcome != audit.OutcomeDenied || en.Reason != tc.reason || en.Subject != tc.subject ||
		en.Namespace != tc.scope || en.Action != string(identity.ActionRegistryRead) {
		t.Fatalf("entry = %+v, want a denied read by %s in %s with the reason %q", en, tc.subject, tc.scope, tc.reason)
	}

	if tc.hostile != "" && strings.Contains(fmt.Sprintf("%+v", en), tc.hostile) {
		t.Fatalf("the entry holds the text %q of the request: %+v", tc.hostile, en)
	}
}
