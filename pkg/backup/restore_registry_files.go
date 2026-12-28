package backup

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"regexp"
	"slices"

	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// backupCreateHint is the one command that helps after a registry file
// failure. Error text names it so the operator knows the next step.
const backupCreateHint = "opendustpan backup"

// RegistryFileSectionVersion identifies the registry file section format.
const RegistryFileSectionVersion = 1

// MaxRegistryFileBytes is the size limit of one registry file, at backup and
// at restore. A larger file stops the backup or the restore.
const MaxRegistryFileBytes int64 = 512 << 20

// checkRegistryFileSize refuses a size that is negative or above the limit of
// one file. No limit applies to the sum of the files: a backup and a restore
// hold no file in memory.
func checkRegistryFileSize(size int64) error {
	if size < 0 {
		return fmt.Errorf("size %d is negative: %w", size, ErrCorrupt)
	}

	if size > MaxRegistryFileBytes {
		return fmt.Errorf(
			"size %d is above the limit of %d bytes for one file: %w",
			size, MaxRegistryFileBytes, ErrCorrupt,
		)
	}

	return nil
}

// registrySHA256RE allows only a SHA-256 in 64 lowercase hex characters, so a
// hostile hash with a separator never becomes part of a blob key.
var registrySHA256RE = regexp.MustCompile(`^[0-9a-f]{64}$`)

// ValidRegistryFileHash reports whether hash is a SHA-256 in 64 lowercase hex
// characters.
func ValidRegistryFileHash(hash string) bool {
	return registrySHA256RE.MatchString(hash)
}

// RegistryFileEntry is one copied registry release file: its SHA-256 content
// key, its size in bytes, and the release and version that names it.
type RegistryFileEntry struct {
	SHA256  string `json:"sha256"`
	Size    int64  `json:"size"`
	Release string `json:"release"`
	Version string `json:"version"`
}

// RegistryFileSection is the registry file manifest section of a backup: the
// section version plus one entry per unique file.
type RegistryFileSection struct {
	Version int                 `json:"version"`
	Files   []RegistryFileEntry `json:"files"`
}

// RegistryFileReport is the count of copied registry files and the total
// bytes copied, as the backup result reports it.
type RegistryFileReport struct {
	Count      int   `json:"count"`
	TotalBytes int64 `json:"totalBytes"`
}

// RegistryFileCollector gathers one entry per unique registry file hash. The
// zero value is not ready; build it with NewRegistryFileCollector.
type RegistryFileCollector struct {
	namespaceID string
	entries     []RegistryFileEntry
	seen        map[string]struct{}
}

// NewRegistryFileCollector builds a collector for the namespace with the
// given ID. It returns an error that names the namespace ID when the ID is
// empty.
func NewRegistryFileCollector(namespaceID string) (*RegistryFileCollector, error) {
	if _, err := namespace.ParseID(namespaceID); err != nil {
		return nil, fmt.Errorf("registry file collector: namespace ID %q is not valid: %w", namespaceID, ErrCorrupt)
	}

	return &RegistryFileCollector{
		namespaceID: namespaceID,
		entries:     nil,
		seen:        make(map[string]struct{}),
	}, nil
}

// AddRelease adds one entry per unique hash of a published release. It keeps
// the first release and version that names a shared key, so a shared content
// key is stored once. It returns an error that names the release and version
// when a hash is empty or outside 64 lowercase hex characters.
func (c *RegistryFileCollector) AddRelease(
	release, version string,
	hashes []string,
	sizes []int64,
) error {
	for i, hash := range hashes {
		var size int64
		if i < len(sizes) {
			size = sizes[i]
		}

		if _, dup := c.seen[hash]; dup {
			continue
		}

		if !ValidRegistryFileHash(hash) {
			return fmt.Errorf(
				"registry file of release %q version %q: hash %q is not valid: %w",
				release, version, hash, ErrCorrupt,
			)
		}

		// Limit layer: the backup refuses a file above the limit, so the
		// restore limit is not the only one.
		if err := checkRegistryFileSize(size); err != nil {
			return fmt.Errorf("registry file of release %q version %q: %w", release, version, err)
		}

		c.seen[hash] = struct{}{}
		c.entries = append(c.entries, RegistryFileEntry{
			SHA256:  hash,
			Size:    size,
			Release: release,
			Version: version,
		})
	}

	return nil
}

// Entries returns the collected entries in the order added.
func (c *RegistryFileCollector) Entries() []RegistryFileEntry {
	return slices.Clone(c.entries)
}

// Section returns the manifest section with the section version field.
func (c *RegistryFileCollector) Section() RegistryFileSection {
	return RegistryFileSection{Version: RegistryFileSectionVersion, Files: SortRegistryFileEntries(c.entries)}
}

// Report returns the count of files and the total bytes copied.
func (c *RegistryFileCollector) Report() RegistryFileReport {
	var total int64
	for _, e := range c.entries {
		total += e.Size
	}

	return RegistryFileReport{Count: len(c.entries), TotalBytes: total}
}

// RegistryFileBlobKey builds the blob key of a registry file under the
// namespace with the given ID. It validates the hash first and never joins
// raw input into a path.
func RegistryFileBlobKey(namespaceID, hash string) (string, error) {
	// Defense in depth: the callers check the namespace ID too. This check
	// stays so that no caller can build a key outside a namespace root.
	if _, err := namespace.ParseID(namespaceID); err != nil {
		return "", fmt.Errorf("registry file key: namespace ID %q is not valid: %w", namespaceID, ErrCorrupt)
	}

	if !ValidRegistryFileHash(hash) {
		return "", fmt.Errorf("registry file key %q is not valid: %w", hash, ErrCorrupt)
	}

	return "namespaces/" + namespaceID + "/registry/sha256/" + hash, nil
}

// RegistryFilesOf groups the registry file entries of each namespace into
// the manifest sections: one section per namespace, with the section version
// and the entries ordered by SHA-256 key. It returns an empty map when no
// namespace holds a published registry release.
func RegistryFilesOf(entries map[string][]RegistryFileEntry) map[string]RegistryFileSection {
	out := make(map[string]RegistryFileSection, len(entries))

	for nsID, list := range entries {
		out[nsID] = RegistryFileSection{Version: RegistryFileSectionVersion, Files: SortRegistryFileEntries(list)}
	}

	return out
}

// RegistryFileReportOf returns the count of the registry files that the
// sections name and their total bytes in the manifest: the size report of a
// backup result.
func RegistryFileReportOf(sections map[string]RegistryFileSection) RegistryFileReport {
	report := RegistryFileReport{Count: 0, TotalBytes: 0}

	for _, section := range sections {
		report.Count += len(section.Files)

		for _, e := range section.Files {
			report.TotalBytes += e.Size
		}
	}

	return report
}

// registryFileNamespaces returns the namespace IDs of the manifest sections
// in order, and refuses a section key that is not a stable namespace ID
// before any registry file is read or written. The section keys are
// untrusted: the manifest is not signed.
func registryFileNamespaces(manifest Manifest) ([]string, error) {
	for nsID := range manifest.RegistryFiles {
		if _, err := namespace.ParseID(nsID); err != nil {
			return nil, fmt.Errorf("the registry file section names %q, not a namespace ID: %w", nsID, ErrCorrupt)
		}
	}

	return slices.Sorted(maps.Keys(manifest.RegistryFiles)), nil
}

// registryRestoreFile is one registry file of a restore: its manifest entry,
// its key in the backup and its live key.
type registryRestoreFile struct {
	entry  RegistryFileEntry
	source blob.Key
	live   blob.Key
}

// registryRestoreFiles returns the registry files that the backup holds, in
// the order of the namespaces, and checks each namespace ID, hash and size
// before any file is read. It refuses a section that names one hash two times:
// a backup writes one entry for each hash, and a repeated entry makes the
// restore read one file again and again. The bound on the size of the manifest
// limits the count of the entries.
func registryRestoreFiles(manifest Manifest) ([]registryRestoreFile, error) {
	namespaces, err := registryFileNamespaces(manifest)
	if err != nil {
		return nil, err
	}

	var out []registryRestoreFile

	for _, nsID := range namespaces {
		// The backup holds no copy of a file of its damaged list: the restore
		// leaves that live key as it is, and its answer names the file.
		section := heldRegistryFiles(manifest, nsID)
		seen := make(map[string]struct{}, len(section.Files))

		for _, e := range section.Files {
			if _, dup := seen[e.SHA256]; dup {
				return nil, fmt.Errorf("the registry file section of namespace %s names the key %q two times: %w",
					nsID, e.SHA256, ErrCorrupt)
			}

			seen[e.SHA256] = struct{}{}

			file, fileErr := newRegistryRestoreFile(nsID, e)
			if fileErr != nil {
				return nil, fmt.Errorf("registry file %q of namespace %s: %w", e.SHA256, nsID, fileErr)
			}

			out = append(out, file)
		}
	}

	return out, nil
}

// newRegistryRestoreFile checks the size and the hash of e and builds the two
// keys of the file.
func newRegistryRestoreFile(nsID string, e RegistryFileEntry) (registryRestoreFile, error) {
	var none registryRestoreFile

	if err := checkRegistryFileSize(e.Size); err != nil {
		return none, err
	}

	key, err := RegistryFileBlobKey(nsID, e.SHA256)
	if err != nil {
		return none, err
	}

	live, err := blob.ParseKey(key)
	if err != nil {
		return none, fmt.Errorf("registry file key %q: %w: %w", key, err, ErrCorrupt)
	}

	source, err := blob.ParseKey("blobs/" + key)
	if err != nil {
		return none, fmt.Errorf("registry file key %q: %w: %w", key, err, ErrCorrupt)
	}

	return registryRestoreFile{entry: e, source: source, live: live}, nil
}

// restoreRegistryFiles writes the registry files of each namespace of the
// backup into the live store, before the copy of the other blobs. It works
// file by file and holds no file in memory, so the size of a namespace has no
// limit here:
//
//  1. The first pass reads and checks each file of the backup and each live key
//     that exists. It writes nothing, so a backup with a missing or changed file
//     stops the restore before the first write.
//  2. The second pass copies each file that the live store does not hold. It
//     checks the size and the SHA-256 again during the copy, because the file can
//     change after the first pass.
//
// Each file that this function leaves in the live store is complete and
// checked. An error that the runner tries again keeps them: the first pass of
// the next attempt checks them again, and its second pass copies only the rest.
// An error that ends the restore removes the files that this attempt wrote. No
// record says which files an earlier attempt wrote, and a file can also be from
// before the restore, so those files stay and the log gives their count.
func (s *RestoreService) restoreRegistryFiles(
	ctx context.Context, sc durable.StepContext, in restoreInput, manifest checkedManifest,
) error {
	// Defense in depth: parseManifest refuses a manifest without the registry
	// file object. This check does not rely on it: a range over a nil map runs
	// zero times, so without it a new caller could restore no registry file and
	// succeed.
	if manifest.RegistryFiles == nil {
		return fmt.Errorf(
			"restore %s of backup %s: the manifest does not have the registry file object: %w, run %s again",
			in.ID, in.BackupID, ErrCorrupt, backupCreateHint,
		)
	}

	files, err := registryRestoreFiles(manifest.Manifest)
	if err != nil {
		return fmt.Errorf("restore %s of backup %s: %w", in.ID, in.BackupID, err)
	}

	absent, held, err := s.checkRegistryFiles(ctx, files)
	if err != nil {
		s.logKeptRegistryFiles(ctx, sc.Operation, in.ID, held, err)

		return fmt.Errorf("restore %s of backup %s: %w", in.ID, in.BackupID, err)
	}

	var written []blob.Key

	for _, f := range absent {
		wrote, writeErr := s.writeRegistryFile(ctx, sc.Fence, in.ID, f)
		if wrote {
			written = append(written, f.live)
		}

		if writeErr == nil {
			continue
		}

		cause := fmt.Errorf("restore %s: write registry file %q: %w", in.ID, f.live, writeErr)
		if !restoreEnds(ctx, sc.Operation, cause) {
			return cause
		}

		s.logKeptRegistryFiles(ctx, sc.Operation, in.ID, held, cause)

		return s.removeRegistryFiles(ctx, sc.Fence, in.ID, written, cause)
	}

	return nil
}

// logKeptRegistryFiles logs held, the count of the files of the backup that the
// live store held when this attempt checked them, when cause ends the restore
// and an earlier attempt of op ran. An earlier attempt can be the writer of some
// of them. When the check itself failed, held counts the files before the
// failure only.
func (s *RestoreService) logKeptRegistryFiles(
	ctx context.Context, op durable.Operation, id RestoreID, held int, cause error,
) {
	if op.Attempt <= 1 || held == 0 || !restoreEnds(ctx, op, cause) {
		return
	}

	s.logger.WarnContext(ctx, "the failed restore leaves registry files in the live store: "+
		"an earlier attempt may have written some of them, "+
		"and the live data does not refer to those that no release names",
		slog.String("restore_id", id.String()), slog.Int("files_at_least", held))
}

// checkRegistryFiles is the first pass of restoreRegistryFiles. It returns the
// files that the live store does not hold and the count of those that it holds,
// also with an error.
func (s *RestoreService) checkRegistryFiles(
	ctx context.Context, files []registryRestoreFile,
) ([]registryRestoreFile, int, error) {
	var absent []registryRestoreFile

	present := 0

	for _, f := range files {
		if err := checkStoredRegistryFile(ctx, s.target, f.source, f.entry); err != nil {
			return nil, present, sourceRegistryFileError(f, err)
		}

		held, err := s.liveRegistryFileHeld(ctx, f)

		switch {
		case err != nil:
			return nil, present, err
		case held:
			present++
		default:
			absent = append(absent, f)
		}
	}

	return absent, present, nil
}

// sourceRegistryFileError returns the error of a read of f in the backup: a
// *MissingObjectError for a missing file, and the command that helps for a file
// with other bytes.
func sourceRegistryFileError(f registryRestoreFile, err error) error {
	switch {
	case errors.Is(err, blob.ErrNotFound):
		return &MissingObjectError{Key: f.source}
	case errors.Is(err, ErrCorrupt):
		return fmt.Errorf("registry file %q of the backup: %w, run %s again", f.source, err, backupCreateHint)
	default:
		return fmt.Errorf("registry file %q of the backup: %w", f.source, err)
	}
}

// liveRegistryFileHeld reports whether the live store holds the bytes of f. A
// live key with other bytes is a *liveRegistryFileError: the restore never
// writes over it.
func (s *RestoreService) liveRegistryFileHeld(ctx context.Context, f registryRestoreFile) (bool, error) {
	err := checkStoredRegistryFile(ctx, s.blobs, f.live, f.entry)

	switch {
	case err == nil:
		return true, nil
	case errors.Is(err, blob.ErrNotFound):
		return false, nil
	case errors.Is(err, ErrCorrupt):
		return false, &liveRegistryFileError{key: f.live, cause: err}
	default:
		return false, fmt.Errorf("live registry file %q: %w", f.live, err)
	}
}

// liveRegistryFileError stops a restore at a live registry file with other bytes
// than its content key names. The backup holds the good bytes: the restore
// checks the file of the backup first. It wraps ErrCorrupt, so no retry follows.
type liveRegistryFileError struct {
	cause error
	key   blob.Key
}

// Error implements error. The restore row stores this text.
func (e *liveRegistryFileError) Error() string {
	return fmt.Sprintf("live registry file %q has other bytes than its name says, "+
		"and the restore does not overwrite it. The file of the backup is good. "+
		"Move the live file away and keep it, then run the restore again", e.key)
}

// Unwrap returns what the check of the live file found.
func (e *liveRegistryFileError) Unwrap() error { return e.cause }

// writeRegistryFile copies f into the live store. It reports whether it wrote
// the live key with the complete, checked bytes, also with an error. It removes
// an object with other bytes at once.
func (s *RestoreService) writeRegistryFile(
	ctx context.Context, fence durable.StepFence, id RestoreID, f registryRestoreFile,
) (bool, error) {
	// The write changes a store that the fence does not guard, so the claim is
	// checked just before it. A holder that lost its claim writes nothing.
	if err := s.live.CheckRestoreFence(ctx, fence, id); err != nil {
		return false, fmt.Errorf("check the claim: %w", err)
	}

	// The first pass can be long ago. A key that exists now is not a key of
	// this try, so the try does not write it and does not remove it later.
	held, err := s.liveRegistryFileHeld(ctx, f)
	if err != nil || held {
		return false, err
	}

	source, err := s.target.Get(ctx, f.source)
	if err != nil {
		return false, sourceRegistryFileError(f, err)
	}

	// The reader fails before the end of a file that is not the one that the
	// first pass checked, and a failed Put leaves no object.
	checked := newRegistryFileReader(source, f.entry)
	putErr := s.blobs.Put(ctx, f.live, checked)
	closeErr := source.Close()

	var copyErr error

	switch {
	case checked.failed != nil:
		copyErr = sourceRegistryFileError(f, checked.failed)
	case putErr != nil:
		copyErr = fmt.Errorf("copy %q: %w", f.source, putErr)
	case !checked.complete:
		// Defense in depth: a store reads its input to the end. This check does
		// not rely on that: a store that stops earlier wrote bytes that no check
		// saw.
		copyErr = fmt.Errorf("the live store did not read all bytes of %q: %w", f.source, ErrCorrupt)
	case closeErr != nil:
		return true, fmt.Errorf("close %q: %w", f.source, closeErr)
	default:
		return true, nil
	}

	// Defense in depth: a store whose Put fails leaves no object. This remove
	// does not rely on that: a store that reports success for a broken read holds
	// an incomplete file, which must not wait for the next attempt.
	if putErr == nil {
		return false, s.removeRegistryFiles(ctx, fence, id, []blob.Key{f.live}, copyErr)
	}

	return false, copyErr
}

// removeRegistryFiles removes live keys that this attempt wrote and returns
// cause, joined with the first failure of a remove. It checks the claim before
// each remove, as the write does.
func (s *RestoreService) removeRegistryFiles(
	ctx context.Context, fence durable.StepFence, id RestoreID, keys []blob.Key, cause error,
) error {
	var first error

	for _, key := range keys {
		err := s.live.CheckRestoreFence(ctx, fence, id)
		if err == nil {
			err = s.blobs.Delete(ctx, key)
		}

		if err != nil && !errors.Is(err, blob.ErrNotFound) && first == nil {
			first = fmt.Errorf("remove restored registry file %q: %w", key, err)
		}
	}

	if first != nil {
		return errors.Join(cause, first)
	}

	return cause
}

// checkStoredRegistryFile reads the object of store under key and checks it
// against the size and the SHA-256 of entry. It keeps no byte. A missing object
// is an error that wraps blob.ErrNotFound.
func checkStoredRegistryFile(ctx context.Context, store blob.Store, key blob.Key, entry RegistryFileEntry) error {
	object, err := store.Get(ctx, key)
	if err != nil {
		return fmt.Errorf("read: %w", err)
	}

	_, readErr := io.Copy(io.Discard, newRegistryFileReader(object, entry))
	closeErr := object.Close()

	if readErr != nil {
		return fmt.Errorf("read: %w", readErr)
	}

	if closeErr != nil {
		return fmt.Errorf("close: %w", closeErr)
	}

	return nil
}
