package service_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/registry/service"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/registry"
)

// earlyPublishCase is one early refusal of PublishPlugin.
type earlyPublishCase struct {
	name    string
	caller  *service.Caller
	ns      namespace.Name
	wantErr error
	reason  string
	subject string
	// hostile is a text of the request that the entry must not hold.
	hostile string
}

func earlyPublishCases() []earlyPublishCase {
	const hostile = "Be ta"

	return []earlyPublishCase{
		{
			name: "nil caller", caller: nil, ns: acme, wantErr: identity.ErrUnauthenticated,
			reason: "unauthenticated", subject: "anonymous", hostile: "",
		},
		{
			name: "caller with no subject", caller: callerOf(""), ns: acme, wantErr: identity.ErrUnauthenticated,
			reason: "unauthenticated", subject: "anonymous", hostile: "",
		},
		{
			name: "namespace that does not parse", caller: callerOf(subject), ns: "../" + hostile,
			wantErr: registry.ErrInvalid, reason: "invalid-request", subject: subject, hostile: hostile,
		},
		{
			name: "namespace that does not exist", caller: callerOf(subject), ns: "nowhere",
			wantErr: namespace.ErrNotFound, reason: "not-found", subject: subject, hostile: "nowhere",
		},
	}
}

// TestPluginPublish_EarlyRefusalsWriteAuditEntry sends each early refusal of
// PublishPlugin straight to the service: a nil caller, a caller with no
// subject, a namespace that does not parse and a namespace that does not
// exist. Each writes one denied entry for the publish action in the
// installation scope, with a fixed reason and no text of the request, and
// none in the namespace. It fails when the entry of a branch is removed.
func TestPluginPublish_EarlyRefusalsWriteAuditEntry(t *testing.T) {
	t.Parallel()

	for _, tc := range earlyPublishCases() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			e := newEnv(t, false)
			sg := newSigner(t)
			e.trust(t, acme, sg)

			req := pubStage(t, e, pubBuildSet(t, sg, pubLinux))
			req.Namespace = tc.ns

			_, err := e.svc.PublishPlugin(context.Background(), tc.caller, req)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("PublishPlugin = %v, want %v", err, tc.wantErr)
			}

			if n := len(auditEntries(e)); n != 0 {
				t.Fatalf("entries in the namespace = %d, want 0", n)
			}

			checkEarlyPublishEntry(t, e, &tc)
		})
	}
}

// checkEarlyPublishEntry checks that the refusal wrote exactly one denied
// publish entry in the installation scope, with the fixed reason and no text of
// the request.
func checkEarlyPublishEntry(t *testing.T, e *env, tc *earlyPublishCase) {
	t.Helper()

	got := e.aud.serverEntries()
	if len(got) != 1 {
		t.Fatalf("entries in the installation scope = %d, want 1", len(got))
	}

	en := got[0]
	if en.Outcome != audit.OutcomeDenied || en.Reason != tc.reason || en.Subject != tc.subject ||
		en.Namespace != audit.ServerScope || en.Action != string(identity.ActionRegistryPublish) {
		t.Fatalf("entry = %+v, want a denied publish by %s with the reason %q", en, tc.subject, tc.reason)
	}

	if tc.hostile != "" && strings.Contains(fmt.Sprintf("%+v", en), tc.hostile) {
		t.Fatalf("the entry holds the text %q of the request: %+v", tc.hostile, en)
	}
}
