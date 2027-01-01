package backup

import (
	"context"
	"fmt"

	"opendustpan.org/opendustpan/pkg/blob"
)

// backupLists is what a manifest holds for its lists.
type backupLists struct {
	unverified    []string
	blobs         listParts
	damaged       listParts
	registryFiles listParts
}

// checkedLists is the lists of a backup that checkLists read in full and
// accepted. Only checkLists makes one. A reader of it compares the SHA-256 of
// each part again.
type checkedLists struct {
	target blob.Store
	prefix attemptPrefix
	lists  backupLists
	limits backupLimits
}

// blobs returns a reader of the list of the blobs.
func (c checkedLists) blobs() (*listReader[blobLine], error) {
	return newListReader[blobLine](c.target, c.prefix, listBlobs, c.lists.blobs, c.limits)
}

// damaged returns a reader of the list of the damaged blobs.
func (c checkedLists) damaged() (*listReader[DamagedBlob], error) {
	return newListReader[DamagedBlob](c.target, c.prefix, listDamaged, c.lists.damaged, c.limits)
}

// registryFiles returns a reader of the list of the registry files.
func (c checkedLists) registryFiles() (*listReader[registryLine], error) {
	return newListReader[registryLine](c.target, c.prefix, listRegistryFiles, c.lists.registryFiles, c.limits)
}

// checkLists reads each part of the three lists one time, and holds one part of
// each list in memory. It checks the rules of each list and the rules between
// the lists:
//
//   - A key is in one of the blobs, the damaged blobs and the unverified keys
//     only.
//   - Each registry file has its blob in the blobs, not sealed, with the same
//     size and SHA-256, or in the damaged blobs, with the same size.
//   - Each damaged registry file has its release in the registry files.
//   - Each registry file stays within the size limit of a
//     restore.
func checkLists(
	ctx context.Context, target blob.Store, prefix attemptPrefix, lists backupLists, limits backupLimits,
) (checkedLists, error) {
	out := checkedLists{target: target, prefix: prefix, lists: lists, limits: limits}

	check, err := newListCheck(ctx, out)
	if err != nil {
		return checkedLists{}, err
	}

	if err := check.run(ctx); err != nil {
		return checkedLists{}, err
	}

	return out, nil
}

// listCheck holds the position in each list while checkLists merges them.
type listCheck struct {
	files      *listReader[registryLine]
	named      *namedReader
	unverified map[string]bool
	file       registryLine
	fileKey    string
	more       bool
}

func newListCheck(ctx context.Context, lists checkedLists) (*listCheck, error) {
	named, err := newNamedReader(ctx, lists)
	if err != nil {
		return nil, err
	}

	files, err := lists.registryFiles()
	if err != nil {
		return nil, err
	}

	unverified := make(map[string]bool, len(lists.lists.unverified))
	for _, key := range lists.lists.unverified {
		unverified[key] = true
	}

	c := &listCheck{
		files: files, named: named, unverified: unverified,
		file: registryLine{Namespace: "", SHA256: "", Release: "", Version: "", Size: 0}, fileKey: "", more: false,
	}

	if nextErr := c.nextFile(ctx); nextErr != nil {
		return nil, nextErr
	}

	return c, nil
}

// run reads the blobs and the damaged blobs in the order of their keys, with
// the registry files next to them.
func (c *listCheck) run(ctx context.Context) error {
	for {
		entry, more, err := c.named.next(ctx)
		if err != nil {
			return err
		}

		if !more {
			break
		}

		if c.unverified[entry.key] {
			return corruptList(entry.list, "the key %q is also in the unverified keys", truncateKey(entry.key))
		}

		if err := c.compare(ctx, entry); err != nil {
			return err
		}
	}

	if c.more {
		return c.noBlob()
	}

	return nil
}

// compare checks entry with the registry file at the position.
func (c *listCheck) compare(ctx context.Context, entry namedBlob) error {
	if c.more && c.fileKey < entry.key {
		return c.noBlob()
	}

	if !c.more || c.fileKey != entry.key {
		if _, file := registryFileSHAOfKey(entry.key); file && entry.list == listDamaged {
			return fmt.Errorf("damaged blob %q: %w: %w", truncateKey(entry.key), errUnnamedRegistryFile, ErrCorrupt)
		}

		return nil
	}

	same := entry.size == c.file.Size
	if entry.list == listBlobs {
		same = same && !entry.sealed && entry.sha == c.file.SHA256
	}

	if !same {
		return corruptList(listRegistryFiles, "the file %q differs from its blob", truncateKey(c.fileKey))
	}

	return c.nextFile(ctx)
}

// noBlob returns the refusal of the registry file at the position.
func (c *listCheck) noBlob() error {
	return corruptList(listRegistryFiles, "the file %q has no blob in the backup", truncateKey(c.fileKey))
}

// nextFile goes to the next registry file, and checks the size limits of a
// restore.
func (c *listCheck) nextFile(ctx context.Context) error {
	var err error

	c.file, c.more, err = c.files.next(ctx)
	if err != nil || !c.more {
		return err
	}

	if c.fileKey, err = c.file.orderKey(); err != nil {
		return err
	}

	if err := checkRegistryFileSize(c.file.Size); err != nil {
		return fmt.Errorf("registry file %q: %w: %w", truncateKey(c.fileKey), err, ErrCorrupt)
	}

	return nil
}

// namedBlob is a key that the data of a backup names, with what the backup
// holds for it.
type namedBlob struct {
	list   listName
	key    string
	sha    string
	size   int64
	sealed bool
}

// namedReader gives the blobs and the damaged blobs as one list in the order of
// their keys.
type namedReader struct {
	blobs       *listReader[blobLine]
	damaged     *listReader[DamagedBlob]
	blob        blobLine
	bad         DamagedBlob
	moreBlobs   bool
	moreDamaged bool
}

func newNamedReader(ctx context.Context, lists checkedLists) (*namedReader, error) {
	blobs, err := lists.blobs()
	if err != nil {
		return nil, err
	}

	damaged, err := lists.damaged()
	if err != nil {
		return nil, err
	}

	r := &namedReader{
		blobs:       blobs,
		damaged:     damaged,
		blob:        blobLine{Key: "", MD5: "", SHA256: "", Size: 0, Sealed: false},
		bad:         DamagedBlob{Key: "", State: "", Reason: "", MD5: "", Size: 0, Sealed: false},
		moreBlobs:   false,
		moreDamaged: false,
	}

	if r.blob, r.moreBlobs, err = blobs.next(ctx); err != nil {
		return nil, err
	}

	if r.bad, r.moreDamaged, err = damaged.next(ctx); err != nil {
		return nil, err
	}

	return r, nil
}

// next returns the entry with the lowest key, and false after the last one. A
// key that is in the two lists is ErrCorrupt.
func (r *namedReader) next(ctx context.Context) (namedBlob, bool, error) {
	var (
		err  error
		none namedBlob
	)

	switch {
	case r.moreBlobs && r.moreDamaged && r.blob.Key == r.bad.Key:
		return none, false, corruptList(listDamaged, "the key %q is also in the blobs", truncateKey(r.bad.Key))
	case r.moreBlobs && (!r.moreDamaged || r.blob.Key < r.bad.Key):
		out := namedBlob{
			list: listBlobs, key: r.blob.Key, sha: r.blob.SHA256, size: r.blob.Size, sealed: r.blob.Sealed,
		}
		r.blob, r.moreBlobs, err = r.blobs.next(ctx)

		return out, err == nil, err
	case r.moreDamaged:
		out := namedBlob{list: listDamaged, key: r.bad.Key, sha: "", size: r.bad.Size, sealed: r.bad.Sealed}
		r.bad, r.moreDamaged, err = r.damaged.next(ctx)

		return out, err == nil, err
	default:
		return none, false, nil
	}
}
