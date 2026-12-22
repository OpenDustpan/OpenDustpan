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
		quoted = append(quoted, strconv.Quote(id))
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
	WrapperID string `json:"wrapperId"`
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
}

// findItemKeys reads the item keys of the key-encryption key of c and looks
// for the blob of each one in the lists of the manifest.
func (c backupKeyCheck) findItemKeys(ctx context.Context, open PortableOpener) (itemKeyCopies, error) {
	held := make(map[string]struct{}, len(c.manifest.Blobs))
	for _, ref := range c.manifest.Blobs {
		held[ref.Key] = struct{}{}
	}

	damaged := make(map[string]struct{}, len(c.manifest.Damaged))
	for _, ref := range c.manifest.Damaged {
		damaged[ref.Key] = struct{}{}
	}

	var (
		out    itemKeyCopies
		keyErr error
	)

	err := c.peeker.VisitPortableItemKeys(ctx, open, c.manifest.SQLFiles, c.key.ID(),
		func(ns namespace.ID, record secret.ItemKey) {
			live, err := secret.ItemKeyBlobKey(ns, record)
			if err != nil {
				keyErr = errors.Join(keyErr, fmt.Errorf("item key blob of the backup: %w: %w", err, ErrCorrupt))

				return
			}

			if _, ok := held[live.String()]; ok {
				if out.namespace == "" {
					out.namespace, out.record = ns, record
				}

				return
			}

			if _, ok := damaged[live.String()]; ok {
				out.notHeld++

				return
			}

			if out.missing == "" {
				out.missing = live.String()
			}
		})
	if err != nil {
		return out, fmt.Errorf("read the item keys of the backup: %w", err)
	}

	return out, keyErr
}

// openItemKey proves that the key-encryption key opens one item key of the
// backup. The SQL part holds the record of an item key, and the target holds
// the wrapped key as a blob. It opens the first record whose blob the manifest
// lists. When there is none, and the damaged list of the manifest names the
// blob of each record, the backup has nothing that this key can open or lose:
// it returns an UnprovenKey. Every other record with no blob in the backup
// refuses the restore.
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
