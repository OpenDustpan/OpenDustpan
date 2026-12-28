package storetest

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/secret"
	"opendustpan.org/opendustpan/pkg/secret/secrettest"
	"opendustpan.org/opendustpan/pkg/stack"
)

// StackReader reads the stack of an update, for its stable ID.
type StackReader interface {
	GetStack(ctx context.Context, ref stack.Ref) (stack.Stack, error)
}

// updateKeyWrapper is the wrapper ID of each key of UpdateKey. The seed of the backup
// cases has a data key with the same ID, as a stack with secrets has.
const updateKeyWrapper = "kek-1"

// UpdateKey returns the prepared item key of the new update u. The store writes
// its record with the update. No blob exists, so the suites of the stores need
// no sealer. For a stack that does not exist, the key names an ID that no stack
// has.
func UpdateKey(tb testing.TB, s StackReader, u stack.Update) secret.PreparedItemKey {
	tb.Helper()

	st, err := s.GetStack(tb.Context(), u.Ref)
	if err != nil && !errors.Is(err, stack.ErrNotFound) {
		tb.Fatalf("stack of update %s: %v", u.ID, err)
	}

	id := st.ID
	if err != nil {
		id = "stk-none"
	}

	ref, err := stack.UpdateItem(u.Ref.Namespace, id, u.ID)
	if err != nil {
		tb.Fatalf("item of update %s: %v", u.ID, err)
	}

	return secrettest.PreparedKeyWrapped(tb, ref, updateKeyWrapper)
}

// updateKeyBlobRef returns the reference to the wrapped key of u that a backup of s
// must hold. It comes from the stored record of the key.
func updateKeyBlobRef(t *testing.T, s any, u stack.Update) backup.BlobRef {
	t.Helper()

	store, ok := s.(interface {
		itemKeySource
		StackReader
	})
	if !ok {
		t.Fatalf("store %T keeps no item keys", s)
	}

	k, err := store.GetItemKey(t.Context(), UpdateKey(t, store, u).Ref())
	if err != nil {
		t.Fatalf("item key of update %s: %v", u.ID, err)
	}

	ns, err := store.GetNamespace(t.Context(), u.Ref.Namespace)
	if err != nil {
		t.Fatalf("namespace of update %s: %v", u.ID, err)
	}

	return backup.BlobRef{
		MD5: k.Blob.MD5, Size: k.Blob.Size, Sealed: false,
		Key: fmt.Sprintf("namespaces/%s/item-keys/%s/v%d-%s", ns.ID, k.ID, k.Blob.Version, k.Blob.Attempt),
	}
}
