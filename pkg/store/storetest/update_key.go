package storetest

import (
	"context"
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/secret"
	"opendustpan.org/opendustpan/pkg/secret/secrettest"
	"opendustpan.org/opendustpan/pkg/stack"
)

// StackReader reads the stack of an update, for its stable ID.
type StackReader interface {
	GetStack(ctx context.Context, ref stack.Ref) (stack.Stack, error)
}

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

	return secrettest.PreparedKey(tb, ref)
}
