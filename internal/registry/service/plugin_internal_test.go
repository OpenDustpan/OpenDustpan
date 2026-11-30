package service

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/registry"
)

// errAuditDown is the failure of the audit store of these tests.
var errAuditDown = errors.New("audit store is down")

// internalBlobs is a blob store that answers every Get with data and counts
// the calls.
type internalBlobs struct {
	blob.Store

	data []byte
	gets *atomic.Int32
}

func (b internalBlobs) Get(context.Context, blob.Key) (io.ReadCloser, error) {
	b.gets.Add(1)

	return io.NopCloser(bytes.NewReader(b.data)), nil
}

// internalAudit is an audit store that fails each append when fail is set.
type internalAudit struct{ fail bool }

func (a internalAudit) Append(_ context.Context, _ namespace.Fence, e audit.Entry) (audit.Entry, error) {
	if a.fail {
		return audit.Entry{}, errAuditDown
	}

	return e, nil
}

// recordingAudit is an audit store that keeps each appended entry.
type recordingAudit struct {
	mu      sync.Mutex
	entries []audit.Entry
}

func (a *recordingAudit) Append(_ context.Context, _ namespace.Fence, e audit.Entry) (audit.Entry, error) {
	a.mu.Lock()
	defer a.mu.Unlock()

	a.entries = append(a.entries, e)

	return e, nil
}

// all returns a copy of the appended entries.
func (a *recordingAudit) all() []audit.Entry {
	a.mu.Lock()
	defer a.mu.Unlock()

	return append([]audit.Entry(nil), a.entries...)
}

// allowAll is an authorizer that allows each action.
type allowAll struct{}

func (allowAll) Authorize(context.Context, identity.Principal, identity.Action, identity.Object) error {
	return nil
}

// internalNamespace returns the namespace record of name.
func internalNamespace(name namespace.Name) namespace.Namespace {
	return namespace.Namespace{
		CreatedAt: time.Date(2026, 10, 21, 9, 0, 0, 0, time.UTC), ID: namespace.NewID(), Name: name,
		PrimaryInstallation: "eu-west", FailoverVersion: 1,
		Overrides: namespace.Overrides{Forced: false, Unlocked: false},
	}
}

// internalServer is an installation-scope audit store that keeps nothing.
type internalServer struct{}

func (internalServer) AppendServer(_ context.Context, e audit.Entry) (audit.Entry, error) {
	return e, nil
}

// internalService returns a service over blobs and aud. The other ports are
// never called by the tests of this file.
func internalService(t *testing.T, blobs blob.Store, aud Auditor) *Service {
	t.Helper()

	s, err := New(Config{
		Store: struct{ registry.Store }{nil}, Keys: struct{ registry.KeyStore }{nil},
		Verifier: struct{ registry.SignatureVerifier }{nil}, Inspector: struct{ registry.KeyInspector }{nil},
		Blobs: blobs, Namespaces: struct{ Namespaces }{nil}, Authorizer: allowAll{}, Audit: aud,
		ServerAudit: internalServer{}, DenialLimiter: nil,
		Logger: slog.New(slog.DiscardHandler), OnAuditFailure: func() {}, Now: nil,
		MaxArchiveBytes: 0, MaxReleaseBytes: 0, MaxModuleArchiveBytes: 0,
	})
	if err != nil {
		t.Fatalf("new service: %v", err)
	}

	return s
}

// internalCaller returns a caller with a subject.
func internalCaller() *Caller {
	var c Caller

	c.Principal.Subject = "user:ada"

	return &c
}

// internalRequest returns the request of the plugin aws-extra 1.2.3 for
// linux amd64 in ns.
func internalRequest(ns namespace.Name) PluginRequest {
	return PluginRequest{Namespace: ns, Name: "aws-extra", Version: "1.2.3", OS: "linux", Arch: "amd64"}
}

// internalRelease returns a plugin release of req with one archive of data.
func internalRelease(req PluginRequest, data []byte) registry.Release {
	sum := sha256.Sum256(data)

	return registry.Release{
		PublishedAt: time.Date(2026, 10, 21, 9, 0, 0, 0, time.UTC),
		Address:     registry.Address{Namespace: req.Namespace, Kind: registry.KindPlugin, Name: req.Name, System: ""},
		Version:     req.Version, SumsFile: "", SumsSHA256: "", SignatureFile: "", SignatureSHA256: "",
		KeyFingerprint: "", PublishedBy: "user:ada", Protocols: nil,
		Archives: []registry.Archive{{
			Platform: req.platform(), FileName: registry.PluginArchiveName(req.Name, req.Version, req.platform()),
			SHA256: hex.EncodeToString(sum[:]), Size: int64(len(data)), H1: "",
		}},
		Files: nil,
	}
}

// TestStreamPluginArchive_ForeignNamespaceRef checks the namespace guard of the
// stream: a reference whose download is in another namespace than its request
// opens no blob. It fails when the guard is removed.
func TestStreamPluginArchive_ForeignNamespaceRef(t *testing.T) {
	t.Parallel()

	data := []byte("archive bytes of acme")
	gets := &atomic.Int32{}
	s := internalService(t, internalBlobs{Store: nil, data: data, gets: gets}, internalAudit{fail: false})

	acme := internalNamespace("acme")
	dl, err := newPluginDownload(acme, internalRelease(internalRequest("acme"), data), internalRequest("acme"))
	if err != nil {
		t.Fatalf("new download: %v", err)
	}

	ref := PluginRef{req: internalRequest("beta"), dl: dl}

	got, err := s.StreamPluginArchive(context.Background(), internalCaller(), ref)
	if got != nil {
		t.Fatalf("a foreign reference returned an archive: %+v", got)
	}

	if !errors.Is(err, registry.ErrNotFound) {
		t.Fatalf("stream = %v, want ErrNotFound", err)
	}

	if n := gets.Load(); n != 0 {
		t.Fatalf("blob reads = %d, want 0", n)
	}
}

// TestStreamPluginArchive_SuccessAuditFails checks that a download whose
// success entry cannot be written returns no archive and errDownloadAudit. It
// fails when the audit check of the stream is removed.
func TestStreamPluginArchive_SuccessAuditFails(t *testing.T) {
	t.Parallel()

	data := []byte("archive bytes of acme")
	gets := &atomic.Int32{}
	s := internalService(t, internalBlobs{Store: nil, data: data, gets: gets}, internalAudit{fail: true})

	req := internalRequest("acme")

	dl, err := newPluginDownload(internalNamespace("acme"), internalRelease(req, data), req)
	if err != nil {
		t.Fatalf("new download: %v", err)
	}

	got, err := s.StreamPluginArchive(context.Background(), internalCaller(), PluginRef{req: req, dl: dl})
	if got != nil {
		t.Fatalf("a download with no success entry returned an archive: %+v", got)
	}

	if !errors.Is(err, errDownloadAudit) {
		t.Fatalf("stream = %v, want errDownloadAudit", err)
	}

	if n := gets.Load(); n != 1 {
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
	gets := &atomic.Int32{}
	aud := &recordingAudit{mu: sync.Mutex{}, entries: nil}
	s := internalService(t, internalBlobs{Store: nil, data: data, gets: gets}, aud)

	req := internalRequest("acme")

	dl, err := newPluginDownload(internalNamespace("acme"), internalRelease(req, data), req)
	if err != nil {
		t.Fatalf("new download: %v", err)
	}

	dl.archive.Size = size(s.maxFile)

	got, err := s.StreamPluginArchive(t.Context(), internalCaller(), PluginRef{req: req, dl: dl})
	if got != nil {
		t.Fatalf("a download with a stored size out of the limit returned an archive: %+v", got)
	}

	if !errors.Is(err, ErrIntegrity) {
		t.Fatalf("stream = %v, want ErrIntegrity", err)
	}

	if n := gets.Load(); n != 0 {
		t.Fatalf("blob reads = %d, want 0", n)
	}

	entries := aud.all()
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
	req := internalRequest("acme")
	acme := internalNamespace("acme")

	cases := []struct {
		name   string
		rec    namespace.Namespace
		mutate func(*registry.Release)
	}{
		{"guard: another kind", acme, func(r *registry.Release) { r.Address.Kind = registry.KindProvider }},
		{"guard: another namespace", acme, func(r *registry.Release) { r.Address.Namespace = "beta" }},
		{"guard: another name", acme, func(r *registry.Release) { r.Address.Name = "aws-other" }},
		{"guard: another version", acme, func(r *registry.Release) { r.Version = "1.2.4" }},
		{"guard: a namespace record of another namespace", internalNamespace("beta"), func(*registry.Release) {}},
		{"guard: no archive for the platform", acme, func(r *registry.Release) {
			r.Archives[0].Platform = "darwin_arm64"
		}},
	}

	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			rel := internalRelease(req, data)
			tt.mutate(&rel)

			dl, err := newPluginDownload(tt.rec, rel, req)
			if dl != nil || !errors.Is(err, registry.ErrNotFound) {
				t.Fatalf("new download = %+v, %v, want ErrNotFound", dl, err)
			}
		})
	}

	dl, err := newPluginDownload(acme, internalRelease(req, data), req)
	if err != nil || dl == nil || dl.rec.ID != acme.ID || dl.version != req.Version {
		t.Fatalf("new download of a valid release = %+v, %v", dl, err)
	}
}
