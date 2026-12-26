package jobstore

import (
	"context"
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/secret"
)

// errRedactedKeyRefRead is the error of the key read of the test transaction.
var errRedactedKeyRefRead = errors.New("key read of the scope test")

// redactedKeyProvider implements the ItemKeys method of Tx. It is generic so
// that its result type is the interface of the port without a lint marker.
type redactedKeyProvider[K any] struct {
	keys K
}

// ItemKeys implements Tx.
func (p redactedKeyProvider[K]) ItemKeys(namespace.Fence) K { return p.keys }

// redactedBaseTx holds the transaction that the scope test never reaches: the
// scope check fails before any other call of the transaction.
type redactedBaseTx struct {
	Tx
}

// redactedKeyRefTx is the transaction of the key scope test: it answers a key
// read with errRedactedKeyRefRead, so a call that reaches the read fails with
// that error and not with the fence error.
type redactedKeyRefTx struct {
	redactedBaseTx
	redactedKeyProvider[secret.ItemKeyTx]
}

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

	in := &RedactInput{
		Redaction: history.Redaction{
			At: time.Unix(0, 0).UTC(),
			Item: history.ItemRef{
				Unit: history.Unit{Namespace: "other-ns", Tool: "opentofu", ID: "unt-1"},
				Kind: secret.ItemKindJobLog, Item: "jlv-old",
			},
			ID: "rdx-scope", By: history.Actor{Subject: "ana", TokenID: "tok-1", JobID: ""},
			Reason: "a token in the log", Cause: history.CauseRequest, ItemKey: "itk-scope",
			AuditHash: "", Blobs: nil, KeyBlobs: nil, Targets: nil,
		},
		Entry: audit.Entry{
			At: time.Unix(0, 0).UTC(), Namespace: "acme", Subject: "ana", IDPSubject: "", TokenID: "tok-1",
			Action: "unit:redact", Object: "opentofu:acme/unt-1", Version: "jlv-old", ValuePath: "",
			ValueCount: nil, Changes: nil, SourceIP: "192.0.2.1", UserAgent: "scope-test",
			Channel: audit.ChannelAPI, Kind: audit.KindChange, Outcome: audit.OutcomeSuccess, RequestID: "req-1",
			ObjectID: "unt-1", PrevHash: "", Hash: "", Sequence: 0, FenceVersion: 1, PrincipalKind: "",
			JobID: "", Reason: "a token in the log", Origin: nil,
		},
		Fence:   namespace.Fence{Namespace: "acme", FailoverVersion: 1},
		Targets: nil,
	}

	tx := redactedKeyRefTx{
		redactedBaseTx{Tx: nil},
		redactedKeyProvider[secret.ItemKeyTx]{keys: redactedKeyRefKeys{}},
	}

	_, err := redactedKeyRef(t.Context(), tx, in, &RedactTarget{Rule: nil, Mark: nil, What: "log version", ItemKey: ""})
	if !errors.Is(err, namespace.ErrFenced) {
		t.Fatalf("redactedKeyRef = %v, want ErrFenced", err)
	}
}
