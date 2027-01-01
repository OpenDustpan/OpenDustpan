// Package blobrefs turns the rows that name a blob outside SQL into the blob
// references of a backup: the blobs of job plans, of job log chunks and of
// registry releases. The SQLite and PostgreSQL adapters read the rows in their
// own dialect and give them to a Collector, so both build the same keys and
// apply the same rules.
//
// A row that names a blob without the size and the MD5 of its stored bytes
// (a row from an earlier version of the server) gives no reference. Its key
// goes to the list of blobs that the backup does not copy, so that the
// manifest reports it. The backup never copies a blob that it cannot check.
//
// The rows are untrusted: a restore or another version of the server can have
// written them. Every ID is checked against an allowlist before it becomes
// part of a key.
package blobrefs

import (
	"encoding/hex"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"opendustpan.org/opendustpan/internal/filesets"
	"opendustpan.org/opendustpan/internal/store/jobstore"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/registry"
	"opendustpan.org/opendustpan/pkg/secret"
)

// ErrRow reports a row that names a blob in a way that no server writes: an ID
// outside the allowlist or a plan document that does not decode. It matches
// backup.ErrCorrupt.
var ErrRow = fmt.Errorf("blob reference row is not valid: %w", backup.ErrCorrupt)

// md5Size is the size of an MD5 in bytes.
const md5Size = 16

// idRE is the allowlist of an ID that becomes a part of a key: lowercase
// letters, digits and dashes.
var idRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,127}$`)

// ChunkRow is one row of the log chunk table, joined with the job of its log
// version and with the item key of that version.
type ChunkRow struct {
	NamespaceID string
	JobID       string
	LogID       string
	Seq         int64
	Confirmed   bool
	// Shredded is true when a redaction shredded the item key of the log
	// version: the redaction deleted the blob, so no blob is left to copy.
	Shredded   bool
	StoredSize int64
	StoredMD5  []byte
	// BlobKey is the key of the blob of the attempt that won the chunk, as
	// job.ChunkBlobKey reads it. A confirmed chunk always has one.
	BlobKey string
}

// PlanRow is one row of the plan table, with the item key of the plan.
type PlanRow struct {
	NamespaceID string
	JobID       string
	ID          string
	Body        string
	Shredded    bool
}

// FileSetRow is one row of the table of file sets, with the item key of the file
// set. Attempt is empty when the tar file is not stored yet.
type FileSetRow struct {
	NamespaceID string
	Tool        string
	UnitID      string
	Item        string
	Attempt     string
	StoredSize  int64
	StoredMD5   []byte
	Redacted    bool
	Shredded    bool
}

// UnstoredRow is one kept recovery file row and its stored bytes.
type UnstoredRow struct {
	NamespaceID string
	JobID       string
	BlobKey     string
	StoredSize  int64
	StoredMD5   string
}

// ReleaseRow is one row of the registry release table. Release is the
// release that registrystore.Release built from the row, and NamespaceID is
// the stable ID of the namespace, which the content keys use.
type ReleaseRow struct {
	NamespaceID string
	Release     registry.Release
}

// Collector gathers the references of a backup. The zero value is ready.
//
// The collector keeps no set of the keys that it added: the key of a log chunk
// and the key of a plan part belong to one row, and a registry file is added
// once for each namespace and content hash. So the memory of the collector
// grows only with the references. The backup service sorts the references and
// drops a key that two rows name with the same bytes. It refuses a key that
// two rows name with other bytes. The collector keeps one set of the keys that
// it listed as not copied, which are few.
type Collector struct {
	refs       []backup.BlobRef
	unverified map[string]struct{}
	// regFiles holds one registry file entry per unique SHA-256 content key
	// of each namespace, so the backup manifest can name the copied files by
	// content key while the MD5 references above keep the streamed copy path
	// unchanged.
	regFiles     map[string][]backup.RegistryFileEntry
	seenRegFiles map[string]struct{}
}

// NewCollector returns a collector whose references start with first, in
// that order. The collector takes the slice: the caller does not use it after
// the call. The keys of first are not in the set that the collector uses to
// drop a key that two rows name, so first keeps every reference it holds. A
// caller that reads rows with its own query gives them here, so that the
// references of all rows stay in one slice and no copy of it is made.
func NewCollector(first []backup.BlobRef) *Collector {
	return &Collector{
		refs: first, unverified: nil, regFiles: nil, seenRegFiles: nil,
	}
}

// RegistryFiles returns one entry per unique registry file content hash of
// each namespace, keyed by the stable namespace ID.
func (c *Collector) RegistryFiles() map[string][]backup.RegistryFileEntry {
	out := make(map[string][]backup.RegistryFileEntry, len(c.regFiles))

	for nsID, entries := range c.regFiles {
		out[nsID] = slices.Clone(entries)
	}

	return out
}

// BackupRefs holds the blob references of one backup snapshot: the MD5
// references that the backup copies, the registry file entries of each
// namespace for the manifest section, and the keys that the backup does not
// copy.
type BackupRefs struct {
	Refs          []backup.BlobRef
	RegistryFiles map[string][]backup.RegistryFileEntry
	Unverified    []string
}

// BackupRefs returns everything the collector gathered.
func (c *Collector) BackupRefs() BackupRefs {
	return BackupRefs{Refs: c.Refs(), RegistryFiles: c.RegistryFiles(), Unverified: c.Unverified()}
}

// Refs returns the references that the backup copies, in the order added. The
// slice is the one that the collector holds, so it makes no copy of a list that
// can hold a million references: the caller does not add rows to the collector
// after it changes the slice.
func (c *Collector) Refs() []backup.BlobRef {
	return c.refs
}

// Unverified returns the keys that rows name and that the backup does not
// copy, because the rows hold no size and MD5 of the stored bytes. It is
// sorted and has no key twice.
func (c *Collector) Unverified() []string {
	out := make([]string, 0, len(c.unverified))
	for key := range c.unverified {
		out = append(out, key)
	}

	slices.Sort(out)

	return out
}

// Chunk adds the blob of a log chunk. A chunk that no writer confirmed has no
// blob that a reader counts. A chunk of a shredded log version has no blob.
func (c *Collector) Chunk(row ChunkRow) error {
	if !row.Confirmed || row.Shredded {
		return nil
	}

	if !idRE.MatchString(row.NamespaceID) || !idRE.MatchString(row.JobID) || !idRE.MatchString(row.LogID) ||
		row.Seq < 0 || row.Seq >= job.MaxLogChunks {
		return fmt.Errorf("%w: log chunk %d of log %q", ErrRow, row.Seq, row.LogID)
	}

	rel, err := job.ChunkBlobKey(job.ID(row.JobID), row.LogID, int(row.Seq), row.BlobKey)
	if err != nil {
		return fmt.Errorf("%w: log chunk key: %w", ErrRow, err)
	}

	key, err := scopedKey(row.NamespaceID, rel.String())
	if err != nil {
		return err
	}

	c.add(key, row.StoredSize, row.StoredMD5)

	return nil
}

// Plan adds the blob of each part of a stored plan. A reserved plan has no
// part, and a redacted plan or a plan of a shredded key has no blob.
func (c *Collector) Plan(row PlanRow) error {
	if row.Shredded {
		return nil
	}

	if !idRE.MatchString(row.NamespaceID) || !idRE.MatchString(row.JobID) || !idRE.MatchString(row.ID) {
		return fmt.Errorf("%w: plan %q", ErrRow, row.ID)
	}

	plan, err := jobstore.ParsePlan(row.ID, row.Body)
	if err != nil {
		return fmt.Errorf("%w: plan %q: %w", ErrRow, row.ID, err)
	}

	if !plan.RedactedAt.IsZero() {
		return nil
	}

	for _, part := range plan.Parts {
		rel, keyErr := job.PlanPartKey(job.ID(row.JobID), row.ID, part.Kind)
		if keyErr != nil {
			return fmt.Errorf("%w: plan part key: %w", ErrRow, keyErr)
		}

		key, scopeErr := scopedKey(row.NamespaceID, rel.String())
		if scopeErr != nil {
			return scopeErr
		}

		sum, ok := parseMD5(part.StoredMD5)
		if !ok {
			c.add(key, part.StoredSize, nil)

			continue
		}

		c.add(key, part.StoredSize, sum[:])
	}

	return nil
}

// FileSet adds the sealed tar file of a file set. A file set with no tar file
// yet, a redacted one and one of a shredded key have no blob to copy.
func (c *Collector) FileSet(row FileSetRow) error {
	if row.Shredded || row.Redacted || row.Attempt == "" {
		return nil
	}

	ref, err := filesets.RefOf(history.ItemRef{
		// The name of the namespace is not a part of the key: only its ID is.
		Unit: history.Unit{Namespace: "any", Tool: row.Tool, ID: row.UnitID},
		Kind: secret.ItemKindFileSet, Item: row.Item,
	})
	if err != nil {
		return fmt.Errorf("%w: file set %q: %w", ErrRow, row.Item, err)
	}

	rel, err := filesets.BlobKey(ref, row.Attempt)
	if err != nil {
		return fmt.Errorf("%w: file set %q: %w", ErrRow, row.Item, err)
	}

	if !idRE.MatchString(row.NamespaceID) {
		return fmt.Errorf("%w: file set %q", ErrRow, row.Item)
	}

	key, err := scopedKey(row.NamespaceID, rel.String())
	if err != nil {
		return err
	}

	c.add(key, row.StoredSize, row.StoredMD5)

	return nil
}

// Unstored adds the blob of one kept recovery file of a changing step.
func (c *Collector) Unstored(row UnstoredRow) error {
	if !idRE.MatchString(row.NamespaceID) || !idRE.MatchString(row.JobID) {
		return fmt.Errorf("%w: recovery file of job %q", ErrRow, row.JobID)
	}
	key, err := blob.ParseKey(row.BlobKey)
	if err != nil {
		return fmt.Errorf("%w: recovery file key: %w", ErrRow, err)
	}
	prefix := "job/" + row.JobID + "/unstored-state/"
	rel, ok := strings.CutPrefix(key.String(), prefix)
	if !ok {
		return fmt.Errorf("%w: recovery file key of another job", ErrRow)
	}
	const unstoredBlobParts = 3
	parts := strings.Split(rel, "/")
	if len(parts) != unstoredBlobParts {
		return fmt.Errorf("%w: recovery file key", ErrRow)
	}
	built, err := job.UnstoredStateBlobKey(job.ID(row.JobID), parts[0], parts[1], parts[2])
	if err != nil || built.String() != key.String() {
		return fmt.Errorf("%w: recovery file key", ErrRow)
	}
	scoped, err := scopedKey(row.NamespaceID, key.String())
	if err != nil {
		return err
	}
	sum, ok := parseMD5(row.StoredMD5)
	if !ok {
		c.add(scoped, row.StoredSize, nil)

		return nil
	}
	c.add(scoped, row.StoredSize, sum[:])

	return nil
}

// Release adds the blob of each file of a registry release, once for each
// content hash.
func (c *Collector) Release(row ReleaseRow) error {
	if !idRE.MatchString(row.NamespaceID) {
		return fmt.Errorf("%w: registry release in namespace %q", ErrRow, row.NamespaceID)
	}

	for _, hash := range row.Release.FileHashes() {
		if !backup.ValidRegistryFileHash(hash) {
			return registryRowError(row, hash, "the hash is not valid")
		}

		key, err := registry.BlobKey(namespace.ID(row.NamespaceID), hash)
		if err != nil {
			return fmt.Errorf("%w: registry file key: %w", ErrRow, err)
		}

		i := slices.IndexFunc(row.Release.Files, func(f registry.StoredFile) bool { return f.SHA256 == hash })
		if i < 0 {
			// A published release that names a file its row does not hold
			// stops the backup: a restored registry that names a missing
			// file breaks installs without a clear cause.
			return registryRowError(row, hash, "the row holds no size and MD5 of the file")
		}

		sum, ok := parseMD5(row.Release.Files[i].MD5)
		if !ok {
			return registryRowError(row, hash, "the MD5 is not valid")
		}

		// The check comes before the first reference of the file, so a file
		// that a restore refuses stops the backup during the snapshot. The
		// caller drops the collector after an error.
		if limitErr := checkRegistryFile(hash, row.Release.Files[i].Size, row); limitErr != nil {
			return limitErr
		}

		// A namespace holds one blob for each content hash, so a hash that
		// two releases name gives one reference.
		if c.registryFileSeen(hash, row) {
			continue
		}

		c.add(key.String(), row.Release.Files[i].Size, sum[:])
		c.addRegistryFile(hash, row.Release.Files[i].Size, row)
	}

	return nil
}

// registryRowError refuses the file hash of the release row with problem.
func registryRowError(row ReleaseRow, hash, problem string) error {
	return fmt.Errorf("%w: %w", ErrRow, &backup.RegistryFileRowError{
		Release: row.Release.Address.Name, Version: row.Release.Version, SHA256: hash, Problem: problem,
	})
}

// checkRegistryFile refuses a registry file that a restore refuses: a negative
// size, or a size above the limit of one file.
//
// Defense in depth: the backup service checks the same limit again before it
// copies a blob. This check does not rely on that one: it stops a backup
// whose store snapshot holds such a file, also when a caller uses the
// collector with no service.
func checkRegistryFile(hash string, size int64, row ReleaseRow) error {
	err := backup.CheckRegistryFile(row.Release.Address.Name, row.Release.Version, size)
	if err != nil {
		return fmt.Errorf("registry file %q of namespace %q: %w", hash, row.NamespaceID, err)
	}

	return nil
}

// registryFileSeen reports whether the collector already holds the registry
// file hash of the namespace of row.
func (c *Collector) registryFileSeen(hash string, row ReleaseRow) bool {
	_, seen := c.seenRegFiles[row.NamespaceID+"\x00"+hash]

	return seen
}

// addRegistryFile records one manifest entry per unique SHA-256 content key
// of each namespace, keeping the first release and version that names a
// shared key.
func (c *Collector) addRegistryFile(hash string, size int64, row ReleaseRow) {
	if c.registryFileSeen(hash, row) {
		return
	}

	seen := row.NamespaceID + "\x00" + hash

	if c.seenRegFiles == nil {
		c.seenRegFiles = make(map[string]struct{})
		c.regFiles = make(map[string][]backup.RegistryFileEntry)
	}

	c.seenRegFiles[seen] = struct{}{}
	c.regFiles[row.NamespaceID] = append(c.regFiles[row.NamespaceID], backup.RegistryFileEntry{
		SHA256:  hash,
		Size:    size,
		Release: row.Release.Address.Name,
		Version: row.Release.Version,
	})
}

// list adds key to the keys that the backup does not copy.
func (c *Collector) list(key string) {
	if c.unverified == nil {
		c.unverified = make(map[string]struct{})
	}

	c.unverified[key] = struct{}{}
}

// add adds a reference when the size and the MD5 are those of stored bytes,
// and lists the key as not copied otherwise. It keeps no set of the added
// keys: Release adds a registry file once for each namespace and content hash,
// and a chunk or a plan part belongs to one row. The backup service drops a
// key that two references name with the same bytes after its sort.
func (c *Collector) add(key string, size int64, md5sum []byte) {
	if size <= 0 || len(md5sum) != md5Size {
		c.list(key)

		return
	}

	var sum [md5Size]byte

	copy(sum[:], md5sum)

	c.refs = append(c.refs, backup.BlobRef{MD5: sum, Key: key, Size: size, Sealed: false})
}

// scopedKey returns the key of rel inside the namespace with the given ID.
func scopedKey(nsID, rel string) (string, error) {
	key, err := blob.ParseKey("namespaces/" + nsID + "/" + rel)
	if err != nil {
		return "", fmt.Errorf("%w: key: %w", ErrRow, err)
	}

	return key.String(), nil
}

// parseMD5 reads an MD5 in lowercase hexadecimal.
func parseMD5(s string) ([md5Size]byte, bool) {
	var out [md5Size]byte

	if !job.ValidMD5(s) {
		return out, false
	}

	b, err := hex.DecodeString(s)
	if err != nil || len(b) != md5Size {
		return out, false
	}

	copy(out[:], b)

	return out, true
}
