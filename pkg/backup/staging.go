package backup

import (
	"bytes"
	"context"
	"crypto/md5" //nolint:gosec // The manifest records MD5 per ADR 30, for integrity, not security.
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"slices"

	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/secret"
)

// CheckStore is the live store ports that a server-side restore check needs
// (ADR 38 decision 3): it reads the live dialect and version through
// ExportPortable, proves the key-encryption key through PeekPortableKey, and
// stages the SQL part through StagePortable. It never loads into the live data.
type CheckStore interface {
	PortableExporter
	KeyPeeker
	PortableStager
	// DiscardStaging removes the staging area, if any. It leaves the live data
	// unchanged. A check-only restore calls it after the checks.
	DiscardStaging(ctx context.Context) error
}

// CheckInput holds one server-side restore check: the backup target to read
// from, the live store to stage in, the key-encryption key, the backup ID, and
// the installation name of this server, for the warning. A blank Installation
// disables the warning.
type CheckInput struct {
	Target       blob.Store
	Live         CheckStore
	Key          secret.Wrapper
	ID           ID
	Installation string
	// Stage is passed to the stage call: the kind that the manifest claims
	// and whether a dev backup is allowed. The store adapter compares it with
	// the live kind that it reads from its own database.
	Stage StageOptions
	// AfterStage runs after the stage call and its count checks, before the
	// staging area is discarded. An error fails the check and discards the
	// staging area. Nil skips it. The restore service uses it to look for dev
	// data in the staged data.
	AfterStage func(ctx context.Context) error
}

// CheckRestore runs every restore check of ADR 38 decision 3 in check-only
// mode: the manifest, the key-encryption key, every blob the manifest names
// with size and checksum, the SQL part with size and checksum, and the staged
// data with row counts, foreign keys, blob references and schema version. It
// loads the SQL part into the staging area only, then removes the staging
// area and applies nothing. The live data stays unchanged, also after a
// failed check. When the final discard fails, the staging area may remain:
// discard it again. It returns the Summary of the staged data with the
// warning, which is empty when the installation name is blank or among the
// primary installations of the manifest.
func CheckRestore(ctx context.Context, in CheckInput) (Summary, string, error) {
	var none Summary

	if err := ctx.Err(); err != nil {
		return none, "", fmt.Errorf("check restore of backup %s: %w", in.ID, err)
	}

	if in.Target == nil || in.Live == nil {
		return none, "", fmt.Errorf("check restore of backup %s: %w", in.ID, ErrMissingDependency)
	}

	plan, err := loadCheckPlan(ctx, in.Target, in.ID, in.Live)
	if err != nil {
		return none, "", err
	}

	if sqlErr := verifySQLPart(ctx, in.Target, in.ID, plan.manifest.Attempt, plan.manifest.SQLFiles); sqlErr != nil {
		return none, "", sqlErr
	}

	check := backupKeyCheck{
		target:   in.Target,
		peeker:   in.Live,
		id:       in.ID,
		manifest: plan.manifest,
		key:      in.Key,
	}

	// This check refuses a backup with a damaged list above, so the result
	// never names an unproven key.
	if _, keyErr := check.run(ctx, nil); keyErr != nil {
		return none, "", keyErr
	}

	if blobErr := verifyTargetBlobs(ctx, in.Target, plan.manifest.Blobs); blobErr != nil {
		return none, "", blobErr
	}

	staged, err := stageBackup(ctx, in.Target, in.Live, in.ID, stagePlan{
		attempt: plan.manifest.Attempt,
		want:    restoreWant(plan.manifest, plan.wantBlobs),
		files:   plan.manifest.SQLFiles,
		opts:    in.Stage,
	})
	if err != nil {
		return none, "", err
	}

	if stagedErr := checkStagedData(ctx, in, check, staged); stagedErr != nil {
		return none, "", stagedErr
	}

	if discardErr := in.Live.DiscardStaging(context.WithoutCancel(ctx)); discardErr != nil {
		return none, "", fmt.Errorf(
			"check restore of backup %s: discard staging area: %w (staging area may remain, discard it again)",
			in.ID,
			discardErr,
		)
	}

	return staged, restoreWarning(plan.manifest, in.Installation), nil
}

// checkStagedData checks the key-encryption key against the staged records,
// then runs the hook of the caller. It opens a key only when the manifest lists
// no wrapper ID: the check before the stage opened one otherwise. A check that
// fails discards the staging area.
func checkStagedData(ctx context.Context, in CheckInput, check backupKeyCheck, staged Summary) error {
	keyErr := check.checkIDs(ctx, staged.WrapperIDs)
	if keyErr == nil && len(check.manifest.WrapperIDs) == 0 {
		_, keyErr = check.run(ctx, staged.WrapperIDs)
	}

	if keyErr != nil {
		return discardAfter(ctx, in.Live, keyErr)
	}

	if in.AfterStage == nil {
		return nil
	}

	if afterErr := in.AfterStage(ctx); afterErr != nil {
		return discardAfter(ctx, in.Live, fmt.Errorf("check restore of backup %s: %w", in.ID, afterErr))
	}

	return nil
}

// checkPlan carries the checked manifest of one restore check with the decoded
// SQL checksum, the blob references and the live summary.
type checkPlan struct {
	manifest  Manifest
	wantSHA   []byte
	wantBlobs []BlobRef
	live      Summary
}

// loadCheckPlan reads the manifest, decodes its checksums, reads the live
// summary, and checks the dialect and the schema version.
func loadCheckPlan(ctx context.Context, target blob.Store, id ID, live CheckStore) (checkPlan, error) {
	manifest, err := readManifest(ctx, target, id)
	if err != nil {
		return checkPlan{}, err
	}

	wantSHA, err := parseSQLSHA(manifest, id)
	if err != nil {
		return checkPlan{}, err
	}

	// This check reads no record of operations, so it cannot prove that a
	// restore of this installation took a backup with a damaged list. It
	// refuses such a backup: fail closed.
	if len(manifest.Damaged) > 0 {
		return checkPlan{}, fmt.Errorf("backup %s: %w: %w", id, ErrDamagedListForeign, ErrCorrupt)
	}

	wantBlobs, err := restoreWantBlobs(manifest, id)
	if err != nil {
		return checkPlan{}, err
	}

	liveSum, _, err := live.ExportPortable(ctx, discardSink)
	if err != nil {
		return checkPlan{}, fmt.Errorf("check restore of backup %s: read live data: %w", id, err)
	}

	if schemaErr := checkRestoreSchema(manifest, liveSum, id); schemaErr != nil {
		return checkPlan{}, schemaErr
	}

	return checkPlan{manifest: manifest, wantSHA: wantSHA, wantBlobs: wantBlobs, live: liveSum}, nil
}

// stagePlan names what a stage checks: the summary the backup must match, and the
// table files to load.
type stagePlan struct {
	// attempt is the attempt directory that the manifest names.
	attempt string
	want    Summary
	files   []PortableFile
	opts    StageOptions
}

// stageBackup stages the table files of backup id in the live store. A failed
// stage removes the staging area before the error returns, so the live data
// stays unchanged.
func stageBackup(
	ctx context.Context, target blob.Store, live CheckStore, id ID, plan stagePlan,
) (Summary, error) {
	var none Summary

	staged, stageErr := live.StagePortable(
		ctx,
		portableOpener(ctx, target, id, plan.attempt),
		plan.want,
		plan.files,
		plan.opts,
	)
	if stageErr != nil {
		return none, discardAfter(ctx, live, fmt.Errorf("check restore of backup %s: %w", id, stageErr))
	}

	return staged, nil
}

// discardAfter discards the staging area after a check that failed with
// cause, also when ctx is canceled, and returns cause. When the discard fails
// too, it returns both errors, cause first, so that the operator sees that the
// staging area can remain.
func discardAfter(ctx context.Context, live CheckStore, cause error) error {
	if err := live.DiscardStaging(context.WithoutCancel(ctx)); err != nil {
		return errors.Join(cause,
			fmt.Errorf("discard staging area: %w (staging area may remain, discard it again)", err))
	}

	return cause
}

// discardSink is a sink that keeps no bytes: a summary reads the store through it.
func discardSink(string) (io.WriteCloser, error) {
	return nopSinkCloser{Writer: io.Discard}, nil
}

// nopSinkCloser is a writer whose Close does nothing.
type nopSinkCloser struct {
	io.Writer
}

// Close does nothing.
func (nopSinkCloser) Close() error {
	return nil
}

// verifyTargetBlobs checks that the target holds every blob the manifest names,
// with the recorded size and MD5. It writes nothing.
func verifyTargetBlobs(ctx context.Context, target blob.Store, refs []ManifestBlob) error {
	for _, ref := range refs {
		if err := verifyTargetBlob(ctx, target, ref); err != nil {
			return err
		}
	}

	return nil
}

// verifyTargetBlob Gets one blob from the target and compares its bytes with
// the size and MD5 of the manifest. It writes nothing.
func verifyTargetBlob(ctx context.Context, target blob.Store, ref ManifestBlob) error {
	wantMD5, err := hex.DecodeString(ref.MD5)
	if err != nil || len(wantMD5) != md5.Size {
		return fmt.Errorf("%w: blob %q MD5 %q", ErrCorrupt, ref.Key, ref.MD5)
	}

	source, err := blob.ParseKey("blobs/" + ref.Key)
	if err != nil {
		return fmt.Errorf("restore blob key %q: %w", ref.Key, err)
	}

	reader, err := target.Get(ctx, source)
	if err != nil {
		if isNotFound(err) {
			return &MissingObjectError{Key: source}
		}

		return fmt.Errorf("read backup object %q: %w", source, err)
	}

	counter := &md5SizeWriter{hash: blob.NewMD5(), size: 0}

	_, copyErr := io.Copy(io.Discard, io.TeeReader(reader, counter))
	closeErr := reader.Close()

	if copyErr != nil {
		return fmt.Errorf("read backup object %q: %w", source, copyErr)
	}

	if closeErr != nil {
		return fmt.Errorf("close backup object %q: %w", source, closeErr)
	}

	if counter.size != ref.Size || !bytes.Equal(counter.hash.Sum(nil), wantMD5) {
		return &objectDiffersError{
			detail: fmt.Errorf("%w: blob %q holds %d bytes, the manifest names %d",
				ErrCorrupt, ref.Key, counter.size, ref.Size),
			key: source,
		}
	}

	return nil
}

// backupKeyCheck carries one key-encryption key check: the backup target to
// read the SQL part from, the peeker that knows the stream format, the backup
// ID, the manifest, and the key-encryption key.
type backupKeyCheck struct {
	target   blob.Store
	peeker   KeyPeeker
	id       ID
	manifest Manifest
	key      secret.Wrapper
}

// run proves that the server can read the data of the backup: checkIDs with
// records, and then one key of the backup that the key-encryption key opens.
// records are the wrapper IDs that the staged records name, and nil before the
// stage. A backup with no wrapper ID needs no key. It reads the key files one
// time.
//
// The result names the key when the backup holds no copy of any key that it
// wraps, so that nothing proves it. Otherwise its count is zero.
func (c backupKeyCheck) run(ctx context.Context, records []string) (UnprovenKey, error) {
	if err := c.checkIDs(ctx, records); err != nil {
		return UnprovenKey{WrapperID: "", ItemKeys: 0}, err
	}

	if len(c.manifest.WrapperIDs) == 0 && len(records) == 0 {
		return UnprovenKey{WrapperID: "", ItemKeys: 0}, nil
	}

	return c.openKey(ctx)
}

// checkIDs proves that the key-encryption key is the key of the backup, and
// reads no key. The manifest must list its ID, or list none, and each ID of
// records must be its ID: a record of another key does not open after the
// restore. The *MissingKeysError of a refusal names each ID that the server
// does not hold: when the manifest refuses the key, the IDs of the manifest and
// of records.
//
// Defense in depth: the manifest and the records are checked apart. The check
// of the records stays because a manifest can leave an ID out, as the manifests
// of earlier versions do, and it does not rely on the manifest. The form of the
// IDs of the records is checked here for the same reason.
func (c backupKeyCheck) checkIDs(ctx context.Context, records []string) error {
	if err := checkWrapperIDs(records); err != nil {
		return fmt.Errorf("restore backup %s: the staged records: %w", c.id, err)
	}

	notHeld := func(id string) bool { return c.key == nil || c.key.ID() != id }
	listed := c.manifest.WrapperIDs

	needed := records
	if len(listed) > 0 && (c.key == nil || !slices.Contains(listed, c.key.ID())) {
		needed = append(slices.Clone(listed), records...)
	}

	var missing []string

	seen := make(map[string]struct{}, len(needed))

	for _, id := range needed {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("restore backup %s: check the key-encryption key: %w", c.id, err)
		}

		if _, done := seen[id]; !done && notHeld(id) {
			missing = append(missing, id)
		}

		seen[id] = struct{}{}
	}

	if len(missing) > 0 {
		return fmt.Errorf("restore backup %s: %w", c.id, newMissingKeysError(c.key, missing))
	}

	return nil
}

// openKey proves that the key-encryption key opens one key of the backup: a
// data key, an installation data key, or, when the backup holds neither, an
// item key with its blob in the target.
func (c backupKeyCheck) openKey(ctx context.Context) (UnprovenKey, error) {
	none := UnprovenKey{WrapperID: "", ItemKeys: 0}
	open := portableOpener(ctx, c.target, c.id, c.manifest.Attempt)

	err := OpenPortableKey(ctx, c.peeker, open, c.manifest.SQLFiles, c.key)
	if err == nil {
		return none, nil
	}

	if !errors.Is(err, ErrNoDataKey) {
		return none, fmt.Errorf("restore backup %s: %w", c.id, err)
	}

	unproven, err := c.openItemKey(ctx, open)
	if err != nil {
		return none, fmt.Errorf("restore backup %s: %w", c.id, err)
	}

	return unproven, nil
}

// OpenPortableKey proves that key opens one data key of the SQL part in
// files, read with open, before a restore writes anything. It reads a key of
// key.ID() from the secret_keys file. When that file holds none, it reads one
// from the installation_secret_keys file through the InstallationKeyPeeker of
// peeker, and returns ErrKeyUnchecked when peeker does not implement it.
// Every error about the key names DUSTPAN_KEY_ENCRYPTION_KEY.
func OpenPortableKey(
	ctx context.Context, peeker KeyPeeker, open PortableOpener, files []PortableFile, key secret.Wrapper,
) error {
	if key == nil {
		return fmt.Errorf("open a data key of the backup: set DUSTPAN_KEY_ENCRYPTION_KEY: %w",
			secret.ErrKeyNotConfigured)
	}

	wrapped, installation, err := peekAnyBackupKey(ctx, peeker, open, files, key.ID())
	if err != nil {
		return err
	}

	openKey := secret.OpenKey
	if installation {
		openKey = secret.OpenInstallationKey
	}

	opened, err := openKey(ctx, key, wrapped)
	if err != nil {
		return fmt.Errorf("key %q does not open the backup: "+
			"set DUSTPAN_KEY_ENCRYPTION_KEY to the matching key: %w", key.ID(), err)
	}

	clear(opened)

	return nil
}

// peekAnyBackupKey reads one data key of wrapperID from the secret_keys file,
// or else from the installation_secret_keys file. It reports whether the key
// is an installation key.
func peekAnyBackupKey(
	ctx context.Context, peeker KeyPeeker, open PortableOpener, files []PortableFile, wrapperID string,
) (secret.WrappedKey, bool, error) {
	var none secret.WrappedKey

	wrapped, err := peekBackupKey(ctx, peeker, open, files, wrapperID)
	if err == nil || !errors.Is(err, ErrNoDataKey) {
		return wrapped, false, err
	}

	installation, ok := peeker.(InstallationKeyPeeker)
	if !ok {
		return none, false, fmt.Errorf("the store cannot read the installation keys of the backup, "+
			"so the restore cannot check the key-encryption key: %w", ErrKeyUnchecked)
	}

	file, ok := portableFileOf(files, "installation_secret_keys")
	if !ok {
		return none, false, fmt.Errorf("the SQL part holds no installation_secret_keys file: %w", ErrCorrupt)
	}

	wrapped, err = installation.PeekPortableInstallationKey(ctx, open, file, wrapperID)
	if err != nil {
		return none, false, fmt.Errorf("read backup key of %q: %w", file.Path, err)
	}

	return wrapped, true, nil
}

// peekBackupKey reads one data key of wrapperID from the secret_keys file of the
// SQL part, without loading any store.
func peekBackupKey(
	ctx context.Context, peeker KeyPeeker, open PortableOpener, files []PortableFile, wrapperID string,
) (secret.WrappedKey, error) {
	var none secret.WrappedKey

	file, ok := portableFileOf(files, "secret_keys")
	if !ok {
		return none, fmt.Errorf("the SQL part holds no secret_keys file: %w", ErrCorrupt)
	}

	wrapped, peekErr := peeker.PeekPortableKey(ctx, open, file, wrapperID)
	if peekErr != nil {
		return none, fmt.Errorf("read backup key of %q: %w", file.Path, peekErr)
	}

	return wrapped, nil
}
