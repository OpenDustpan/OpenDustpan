package storetest

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"maps"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/registry"
	"opendustpan.org/opendustpan/pkg/registry/registrytest"
)

// The blobs are intact so the backup can verify them. The file flags record
// earlier download failures and must survive the restore independently.
func testProviderFlagBackup(t *testing.T, newRig StoredBlobBackupFactory) {
	t.Helper()
	ctx := t.Context()
	in := newStoredBlobInput(t)
	src := newRig(t, in)
	ns := newNamespace(t, src.Keys, "acme")
	makeDataKey(t, src, ns, in.Key)
	rel := seedFlaggedProvider(t, src, ns)
	id := backup.ID(ident.NewID("bkp-"))
	if _, err := src.Backups.Run(ctx, id); err != nil {
		t.Fatalf("back up provider: %v", err)
	}
	dst := newRig(t, in)
	restoreID := backup.RestoreID(ident.NewID("rst-"))
	if err := dst.Restores.Start(ctx, restoreID, restoreRequest(id)); err != nil {
		t.Fatalf("restore provider: %v", err)
	}
	waitItemKeyRestore(t, dst.Restores, restoreID)
	got, err := dst.Registry.Get(ctx, rel.Address, rel.Version)
	if err != nil || got.State != registry.Published || !got.SameContent(rel) {
		t.Fatalf("restored release: %v, %v", got, err)
	}
	rows, err := dst.Registry.ListUnflagged(ctx, rel.Address)
	if err != nil || len(rows) != 1 || rows[0].Version != "2.0.0" {
		t.Fatalf("unflagged versions: %v, %v", rows, err)
	}
	checkRestoredProviderFlags(t, dst, rel)
}

func seedFlaggedProvider(t *testing.T, rig *StoredBlobBackupRig, ns namespace.Namespace) registry.Release {
	t.Helper()
	ctx := t.Context()
	keys, ok := rig.Keys.(interface{ RegistryKeys() registry.KeyStore })
	if !ok {
		t.Fatal("the store has no registry key store")
	}
	key := registry.KeyRecord{
		Namespace: ns.Name, AddedAt: now(), AddedBy: "admin",
		Key: registry.TrustedKey{
			Fingerprint: strings.Repeat("AB", 20),
			Armored:     []byte("-----BEGIN PGP PUBLIC KEY BLOCK-----\nfixture\n-----END PGP PUBLIC KEY BLOCK-----\n"),
		},
	}
	if err := keys.RegistryKeys().AddKey(ctx, key, ns.Fence(), gateEntry(ns.Name, "registry:manage-keys")); err != nil {
		t.Fatal(err)
	}
	archive := storeProviderFile(t, rig, ns, "archive")
	sums := storeProviderFile(t, rig, ns, "checksums")
	signature := storeProviderFile(t, rig, ns, "signature")
	rel := registry.Release{
		State:       registry.Published,
		PublishedAt: now(),
		PublishedBy: "admin",
		Address: registry.Address{
			Namespace: ns.Name,
			Kind:      registry.KindProvider,
			Name:      "payments",
			System:    "",
		},
		Version:         "1.0.0",
		Protocols:       []string{"5.0"},
		KeyFingerprint:  key.Key.Fingerprint,
		SumsFile:        "SHA256SUMS",
		SumsSHA256:      sums.SHA256,
		SignatureFile:   "SHA256SUMS.sig",
		SignatureSHA256: signature.SHA256,
		Archives: []registry.Archive{
			{Platform: "linux_amd64", FileName: "payments.zip", SHA256: archive.SHA256, Size: archive.Size, H1: ""},
		},
		Files: []registry.StoredFile{archive, sums, signature},
	}
	healthy := rel
	healthy.Version = "2.0.0"
	for _, release := range []*registry.Release{&rel, &healthy} {
		entry := gateEntry(ns.Name, "registry:publish")
		if err := registrytest.PublishHeld(ctx, rig.Registry, *release, ns.Fence(), entry); err != nil {
			t.Fatal(err)
		}
	}
	for _, sum := range []string{rel.SumsSHA256, rel.SignatureSHA256} {
		e := gateEntry(ns.Name, "registry:read")
		e.Subject = "registry-integrity-check"
		e.Object = rel.Address.Label() + "@" + rel.Version
		ref := registry.FileRef{Address: rel.Address, Version: rel.Version, SHA256: sum}
		if err := rig.Registry.FlagProviderFile(ctx, ref, ns.Fence(), e); err != nil {
			t.Fatal(err)
		}
	}
	return rel
}

func storeProviderFile(
	t *testing.T,
	rig *StoredBlobBackupRig,
	ns namespace.Namespace,
	body string,
) registry.StoredFile {
	t.Helper()
	digest, err := blob.DigestOf(strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(body))
	hash := hex.EncodeToString(sum[:])
	key, err := registry.BlobKey(ns.ID, hash)
	if err != nil {
		t.Fatal(err)
	}
	if err = rig.Recorder.Blobs.Put(t.Context(), key, strings.NewReader(body)); err != nil {
		t.Fatal(err)
	}
	return registry.StoredFile{SHA256: hash, Size: digest.Size, MD5: hex.EncodeToString(digest.MD5[:])}
}

// Re-export the restored rows to check the exact set of failed digests.
func checkRestoredProviderFlags(t *testing.T, rig *StoredBlobBackupRig, rel registry.Release) {
	t.Helper()
	exporter, ok := rig.Keys.(backup.PortableExporter)
	if !ok {
		t.Fatal("the restored store has no portable exporter")
	}
	sink, _, _ := exportPortable(t, exporter)
	path := backup.PortablePath("registry_releases")
	rows := readPortableLines(t, path, sink.files[path].Bytes())
	row := findPortableRow(t, rows, "version", rel.Version)
	raw, ok := row["corrupt_files"].(string)
	if !ok {
		t.Fatal("missing corrupt_files in the restored release")
	}
	var got map[string]int
	if err := json.Unmarshal([]byte(raw), &got); err != nil {
		t.Fatal(err)
	}
	want := map[string]int{rel.SumsSHA256: 1, rel.SignatureSHA256: 1}
	if !maps.Equal(got, want) {
		t.Fatalf("restored file flags: got %v, want %v", got, want)
	}
}
