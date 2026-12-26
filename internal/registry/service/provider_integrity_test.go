package service_test

import (
	"context"
	"errors"
	"io"
	"testing"

	"opendustpan.org/opendustpan/internal/registry/service"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/registry"
)

func TestProviderFileIntegrity(t *testing.T) {
	t.Parallel()
	for _, content := range []string{"archive", "sums", "sig"} {
		t.Run(content, func(t *testing.T) {
			t.Parallel()
			e := dlNew(t, nil)
			rel := dlSeed(t, e, registry.KindProvider, []byte("archive"))
			sum := hashOf([]byte(content))
			if content != "archive" {
				dlPutBlob(t, e, acme, sum, []byte(content))
			}
			requireListedProvider(t, e, rel)
			readProviderFile(t, e, rel, content)
			dlDropBlob(t, e, acme, sum)
			dlPutBlob(t, e, acme, sum, []byte("X"+content[1:]))
			requireDamagedFile(t, e, rel, sum)
			requireExcludedProvider(t, e, rel)
			requireFlaggedRelease(t, e, rel, sum)
		})
	}
}

// requireFlaggedRelease checks a release after the server flagged its file
// sum: every file is refused, the release is not servable, the flag shows,
// and the audit log holds the flag entry and the two denials.
func requireFlaggedRelease(t *testing.T, e *dlEnv, rel registry.Release, sum string) {
	t.Helper()
	// Every file of the flagged release is refused, also the intact ones and
	// the damaged one again.
	for _, file := range []string{"archive", "sums", "sig"} {
		requireFlaggedFile(t, e, rel, hashOf([]byte(file)))
	}
	_, err := e.svc.ServableRelease(t.Context(), acme, rel.Address.Name, rel.Version, "")
	if !errors.Is(err, registry.ErrFileCorrupt) {
		t.Fatalf("servable release of a flagged version: %v", err)
	}
	flags, err := e.svc.ProviderFileFlags(t.Context(), acme, rel.Address.Name, rel.Version)
	if err != nil || len(flags) != 1 || flags[0] != sum {
		t.Fatalf("flags: %v, %v", flags, err)
	}
	requireFlagEntry(t, e, rel, sum)
	entries := namespaceEntries(e.aud)
	if len(entries) != 2 {
		t.Fatalf("got %d entries, want the checksum denial and one rate-limited flag denial", len(entries))
	}
	checkEntry(t, entries[0], identity.ActionRegistryRead, audit.OutcomeDenied,
		"stored provider file fails its checksum")
	checkEntry(t, entries[1], identity.ActionRegistryRead, audit.OutcomeDenied,
		"provider release has a file that failed its checksum")
	for i := range entries {
		if entries[i].Subject != "registry-file-url" || entries[i].Namespace != acme ||
			entries[i].Version != rel.Version {
			t.Fatalf("wrong audit identity or scope: %+v", entries[i])
		}
	}
}

func requireListedProvider(t *testing.T, e *dlEnv, rel registry.Release) {
	t.Helper()
	var key registry.KeyRecord
	key.Key.Fingerprint = rel.KeyFingerprint
	e.store.keys[acme] = []registry.KeyRecord{key}
	if rows, err := e.svc.MirrorIndex(t.Context(), acme, rel.Address.Name); err != nil || len(rows) != 1 {
		t.Fatalf("before damage: %v, %v", rows, err)
	}
}

func requireExcludedProvider(t *testing.T, e *dlEnv, rel registry.Release) {
	t.Helper()
	rows, err := e.svc.ServableReleases(t.Context(), acme, rel.Address.Name, "")
	if !errors.Is(err, registry.ErrNotFound) || len(rows) != 0 {
		t.Fatalf("provider index: %v, %v", rows, err)
	}
	rows, err = e.svc.MirrorIndex(t.Context(), acme, rel.Address.Name)
	if !errors.Is(err, registry.ErrNotFound) || len(rows) != 0 {
		t.Fatalf("mirror index: %v, %v", rows, err)
	}
}

func readProviderFile(t *testing.T, e *dlEnv, rel registry.Release, want string) {
	t.Helper()
	_, body, err := e.svc.OpenFile(t.Context(), acme, rel.Address.Name, rel.Version, hashOf([]byte(want)))
	if err != nil {
		t.Fatal(err)
	}
	defer closeQuietly(body)
	got, err := io.ReadAll(body)
	if err != nil || string(got) != want {
		t.Fatalf("read %q: got %q, %v", want, got, err)
	}
}

func TestProviderFileSize(t *testing.T) {
	t.Parallel()
	e := dlNew(t, nil)
	rel := dlSeed(t, e, registry.KindProvider, []byte("archive"))
	for _, size := range []int64{0, 6, 8} {
		dlResize(e, rel, size)
		e.store.clearFlags()
		_, body, err := e.svc.OpenFile(t.Context(), acme, rel.Address.Name, rel.Version, hashOf([]byte("archive")))
		if body != nil {
			closeQuietly(body)
			t.Fatalf("opened archive with stored size %d", size)
		}
		if !errors.Is(err, service.ErrIntegrity) {
			t.Fatalf("size %d: %v", size, err)
		}
	}
}

func TestProviderFileCapacity(t *testing.T) {
	t.Parallel()
	e := dlNew(t, nil)
	rel := dlSeed(t, e, registry.KindProvider, []byte("archive"))
	open := func() (io.ReadCloser, error) {
		_, body, err := e.svc.OpenFile(t.Context(), acme, rel.Address.Name, rel.Version, hashOf([]byte("archive")))
		return body, err
	}
	held := make([]io.ReadCloser, 0, service.DefaultMaxPluginSpools)
	for range service.DefaultMaxPluginSpools {
		body, err := open()
		if err != nil {
			t.Fatal(err)
		}
		held = append(held, body)
	}
	body, err := open()
	for _, r := range held {
		closeQuietly(r)
	}
	if body != nil {
		closeQuietly(body)
		t.Fatal("unbounded provider downloads")
	}
	if !errors.Is(err, registry.ErrSpoolsBusy) {
		t.Fatalf("full: %v", err)
	}
	readProviderFile(t, e, rel, "archive")
}

func requireDamagedFile(t *testing.T, e *dlEnv, rel registry.Release, sum string) {
	t.Helper()

	_, body, err := e.svc.OpenFile(t.Context(), acme, rel.Address.Name, rel.Version, sum)
	if body != nil {
		closeQuietly(body)
		t.Fatal("returned a reader for a damaged file")
	}
	if !errors.Is(err, service.ErrIntegrity) {
		t.Fatalf("open damaged file: %v", err)
	}
}

// requireFlaggedFile checks that OpenFile refuses the file sum of the flagged
// release rel before it opens a blob.
func requireFlaggedFile(t *testing.T, e *dlEnv, rel registry.Release, sum string) {
	t.Helper()

	_, body, err := e.svc.OpenFile(t.Context(), acme, rel.Address.Name, rel.Version, sum)
	if body != nil {
		closeQuietly(body)
		t.Fatal("returned a reader for a file of a flagged release")
	}
	if !errors.Is(err, registry.ErrFileCorrupt) {
		t.Fatalf("open file of a flagged release: %v", err)
	}
}

// onlyFlagEntry returns the one flag entry of audits.
func onlyFlagEntry(t *testing.T, audits []audit.Entry) *audit.Entry {
	t.Helper()
	var flags []*audit.Entry
	for i := range audits {
		if audits[i].Subject == "registry-integrity-check" {
			flags = append(flags, &audits[i])
		}
	}
	if len(flags) != 1 {
		t.Fatalf("got %d flag entries, want 1", len(flags))
	}
	return flags[0]
}

// requireFlagEntry checks the one store entry of the flag of sum: the server
// is the actor, and the entry names the reason and the digest.
func requireFlagEntry(t *testing.T, e *dlEnv, rel registry.Release, sum string) {
	t.Helper()

	e.store.mu.Lock()
	defer e.store.mu.Unlock()

	f := onlyFlagEntry(t, e.store.audits)
	if f.Namespace != acme || f.Object != rel.Address.Label()+"@"+rel.Version || f.Version != rel.Version {
		t.Fatalf("flag entry scope: %+v", f)
	}
	if f.Kind != audit.KindChange || f.Outcome != audit.OutcomeSuccess ||
		f.Reason != "digest mismatch: the server flagged the provider file" {
		t.Fatalf("flag entry kind or reason: %+v", f)
	}
	if len(f.Changes) != 1 || f.Changes[0].Key != "registry.corruptFile" || f.Changes[0].New != sum {
		t.Fatalf("flag entry change: %+v", f.Changes)
	}
}

// TestProviderFlagAfterCancel checks that the server flags a damaged file also
// when the client cancels the request before the flag write.
func TestProviderFlagAfterCancel(t *testing.T) {
	t.Parallel()
	e := dlNew(t, nil)
	rel := dlSeed(t, e, registry.KindProvider, []byte("archive"))
	sum := hashOf([]byte("archive"))
	dlDropBlob(t, e, acme, sum)
	dlPutBlob(t, e, acme, sum, []byte("Xrchive"))

	// The client goes away after the server read the damaged bytes and
	// before the flag write.
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	e.store.mu.Lock()
	e.store.beforeFlag = cancel
	e.store.mu.Unlock()
	_, body, err := e.svc.OpenFile(ctx, acme, rel.Address.Name, rel.Version, sum)
	if body != nil {
		closeQuietly(body)
		t.Fatal("served a damaged file")
	}
	if !errors.Is(err, service.ErrIntegrity) {
		t.Fatalf("open: %v, want ErrIntegrity", err)
	}
	flags, err := e.svc.ProviderFileFlags(t.Context(), acme, rel.Address.Name, rel.Version)
	if err != nil || len(flags) != 1 || flags[0] != sum {
		t.Fatalf("flags after a canceled request: %v, %v", flags, err)
	}
}

// errBadFlagRow is the answer of the fake store to a read of the file flags.
var errBadFlagRow = errors.New("decode the provider file flags: bad row")

// TestProviderFlagsUnreadable checks that a file flag that the store cannot
// read refuses the file and the download (fail closed).
func TestProviderFlagsUnreadable(t *testing.T) {
	t.Parallel()
	e := dlNew(t, nil)
	rel := dlSeed(t, e, registry.KindProvider, []byte("archive"))
	e.store.mu.Lock()
	e.store.flagsErr = errBadFlagRow
	e.store.mu.Unlock()

	_, body, err := e.svc.OpenFile(t.Context(), acme, rel.Address.Name, rel.Version, hashOf([]byte("archive")))
	if body != nil {
		closeQuietly(body)
		t.Fatal("served a file with unreadable flags")
	}
	if err == nil || errors.Is(err, registry.ErrNotFound) {
		t.Fatalf("open: %v, want an internal error", err)
	}
	if _, err = e.svc.ServableRelease(t.Context(), acme, rel.Address.Name, rel.Version, ""); err == nil {
		t.Fatal("servable release with unreadable flags")
	}
	entries := namespaceEntries(e.aud)
	if len(entries) != 1 {
		t.Fatalf("got %d entries, want 1", len(entries))
	}
	checkEntry(t, entries[0], identity.ActionRegistryRead, audit.OutcomeFailure, "provider file flags cannot be read")
}
