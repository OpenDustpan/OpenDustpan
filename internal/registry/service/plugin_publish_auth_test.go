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
	"opendustpan.org/opendustpan/pkg/registry"
)

// pubAuthSetup returns an environment whose authorizer is authz, with a trusted
// key and one valid plugin set that the allowed caller staged.
func pubAuthSetup(t *testing.T, authz service.Authorizer) (*dlEnv, service.PluginPublishRequest, *pubSet) {
	t.Helper()

	e := dlNewAuthz(t, nil, authz)
	sg := newSigner(t)
	e.trust(t, acme, sg)

	s := pubBuildSet(t, sg, pubLinux)

	return e, pubStage(t, e.env, s), s
}

// TestPluginPublish_AuthorizesAtService calls PublishPlugin direct, with no
// adapter in front. A caller without the registry publish action is refused and
// stores no release, no content key and no staged file is read or removed. It
// fails when the authorizer call is removed from PublishPlugin.
func TestPluginPublish_AuthorizesAtService(t *testing.T) {
	t.Parallel()

	t.Run("guard: a caller without the publish action is refused", func(t *testing.T) {
		t.Parallel()

		e, req, _ := pubAuthSetup(t, testAuthz{deny: map[string]bool{intruder: true}})

		rel, err := e.svc.PublishPlugin(context.Background(), callerOf(intruder), req)
		if !errors.Is(err, identity.ErrDenied) {
			t.Fatalf("PublishPlugin = %v, want ErrDenied", err)
		}

		if rel.Version != "" || len(rel.Archives) != 0 {
			t.Fatalf("a refused publish returned a release: %+v", rel)
		}

		pubAssertNothingStored(t, e.env, pubName)

		// The refused caller touched no staged file: the allowed caller can still
		// publish the same staged set.
		if _, err = e.svc.PublishPlugin(context.Background(), e.caller, req); err != nil {
			t.Fatalf("PublishPlugin by the allowed caller: %v", err)
		}
	})

	t.Run("guard: an authorizer failure refuses the publish", testPluginPublishAuthorizerFails)
}

// testPluginPublishAuthorizerFails checks that an authorizer failure refuses
// the publish with registry.ErrAuthorizeFailed and no text of the cause, writes
// one failure entry in the installation scope and none in the namespace, and
// logs the cause.
func testPluginPublishAuthorizerFails(t *testing.T) {
	t.Parallel()

	e, req, _ := pubAuthSetup(t, failingAuthz{})

	_, err := e.svc.PublishPlugin(context.Background(), e.caller, req)
	if !errors.Is(err, registry.ErrAuthorizeFailed) || errors.Is(err, errPolicyStoreDown) ||
		strings.Contains(err.Error(), "pg-7") {
		t.Fatalf("PublishPlugin = %v, want registry.ErrAuthorizeFailed with no text of the cause", err)
	}

	pubAssertNothingStored(t, e.env, pubName)

	if n := len(auditEntries(e.env)); n != 0 {
		t.Fatalf("entries in the namespace = %d, want 0", n)
	}

	en := e.aud.serverEntries()
	if len(en) != 1 || en[0].Reason != "authorize-failed" || en[0].Outcome != audit.OutcomeFailure ||
		strings.Contains(fmt.Sprintf("%+v", en[0]), "pg-7") {
		t.Fatalf("installation entries = %+v", en)
	}

	if !strings.Contains(e.logs.String(), "pg-7") {
		t.Fatalf("the log of the service lacks the cause: %s", e.logs.String())
	}
}

// TestPluginPublish_DeniedWritesAuditEntry checks that the refusal of
// PublishPlugin for a caller without the publish action writes one denied entry
// in the installation scope with the principal, the namespace, the action and
// the plugin, and no byte of a staged file. The audit log of the namespace gets
// no entry (see TestPluginPublish_DeniedCallerWritesNoNamespaceEntry).
func TestPluginPublish_DeniedWritesAuditEntry(t *testing.T) {
	t.Parallel()

	e, req, s := pubAuthSetup(t, testAuthz{deny: map[string]bool{intruder: true}})

	_, err := e.svc.PublishPlugin(context.Background(), callerOf(intruder), req)
	if !errors.Is(err, identity.ErrDenied) {
		t.Fatalf("PublishPlugin = %v, want ErrDenied", err)
	}

	en := e.aud.serverEntries()
	if len(en) != 1 {
		t.Fatalf("installation entries = %d (%+v), want 1", len(en), en)
	}

	checkPublishDeniedEntry(t, en[0], s)

	_, getErr := e.store.Get(context.Background(), pubAddress(pubName), pubVersion)
	if !errors.Is(getErr, registry.ErrNotFound) {
		t.Fatalf("Get after a refused publish = %v, want ErrNotFound", getErr)
	}
}

// checkPublishDeniedEntry checks the denied entry of a publish by intruder: its
// outcome, reason, action, subject, namespace and plugin, and that it holds no
// byte of the checksums file or the signature.
func checkPublishDeniedEntry(t *testing.T, got audit.Entry, s *pubSet) {
	t.Helper()

	if got.Outcome != audit.OutcomeDenied || got.Reason != "publish-denied" ||
		got.Action != string(identity.ActionRegistryPublish) || got.Subject != intruder ||
		got.Namespace != audit.ServerScope {
		t.Fatalf("entry = %+v, want a denied publish by %s in the installation scope with the reason publish-denied",
			got, intruder)
	}

	// The namespace and the plugin are text of the entry, not its scope.
	changes := map[string]string{}
	for _, c := range got.Changes {
		changes[c.Key] = c.New
	}

	if len(got.Changes) != 2 || changes["registry.namespace"] != string(acme) || changes["registry.plugin"] != pubName {
		t.Fatalf("entry changes = %+v, want the namespace %s and the plugin %s", got.Changes, acme, pubName)
	}

	text := fmt.Sprintf("%+v", got)
	for _, secret := range [][]byte{s.sig, s.sums} {
		if strings.Contains(text, string(secret)) {
			t.Fatal("the denied entry holds the bytes of a file")
		}
	}
}
