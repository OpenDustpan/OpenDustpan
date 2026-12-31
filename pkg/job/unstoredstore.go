//nolint:exhaustruct_v5 // Optional fields keep their zero values.
package job

import (
	"bytes"
	"context"
	"crypto/md5" //nolint:gosec // Integrity of stored bytes for backup copies, as for log chunks.
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"strconv"
	"time"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/secret"
)

// MaxUnstoredStateBytes bounds one recovery file. It is the default limit of
// one state upload (workspace.DefaultMaxStateBytes).
const MaxUnstoredStateBytes = 32 << 20

// UnstoredStoreConfig holds the dependencies of UnstoredStore.
type UnstoredStoreConfig struct {
	Records    UnstoredStates
	Blobs      *ArtifactBlobs
	Sealer     secret.ItemSealer
	Namespaces NamespaceReader
	Now        func() time.Time
}

// UnstoredStore seals, reads and records the recovery files of changing steps.
type UnstoredStore struct {
	records    UnstoredStates
	blobs      *ArtifactBlobs
	sealer     secret.ItemSealer
	namespaces NamespaceReader
	now        func() time.Time
}

// NewUnstoredStore returns the store of recovery files.
func NewUnstoredStore(cfg UnstoredStoreConfig) (*UnstoredStore, error) {
	switch {
	case cfg.Records == nil:
		return nil, fmt.Errorf("%w: recovery file records", ErrInvalid)
	case cfg.Blobs == nil:
		return nil, fmt.Errorf("%w: recovery file blobs", ErrInvalid)
	case cfg.Sealer == nil:
		return nil, fmt.Errorf("%w: recovery file sealer", ErrInvalid)
	case cfg.Namespaces == nil:
		return nil, fmt.Errorf("%w: recovery file namespaces", ErrInvalid)
	}

	now := cfg.Now
	if now == nil {
		now = time.Now
	}

	return &UnstoredStore{
		records: cfg.Records, blobs: cfg.Blobs, sealer: cfg.Sealer, namespaces: cfg.Namespaces, now: now,
	}, nil
}

// unstoredBinding returns the associated data that binds a sealed recovery
// file to its plain SHA-256.
func unstoredBinding(sha string) []byte {
	return []byte("unstored-state\x00" + sha)
}

// PutKept stores the exact recovery file bytes of a changing step. The signed
// SHA-256 is the hash that the session proof signed. It returns the existing
// receipt for an identical retry inside the window.
//
//nolint:cyclop,funlen,revive // One upload seals, stores and records the file before it reports the receipt.
func (u *UnstoredStore) PutKept(
	ctx context.Context, pc PhaseClaim, unit identity.Object, sessionID, step string, body, signedSHA []byte,
) (UnstoredReceipt, error) {
	if !ValidStepName(step) {
		return UnstoredReceipt{}, fmt.Errorf("%w: recovery file step %q", ErrInvalid, step)
	}
	if len(body) > MaxUnstoredStateBytes {
		return UnstoredReceipt{}, ErrUnstoredTooLarge
	}
	if len(signedSHA) != sha256.Size {
		return UnstoredReceipt{}, fmt.Errorf("%w: recovery file signed digest", ErrInvalid)
	}
	sum := sha256.Sum256(body)
	if !bytes.Equal(sum[:], signedSHA) {
		return UnstoredReceipt{}, fmt.Errorf("%w: recovery file does not match the signed SHA-256", ErrInvalid)
	}
	sha := hex.EncodeToString(sum[:])
	size := int64(len(body))

	ns, err := u.namespaces.GetNamespace(ctx, pc.Fence.Namespace)
	if err != nil {
		return UnstoredReceipt{}, fmt.Errorf("read namespace of recovery file: %w", err)
	}
	if ns.ID == "" {
		return UnstoredReceipt{}, fmt.Errorf("%w: recovery file namespace ID", ErrInvalid)
	}
	if unit.Tool() == "" || unit.UnitID() == "" || unit.Namespace() != ns.Name {
		return UnstoredReceipt{}, fmt.Errorf("%w: recovery file unit", ErrInvalid)
	}

	attempt := UnstoredAttemptID(pc.Job, pc.Phase, string(pc.Claim.Operation), pc.Claim.Token)
	invocation := UnstoredInvocationID(attempt, step)
	itemID := ident.NewID("ust-")
	unitRef := history.Unit{Namespace: ns.Name, Tool: unit.Tool(), ID: unit.UnitID()}
	ref, err := (history.ItemRef{Unit: unitRef, Kind: secret.ItemKindUnstoredState, Item: itemID}).KeyRef()
	if err != nil {
		return UnstoredReceipt{}, fmt.Errorf("recovery file item reference: %w", err)
	}

	key, err := u.sealer.PrepareItemKey(ctx, ref, ns)
	if err != nil {
		return UnstoredReceipt{}, fmt.Errorf("prepare recovery file item key: %w", err)
	}

	writeID := ident.NewID("ustw-")
	blobKey, err := UnstoredStateBlobKey(pc.Job, attempt, invocation, writeID)
	if err != nil {
		u.sealer.DiscardItemKey(ctx, key)

		return UnstoredReceipt{}, err
	}

	binding := unstoredBinding(sha)
	sealed, err := u.sealer.SealContent(ctx, ref, binding, bytes.NewReader(body))
	if err != nil {
		u.sealer.DiscardItemKey(ctx, key)

		return UnstoredReceipt{}, fmt.Errorf("seal recovery file: %w", err)
	}

	digest := md5.New() //nolint:gosec // The stored-bytes checksum of backups, as for log chunks.
	counted := &unstoredCountReader{r: io.TeeReader(sealed, digest)}
	putErr := u.blobs.PutUnstoredState(ctx, ns.ID, pc.Job, blobKey, counted)
	if putErr != nil {
		u.sealer.DiscardItemKey(ctx, key)
		u.discardUnstoredBlob(ctx, ns.ID, pc.Job, blobKey)

		return UnstoredReceipt{}, fmt.Errorf("store recovery file: %w", putErr)
	}

	storedMD5 := hex.EncodeToString(digest.Sum(nil))
	rec, created, err := u.records.PutUnstoredState(ctx, UnstoredStateInput{
		PC: pc, SessionID: sessionID, Step: step, Result: UnstoredKept,
		Size: &size, SHA256: sha, ItemKey: key, BlobKey: blobKey.String(),
		StoredSize: counted.n, StoredMD5: storedMD5,
	})
	if err != nil {
		u.sealer.DiscardItemKey(ctx, key)
		u.discardUnstoredBlob(ctx, ns.ID, pc.Job, blobKey)

		return UnstoredReceipt{}, err
	}

	if !created {
		// Another request stored the receipt first. Keep its file and drop ours.
		u.sealer.DiscardItemKey(ctx, key)
		u.discardUnstoredBlob(ctx, ns.ID, pc.Job, blobKey)
	}

	return rec, nil
}

// PutLost records that the launcher found a recovery file and could not keep
// it. The loss replaces no kept file.
func (u *UnstoredStore) PutLost(
	ctx context.Context, pc PhaseClaim, sessionID, step string, report UnstoredState,
) (UnstoredReceipt, error) {
	if report.Step != "" && report.Step != step {
		return UnstoredReceipt{}, fmt.Errorf("%w: recovery file step", ErrInvalid)
	}
	report.Step = step
	if err := report.Validate(); err != nil {
		return UnstoredReceipt{}, err
	}
	if report.Result != UnstoredLost {
		return UnstoredReceipt{}, fmt.Errorf("%w: not a lost recovery file report", ErrInvalid)
	}

	rec, _, err := u.records.PutUnstoredState(ctx, UnstoredStateInput{
		PC: pc, SessionID: sessionID, Step: step, Result: UnstoredLost, Reason: report.Reason,
		Size: report.Size, SHA256: report.SHA256,
	})
	if err != nil {
		return UnstoredReceipt{}, err
	}

	return rec, nil
}

// CheckFinishKept proves that the server has the exact kept file that a
// signed finish reports for the attempt and step.
func (u *UnstoredStore) CheckFinishKept(
	ctx context.Context, pc PhaseClaim, step string, report UnstoredState,
) error {
	if report.Step != step || report.Result != UnstoredKept {
		return fmt.Errorf("%w: recovery file finish report", ErrInvalid)
	}
	attempt := UnstoredAttemptID(pc.Job, pc.Phase, string(pc.Claim.Operation), pc.Claim.Token)
	invocation := UnstoredInvocationID(attempt, step)
	rec, err := u.records.UnstoredState(ctx, pc.Fence.Namespace, pc.Job, attempt, invocation)
	if errors.Is(err, ErrUnstoredNone) {
		return fmt.Errorf("%w: the server has no kept recovery file of step %q", ErrUnstoredNone, step)
	}
	if err != nil {
		return err
	}
	if rec.Result != UnstoredKept || rec.Step != step || rec.SHA256 != report.SHA256 ||
		rec.Size == nil || report.Size == nil || *rec.Size != *report.Size {
		return fmt.Errorf("%w: the kept recovery file does not match the finish report", ErrUnstoredNone)
	}

	return nil
}

// Receipt returns one stored receipt of the namespace and job.
func (u *UnstoredStore) Receipt(
	ctx context.Context, ns namespace.Name, id ID, attempt, invocation string,
) (UnstoredReceipt, error) {
	return u.records.UnstoredState(ctx, ns, id, attempt, invocation)
}

// Receipts returns the receipts of one job, newest first.
func (u *UnstoredStore) Receipts(ctx context.Context, ns namespace.Name, id ID) ([]UnstoredReceipt, error) {
	return u.records.JobUnstoredStates(ctx, ns, id)
}

// Open returns the plain recovery file bytes of a kept receipt.
func (u *UnstoredStore) Open(ctx context.Context, ns namespace.Name, rec UnstoredReceipt) (io.ReadCloser, error) {
	if rec.Result != UnstoredKept || rec.ItemKey == "" || rec.BlobKey == "" {
		return nil, fmt.Errorf("%w: no kept recovery file", ErrUnstoredNone)
	}
	scope, err := secret.NewScope(ns, rec.WorkspaceID)
	if err != nil {
		return nil, fmt.Errorf("recovery file scope: %w", err)
	}
	ref, err := secret.NewItemRef(scope, secret.ItemKindUnstoredState, string(rec.ItemKey))
	if err != nil {
		return nil, fmt.Errorf("recovery file item reference: %w", err)
	}
	blobKey, err := blob.ParseKey(rec.BlobKey)
	if err != nil {
		return nil, fmt.Errorf("%w: recovery file blob key", ErrInvalid)
	}
	raw, err := u.blobs.OpenUnstoredState(ctx, rec.NamespaceID, rec.Job, blobKey)
	if err != nil {
		return nil, fmt.Errorf("open recovery file: %w", err)
	}
	opened, err := u.sealer.OpenContent(ctx, ref, unstoredBinding(rec.SHA256), raw)
	if err != nil {
		ignoreCleanupError(raw.Close())

		return nil, fmt.Errorf("open recovery file: %w", err)
	}

	return &unstoredReadCloser{opened: opened, raw: raw}, nil
}

// discardUnstoredBlob removes a file that no receipt names. Cleanup is best
// effort because the receipt already carries the answer.
func (u *UnstoredStore) discardUnstoredBlob(ctx context.Context, ns namespace.ID, id ID, key blob.Key) {
	ignoreCleanupError(u.blobs.DeleteUnstoredState(context.WithoutCancel(ctx), ns, id, key))
}

// ignoreCleanupError discards the result of a best-effort cleanup.
func ignoreCleanupError(error) {}

// unstoredCountReader counts the bytes read through it.
type unstoredCountReader struct {
	r io.Reader
	n int64
}

func (c *unstoredCountReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)

	return n, err //nolint:wrapcheck // Transparent wrapper: callers must see io.EOF unchanged.
}

// unstoredReadCloser closes both the opened stream and its blob.
type unstoredReadCloser struct {
	opened io.ReadCloser
	raw    io.ReadCloser
}

func (r *unstoredReadCloser) Read(p []byte) (int, error) {
	return r.opened.Read(p) //nolint:wrapcheck // Transparent reader: callers see the stream errors unchanged.
}

func (r *unstoredReadCloser) Close() error {
	return errors.Join(r.opened.Close(), r.raw.Close())
}

// UnstoredSizeText returns the size of a receipt for an audit reason.
func UnstoredSizeText(size *int64) string {
	if size == nil {
		return ""
	}

	return strconv.FormatInt(*size, 10)
}
