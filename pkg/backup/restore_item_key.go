package backup

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"

	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/secret"
)

// maxNamedWrappers bounds the wrapper IDs in the text of a MissingKeysError:
// the IDs come from the backup.
const maxNamedWrappers = 20

// MissingKeysError reports a backup with records of key-encryption keys that
// the server does not hold. It unwraps to secret.ErrKeyNotConfigured when the
// server has no key, and to secret.ErrWrapperMismatch when it has another
// one. A wrapper ID names a key and holds no key material.
type MissingKeysError struct {
	cause error
	// WrapperIDs are the IDs that the server does not hold, in the order of
	// the backup.
	WrapperIDs []string
}

// newMissingKeysError returns the refusal of a server that holds key, which
// can be nil, for the wrapper IDs missing.
func newMissingKeysError(key secret.Wrapper, missing []string) *MissingKeysError {
	if key == nil {
		return &MissingKeysError{WrapperIDs: missing, cause: secret.ErrKeyNotConfigured}
	}

	return &MissingKeysError{WrapperIDs: missing, cause: secret.ErrWrapperMismatch}
}

// Error implements error.
func (e *MissingKeysError) Error() string {
	return fmt.Sprintf("the server does not hold the key-encryption key %s of the backup: "+
		"set DUSTPAN_KEY_ENCRYPTION_KEY to the matching key: %v", e.names(), e.cause)
}

// Unwrap returns the sentinel of the refusal.
func (e *MissingKeysError) Unwrap() error {
	return e.cause
}

// names returns the quoted wrapper IDs, at most maxNamedWrappers of them, and
// the count of the rest.
func (e *MissingKeysError) names() string {
	shown := e.WrapperIDs[:min(len(e.WrapperIDs), maxNamedWrappers)]
	quoted := make([]string, 0, len(shown))

	for _, id := range shown {
		// Defense in depth: the readers of the manifest and of the staged
		// records bound the length of an ID. This bound stays because it does
		// not rely on them: the text goes to the restore row and to the log.
		quoted = append(quoted, strconv.Quote(truncateKey(id)))
	}

	text := strings.Join(quoted, ", ")
	if rest := len(e.WrapperIDs) - len(shown); rest > 0 {
		text += fmt.Sprintf(" and %d more", rest)
	}

	return text
}

// UnprovenKey is a key-encryption key that a restore could not prove, because
// the backup holds no copy of any key that it wraps: the backup before an
// earlier restore found the blob of each of these item keys missing or damaged.
// A count of zero means that no key is unproven.
type UnprovenKey struct {
	// WrapperID names the key-encryption key. It holds no key material.
	WrapperID string `json:"wrapperID"`
	// ItemKeys counts the item keys that the key wraps. Not one of them has a
	// copy in the backup.
	ItemKeys int64 `json:"itemKeys"`
}

// itemKeyCopies says where the item keys of one key-encryption key are.
type itemKeyCopies struct {
	// namespace and record are the first item key with a copy in the backup.
	// The namespace is empty when no item key has one.
	namespace namespace.ID
	record    secret.ItemKey
	// notHeld counts the item keys whose blob the damaged list names.
	notHeld int64
	// missing is the first blob key that neither list of the manifest names.
	missing string
	// other is the first record that the damaged list names and whose key is
	// not the key of a log or a plan. It is empty when there is none.
	other secret.ItemKeyID
}

// isLogOrPlan reports whether an item key of kind seals only an event log, a
// plan or a job log. The restore goes on with a key that it could not prove
// only for these. A kind that is not here refuses the restore.
//
// An item key of the kind ItemKindState seals the event log of a Pulumi update
// and nothing else now. The journal of an update is state until its result is
// stored as a version, because the server builds the checkpoint from it and it
// can be the only record of a created resource. No item key seals the journal, a
// checkpoint or a state version, so a lost key loses no state. When an item key
// starts to seal one of them, the kind must leave this list. The cases of
// storetest.RunEventSealing and of storetest.RunWorkspace for the state, and the
// restore case of a running update with a journal, fail then.
func isLogOrPlan(kind secret.ItemKind) bool {
	switch kind {
	case secret.ItemKindState, secret.ItemKindPlan, secret.ItemKindJobLog:
		return true
	case secret.ItemKindFileSet, secret.ItemKindUnstoredState:
		// The file set holds the uploaded source of a run, and the recovery
		// file holds the state of a changing step while its hold stands.
		return false
	}

	return false
}

// itemKeyFinder sorts the item keys of a backup by the lists of its manifest.
type itemKeyFinder struct {
	held    map[string]struct{}
	damaged map[string]struct{}
	err     error
	found   itemKeyCopies
}

// visit adds one item key of the namespace ns.
func (f *itemKeyFinder) visit(ns namespace.ID, record secret.ItemKey) {
	live, err := secret.ItemKeyBlobKey(ns, record)
	if err != nil {
		f.err = errors.Join(f.err, fmt.Errorf("item key blob of the backup: %w: %w", err, ErrCorrupt))

		return
	}

	_, held := f.held[live.String()]
	_, damaged := f.damaged[live.String()]

	switch {
	case held:
		if f.found.namespace == "" {
			f.found.namespace, f.found.record = ns, record
		}
	case damaged:
		f.found.notHeld++

		if f.found.other == "" && !isLogOrPlan(record.Ref.Kind) {
			f.found.other = record.ID
		}
	default:
		// The blob is in no list, so the backup proves nothing about it. Each
		// such blob refuses, and the error names the first one.
		if f.found.missing == "" {
			f.found.missing = live.String()
		}
	}
}

// findItemKeys reads the item keys of the key-encryption key of c and looks
// for the blob of each one in the lists of the manifest.
func (c backupKeyCheck) findItemKeys(ctx context.Context, open PortableOpener) (itemKeyCopies, error) {
	var none itemKeyCopies

	finder := itemKeyFinder{
		found:   none,
		held:    make(map[string]struct{}, len(c.manifest.Blobs)),
		damaged: make(map[string]struct{}, len(c.manifest.Damaged)),
		err:     nil,
	}

	for i := range c.manifest.Blobs {
		finder.held[c.manifest.Blobs[i].Key] = struct{}{}
	}

	for i := range c.manifest.Damaged {
		finder.damaged[c.manifest.Damaged[i].Key] = struct{}{}
	}

	err := c.peeker.VisitPortableItemKeys(ctx, open, c.manifest.SQLFiles, c.key.ID(), finder.visit)
	if err != nil {
		return finder.found, fmt.Errorf("read the item keys of the backup: %w", err)
	}

	return finder.found, finder.err
}

// openItemKey proves that the key-encryption key opens one item key of the
// backup. The SQL part holds the record of an item key, and the target holds
// the wrapped key as a blob. It opens the first record whose blob the manifest
// lists. When there is none, and the damaged list of the manifest names the
// blob of each record, the backup has nothing that this key can open or lose:
// it returns an UnprovenKey. Every other record with no blob in the backup
// refuses the restore, and so does an item key that does not seal a log or a
// plan. The caller looks for a data key and an installation data key first: a
// backup with one of them never gets here, also when that key does not open.
func (c backupKeyCheck) openItemKey(ctx context.Context, open PortableOpener) (UnprovenKey, error) {
	none := UnprovenKey{WrapperID: "", ItemKeys: 0}

	found, err := c.findItemKeys(ctx, open)
	if err != nil {
		return none, err
	}

	switch {
	case found.namespace != "":
		return none, c.openItemKeyRecord(ctx, found.namespace, found.record)
	case found.missing != "":
		key, err := blob.ParseKey("blobs/" + found.missing)
		if err != nil {
			return none, fmt.Errorf("item key blob of the backup: %w: %w", err, ErrCorrupt)
		}

		return none, &MissingObjectError{Key: key}
	case found.notHeld == 0:
		return none, fmt.Errorf("the backup holds no key of %q: %w", c.key.ID(), ErrNoDataKey)
	case found.other != "":
		// Defense in depth: the store adapter refuses a record of an unknown
		// kind too. This check stays so that a new kind does not pass before
		// isLogOrPlan names it.
		return none, fmt.Errorf(
			"the backup holds no copy of the item key %s, which is not the key of a log or a plan, "+
				"so the restore cannot check the key-encryption key %q: %w",
			found.other,
			c.key.ID(),
			ErrCorrupt,
		)
	default:
		return UnprovenKey{WrapperID: c.key.ID(), ItemKeys: found.notHeld}, nil
	}
}

// openItemKeyRecord proves that the key-encryption key opens the blob of
// record, an item key of the namespace ns.
func (c backupKeyCheck) openItemKeyRecord(ctx context.Context, ns namespace.ID, record secret.ItemKey) error {
	wrapped, err := readTargetItemKey(ctx, c.target, ns, record)
	if err != nil {
		return err
	}

	opened, err := secret.OpenItemKey(ctx, c.key, record, wrapped)
	if errors.Is(err, secret.ErrItemKeyBlobMismatch) {
		return fmt.Errorf("item key blob of the backup: %w: %w", err, ErrCorrupt)
	}

	if err != nil {
		return fmt.Errorf("key %q does not open the backup: "+
			"set DUSTPAN_KEY_ENCRYPTION_KEY to the matching key: %w", c.key.ID(), err)
	}

	clear(opened)

	return nil
}

// readTargetItemKey reads the wrapped key of record, an item key of the
// namespace ns, from the backup target.
func readTargetItemKey(
	ctx context.Context, target blob.Store, ns namespace.ID, record secret.ItemKey,
) ([]byte, error) {
	live, err := secret.ItemKeyBlobKey(ns, record)
	if err != nil {
		return nil, fmt.Errorf("item key blob of the backup: %w: %w", err, ErrCorrupt)
	}

	key, err := blob.ParseKey("blobs/" + live.String())
	if err != nil {
		return nil, fmt.Errorf("item key blob of the backup: %w: %w", err, ErrCorrupt)
	}

	reader, err := target.Get(ctx, key)
	if err != nil {
		if isNotFound(err) {
			return nil, &MissingObjectError{Key: key}
		}

		return nil, fmt.Errorf("read backup object %q: %w", key, err)
	}

	// One byte more than the limit: secret.OpenItemKey refuses a longer blob,
	// because its size is not the size of the record.
	data, readErr := io.ReadAll(io.LimitReader(reader, secret.MaxWrappedItemKeyBytes+1))
	if err := errors.Join(readErr, reader.Close()); err != nil {
		return nil, fmt.Errorf("read backup object %q: %w", key, err)
	}

	return data, nil
}
