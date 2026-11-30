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
	// nsErr, when it is not nil, is the error of every namespace read.
	nsErr   error
	outcome audit.Outcome
	reason  string
	subject string
	// hostile is a text of the request that the entry must not hold.
	hostile string
	// named is the namespace name that the entry holds as text, if any.
	named string
}

func earlyPublishCases() []earlyPublishCase {
	const hostile = "Be ta"

	return []earlyPublishCase{
		{
			name: "namespace that does not parse", caller: callerOf(subject), ns: "../" + hostile,
			wantErr: registry.ErrInvalid, nsErr: nil, outcome: audit.OutcomeDenied, reason: "invalid-request",
			subject: subject, hostile: hostile, named: "",
		},
		{
			name: "namespace that does not exist", caller: callerOf(subject), ns: "nowhere",
			wantErr: identity.ErrDenied, nsErr: nil, outcome: audit.OutcomeDenied, reason: "not-found",
			subject: subject, hostile: "", named: "nowhere",
		},
		{
			name: "namespace read that fails", caller: callerOf(subject), ns: acme,
			wantErr: service.ErrPublishFailed, nsErr: errStoreHost, outcome: audit.OutcomeFailure,
			reason: "store-read-failed", subject: subject, hostile: "pg-7", named: "",
		},
	}
}

// TestPluginPublish_EarlyRefusalsWriteAuditEntry sends each early refusal of
// PublishPlugin straight to the service: a namespace that does not parse, a
// namespace that does not exist and a namespace read that fails. (A nil caller
// and a caller with no subject write no entry: see
// TestPluginPublish_RefusesAnonymousCaller.) Each writes one entry for the
// publish action in the installation scope, with a fixed reason and no hostile
// text of the request or of the cause, and none in the namespace. The entry of
// a namespace that does not exist names the namespace as text. It fails when
// the entry of a branch is removed.
func TestPluginPublish_EarlyRefusalsWriteAuditEntry(t *testing.T) {
	t.Parallel()

	for _, tc := range earlyPublishCases() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			e := dlNew(t, nil)
			sg := newSigner(t)
			e.trust(t, acme, sg)

			req := pubStage(t, e.env, pubBuildSet(t, sg, pubLinux))
			req.Namespace = tc.ns

			if tc.nsErr != nil {
				dlRebuild(t, e, func(cfg *service.Config) { cfg.Namespaces = failingNamespaces{err: tc.nsErr} })
			}

			_, err := e.svc.PublishPlugin(context.Background(), tc.caller, req)
			if !errors.Is(err, tc.wantErr) || strings.Contains(fmt.Sprint(err), "pg-7") {
				t.Fatalf("PublishPlugin = %v, want %v with no text of the cause", err, tc.wantErr)
			}

			if n := len(auditEntries(e.env)); n != 0 {
				t.Fatalf("entries in the namespace = %d, want 0", n)
			}

			checkEarlyPublishEntry(t, e.env, &tc)
		})
	}
}

// checkEarlyPublishEntry checks that the refusal wrote exactly one publish
// entry in the installation scope, with the outcome, the fixed reason, the
// namespace name of tc as text and no hostile text.
func checkEarlyPublishEntry(t *testing.T, e *env, tc *earlyPublishCase) {
	t.Helper()

	got := e.aud.serverEntries()
	if len(got) != 1 {
		t.Fatalf("entries in the installation scope = %d, want 1", len(got))
	}

	en := got[0]
	if en.Outcome != tc.outcome || en.Reason != tc.reason || en.Subject != tc.subject ||
		en.Namespace != audit.ServerScope || en.Action != string(identity.ActionRegistryPublish) {
		t.Fatalf("entry = %+v, want a %s publish by %s with the reason %q", en, tc.outcome, tc.subject, tc.reason)
	}

	if tc.hostile != "" && strings.Contains(fmt.Sprintf("%+v", en), tc.hostile) {
		t.Fatalf("the entry holds the text %q: %+v", tc.hostile, en)
	}

	checkNamedNamespace(t, en.Changes, tc.named)
}

// checkNamedNamespace checks that changes hold only the namespace name named
// as text, or nothing when named is empty.
func checkNamedNamespace(t *testing.T, changes []audit.Change, named string) {
	t.Helper()

	if named == "" {
		if len(changes) != 0 {
			t.Fatalf("entry changes = %+v, want none", changes)
		}

		return
	}

	if len(changes) != 1 || changes[0].Key != "registry.namespace" || changes[0].New != named {
		t.Fatalf("entry changes = %+v, want the namespace %s as text", changes, named)
	}
}

// TestPluginPublish_SameRefusalForUnknownAndDeniedNamespace sends a publish of
// a caller without the publish action to a namespace that does not exist and to
// a namespace that exists. The two errors are the same, byte for byte, so the
// answer does not tell whether the namespace exists. It fails when either
// branch returns its own error.
func TestPluginPublish_SameRefusalForUnknownAndDeniedNamespace(t *testing.T) {
	t.Parallel()

	e, req, _ := pubAuthSetup(t, testAuthz{deny: map[string]bool{intruder: true}})

	_, denied := e.svc.PublishPlugin(context.Background(), callerOf(intruder), req)

	req.Namespace = "nowhere"

	_, unknown := e.svc.PublishPlugin(context.Background(), callerOf(intruder), req)

	if denied == nil || unknown == nil || denied.Error() != unknown.Error() ||
		!errors.Is(denied, identity.ErrDenied) || !errors.Is(unknown, identity.ErrDenied) {
		t.Fatalf("refusals differ: existing namespace %q, unknown namespace %q", denied, unknown)
	}

	got := e.aud.serverEntries()
	if len(got) != 2 || got[0].Reason != "publish-denied" || got[1].Reason != "not-found" {
		t.Fatalf("installation entries = %+v, want publish-denied and not-found", got)
	}
}
