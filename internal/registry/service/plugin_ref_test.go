package service_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"sync/atomic"
	"testing"

	"opendustpan.org/opendustpan/internal/registry/service"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/registry"
)

// refBlobs is a blob store that answers every Get with data and counts the
// calls.
type refBlobs struct {
	blob.Store

	data []byte
	gets *atomic.Int32
}

func (b refBlobs) Get(context.Context, blob.Key) (io.ReadCloser, error) {
	b.gets.Add(1)

	return io.NopCloser(bytes.NewReader(b.data)), nil
}

// refEnv is a service over refBlobs, with the config it was built from.
type refEnv struct {
	svc  *service.Service
	cfg  service.Config
	aud  *memAudit
	gets *atomic.Int32
}

// newRefEnv returns a service whose blob store answers every Get with data.
// When auditErr is set, every audit append fails with it.
func newRefEnv(t *testing.T, data []byte, auditErr error) *refEnv {
	t.Helper()

	aud := newMemAudit()
	aud.err = auditErr
	gets := &atomic.Int32{}
	at := fixtureNow()

	store := newMemStore()
	rel := refRelease(refRequest(acme), data)
	store.releases[relKey(rel.Address, rel.Version)] = rel
	cfg := configAudit(store, refBlobs{Store: nil, data: data, gets: gets},
		nsStub{acme: namespaceOf(acme, namespace.NewID(), at)}, at,
		auditSinks{aud: aud, logger: slog.New(slog.DiscardHandler), onFail: func() {}})

	svc, err := service.New(cfg)
	if err != nil {
		t.Fatalf("new service: %v", err)
	}

	return &refEnv{svc: svc, cfg: cfg, aud: aud, gets: gets}
}

// refRequest returns the request of the plugin aws-extra 1.2.3 for linux amd64
// in ns.
func refRequest(ns namespace.Name) service.PluginRequest {
	return service.PluginRequest{Namespace: ns, Name: "aws-extra", Version: "1.2.3", OS: "linux", Arch: "amd64"}
}

// refRelease returns a plugin release of req with one archive of data.
func refRelease(req service.PluginRequest, data []byte) registry.Release {
	sum := sha256.Sum256(data)
	platform := req.OS + "_" + req.Arch

	return registry.Release{
		State:       registry.Published,
		PublishedAt: fixtureNow(),
		Address:     registry.Address{Namespace: req.Namespace, Kind: registry.KindPlugin, Name: req.Name, System: ""},
		Version:     req.Version, SumsFile: "", SumsSHA256: "", SignatureFile: "", SignatureSHA256: "",
		KeyFingerprint: "", PublishedBy: subject, Protocols: nil,
		Archives: []registry.Archive{{
			Platform: platform, FileName: registry.PluginArchiveName(req.Name, req.Version, platform),
			SHA256: hex.EncodeToString(sum[:]), Size: int64(len(data)), H1: "",
		}},
		Files: nil,
	}
}

// refNamespace returns the namespace record of name.
func refNamespace(name namespace.Name) namespace.Namespace {
	return namespaceOf(name, namespace.NewID(), fixtureNow())
}

// TestStreamPluginArchive_ForeignNamespaceRef checks the namespace guard of the
// stream: a reference whose download is in another namespace than its request
// opens no blob. It fails when the guard is removed.
func TestStreamPluginArchive_ForeignNamespaceRef(t *testing.T) {
	t.Parallel()

	data := []byte("archive bytes of acme")
	e := newRefEnv(t, data, nil)

	ref, err := service.MisroutedPluginRef(refNamespace(acme), refRelease(refRequest(acme), data),
		refRequest(acme), refRequest("beta"))
	if err != nil {
		t.Fatalf("new reference: %v", err)
	}

	got, err := e.svc.StreamPluginArchive(t.Context(), callerOf(subject), ref)
	if got != nil {
		t.Fatalf("a foreign reference returned an archive: %+v", got)
	}

	if !errors.Is(err, registry.ErrNotFound) {
		t.Fatalf("stream = %v, want ErrNotFound", err)
	}

	if n := e.gets.Load(); n != 0 {
		t.Fatalf("blob reads = %d, want 0", n)
	}
}

// TestStreamPluginArchive_SuccessAuditFails checks that a download whose
// success entry cannot be written returns no archive and errDownloadAudit. It
// fails when the audit check of the stream is removed.
func TestStreamPluginArchive_SuccessAuditFails(t *testing.T) {
	t.Parallel()

	data := []byte("archive bytes of acme")
	e := newRefEnv(t, data, errAuditDown)
	req := refRequest(acme)

	ref, err := service.NewPluginRef(refNamespace(acme), refRelease(req, data), req)
	if err != nil {
		t.Fatalf("new reference: %v", err)
	}

	got, err := e.svc.StreamPluginArchive(t.Context(), callerOf(subject), ref)
	if got != nil {
		t.Fatalf("a download with no success entry returned an archive: %+v", got)
	}

	if !errors.Is(err, service.ErrDownloadAudit) {
		t.Fatalf("stream = %v, want errDownloadAudit", err)
	}

	if n := e.gets.Load(); n != 1 {
		t.Fatalf("blob reads = %d, want 1: the check ran before the audit write", n)
	}
}

// TestStreamPluginArchive_StoredSizeOutOfLimit checks the stored-size guard of
// the stream: a download whose stored archive size is 0, or above the limit of
// an archive, reads no blob, returns ErrIntegrity and writes one denied entry.
// It fails when the guard is removed.
func TestStreamPluginArchive_StoredSizeOutOfLimit(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		size func(maxFile int64) int64
	}{
		{"guard: a stored size of 0", func(int64) int64 { return 0 }},
		{"guard: a stored size above the limit", func(maxFile int64) int64 { return maxFile + 1 }},
	}

	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			testStoredSizeOutOfLimit(t, tt.size)
		})
	}
}

// testStoredSizeOutOfLimit streams a download whose stored archive size is
// size(maxFile) and checks the refusal.
func testStoredSizeOutOfLimit(t *testing.T, size func(maxFile int64) int64) {
	t.Helper()

	data := []byte("archive bytes of acme")
	e := newRefEnv(t, data, nil)
	req := refRequest(acme)

	rel := refRelease(req, data)
	rel.Archives[0].Size = size(e.cfg.MaxArchiveBytes)

	ref, err := service.NewPluginRef(refNamespace(acme), rel, req)
	if err != nil {
		t.Fatalf("new reference: %v", err)
	}

	got, err := e.svc.StreamPluginArchive(t.Context(), callerOf(subject), ref)
	if got != nil {
		t.Fatalf("a download with a stored size out of the limit returned an archive: %+v", got)
	}

	if !errors.Is(err, service.ErrIntegrity) {
		t.Fatalf("stream = %v, want ErrIntegrity", err)
	}

	if n := e.gets.Load(); n != 0 {
		t.Fatalf("blob reads = %d, want 0", n)
	}

	e.aud.mu.Lock()
	entries := append([]audit.Entry(nil), e.aud.entries...)
	e.aud.mu.Unlock()

	if len(entries) != 1 {
		t.Fatalf("audit entries = %d, want 1: %+v", len(entries), entries)
	}

	if en := entries[0]; en.Outcome != audit.OutcomeDenied || en.Reason != "stored archive fails its checksum" {
		t.Fatalf("entry = %+v", en)
	}
}

// TestNewPluginDownload_Refuses checks the constructor of a download: it
// refuses a release of another kind, namespace, name or version, a namespace
// record of another namespace, and a release with no archive for the platform.
func TestNewPluginDownload_Refuses(t *testing.T) {
	t.Parallel()

	data := []byte("archive bytes")
	req := refRequest(acme)
	rec := refNamespace(acme)

	cases := []struct {
		name   string
		rec    namespace.Namespace
		mutate func(*registry.Release)
	}{
		{"guard: another kind", rec, func(r *registry.Release) { r.Address.Kind = registry.KindProvider }},
		{"guard: another namespace", rec, func(r *registry.Release) { r.Address.Namespace = "beta" }},
		{"guard: another name", rec, func(r *registry.Release) { r.Address.Name = "aws-other" }},
		{"guard: another version", rec, func(r *registry.Release) { r.Version = "1.2.4" }},
		{"guard: a namespace record of another namespace", refNamespace("beta"), func(*registry.Release) {}},
		{"guard: no archive for the platform", rec, func(r *registry.Release) {
			r.Archives[0].Platform = "darwin_arm64"
		}},
	}

	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			rel := refRelease(req, data)
			tt.mutate(&rel)

			ref, err := service.NewPluginRef(tt.rec, rel, req)
			if ref != (service.PluginRef{}) || !errors.Is(err, registry.ErrNotFound) {
				t.Fatalf("new download = %+v, %v, want ErrNotFound", ref, err)
			}
		})
	}

	ref, err := service.NewPluginRef(rec, refRelease(req, data), req)
	if err != nil || ref.Request() != req {
		t.Fatalf("new download of a valid release = %+v, %v", ref, err)
	}
}
