package jobstore

import (
	"context"
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/secret"
)

// errRedactedKeyRefRead is the error of the key read of the test transaction.
var errRedactedKeyRefRead = errors.New("key read of the scope test")

// redactedKeyRefTx is the transaction of the key scope test: it answers a key
// read with errRedactedKeyRefRead, so a call that reaches the read fails with
// that error and not with the fence error.
type redactedKeyRefTx struct {
	Tx
}

// ItemKeys implements Tx.
func (redactedKeyRefTx) ItemKeys(namespace.Fence) secret.ItemKeyTx { return redactedKeyRefKeys{} }

type redactedKeyRefKeys struct{}

// CreateItemKey implements secret.ItemKeyTx.
func (redactedKeyRefKeys) CreateItemKey(context.Context, secret.ItemKey) (secret.ItemKey, error) {
	return secret.ItemKey{}, errRedactedKeyRefRead
}

// GetItemKey implements secret.ItemKeyTx.
func (redactedKeyRefKeys) GetItemKey(context.Context, secret.ItemRef) (secret.ItemKey, error) {
	return secret.ItemKey{}, errRedactedKeyRefRead
}

// GetNamespace implements secret.ItemKeyTx.
func (redactedKeyRefKeys) GetNamespace(context.Context, namespace.Name) (namespace.Namespace, error) {
	return namespace.Namespace{}, namespace.ErrNotFound
}

// TestRedactedKeyRefRefusesAKeyOfAnotherNamespace calls the key scope check with
// an item of another namespace than the fence. The transaction answers any key
// read with another error, so the fence error and the text come from the scope
// check alone.
func TestRedactedKeyRefRefusesAKeyOfAnotherNamespace(t *testing.T) {
	t.Parallel()

	in := &redactInput{
		r: history.Redaction{Item: history.ItemRef{
			Unit: history.Unit{Namespace: "other-ns", Tool: "opentofu", ID: "unt-1"},
			Kind: secret.ItemKindJobLog, Item: "jlv-old",
		}},
		f: namespace.Fence{Namespace: "acme", FailoverVersion: 1},
	}

	_, err := redactedKeyRef(t.Context(), redactedKeyRefTx{}, in, &redactTarget{what: "log version"})
	if !errors.Is(err, namespace.ErrFenced) {
		t.Fatalf("redactedKeyRef = %v, want ErrFenced", err)
	}
}
