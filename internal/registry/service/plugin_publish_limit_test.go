package service_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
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

// limitedPublish is one refusal of PublishPlugin that a caller can repeat in
// the installation scope.
type limitedPublish struct {
	name    string
	ns      namespace.Name
	authz   service.Authorizer
	wantErr error
	outcome audit.Outcome
	reason  string
	// named is the namespace name that the entry holds as text, if any.
	named string
}

func limitedPublishes() []limitedPublish {
	allow := testAuthz{deny: nil}

	return []limitedPublish{
		{
			name: "a name that ParseName refuses", ns: "../Be ta", authz: allow,
			wantErr: registry.ErrInvalid, outcome: audit.OutcomeDenied, reason: "invalid-request", named: "",
		},
		{
			name: "an unknown namespace", ns: "nowhere", authz: allow,
			wantErr: identity.ErrDenied, outcome: audit.OutcomeDenied, reason: "not-found", named: "nowhere",
		},
		{
			name: "a caller without the publish action", ns: acme,
			authz:   testAuthz{deny: map[string]bool{subject: true}},
			wantErr: identity.ErrDenied, outcome: audit.OutcomeDenied, reason: "publish-denied", named: acme.String(),
		},
		{
			name: "an authorizer failure", ns: acme, authz: errAuthz{fails: subject, err: errPolicyHost},
			wantErr: registry.ErrAuthorizeFailed, outcome: audit.OutcomeFailure, reason: "authorize-failed",
			named: acme.String(),
		},
	}
}

// limitedPublishEnv returns a service with the authorizer authz whose denial
// limiter reads *clock, and the audit store of its entries.
func limitedPublishEnv(t *testing.T, clock *time.Time, authz service.Authorizer) (*service.Service, *memAudit) {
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
	cfg.Authorizer = authz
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

// repeatPublish sends the publish of tc n times. Each must give tc.wantErr.
// The refusals come before any staged file is read, so the request has none.
func repeatPublish(t *testing.T, svc *service.Service, tc *limitedPublish, n int) {
	t.Helper()

	req := service.PluginPublishRequest{Namespace: tc.ns, Name: "aws-extra", Version: "1.0.0", Files: nil}

	for range n {
		if _, err := svc.PublishPlugin(context.Background(), callerOf(subject), req); !errors.Is(err, tc.wantErr) {
			t.Fatalf("PublishPlugin = %v, want %v", err, tc.wantErr)
		}
	}
}

// TestPluginPublish_RepeatedRefusalWritesOneEntry repeats each refusal of
// PublishPlugin that a caller can repeat in the installation scope, three times
// in one window, and once more in the next window. The first window writes one
// entry, with the namespace name as text where the refusal names one; the
// entry of the next window carries the count of the two refusals that wrote
// nothing. It fails when the denial limiter is removed from these refusals
// (three entries in the first window).
func TestPluginPublish_RepeatedRefusalWritesOneEntry(t *testing.T) {
	t.Parallel()

	for _, tc := range limitedPublishes() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			clock := fixtureNow()
			svc, aud := limitedPublishEnv(t, &clock, tc.authz)
			repeatPublish(t, svc, &tc, 3)

			got := aud.serverEntries()
			if len(got) != 1 {
				t.Fatalf("entries after 3 refusals in one window = %d, want 1", len(got))
			}

			checkLimitedPublishEntry(t, got[0], &tc, tc.reason)

			clock = clock.Add(2 * time.Minute)

			repeatPublish(t, svc, &tc, 1)

			got = aud.serverEntries()
			if len(got) != 2 {
				t.Fatalf("entries = %d, want 2 (one for each window)", len(got))
			}

			checkLimitedPublishEntry(t, got[1], &tc, tc.reason+"; 2 further refusals since the last entry")
		})
	}
}

// checkLimitedPublishEntry checks that en is the publish entry of tc in the
// installation scope, with the reason want and the namespace name of tc.
func checkLimitedPublishEntry(t *testing.T, en audit.Entry, tc *limitedPublish, want string) {
	t.Helper()

	if en.Outcome != tc.outcome || en.Reason != want || en.Subject != subject ||
		en.Namespace != audit.ServerScope || en.Action != string(identity.ActionRegistryPublish) {
		t.Fatalf("entry = %+v, want a %s publish entry of %s with the reason %q", en, tc.outcome, subject, want)
	}

	if tc.named == "" {
		checkNamedNamespace(t, en.Changes, "")

		return
	}

	if len(en.Changes) == 0 || en.Changes[0].Key != "registry.namespace" || en.Changes[0].New != tc.named {
		t.Fatalf("entry changes = %s, want the namespace %s as text first", fmt.Sprint(en.Changes), tc.named)
	}
}
