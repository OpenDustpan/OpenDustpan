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

// failingNamespaces is a namespace port whose every read fails with err.
type failingNamespaces struct{ err error }

func (f failingNamespaces) GetNamespace(context.Context, namespace.Name) (namespace.Namespace, error) {
	return namespace.Namespace{}, f.err
}

// failingGetStore is the release store of the download tests whose Get fails
// with err.
type failingGetStore struct {
	*dlStore

	err error
}

func (f failingGetStore) Get(context.Context, registry.Address, string) (registry.Release, error) {
	return registry.Release{}, f.err
}

// dlRebuild replaces the service of e with one over the same stores, the same
// audit sinks and the same blob store, after change edits the config.
func dlRebuild(t *testing.T, e *dlEnv, change func(*service.Config)) {
	t.Helper()

	ns := nsStub{}
	for name, id := range e.ids {
		ns[name] = namespaceOf(name, id, e.now)
	}

	cfg := configAudit(e.env.store, e.blobs, ns, e.now, auditSinks{
		aud: e.aud, logger: slog.New(slog.NewTextHandler(e.logs, nil)), onFail: func() { *e.failures++ },
	})
	cfg.Store = e.store
	change(&cfg)

	svc, err := service.New(cfg)
	if err != nil {
		t.Fatalf("new service: %v", err)
	}

	e.svc = svc
}

// readFailureCase is one failed store read of the plugin read path.
type readFailureCase struct {
	name   string
	change func(e *dlEnv) func(*service.Config)
	// scope is the audit scope of the failure entry.
	scope namespace.Name
}

func readFailureCases() []readFailureCase {
	return []readFailureCase{
		{
			name: "the namespace read fails",
			change: func(*dlEnv) func(*service.Config) {
				return func(cfg *service.Config) { cfg.Namespaces = failingNamespaces{err: errStoreHost} }
			},
			scope: audit.ServerScope,
		},
		{
			name: "the release read fails",
			change: func(e *dlEnv) func(*service.Config) {
				return func(cfg *service.Config) { cfg.Store = failingGetStore{dlStore: e.store, err: errStoreHost} }
			},
			scope: acme,
		},
	}
}

// TestPluginRead_StoreReadFailureWritesEntry makes the namespace read and the
// release read of ResolvePluginArchive fail with an error whose text names a
// host. Each refusal returns an error that holds no text of the cause and is
// not registry.ErrNotFound, writes one failure entry with the reason
// "store-read-failed" in its scope and none in the other scope, and logs the
// cause. It fails when the branch of a read failure is removed, or when the
// branch returns the cause.
func TestPluginRead_StoreReadFailureWritesEntry(t *testing.T) {
	t.Parallel()

	for _, tc := range readFailureCases() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			e := dlNew(t, nil)
			dlSeed(t, e, registry.KindPlugin, []byte("bytes"))
			dlRebuild(t, e, tc.change(e))

			_, err := e.svc.ResolvePluginArchive(context.Background(), e.caller, dlRequest(acme))
			if err == nil || errors.Is(err, errStoreHost) || strings.Contains(err.Error(), "pg-7") ||
				errors.Is(err, registry.ErrNotFound) {
				t.Fatalf("ResolvePluginArchive = %v, want a fixed error with no text of the cause", err)
			}

			checkReadFailureEntry(t, e, tc.scope)

			if !strings.Contains(e.logs.String(), "pg-7") {
				t.Fatalf("the log of the service lacks the cause: %s", e.logs.String())
			}
		})
	}
}

// checkReadFailureEntry checks that the read wrote exactly one failure entry
// with the reason "store-read-failed" in scope, none in the other scope, and
// no text of the cause.
func checkReadFailureEntry(t *testing.T, e *dlEnv, scope namespace.Name) {
	t.Helper()

	got, other := dlEntries(e), e.aud.serverEntries()
	if scope == audit.ServerScope {
		got, other = other, got
	}

	if len(got) != 1 || len(other) != 0 {
		t.Fatalf("entries in %s = %d, in the other scope = %d, want 1 and 0", scope, len(got), len(other))
	}

	en := got[0]
	if en.Outcome != audit.OutcomeFailure || en.Reason != "store-read-failed" || en.Subject != subject ||
		en.Namespace != scope || en.Action != string(identity.ActionRegistryRead) ||
		strings.Contains(fmt.Sprintf("%+v", en), "pg-7") {
		t.Fatalf("entry = %+v, want a failed read in %s with the reason store-read-failed", en, scope)
	}
}

// TestStreamPluginArchive_NilSpoolRefusedAtCallSite makes the spool step of
// StreamPluginArchive return no file and no error, and calls
// StreamPluginArchive. The call refuses with no archive, writes one denied
// entry with the reason "blob-read-failed" in the namespace and no success
// entry. It fails when the spool guard is removed from StreamPluginArchive.
func TestStreamPluginArchive_NilSpoolRefusedAtCallSite(t *testing.T) {
	t.Parallel()

	e := dlNew(t, nil)
	dlSeed(t, e, registry.KindPlugin, []byte("bytes"))

	ref, err := e.svc.ResolvePluginArchive(context.Background(), e.caller, dlRequest(acme))
	if err != nil {
		t.Fatalf("ResolvePluginArchive: %v", err)
	}

	service.WithNilSpool(e.svc)

	archive, err := e.svc.StreamPluginArchive(context.Background(), e.caller, ref)
	if err == nil || archive != nil {
		t.Fatalf("StreamPluginArchive = %v, %v, want a refusal and no archive", archive, err)
	}

	got := dlEntries(e)
	if len(got) != 1 {
		t.Fatalf("entries in the namespace = %d (%+v), want 1", len(got), got)
	}

	if en := got[0]; en.Outcome != audit.OutcomeDenied || en.Reason != "blob-read-failed" ||
		en.Action != string(identity.ActionRegistryRead) || en.Namespace != acme {
		t.Fatalf("entry = %+v, want a denied read in %s with the reason blob-read-failed", en, acme)
	}
}
