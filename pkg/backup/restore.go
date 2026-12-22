package backup

import (
	"bytes"
	"context"
	"crypto/md5" //nolint:gosec // The manifest records MD5 per ADR 30, for integrity, not security.
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"slices"

	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/secret"
)

// KeyPeeker reads one wrapped data key, or one item key record, from the table
// files of a backup without loading it into a store. The server-side restore check calls it on
// the SQL part to prove that the key-encryption key opens the backup before it
// writes anything (ADR 30 decision 7, ADR 42 decision 8). Each store adapter
// delegates to the codec of its tables.
type KeyPeeker interface {
	// PeekPortableKey returns one data key wrapped by wrapperID from the table
	// file of secret_keys. It returns ErrCorrupt when the file holds no key of
	// wrapperID; ErrNoDataKey, which wraps ErrCorrupt, lets the restore check
	// look for the key in the installation keys.
	PeekPortableKey(
		ctx context.Context,
		open PortableOpener,
		file PortableFile,
		wrapperID string,
	) (secret.WrappedKey, error)
	// VisitPortableItemKeys calls visit for each item key record of wrapperID
	// that is not shredded, in the order of the file, with the ID of its
	// namespace. The restore check opens one of them when the backup holds no
	// data key of wrapperID. It returns ErrCorrupt for a bad file or a record
	// that is not valid, also when visit already saw other records, and nil
	// when files hold no record of wrapperID.
	VisitPortableItemKeys(
		ctx context.Context,
		open PortableOpener,
		files []PortableFile,
		wrapperID string,
		visit ItemKeyVisitor,
	) error
}

// ItemKeyVisitor takes one item key record of a backup and the ID of its
// namespace.
type ItemKeyVisitor func(ns namespace.ID, record secret.ItemKey)

// InstallationKeyPeeker reads one wrapped data key from the table file of
// installation_secret_keys without loading it into a store. A KeyPeeker
// implements it to let the restore check open a backup whose key-encryption
// key wraps installation keys only. When the backup holds no data key of the
// key in secret_keys and the peeker does not implement it, the restore check
// refuses the backup.
type InstallationKeyPeeker interface {
	// PeekPortableInstallationKey returns one installation key wrapped by
	// wrapperID from the table file of installation_secret_keys. Its Scope has
	// an empty Namespace. It returns ErrNoDataKey when the file holds no key
	// of wrapperID, and ErrCorrupt for a bad file.
	PeekPortableInstallationKey(
		ctx context.Context,
		open PortableOpener,
		file PortableFile,
		wrapperID string,
	) (secret.WrappedKey, error)
}

var (
	// ErrNoDataKey means that a table file of the backup holds no data key of
	// the wrapper. It wraps ErrCorrupt.
	ErrNoDataKey = fmt.Errorf("backup holds no data key of the wrapper: %w", ErrCorrupt)
	// ErrKeyUnchecked means that the store cannot read the installation keys
	// of the backup, so the restore check cannot prove the key-encryption key.
	ErrKeyUnchecked = errors.New("backup key-encryption key is not checked")
)

// parseSQLSHA decodes the SHA-256 of the manifest. A bad value is a corrupt
// manifest.
func parseSQLSHA(manifest Manifest, id ID) ([]byte, error) {
	sum, err := hex.DecodeString(manifest.SQLSHA256)
	if err != nil || len(sum) != sha256.Size {
		return nil, fmt.Errorf("backup %s has a corrupt manifest: SQL checksum %q: %w",
			id, manifest.SQLSHA256, ErrCorrupt)
	}

	return sum, nil
}

// parseManifestBlobs converts the blob entries to BlobRef values and rejects
// a bad MD5 before any write.
func parseManifestBlobs(manifest Manifest, id ID) ([]BlobRef, error) {
	out := make([]BlobRef, 0, len(manifest.Blobs))

	for _, ref := range manifest.Blobs {
		raw, err := hex.DecodeString(ref.MD5)
		if err != nil || len(raw) != md5.Size {
			return nil, fmt.Errorf("backup %s has a corrupt manifest: blob %q MD5 %q: %w",
				id, ref.Key, ref.MD5, ErrCorrupt)
		}

		var sum [md5.Size]byte

		copy(sum[:], raw)
		out = append(out, BlobRef{MD5: sum, Key: ref.Key, Size: ref.Size, Sealed: ref.Sealed})
	}

	return out, nil
}

// restoreWantBlobs returns the blob references that the staged data of the
// backup id must name: the blobs of manifest and its damaged keys. The
// backup holds no copy of a damaged key, and a restore leaves that key as it
// is, but the rows of the backup still name it with the reference of the
// live row.
func restoreWantBlobs(manifest Manifest, id ID) ([]BlobRef, error) {
	out, err := parseManifestBlobs(manifest, id)
	if err != nil {
		return nil, err
	}

	for _, entry := range manifest.Damaged {
		// Defense in depth: readManifest checks each damaged entry. This
		// check stays so that a manifest from another reader cannot add a
		// reference that is not valid.
		if err := validDamagedEntry(entry); err != nil {
			return nil, fmt.Errorf("backup %s has a corrupt manifest: %w: %w", id, err, ErrCorrupt)
		}

		ref, err := damagedRef(entry)
		if err != nil {
			return nil, fmt.Errorf("backup %s has a corrupt manifest: %w: %w", id, err, ErrCorrupt)
		}

		out = append(out, ref)
	}

	return out, nil
}

// checkRestoreSchema refuses a backup from before the baseline schema, and a
// backup of another schema version. The error names both versions, so the
// operator knows which release to use.
func checkRestoreSchema(manifest Manifest, dst Summary, id ID) error {
	if manifest.SchemaVersion < BaselineSchemaVersion {
		return fmt.Errorf("restore backup %s of schema version %d, baseline schema version %d: %w",
			id, manifest.SchemaVersion, BaselineSchemaVersion, ErrSchemaBeforeBaseline)
	}

	if manifest.SchemaVersion == dst.SchemaVersion {
		return nil
	}

	return fmt.Errorf("restore backup %s of schema version %d into version %d: %w",
		id, manifest.SchemaVersion, dst.SchemaVersion, ErrSchemaMismatch)
}

// CheckStageSchema refuses to stage a portable backup of schema version
// backupVersion into a database of schema version liveVersion. It returns
// ErrSchemaBeforeBaseline for a backup from before the baseline, and
// ErrSchemaMismatch for another schema version. Each PortableStager calls it
// before it stages anything.
func CheckStageSchema(backupVersion, liveVersion int) error {
	if backupVersion < BaselineSchemaVersion {
		return fmt.Errorf("stage portable backup of schema version %d, baseline schema version %d: %w",
			backupVersion, BaselineSchemaVersion, ErrSchemaBeforeBaseline)
	}

	if backupVersion != liveVersion {
		return fmt.Errorf("stage portable backup of schema version %d into version %d: %w",
			backupVersion, liveVersion, ErrSchemaMismatch)
	}

	return nil
}

// verifySQLPart reads each table file of the SQL part and checks its size and
// SHA-256 against its descriptor. It writes nothing: the bytes go to the hash
// only.
func verifySQLPart(ctx context.Context, target blob.Store, id ID, attempt string, files []PortableFile) error {
	open := portableOpener(ctx, target, id, attempt)

	for _, file := range files {
		reader, err := open(file.Path)
		if err != nil {
			return err
		}

		size, sum, readErr := hashStream(reader)
		closeErr := reader.Close()

		if readErr != nil {
			return fmt.Errorf("read backup object %q: %w", file.Path, readErr)
		}

		if closeErr != nil {
			return fmt.Errorf("close backup object %q: %w", file.Path, closeErr)
		}

		want, err := hex.DecodeString(file.SHA256)
		if err != nil || size != file.Size || !bytes.Equal(sum, want) {
			return fmt.Errorf("backup object %q does not match its descriptor: %w", file.Path, ErrCorrupt)
		}
	}

	return nil
}

// portableOpener opens the table files of the attempt directory of backup id
// from the target. The attempt comes from the manifest that the live pointer
// named. A missing object is an incomplete backup.
func portableOpener(ctx context.Context, target blob.Store, id ID, attempt string) PortableOpener {
	return func(path string) (io.ReadCloser, error) {
		prefix, err := newAttemptPrefix(id, attempt)
		if err != nil {
			return nil, fmt.Errorf("restore backup %s: %w", id, err)
		}

		key, err := prefix.key(path)
		if err != nil {
			return nil, fmt.Errorf("restore backup %s: %w", id, err)
		}

		reader, err := target.Get(ctx, key)
		if err != nil {
			if isNotFound(err) {
				return nil, &MissingObjectError{Key: key}
			}

			return nil, fmt.Errorf("read backup object %q: %w", key, err)
		}

		return reader, nil
	}
}

// restoreWant builds the Import want Summary from the manifest.
func restoreWant(manifest Manifest, wantBlobs []BlobRef) Summary {
	return Summary{
		Dialect:              manifest.Dialect,
		PrimaryInstallations: manifest.PrimaryInstallations,
		WrapperIDs:           manifest.WrapperIDs,
		RowCounts:            manifest.RowCounts,
		Blobs:                wantBlobs,
		RegistryFiles:        registryFileEntriesOf(manifest.RegistryFiles),
		Unverified:           manifest.Unverified,
		SchemaVersion:        manifest.SchemaVersion,
	}
}

// registryFileEntriesOf flattens the manifest registry file sections into the
// per-namespace entry lists of a Summary.
func registryFileEntriesOf(sections map[string]RegistryFileSection) map[string][]RegistryFileEntry {
	out := make(map[string][]RegistryFileEntry, len(sections))

	for nsID, section := range sections {
		out[nsID] = section.Files
	}

	return out
}

// restoreWarning warns when Installation is not among the primary installations of the
// manifest. Restore still keeps the primary installation of each namespace.
func restoreWarning(manifest Manifest, installation string) string {
	if installation == "" || slices.Contains(manifest.PrimaryInstallations, installation) {
		return ""
	}

	return fmt.Sprintf(
		"installation %q is not among the primary installations of the backup: %q",
		installation,
		manifest.PrimaryInstallations,
	)
}

// hashStream counts the bytes of reader through SHA-256.
func hashStream(reader io.Reader) (int64, []byte, error) {
	sum := sha256.New()

	size, err := io.Copy(sum, reader)
	if err != nil {
		return 0, nil, fmt.Errorf("hash backup stream: %w", err)
	}

	return size, sum.Sum(nil), nil
}

// isNotFound reports whether err wraps the missing-object error of the blob
// port.
func isNotFound(err error) bool {
	return err != nil && errors.Is(err, blob.ErrNotFound)
}

// md5SizeWriter counts and hashes blob bytes while they stream into the
// destination store.
type md5SizeWriter struct {
	hash hash.Hash
	size int64
}

func (w *md5SizeWriter) Write(p []byte) (int, error) {
	if _, err := w.hash.Write(p); err != nil {
		return 0, fmt.Errorf("hash blob: %w", err)
	}

	w.size += int64(len(p))

	return len(p), nil
}
