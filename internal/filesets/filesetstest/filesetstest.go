// Package filesetstest is the conformance suite of filesets.Store and of the
// vault over it.
package filesetstest

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/filesets"
	"opendustpan.org/opendustpan/internal/scopeaudit"
	"opendustpan.org/opendustpan/internal/source/fileset"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/backup/blobguard"
	"opendustpan.org/opendustpan/pkg/blob"
	blobfs "opendustpan.org/opendustpan/pkg/blob/fs"
	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/secret"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// Backend is what the suite needs from an adapter next to the port: the records
// that a file set writes to, and the writes that seed a unit.
type Backend interface {
	namespace.Store
	secret.KeyStore
	secret.ItemKeyIndex
	history.RedactionLog
	blobguard.Leases
	// List reads the audit entries of a namespace.
	List(ctx context.Context, ns namespace.Name, page audit.Page) (audit.Listing, error)
	CreateWorkspace(ctx context.Context, w workspace.Workspace, fence namespace.Fence) error
}

// Fixture is one empty adapter.
type Fixture struct {
	Backend Backend
	Store   filesets.Store
}

// Factory returns an empty adapter for one test.
type Factory func(t *testing.T) Fixture

const (
	tofu       = "opentofu"
	uploader   = "ada"
	mainFile   = "main.tf"
	planSecret = "password = \"hunter2\""
	unitOne    = "ws-one"
	unitTwo    = "ws-two"
)

func now() time.Time { return time.UnixMilli(1_700_000_000_000).UTC() }

// refusals counts the out-of-scope refusals.
type refusals struct{ n int }

func (r *refusals) RecordOutOfScope(context.Context, namespace.ID, string, scopeaudit.Where) error {
	r.n++

	return nil
}

func (*refusals) RecordMismatch(context.Context, namespace.ID, string) error { return nil }

func (*refusals) RecordInvalidRecord(context.Context, namespace.ID, string) error { return nil }

// world is an adapter with two namespaces, a blob store and a vault. The units
// unitOne and unitTwo are in acme, and "ws-other" is in other.
type world struct {
	filesets.Store

	b           Backend
	blobs       *blobfs.Store
	vault       *filesets.Vault
	purger      *filesets.Purger
	refused     *refusals
	sealer      filesets.ManifestSealer
	acme, other namespace.Namespace
}

func newWorld(t *testing.T, f Fixture) *world {
	t.Helper()

	w := &world{
		Store: f.Store, b: f.Backend, blobs: nil, vault: nil, purger: nil, refused: &refusals{n: 0},
		sealer: nil,
		acme:   newNamespace("acme"), other: newNamespace("other"),
	}

	for _, ns := range []namespace.Namespace{w.acme, w.other} {
		if err := f.Backend.CreateNamespace(t.Context(), ns); err != nil {
			t.Fatalf("create namespace: %v", err)
		}
	}

	seedWorkspace(t, f.Backend, w.acme, unitOne)
	seedWorkspace(t, f.Backend, w.acme, unitTwo)
	seedWorkspace(t, f.Backend, w.other, "ws-other")

	w.build(t)

	return w
}

func newNamespace(name namespace.Name) namespace.Namespace {
	return namespace.Namespace{
		CreatedAt: now(), ID: namespace.NewID(), Name: name, PrimaryInstallation: "local",
		Overrides: namespace.Overrides{Forced: false, Unlocked: false}, FailoverVersion: 1,
	}
}

func seedWorkspace(t *testing.T, b Backend, ns namespace.Namespace, id workspace.ID) {
	t.Helper()

	err := b.CreateWorkspace(t.Context(), workspace.Workspace{
		NamespaceID: ns.ID, CreatedAt: now(), UpdatedAt: now(), LastRelease: workspace.NoRelease(),
		Lock:         workspace.Lock{TokenID: "", JobID: "", LockedAt: time.Time{}, ID: "", Holder: "", Reason: ""},
		InCollection: false, Overrides: namespace.Overrides{Forced: false, Unlocked: false},
		Origin: identity.StateOrigin{Job: "", Commit: ""},
		ID:     id, Ref: workspace.Ref{Namespace: ns.Name, Name: workspace.Name(id)}, Revision: 1,
	}, ns.Fence())
	if err != nil {
		t.Fatalf("create workspace %s: %v", id, err)
	}
}

// build makes the blob store, the vault and the purger.
func (w *world) build(t *testing.T) {
	t.Helper()

	blobs, err := blobfs.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open blob store: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := blobs.Close(); closeErr != nil {
			t.Errorf("close blob store: %v", closeErr)
		}
	})

	w.blobs = blobs
	w.vault = w.vaultOver(t, blobs, w.Store)

	w.purger, err = filesets.NewPurger(filesets.PurgerConfig{
		Blobs: blobs, Refusals: w.refused, Guard: w.b, Now: time.Now, Logger: discard(), OnWait: nil,
	})
	if err != nil {
		t.Fatalf("purger: %v", err)
	}
}

// vaultOver returns a vault over the given blob store and store of records.
func (w *world) vaultOver(t *testing.T, blobs blob.Store, s filesets.Store) *filesets.Vault {
	t.Helper()

	wrapper, err := secret.NewBuiltinWrapper(bytes.Repeat([]byte{7}, 32))
	if err != nil {
		t.Fatalf("wrapper: %v", err)
	}

	keys, err := secret.NewItemKeyBlobs(w.blobs, w.refused, w.refused)
	if err != nil {
		t.Fatalf("item key blobs: %v", err)
	}

	items, err := secret.NewItemKeySealer(secret.ItemSealerConfig{
		Index: w.b, Blobs: keys, Wrapper: wrapper, Namespaces: w.b, Now: time.Now,
	})
	if err != nil {
		t.Fatalf("item sealer: %v", err)
	}

	sealer := w.sealer
	if sealer == nil {
		sealer = w.manifests(t, wrapper)
	}

	v, err := filesets.NewVault(filesets.VaultConfig{
		Store: s, Blobs: blobs, Refusals: w.refused, Items: items, Manifests: sealer,
		Namespaces: w.b, Now: now,
	})
	if err != nil {
		t.Fatalf("vault: %v", err)
	}

	return v
}

// manifests returns the service that seals the manifests.
func (w *world) manifests(t *testing.T, wrapper secret.Wrapper) *secret.Service {
	t.Helper()

	namespaces, err := namespace.NewService(namespace.Config{Store: w.b, Now: nil, Installation: "local"})
	if err != nil {
		t.Fatalf("namespace service: %v", err)
	}

	svc, err := secret.NewService(secret.Config{
		Keys: w.b, Wrapper: wrapper, Namespaces: namespaces, Now: time.Now, MaxBatchBytes: 0,
	})
	if err != nil {
		t.Fatalf("secret service: %v", err)
	}

	return svc
}

func (w *world) unit(id string) history.Unit {
	return history.Unit{Namespace: w.acme.Name, Tool: tofu, ID: id}
}

// upload is a converted file set with its plain tar file.
type upload struct {
	set *fileset.Set
	tar []byte
}

// convert returns the file set of one file with the body.
func convert(t *testing.T, body string) upload {
	t.Helper()

	return convertAs(t, body, "1")
}

// convertAs is convert with the version of the producer. Two versions give two
// digests and one tar file.
func convertAs(t *testing.T, body, version string) upload {
	t.Helper()

	var in, out bytes.Buffer

	zip := gzip.NewWriter(&in)
	w := tar.NewWriter(zip)
	hdr := &tar.Header{Typeflag: tar.TypeReg, Name: mainFile, Mode: 0o644, Size: int64(len(body))}

	if err := w.WriteHeader(hdr); err != nil {
		t.Fatalf("write header: %v", err)
	}

	if _, err := io.WriteString(w, body); err != nil {
		t.Fatalf("write body: %v", err)
	}

	if err := errors.Join(w.Close(), zip.Close()); err != nil {
		t.Fatalf("close the archive: %v", err)
	}

	spool, err := os.CreateTemp(t.TempDir(), "spool")
	if err != nil {
		t.Fatalf("spool: %v", err)
	}

	defer func() {
		if closeErr := spool.Close(); closeErr != nil {
			t.Errorf("close spool: %v", closeErr)
		}
	}()

	set, err := fileset.Convert(
		&in,
		spool,
		&out,
		fileset.Producer{Name: "test", Version: version},
		fileset.DefaultLimits(),
	)
	if err != nil {
		t.Fatalf("convert: %v", err)
	}

	return upload{set: set, tar: out.Bytes()}
}

func (u upload) put(unit history.Unit) filesets.Put {
	return filesets.Put{Set: u.set, Tar: bytes.NewReader(u.tar), Unit: unit, By: uploader}
}

func (w *world) mustPut(t *testing.T, unit history.Unit, u upload) filesets.Record {
	t.Helper()

	rec, err := w.vault.Put(t.Context(), u.put(unit), w.acme.Fence())
	if err != nil {
		t.Fatalf("put file set: %v", err)
	}

	return rec
}

// read opens a file set and returns the bytes of its tar file.
func (w *world) read(ctx context.Context, ref filesets.Ref) ([]byte, error) {
	_, r, err := w.vault.Open(ctx, ref, fileset.DefaultLimits())
	if err != nil {
		return nil, err
	}

	raw, err := io.ReadAll(r)

	return raw, errors.Join(err, r.Close())
}

// key returns the whole blob key of the tar file of rec, in acme.
func (w *world) key(t *testing.T, rec filesets.Record) blob.Key {
	t.Helper()

	rel, err := filesets.BlobKey(rec.Ref, rec.Stored.Attempt)
	if err != nil {
		t.Fatalf("blob key: %v", err)
	}

	return blob.Key("namespaces/" + w.acme.ID.String() + "/" + rel.String())
}

func isTar(key string) bool { return strings.Contains(key, "/file-sets/") }

// tarKeys returns the keys of every stored tar file.
func (w *world) tarKeys(t *testing.T) []string {
	t.Helper()

	var keys []string

	for _, ns := range []namespace.Namespace{w.acme, w.other} {
		err := blob.WalkPages(t.Context(), w.blobs, "namespaces/"+ns.ID.String()+"/", func(page []blob.Object) error {
			for i := range page {
				if key := page[i].Key.String(); isTar(key) {
					keys = append(keys, key)
				}
			}

			return nil
		})
		if err != nil {
			t.Fatalf("list blobs: %v", err)
		}
	}

	return keys
}

func (w *world) raw(t *testing.T, key blob.Key) []byte {
	t.Helper()

	r, err := w.blobs.Get(t.Context(), key)
	if err != nil {
		t.Fatalf("read blob: %v", err)
	}

	raw, err := io.ReadAll(r)
	if err = errors.Join(err, r.Close()); err != nil {
		t.Fatalf("read blob: %v", err)
	}

	if len(raw) == 0 {
		t.Fatalf("blob %s is empty", key)
	}

	return raw
}

func wantErr(t *testing.T, what string, err, want error) {
	t.Helper()

	if !errors.Is(err, want) {
		t.Errorf("%s: %v, want %v", what, err, want)
	}
}

func discard() *slog.Logger { return slog.New(slog.DiscardHandler) }
