//nolint:exhaustruct_v5 // Optional fields keep their zero values.
package dustpan

import (
	"bytes"
	"context"
	"crypto/md5" //nolint:gosec // Integrity of stored bytes for backup copies, as for log chunks.
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"time"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/secret"
)

// unstoredStoreConfig holds the dependencies of unstoredStore.
type unstoredStoreConfig struct {
	Records    job.UnstoredStates
	Blobs      *job.ArtifactBlobs
	Sealer     secret.ItemSealer
	Namespaces job.NamespaceReader
	Now        func() time.Time
}

// unstoredStore seals, reads and records the recovery files of changing steps.
type unstoredStore struct {
	records    job.UnstoredStates
	blobs      *job.ArtifactBlobs
	sealer     secret.ItemSealer
	namespaces job.NamespaceReader
	now        func() time.Time
}

// newUnstoredStoreWithConfig returns the store of recovery files.
func newUnstoredStoreWithConfig(cfg unstoredStoreConfig) (*unstoredStore, error) {
	switch {
	case cfg.Records == nil:
		return nil, fmt.Errorf("%w: recovery file records", job.ErrInvalid)
	case cfg.Blobs == nil:
		return nil, fmt.Errorf("%w: recovery file blobs", job.ErrInvalid)
	case cfg.Sealer == nil:
		return nil, fmt.Errorf("%w: recovery file sealer", job.ErrInvalid)
	case cfg.Namespaces == nil:
		return nil, fmt.Errorf("%w: recovery file namespaces", job.ErrInvalid)
	}

	now := cfg.Now
	if now == nil {
		now = time.Now
	}

	return &unstoredStore{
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
func (u *unstoredStore) PutKept(
	ctx context.Context, pc job.PhaseClaim, unit identity.Object, sessionID, step string, body, signedSHA []byte,
) (job.UnstoredReceipt, error) {
	if !job.ValidStepName(step) {
		return job.UnstoredReceipt{}, fmt.Errorf("%w: recovery file step %q", job.ErrInvalid, step)
	}
	if len(body) > job.MaxUnstoredStateBytes {
		return job.UnstoredReceipt{}, job.ErrUnstoredTooLarge
	}
	if len(signedSHA) != sha256.Size {
		return job.UnstoredReceipt{}, fmt.Errorf("%w: recovery file signed digest", job.ErrInvalid)
	}
	sum := sha256.Sum256(body)
	if !bytes.Equal(sum[:], signedSHA) {
		return job.UnstoredReceipt{}, fmt.Errorf("%w: recovery file does not match the signed SHA-256", job.ErrInvalid)
	}
	sha := hex.EncodeToString(sum[:])
	size := int64(len(body))

	ns, err := u.namespaces.GetNamespace(ctx, pc.Fence.Namespace)
	if err != nil {
		return job.UnstoredReceipt{}, fmt.Errorf("read namespace of recovery file: %w", err)
	}
	if ns.ID == "" {
		return job.UnstoredReceipt{}, fmt.Errorf("%w: recovery file namespace ID", job.ErrInvalid)
	}
	if unit.Tool() == "" || unit.UnitID() == "" || unit.Namespace() != ns.Name {
		return job.UnstoredReceipt{}, fmt.Errorf("%w: recovery file unit", job.ErrInvalid)
	}

	attempt := job.UnstoredAttemptID(pc.Job, pc.Phase, string(pc.Claim.Operation), pc.Claim.Token)
	invocation := job.UnstoredInvocationID(attempt, step)
	itemID := ident.NewID("ust-")
	unitRef := history.Unit{Namespace: ns.Name, Tool: unit.Tool(), ID: unit.UnitID()}
	ref, err := (history.ItemRef{Unit: unitRef, Kind: secret.ItemKindUnstoredState, Item: itemID}).KeyRef()
	if err != nil {
		return job.UnstoredReceipt{}, fmt.Errorf("recovery file item reference: %w", err)
	}

	key, err := u.sealer.PrepareItemKey(ctx, ref, ns)
	if err != nil {
		return job.UnstoredReceipt{}, fmt.Errorf("prepare recovery file item key: %w", err)
	}

	writeID := ident.NewID("ustw-")
	blobKey, err := job.UnstoredStateBlobKey(pc.Job, attempt, invocation, writeID)
	if err != nil {
		u.sealer.DiscardItemKey(ctx, key)

		return job.UnstoredReceipt{}, err
	}

	binding := unstoredBinding(sha)
	sealed, err := u.sealer.SealContent(ctx, ref, binding, bytes.NewReader(body))
	if err != nil {
		u.sealer.DiscardItemKey(ctx, key)

		return job.UnstoredReceipt{}, fmt.Errorf("seal recovery file: %w", err)
	}

	digest := md5.New() //nolint:gosec // The stored-bytes checksum of backups, as for log chunks.
	counted := &unstoredCountReader{r: io.TeeReader(sealed, digest)}
	putErr := u.blobs.PutUnstoredState(ctx, ns.ID, pc.Job, blobKey, counted)
	if putErr != nil {
		u.sealer.DiscardItemKey(ctx, key)
		u.discardUnstoredBlob(ctx, ns.ID, pc.Job, blobKey)

		return job.UnstoredReceipt{}, fmt.Errorf("store recovery file: %w", putErr)
	}

	storedMD5 := hex.EncodeToString(digest.Sum(nil))
	rec, created, err := u.records.PutUnstoredState(ctx, job.UnstoredStateInput{
		PC: pc, SessionID: sessionID, Step: step, Result: job.UnstoredKept,
		Size: &size, SHA256: sha, ItemKey: key, BlobKey: blobKey.String(),
		StoredSize: counted.n, StoredMD5: storedMD5,
	})
	if err != nil {
		u.sealer.DiscardItemKey(ctx, key)
		u.discardUnstoredBlob(ctx, ns.ID, pc.Job, blobKey)

		return job.UnstoredReceipt{}, err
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
func (u *unstoredStore) PutLost(
	ctx context.Context, pc job.PhaseClaim, sessionID, step string, report job.UnstoredState,
) (job.UnstoredReceipt, error) {
	if report.Step != "" && report.Step != step {
		return job.UnstoredReceipt{}, fmt.Errorf("%w: recovery file step", job.ErrInvalid)
	}
	report.Step = step
	if err := report.Validate(); err != nil {
		return job.UnstoredReceipt{}, err
	}
	if report.Result != job.UnstoredLost {
		return job.UnstoredReceipt{}, fmt.Errorf("%w: not a lost recovery file report", job.ErrInvalid)
	}

	rec, _, err := u.records.PutUnstoredState(ctx, job.UnstoredStateInput{
		PC: pc, SessionID: sessionID, Step: step, Result: job.UnstoredLost, Reason: report.Reason,
		Size: report.Size, SHA256: report.SHA256,
	})
	if err != nil {
		return job.UnstoredReceipt{}, err
	}

	return rec, nil
}

// CheckFinishKept proves that the server has the exact kept file that a
// signed finish reports for the attempt and step.
func (u *unstoredStore) CheckFinishKept(
	ctx context.Context, pc job.PhaseClaim, step string, report job.UnstoredState,
) error {
	if report.Step != step || report.Result != job.UnstoredKept {
		return fmt.Errorf("%w: recovery file finish report", job.ErrInvalid)
	}
	attempt := job.UnstoredAttemptID(pc.Job, pc.Phase, string(pc.Claim.Operation), pc.Claim.Token)
	invocation := job.UnstoredInvocationID(attempt, step)
	rec, err := u.records.UnstoredState(ctx, pc.Fence.Namespace, pc.Job, attempt, invocation)
	if errors.Is(err, job.ErrUnstoredNone) {
		return fmt.Errorf("%w: the server has no kept recovery file of step %q", job.ErrUnstoredNone, step)
	}
	if err != nil {
		return err
	}
	if rec.Result != job.UnstoredKept || rec.Step != step || rec.SHA256 != report.SHA256 ||
		rec.Size == nil || report.Size == nil || *rec.Size != *report.Size {
		return fmt.Errorf("%w: the kept recovery file does not match the finish report", job.ErrUnstoredNone)
	}

	return nil
}

// Receipt returns one stored receipt of the namespace and job.
func (u *unstoredStore) Receipt(
	ctx context.Context, ns namespace.Name, id job.ID, attempt, invocation string,
) (job.UnstoredReceipt, error) {
	return u.records.UnstoredState(ctx, ns, id, attempt, invocation)
}

// Receipts returns the receipts of one job, newest first.
func (u *unstoredStore) Receipts(ctx context.Context, ns namespace.Name, id job.ID) ([]job.UnstoredReceipt, error) {
	return u.records.JobUnstoredStates(ctx, ns, id)
}

// Open returns the plain recovery file bytes of a kept receipt.
func (u *unstoredStore) Open(ctx context.Context, ns namespace.Name, rec job.UnstoredReceipt) (io.ReadCloser, error) {
	if rec.Result != job.UnstoredKept || rec.ItemKey == "" || rec.BlobKey == "" {
		return nil, fmt.Errorf("%w: no kept recovery file", job.ErrUnstoredNone)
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
		return nil, fmt.Errorf("%w: recovery file blob key", job.ErrInvalid)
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
func (u *unstoredStore) discardUnstoredBlob(ctx context.Context, ns namespace.ID, id job.ID, key blob.Key) {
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
