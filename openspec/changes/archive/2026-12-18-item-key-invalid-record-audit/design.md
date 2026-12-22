## Context

Three layers check that a stored item key record names a valid blob: the row codec of the store adapter, the key build in the sealer, and `ItemKeyBlobs.Get`. None of them wrote an audit entry.

## Decision

The sealer calls `ItemKeyBlobs.KeyOfRecord`, which builds the key and records a refusal in one step, so the sealer cannot build a key from a record without the record of a refusal. `Get` records its own refusal. An index refusal (`ErrInvalidItemRef` after `checkRef` accepted the reference) is recorded by the sealer. The store adapter cannot write the entry (it has no recorder), so the sealer records the adapter's refusal.

No structure removes the need for the record at each layer: each layer is a separate guard. A mutation test covers each record.

## Contract

```go
// internal/scopeaudit
type IntegrityRecorder interface {
	RecordMismatch(ctx context.Context, ns namespace.ID, op string) error
	RecordInvalidRecord(ctx context.Context, ns namespace.ID, op string) error // ErrInvalidRecord for op != "get"
}
const ActionInvalidRecord = "blob:invalid-record"

// pkg/secret
func (b *ItemKeyBlobs) KeyOfRecord(ctx context.Context, ns namespace.ID, id ItemKeyID, info ItemKeyBlobInfo) (blob.Key, error) // ErrInvalidItemRef
func (b *ItemKeyBlobs) RefuseInvalidRecord(ctx context.Context, ns namespace.ID, err error) error
```
