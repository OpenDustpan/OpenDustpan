package service_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/registry/service"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/registry"
)

var (
	// errNewKind is an error that no class of pluginRefusalReason names.
	errNewKind = errors.New("a new error that nothing names")
	// errDiskFull is an error of a store.
	errDiskFull = errors.New("disk full")
	// errStoreHost is an error of a store whose text names a host.
	errStoreHost = errors.New("pg-7.internal: connection refused")
)

// TestPluginRefusalReason_Classes checks the class of each error of a refused
// plugin publish, and that an error with no class falls in the class internal.
// It never returns an empty class.
func TestPluginRefusalReason_Classes(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		err  error
		want string
	}{
		{"not staged", fmt.Errorf("measure: %w", service.ErrNotStaged), "not-staged"},
		{"fenced", fmt.Errorf("publish release: %w", namespace.ErrFenced), "fenced"},
		{"marked store error", service.StoreFailureOf(errDiskFull), "store-error"},
		{"unmarked unknown error", errDiskFull, "internal"},
		{"a new error value", errNewKind, "internal"},
		{"a wrapped new error value", fmt.Errorf("step: %w", errNewKind), "internal"},
		{"a bad archive", registry.ErrBadArchive, "archive"},
		{"a bad request", service.ErrBadRequest, "request"},
		{"a signature refusal", registry.ErrBadSignature, "signature"},
		{"a version that exists", registry.ErrVersionExists, "version-exists"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if got := service.ReasonOfPluginRefusal(tt.err); got != tt.want {
				t.Fatalf("class = %q, want %q", got, tt.want)
			}
		})
	}
}

// TestStoreFailureOf_KeepsAClassedRefusal checks that a refusal that has its
// own class keeps its class and its text when the store call marks it.
func TestStoreFailureOf_KeepsAClassedRefusal(t *testing.T) {
	t.Parallel()

	got := service.StoreFailureOf(registry.ErrVersionExists)
	if !errors.Is(got, registry.ErrVersionExists) ||
		service.ReasonOfPluginRefusal(got) != "version-exists" || got.Error() != registry.ErrVersionExists.Error() {
		t.Fatalf("a marked refusal with a class = %v", got)
	}

	if err := service.StoreFailureOf(nil); err != nil {
		t.Fatalf("a marked nil = %v, want nil", err)
	}
}

// faultStore is a release store whose Publish fails with err. It passes the
// call to the wrapped store when err is nil.
type faultStore struct {
	*memStore

	err error
}

// Publish returns the error of the store, or stores the release.
func (f faultStore) Publish(
	ctx context.Context, r registry.Release, hold registry.BlobHold, fence namespace.Fence, e audit.Entry,
) error {
	if f.err == nil {
		return f.memStore.Publish(ctx, r, hold, fence, e)
	}

	return f.err
}

// failingVerifier is a signature verifier that fails every call with err.
type failingVerifier struct{ err error }

func (v failingVerifier) Verify(context.Context, []byte, []byte, []registry.TrustedKey) (string, error) {
	return "", v.err
}

// refusalEnv returns an environment whose release store fails Publish with err,
// and whose signature verifier fails with verifyErr when it is not nil.
func refusalEnv(t *testing.T, err, verifyErr error) *env {
	t.Helper()

	e := newEnv(t, false)

	ns := nsStub{}
	for name, id := range e.ids {
		ns[name] = namespaceOf(name, id, e.now)
	}

	cfg := configAudit(e.store, e.blobs, ns, e.now, auditSinks{
		aud: e.aud, logger: slog.New(slog.NewTextHandler(e.logs, nil)), onFail: func() { *e.failures++ },
	})
	cfg.Store = faultStore{memStore: e.store, err: err}

	if verifyErr != nil {
		cfg.Verifier = failingVerifier{err: verifyErr}
	}

	svc, newErr := service.New(cfg)
	if newErr != nil {
		t.Fatalf("new service: %v", newErr)
	}

	e.svc = svc

	return e
}

// classCase is one refusal after the authorization and its class.
type classCase struct {
	name string
	// storeErr is the error of Publish in the release store.
	storeErr error
	// verifyErr, when it is not nil, is the error of the signature verifier.
	verifyErr error
	// repeat publishes the set a second time: the first publish removes the
	// staged files, so the second names files that do not exist.
	repeat bool
	want   error
	reason string
}

func classCases() []classCase {
	return []classCase{
		{"a file that is not staged", nil, nil, true, service.ErrNotStaged, "not-staged"},
		{
			"a fenced write", fmt.Errorf("publish release: %w", namespace.ErrFenced), nil, false,
			namespace.ErrFenced, "fenced",
		},
		{"a store error", errStoreHost, nil, false, service.ErrPublishFailed, "store-error"},
		{"an unclassified error of the verifier", nil, errVerifierHost, false, service.ErrPublishFailed, "internal"},
	}
}

// errVerifierHost is an error that no class names, whose text names a host.
var errVerifierHost = errors.New("pg-7.internal: the verifier stopped")

// TestPluginPublish_EveryRefusalWritesAnEntry sends each refusal that comes
// after the authorization through PublishPlugin: a file that is not staged, a
// fenced write, a store error and an error of the signature verifier that no
// class names. Each writes one denied entry in the audit log of the namespace
// with its reason class, and none in the installation scope. A store error and
// an unclassified error return ErrPublishFailed, and their text is in the log
// and in no entry and no returned error. It fails when the entry of a class is
// removed.
func TestPluginPublish_EveryRefusalWritesAnEntry(t *testing.T) {
	t.Parallel()

	for _, tt := range classCases() {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			e := refusalEnv(t, tt.storeErr, tt.verifyErr)
			sg := newSigner(t)
			e.trust(t, acme, sg)

			req := pubStage(t, e, pubBuildSet(t, sg, pubLinux))

			if tt.repeat {
				if _, err := e.svc.PublishPlugin(t.Context(), e.caller, req); err != nil {
					t.Fatalf("first PublishPlugin = %v, want nil", err)
				}

				e.aud.mu.Lock()
				e.aud.entries = nil
				e.aud.mu.Unlock()
			}

			_, err := e.svc.PublishPlugin(t.Context(), e.caller, req)
			if !errors.Is(err, tt.want) || strings.Contains(fmt.Sprint(err), "pg-7") {
				t.Fatalf("PublishPlugin = %v, want %v with no text of the cause", err, tt.want)
			}

			checkClassEntry(t, e, tt.reason)
		})
	}
}

// checkClassEntry checks that the refusal wrote one denied publish entry with
// the reason in the namespace, none in the installation scope, and no text of
// the cause in the entry. A store error is in the log.
func checkClassEntry(t *testing.T, e *env, reason string) {
	t.Helper()

	ns, server := auditEntries(e), e.aud.serverEntries()
	if len(ns) != 1 || len(server) != 0 {
		t.Fatalf("entries in the namespace = %d, in the installation scope = %d, want 1 and 0", len(ns), len(server))
	}

	en := ns[0]
	if en.Outcome != audit.OutcomeDenied || en.Reason != reason || en.Subject != subject ||
		en.Action != string(identity.ActionRegistryPublish) || strings.Contains(fmt.Sprintf("%+v", en), "pg-7") {
		t.Fatalf("entry = %+v, want a denied publish with the reason %q", en, reason)
	}

	if (reason == "store-error" || reason == "internal") && !strings.Contains(e.logs.String(), "pg-7") {
		t.Fatalf("the log of the service lacks the cause: %s", e.logs.String())
	}
}
