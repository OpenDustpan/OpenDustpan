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

// openItemKey proves that the key-encryption key opens one item key of the
// backup. The SQL part holds the record of an item key, and the target holds
// the wrapped key as a blob.
func (c backupKeyCheck) openItemKey(ctx context.Context, open PortableOpener) error {
	ns, record, err := c.peeker.PeekPortableItemKey(ctx, open, c.manifest.SQLFiles, c.key.ID())
	if err != nil {
		return fmt.Errorf("read an item key of the backup: %w", err)
	}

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
