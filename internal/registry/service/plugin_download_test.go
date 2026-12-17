package service_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"

	"opendustpan.org/opendustpan/internal/registry/service"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/blob"
	blobfs "opendustpan.org/opendustpan/pkg/blob/fs"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/registry"
)

const (
	dlPlatform = "linux_amd64"
	dlVersion  = "1.2.3"
	dlName     = "aws-extra"
)

// dlStore is the release store of the download tests. It counts the reads of a
// release, and it can ignore the kind of an address, as a faulty store would.
type dlStore struct {
	*memStore

	gets       atomic.Int32
	ignoreKind bool
}

func (d *dlStore) Get(ctx context.Context, a registry.Address, v string) (registry.Release, error) {
	d.gets.Add(1)

	if d.ignoreKind {
		a.Kind = registry.KindProvider
	}

	return d.memStore.Get(ctx, a, v)
}

// dlEnv is a service with a counting store, the raw blob directory under the
// wrapper that the service reads, and two namespaces.
type dlEnv struct {
	*env

	store   *dlStore
	raw     blob.Store
	nsReads *atomic.Int32
}

// dlNamespaces is a namespace store that counts its reads.
type dlNamespaces struct {
	nsStub

	reads *atomic.Int32
}

func (n dlNamespaces) GetNamespace(ctx context.Context, name namespace.Name) (namespace.Namespace, error) {
	n.reads.Add(1)

	return n.nsStub.GetNamespace(ctx, name)
}

// dlNew returns a download test environment. wrap, when it is not nil, wraps
// the blob store that the service reads. Seeds go to the raw store.
func dlNew(t *testing.T, wrap func(blob.Store) blob.Store) *dlEnv {
	t.Helper()

	return dlNewAuthz(t, wrap, testAuthz{deny: nil})
}

// dlNewAuthz returns a download test environment whose service asks authz.
func dlNewAuthz(t *testing.T, wrap func(blob.Store) blob.Store, authz service.Authorizer) *dlEnv {
	t.Helper()

	return dlNewNamespaces(t, wrap, authz, nil)
}

// dlNewNamespaces is dlNewAuthz with a namespace store of the test. When
// namespaces is not nil, it replaces the store that counts reads.
func dlNewNamespaces(
	t *testing.T, wrap func(blob.Store) blob.Store, authz service.Authorizer, namespaces service.Namespaces,
) *dlEnv {
	t.Helper()

	dir, err := blobfs.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open blobs: %v", err)
	}

	t.Cleanup(func() { closeQuietly(dir) })

	var served blob.Store = dir
	if wrap != nil {
		served = wrap(dir)
	}

	mem := newMemStore()
	store := &dlStore{memStore: mem, gets: atomic.Int32{}, ignoreKind: false}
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

	nsReads := new(atomic.Int32)

	cfg := configAudit(mem, served, ns, now, auditSinks{
		aud: aud, logger: slog.New(slog.NewTextHandler(logs, nil)), onFail: func() { *failures++ },
	})
	cfg.Namespaces = dlNamespaces{nsStub: ns, reads: nsReads}
	if namespaces != nil {
		cfg.Namespaces = namespaces
	}
	cfg.Store = store
	cfg.Authorizer = authz

	svc, err := service.New(cfg)
	if err != nil {
		t.Fatalf("new service: %v", err)
	}

	return &dlEnv{
		env: &env{
			svc: svc, store: mem, blobs: served, ids: ids, caller: callerOf(subject), now: now, aud: aud,
			logs: logs, failures: failures,
		},
		store:   store,
		raw:     dir,
		nsReads: nsReads,
	}
}

// dlSeed stores a release of kind at dlName and dlVersion in acme with one
// archive for dlPlatform, and writes the bytes of the archive to its content
// key in the raw blob store. It does not use the publish path.
func dlSeed(t *testing.T, e *dlEnv, kind registry.Kind, data []byte) registry.Release {
	t.Helper()

	ns, name, platform := acme, dlName, dlPlatform

	sum := hashOf(data)
	rel := registry.Release{
		State:           registry.Published,
		PublishedAt:     e.now,
		Address:         registry.Address{Namespace: ns, Kind: kind, Name: name, System: ""},
		Version:         dlVersion,
		SumsFile:        registry.PluginSumsName(name, dlVersion),
		SumsSHA256:      hashOf([]byte("sums")),
		SignatureFile:   registry.PluginSignatureName(name, dlVersion),
		SignatureSHA256: hashOf([]byte("sig")),
		KeyFingerprint:  strings.Repeat("AB", 20),
		PublishedBy:     subject,
		Protocols:       nil,
		Archives: []registry.Archive{{
			Platform: platform, FileName: registry.PluginArchiveName(name, dlVersion, platform),
			SHA256: sum, Size: int64(len(data)), H1: "",
		}},
		Files: nil,
	}

	if kind == registry.KindProvider {
		rel.SumsFile = "terraform-provider-" + name + "_" + dlVersion + "_SHA256SUMS"
		rel.SignatureFile = rel.SumsFile + ".sig"
		rel.Protocols = []string{"5.0"}
		rel.Archives[0].FileName = "terraform-provider-" + name + "_" + dlVersion + "_" + platform + ".zip"
	}

	if err := rel.Validate(); err != nil {
		t.Fatalf("the seeded release is not valid: %v", err)
	}

	e.store.mu.Lock()
	e.store.releases[relKey(rel.Address, rel.Version)] = rel
	e.store.mu.Unlock()

	dlPutBlob(t, e, ns, sum, data)

	return rel
}

// dlPutBlob writes data under the content key sum of ns in the raw blob store.
func dlPutBlob(t *testing.T, e *dlEnv, ns namespace.Name, sum string, data []byte) {
	t.Helper()

	view, key := dlView(t, e, ns, sum)

	if err := view.Put(t.Context(), key, bytes.NewReader(data)); err != nil {
		t.Fatalf("put the blob: %v", err)
	}
}

// dlDropBlob removes the content key sum of ns from the raw blob store.
func dlDropBlob(t *testing.T, e *dlEnv, ns namespace.Name, sum string) {
	t.Helper()

	view, key := dlView(t, e, ns, sum)

	if err := view.Delete(t.Context(), key); err != nil {
		t.Fatalf("delete the blob: %v", err)
	}
}

func dlView(t *testing.T, e *dlEnv, ns namespace.Name, sum string) (*blob.Scoped, blob.Key) {
	t.Helper()

	view, err := blob.NewScoped(e.raw, e.ids[ns])
	if err != nil {
		t.Fatalf("scope the blob store: %v", err)
	}

	key, err := registry.BlobKey(e.ids[ns], sum)
	if err != nil {
		t.Fatalf("content key: %v", err)
	}

	return view, key
}

// dlEntries returns a copy of the audit entries that the service wrote.
func dlEntries(e *dlEnv) []audit.Entry {
	e.aud.mu.Lock()
	defer e.aud.mu.Unlock()

	return append([]audit.Entry(nil), e.aud.entries...)
}

// dlRequest returns the request for the seeded plugin in ns.
func dlRequest(ns namespace.Name) service.PluginRequest {
	return service.PluginRequest{Namespace: ns, Name: dlName, Version: dlVersion, OS: "linux", Arch: "amd64"}
}

// dlOnlyEntry returns the one audit entry that the service wrote, or fails.
func dlOnlyEntry(t *testing.T, e *dlEnv) audit.Entry {
	t.Helper()

	got := dlEntries(e)
	if len(got) != 1 {
		t.Fatalf("audit entries = %d (%+v), want 1", len(got), got)
	}

	return got[0]
}

// dlChange returns the new value of the change with key, or "" when it is absent.
func dlChange(en audit.Entry, key string) string {
	for _, c := range en.Changes {
		if c.Key == key {
			return c.New
		}
	}

	return ""
}

// dlCheckDenied checks the denied entry of a refusal: its outcome, its fixed
// reason, its action and its subject. The entry holds none of the forbidden
// texts.
func dlCheckDenied(t *testing.T, en audit.Entry, reason string, forbidden ...string) {
	t.Helper()

	if en.Outcome != audit.OutcomeDenied || en.Reason != reason ||
		en.Action != string(identity.ActionRegistryRead) || en.Subject != subject {
		t.Fatalf("entry = outcome %q reason %q action %q subject %q, want denied %q registry:read %s",
			en.Outcome, en.Reason, en.Action, en.Subject, reason, subject)
	}

	text := fmt.Sprintf("%+v", en)
	for _, f := range forbidden {
		if f != "" && strings.Contains(text, f) {
			t.Fatalf("entry holds the text %q: %s", f, text)
		}
	}
}

// dlNoBytes checks that a refusal gave the caller no archive.
func dlNoBytes(t *testing.T, got *service.PluginArchive) {
	t.Helper()

	if got != nil {
		t.Fatalf("a refusal returned an archive: %+v", got)
	}
}

// dlOpen resolves and streams req, and returns the archive.
func dlOpen(t *testing.T, e *dlEnv, req service.PluginRequest) (*service.PluginArchive, error) {
	t.Helper()

	ref, err := e.svc.ResolvePluginArchive(t.Context(), e.caller, req)
	if err != nil {
		return nil, fmt.Errorf("resolve: %w", err)
	}

	got, err := e.svc.StreamPluginArchive(t.Context(), e.caller, ref)
	if err != nil {
		return nil, fmt.Errorf("stream: %w", err)
	}

	return got, nil
}

// dlReadAll reads and closes the archive.
func dlReadAll(t *testing.T, got *service.PluginArchive) []byte {
	t.Helper()

	data, err := io.ReadAll(got)
	if err != nil {
		t.Fatalf("read the archive: %v", err)
	}

	if err = got.Close(); err != nil {
		t.Fatalf("close the archive: %v", err)
	}

	return data
}

// TestPluginDownload_StreamsStoredArchive checks that a valid name, version,
// OS and arch give the stored archive bytes and one success entry, and that a
// provider release or an unknown platform gives nothing.
func TestPluginDownload_StreamsStoredArchive(t *testing.T) {
	t.Parallel()

	t.Run("the stored archive is streamed and recorded", testDownloadStreamed)
	t.Run("a provider of the same name is not a plugin", testDownloadProviderNotPlugin)
	t.Run("guard: the kind check refuses a provider release from a store that ignores the kind", testDownloadKindCheck)
	t.Run("guard: the platform lookup refuses an OS or an arch with no archive", testDownloadPlatformLookup)
	t.Run("an unknown version or plugin is not found", testDownloadUnknown)
}

func testDownloadStreamed(t *testing.T) {
	t.Parallel()

	e := dlNew(t, nil)
	data := []byte("plugin archive bytes of aws-extra")
	rel := dlSeed(t, e, registry.KindPlugin, data)

	got, err := dlOpen(t, e, dlRequest(acme))
	if err != nil {
		t.Fatalf("open: %v", err)
	}

	if got.SHA256() != rel.Archives[0].SHA256 || got.Size() != int64(len(data)) ||
		got.Name() != registry.PluginArchiveName(dlName, dlVersion, dlPlatform) {
		t.Fatalf("archive = %q %s %d", got.Name(), got.SHA256(), got.Size())
	}

	if body := dlReadAll(t, got); !bytes.Equal(body, data) {
		t.Fatalf("body = %q, want %q", body, data)
	}

	checkSuccessEntry(t, dlOnlyEntry(t, e), rel)
}

// checkSuccessEntry checks the success entry of a download of rel.
func checkSuccessEntry(t *testing.T, en audit.Entry, rel registry.Release) {
	t.Helper()

	if en.Outcome != audit.OutcomeSuccess || en.Subject != subject || en.Namespace != acme ||
		en.Action != string(identity.ActionRegistryRead) || en.Version != dlVersion ||
		en.Kind != audit.KindToolOperation || en.Reason != "" {
		t.Fatalf("success entry = %+v", en)
	}

	if dlChange(en, "registry.plugin") != dlName || dlChange(en, "registry.platform") != dlPlatform ||
		dlChange(en, "registry.archiveSha256") != rel.Archives[0].SHA256 {
		t.Fatalf("success entry changes = %+v", en.Changes)
	}
}

func testDownloadProviderNotPlugin(t *testing.T) {
	t.Parallel()

	e := dlNew(t, nil)
	dlSeed(t, e, registry.KindProvider, []byte("zip bytes"))

	got, err := dlOpen(t, e, dlRequest(acme))

	dlNoBytes(t, got)

	if !errors.Is(err, registry.ErrNotFound) {
		t.Fatalf("open = %v, want ErrNotFound", err)
	}

	dlCheckDenied(t, dlOnlyEntry(t, e), "not-found")
}

func testDownloadKindCheck(t *testing.T) {
	t.Parallel()

	e := dlNew(t, nil)
	e.store.ignoreKind = true
	dlSeed(t, e, registry.KindProvider, []byte("zip bytes"))

	got, err := dlOpen(t, e, dlRequest(acme))

	dlNoBytes(t, got)

	if !errors.Is(err, registry.ErrNotFound) {
		t.Fatalf("open = %v, want ErrNotFound", err)
	}

	dlCheckDenied(t, dlOnlyEntry(t, e), "not-found")
}

func testDownloadPlatformLookup(t *testing.T) {
	t.Parallel()

	for _, p := range []struct{ os, arch string }{{"darwin", "amd64"}, {"linux", "arm64"}} {
		e := dlNew(t, nil)
		dlSeed(t, e, registry.KindPlugin, []byte("bytes"))

		req := dlRequest(acme)
		req.OS, req.Arch = p.os, p.arch

		got, err := dlOpen(t, e, req)

		dlNoBytes(t, got)

		if !errors.Is(err, registry.ErrNotFound) {
			t.Fatalf("open %s_%s = %v, want ErrNotFound", p.os, p.arch, err)
		}

		en := dlOnlyEntry(t, e)
		dlCheckDenied(t, en, "not-found")

		if dlChange(en, "registry.platform") != p.os+"_"+p.arch {
			t.Fatalf("entry changes = %+v", en.Changes)
		}
	}
}

func testDownloadUnknown(t *testing.T) {
	t.Parallel()

	e := dlNew(t, nil)
	dlSeed(t, e, registry.KindPlugin, []byte("bytes"))

	for _, mutate := range []func(*service.PluginRequest){
		func(r *service.PluginRequest) { r.Version = "9.9.9" },
		func(r *service.PluginRequest) { r.Name = "other" },
	} {
		req := dlRequest(acme)
		mutate(&req)

		if got, err := dlOpen(t, e, req); got != nil || !errors.Is(err, registry.ErrNotFound) {
			t.Fatalf("open %+v = %v, %v; want nil and ErrNotFound", req, got, err)
		}
	}

	if n := len(dlEntries(e)); n != 2 {
		t.Fatalf("entries = %d, want 2", n)
	}
}
