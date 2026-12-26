package service_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"

	"opendustpan.org/opendustpan/internal/registry/service"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/blob"
	blobfs "opendustpan.org/opendustpan/pkg/blob/fs"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/registry"
)

// newEnvAuthz is newEnv with the authorizer authz in the service.
func newEnvAuthz(t *testing.T, authz service.Authorizer) *env {
	t.Helper()

	e, _ := newEnvAuthzAlt(t, authz, func(*service.Config) {})

	return e
}

// newEnvAuthzAlt is newEnvAuthz. It also returns a second service over the
// same stores and audit sinks, with the config that change edits.
func newEnvAuthzAlt(t *testing.T, authz service.Authorizer, change func(*service.Config)) (*env, *service.Service) {
	t.Helper()

	dir, err := blobfs.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open blobs: %v", err)
	}

	t.Cleanup(func() { closeQuietly(dir) })

	blobs := &flipBlobs{Store: dir, mu: sync.Mutex{}, reads: map[blob.Key]int{}, flip: false, beforePut: nil}
	store := newMemStore()
	now := fixtureNow()
	ids := map[namespace.Name]namespace.ID{}
	ns := nsStub{}

	for _, name := range []namespace.Name{acme, beta} {
		ids[name] = namespace.NewID()
		ns[name] = namespaceOf(name, ids[name], now)
	}

	aud := newMemAudit()
	logs := &bytes.Buffer{}
	failures := new(int)

	cfg := configAudit(store, blobs, ns, now, auditSinks{
		aud: aud, logger: slog.New(slog.NewTextHandler(logs, nil)), onFail: func() { *failures++ },
	})
	cfg.Authorizer = authz

	svc, err := service.New(cfg)
	if err != nil {
		t.Fatalf("new service: %v", err)
	}

	change(&cfg)

	alt, err := service.New(cfg)
	if err != nil {
		t.Fatalf("new service: %v", err)
	}

	return &env{
		svc: svc, store: store, blobs: blobs, ids: ids, caller: callerOf(subject), now: now, aud: aud,
		logs: logs, failures: failures,
	}, alt
}

// providerAuthSetup returns an environment with a trusted key and one staged
// provider set that the allowed caller staged.
func providerAuthSetup(t *testing.T, authz service.Authorizer) (*env, service.PublishRequest) {
	t.Helper()

	e := newEnvAuthz(t, authz)
	sg := newSigner(t)
	e.trust(t, acme, sg)

	req := e.stage(t, acme, buildZipSet(t, sg, binaryZip(t)))

	return e, req
}

// TestPublish_AuthorizesAtService calls Publish direct, with no adapter in
// front. A caller without the registry publish action is refused, nothing is
// stored and no staged file is read or removed. It fails when the authorizer
// call is removed from Publish.
func TestPublish_AuthorizesAtService(t *testing.T) {
	t.Parallel()

	e, req := providerAuthSetup(t, testAuthz{deny: map[string]bool{intruder: true}})

	rel, err := e.svc.Publish(t.Context(), callerOf(intruder), req)
	if !errors.Is(err, identity.ErrDenied) {
		t.Fatalf("Publish = %v, want ErrDenied", err)
	}

	if rel.Version != "" {
		t.Fatalf("a refused publish returned a release: %+v", rel)
	}

	requireNoRelease(t, e)

	// The refused caller removed no staged file: the allowed caller can still
	// publish the same staged set.
	if _, err = e.svc.Publish(t.Context(), e.caller, req); err != nil {
		t.Fatalf("Publish by the allowed caller: %v", err)
	}
}

// TestPublish_AuthorizerFailureRefuses checks that an authorizer failure refuses
// the publish with registry.ErrAuthorizeFailed and no text of the cause, writes
// one failure entry in the installation scope and none in the namespace, and
// logs the cause.
func TestPublish_AuthorizerFailureRefuses(t *testing.T) {
	t.Parallel()

	e, req := providerAuthSetup(t, failingAuthz{})

	_, err := e.svc.Publish(t.Context(), e.caller, req)
	if !errors.Is(err, registry.ErrAuthorizeFailed) || errors.Is(err, errPolicyStoreDown) ||
		strings.Contains(err.Error(), "pg-7") {
		t.Fatalf("Publish = %v, want registry.ErrAuthorizeFailed with no text of the cause", err)
	}

	requireNoRelease(t, e)

	if n := len(auditEntries(e)); n != 0 {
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

// TestPublish_DeniedWritesAuditEntry checks that the refusal of Publish for a
// caller without the publish action writes one denied entry in the installation
// scope with the principal, the namespace, the action and the provider, and none
// in the audit log of the namespace.
func TestPublish_DeniedWritesAuditEntry(t *testing.T) {
	t.Parallel()

	e, req := providerAuthSetup(t, testAuthz{deny: map[string]bool{intruder: true}})

	if _, err := e.svc.Publish(t.Context(), callerOf(intruder), req); !errors.Is(err, identity.ErrDenied) {
		t.Fatalf("Publish = %v, want ErrDenied", err)
	}

	if n := len(auditEntries(e)); n != 0 {
		t.Fatalf("entries in the namespace = %d, want 0", n)
	}

	en := e.aud.serverEntries()
	if len(en) != 1 {
		t.Fatalf("installation entries = %d (%+v), want 1", len(en), en)
	}

	checkProviderDeniedEntry(t, en[0])
}

// checkProviderDeniedEntry checks the denied entry of a provider publish by
// intruder: its outcome, reason, action, subject, scope and text.
func checkProviderDeniedEntry(t *testing.T, got audit.Entry) {
	t.Helper()

	if got.Outcome != audit.OutcomeDenied || got.Reason != "publish-denied" ||
		got.Action != string(identity.ActionRegistryPublish) || got.Subject != intruder ||
		got.Namespace != audit.ServerScope {
		t.Fatalf("entry = %+v, want a denied publish by %s in the installation scope", got, intruder)
	}

	changes := map[string]string{}
	for _, c := range got.Changes {
		changes[c.Key] = c.New
	}

	if len(got.Changes) != 2 || changes["registry.namespace"] != string(acme) ||
		changes["registry.provider"] != "payments" {
		t.Fatalf("entry changes = %+v, want the namespace and the provider", got.Changes)
	}
}

// TestPublish_MissingNamespaceAnswersAsForbidden calls Publish direct as a
// caller without the publish action, once for a namespace that does not exist
// and once for a namespace that exists with a staged set. The two answers are
// the same, so the caller learns nothing about the namespace or its staged
// files. Each writes one denied entry in the installation scope. It fails when
// Publish reads the namespace or checks the request before the authorization.
func TestPublish_MissingNamespaceAnswersAsForbidden(t *testing.T) {
	t.Parallel()

	e, req := providerAuthSetup(t, testAuthz{deny: map[string]bool{intruder: true}})

	missing := req
	missing.Namespace = "gamma"
	missing.Files = nil

	_, errMissing := e.svc.Publish(t.Context(), callerOf(intruder), missing)
	_, errForbidden := e.svc.Publish(t.Context(), callerOf(intruder), req)

	if !errors.Is(errMissing, identity.ErrDenied) || !errors.Is(errForbidden, identity.ErrDenied) ||
		errMissing.Error() != errForbidden.Error() {
		t.Fatalf("Publish = %v (missing), %v (forbidden), want the same ErrDenied", errMissing, errForbidden)
	}

	requireNoRelease(t, e)

	reasons := make([]string, 0, 2)
	for _, en := range e.aud.serverEntries() {
		if en.Outcome != audit.OutcomeDenied || en.Subject != intruder {
			t.Fatalf("installation entry = %+v, want a denied entry of %s", en, intruder)
		}

		reasons = append(reasons, en.Reason)
	}

	if len(reasons) != 2 || reasons[0] != "not-found" || reasons[1] != "publish-denied" {
		t.Fatalf("installation entry reasons = %v, want [not-found publish-denied]", reasons)
	}

	// The refused caller removed no staged file.
	if _, err := e.svc.Publish(t.Context(), e.caller, req); err != nil {
		t.Fatalf("Publish by the allowed caller: %v", err)
	}
}

// TestPublish_NamespaceReadFailureWritesEntry calls Publish direct when the
// read of the namespace fails. The publish is refused with
// service.ErrPublishFailed and no text of the cause, and one failure entry is
// written in the installation scope, also when the store fails.
func TestPublish_NamespaceReadFailureWritesEntry(t *testing.T) {
	t.Parallel()

	e, failing := newEnvAuthzAlt(t, testAuthz{deny: map[string]bool{}}, func(cfg *service.Config) {
		cfg.Namespaces = failingNamespaces{err: errStoreHost}
	})
	sg := newSigner(t)
	e.trust(t, acme, sg)
	req := e.stage(t, acme, buildZipSet(t, sg, binaryZip(t)))

	_, err := failing.Publish(t.Context(), e.caller, req)
	if !errors.Is(err, service.ErrPublishFailed) || strings.Contains(err.Error(), "pg-7") {
		t.Fatalf("Publish = %v, want ErrPublishFailed with no text of the cause", err)
	}

	requireNoRelease(t, e)

	en := e.aud.serverEntries()
	if len(en) != 1 || en[0].Outcome != audit.OutcomeFailure || en[0].Reason != "store-read-failed" ||
		strings.Contains(fmt.Sprintf("%+v", en[0]), "pg-7") {
		t.Fatalf("installation entries = %+v, want one store-read-failed entry", en)
	}
}

// grantAuthz allows an action only for a stored grant: the subject, the action
// and the object must all match.
type grantAuthz struct{ grants map[string]bool }

func (a grantAuthz) Authorize(
	_ context.Context, p identity.Principal, action identity.Action, obj identity.Object,
) error {
	if a.grants[p.Subject+" "+string(action)+" "+obj.String()] {
		return nil
	}

	return fmt.Errorf("%w: %s may not %s on %s", identity.ErrDenied, p.Subject, action, obj.String())
}

// TestPublish_AuthorizesActionOnProviderNamespace calls Publish direct as a
// caller that holds the publish action on another namespace and only the read
// action on the namespace of the provider. The publish is refused: the check
// is for the publish action on the namespace of the provider. It fails when
// the check uses another action or another object.
func TestPublish_AuthorizesActionOnProviderNamespace(t *testing.T) {
	t.Parallel()

	grants := map[string]bool{
		intruder + " " + string(identity.ActionRegistryPublish) + " " + identity.NamespaceObject(beta).String(): true,
		intruder + " " + string(identity.ActionRegistryRead) + " " + identity.NamespaceObject(acme).String():    true,
	}

	e, req := providerAuthSetup(t, grantAuthz{grants: grants})

	if _, err := e.svc.Publish(t.Context(), callerOf(intruder), req); !errors.Is(err, identity.ErrDenied) {
		t.Fatalf("Publish = %v, want ErrDenied", err)
	}

	requireNoRelease(t, e)

	en := e.aud.serverEntries()
	if len(en) != 1 {
		t.Fatalf("installation entries = %d (%+v), want 1", len(en), en)
	}

	checkProviderDeniedEntry(t, en[0])
}
