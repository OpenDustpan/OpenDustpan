package dustpan

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"opendustpan.org/opendustpan/internal/api/runnerapi"
	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/secret"
)

// unstoredSealer seals a recovery file with a prepared item key before the
// store commits its record.
type unstoredSealer interface {
	secret.ItemSealer
	SealPreparedContent(ctx context.Context, p secret.PreparedItemKey, binding []byte, r io.Reader) (io.Reader, error)
}

// unstoredStoreConfig holds the dependencies of unstoredStore.
type unstoredStoreConfig struct {
	Records    job.UnstoredStates
	Blobs      *job.ArtifactBlobs
	Sealer     unstoredSealer
	Namespaces job.NamespaceReader
	Now        func() time.Time
}

// unstoredStore seals, reads and records the recovery files of changing steps.
type unstoredStore struct {
	records    job.UnstoredStates
	blobs      *job.ArtifactBlobs
	sealer     unstoredSealer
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

// unstoredItemID returns the history item ID of one recovery file from its
// invocation ID. The ID is stable, so the opener of the stored receipt names
// the same item and opens its sealed content.
func unstoredItemID(invocation string) string {
	return "ust-" + strings.TrimPrefix(invocation, "inv-")
}

type unstoredKept struct {
	in         runnerapi.UnstoredKept
	sha        string
	size       int64
	ns         namespace.Namespace
	attempt    string
	invocation string
	ref        secret.ItemRef
	key        secret.PreparedItemKey
	blobKey    blob.Key
	storedSize int64
	storedMD5  string
}

// PutKept stores the exact recovery file bytes of a changing step. The signed
// SHA-256 is the hash that the session proof signed. It returns the existing
// receipt for an identical retry inside the window.
func (u *unstoredStore) PutKept(ctx context.Context, in runnerapi.UnstoredKept) (job.UnstoredReceipt, error) {
	k, err := u.prepareKept(ctx, in)
	if err != nil {
		return job.UnstoredReceipt{}, err
	}
	key, err := u.sealer.PrepareItemKey(ctx, k.ref, k.ns)
	if err != nil {
		return job.UnstoredReceipt{}, fmt.Errorf("prepare recovery file item key: %w", err)
	}
	k.key = key
	blobKey, err := job.UnstoredStateBlobKey(k.in.Claim.Job, k.attempt, k.invocation, ident.NewID("ustw-"))
	if err != nil {
		u.sealer.DiscardItemKey(ctx, key)

		return job.UnstoredReceipt{}, err
	}
	k.blobKey = blobKey
	if blobWritten, blobErr := u.putKeptBlob(ctx, k); blobErr != nil {
		u.sealer.DiscardItemKey(ctx, key)
		if blobWritten {
			u.discardUnstoredBlob(ctx, k.ns.ID, k.in.Claim.Job, k.blobKey)
		}

		return job.UnstoredReceipt{}, blobErr
	}
	rec, created, err := u.records.PutUnstoredState(ctx, job.UnstoredStateInput{
		PC: k.in.Claim, SessionID: k.in.SessionID, Step: k.in.Step, Result: job.UnstoredKept,
		Size: &k.size, SHA256: k.sha, ItemKey: k.key, BlobKey: k.blobKey.String(),
		StoredSize: k.storedSize, StoredMD5: k.storedMD5, Reason: "",
	})
	if err != nil {
		if keptStoreRefused(err) {
			u.sealer.DiscardItemKey(ctx, key)
			u.discardUnstoredBlob(ctx, k.ns.ID, k.in.Claim.Job, k.blobKey)
		}
		// Preserve the sealed file and key on an unknown outcome: the receipt
		// may have committed and these are the only copy of the final state.

		return job.UnstoredReceipt{}, err
	}
	if !created {
		u.sealer.DiscardItemKey(ctx, key)
		u.discardUnstoredBlob(ctx, k.ns.ID, k.in.Claim.Job, k.blobKey)
	}

	return rec, nil
}

// keptStoreRefused reports whether PutUnstoredState definitely rolled back
// its transaction. Any other error can follow an attempted commit, so the
// caller must keep the recovery file and its item key for the receipt that
// may name them.
func keptStoreRefused(err error) bool {
	return errors.Is(err, job.ErrInvalid) || errors.Is(err, job.ErrNotFound) ||
		errors.Is(err, job.ErrClaimLost) || errors.Is(err, job.ErrUnstoredClosed) ||
		errors.Is(err, job.ErrUnstoredConflict) || errors.Is(err, job.ErrUnstoredTooLarge) ||
		errors.Is(err, job.ErrUnstoredNone) || errors.Is(err, namespace.ErrFenced) ||
		errors.Is(err, namespace.ErrNotFound)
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
		Size: report.Size, SHA256: report.SHA256, ItemKey: secret.PreparedItemKey{},
		BlobKey: "", StoredSize: 0, StoredMD5: "",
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
	ref, err := secret.NewItemRef(scope, secret.ItemKindUnstoredState, unstoredItemID(rec.Invocation))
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

func (u *unstoredStore) prepareKept(ctx context.Context, in runnerapi.UnstoredKept) (*unstoredKept, error) {
	sha, size, err := validateUnstoredKept(in)
	if err != nil {
		return nil, err
	}
	ns, err := u.namespaces.GetNamespace(ctx, in.Claim.Fence.Namespace)
	if err != nil {
		return nil, fmt.Errorf("read namespace of recovery file: %w", err)
	}
	if unitErr := checkKeptNamespaceUnit(ns, in.Unit); unitErr != nil {
		return nil, unitErr
	}
	attempt := job.UnstoredAttemptID(
		in.Claim.Job,
		in.Claim.Phase,
		string(in.Claim.Claim.Operation),
		in.Claim.Claim.Token,
	)
	invocation := job.UnstoredInvocationID(attempt, in.Step)
	itemID := unstoredItemID(invocation)
	unitRef := history.Unit{Namespace: ns.Name, Tool: in.Unit.Tool(), ID: in.Unit.UnitID()}
	ref, err := (history.ItemRef{Unit: unitRef, Kind: secret.ItemKindUnstoredState, Item: itemID}).KeyRef()
	if err != nil {
		return nil, fmt.Errorf("recovery file item reference: %w", err)
	}

	k := new(unstoredKept)
	k.in, k.sha, k.size, k.ns, k.attempt, k.invocation, k.ref = in, sha, size, ns, attempt, invocation, ref

	return k, nil
}

func validateUnstoredKept(in runnerapi.UnstoredKept) (string, int64, error) {
	if !job.ValidStepName(in.Step) {
		return "", 0, fmt.Errorf("%w: recovery file step %q", job.ErrInvalid, in.Step)
	}
	if len(in.Body) > job.MaxUnstoredStateBytes {
		return "", 0, job.ErrUnstoredTooLarge
	}
	if len(in.SignedSHA) != sha256.Size {
		return "", 0, fmt.Errorf("%w: recovery file signed digest", job.ErrInvalid)
	}
	sum := sha256.Sum256(in.Body)
	if !bytes.Equal(sum[:], in.SignedSHA) {
		return "", 0, fmt.Errorf("%w: recovery file does not match the signed SHA-256", job.ErrInvalid)
	}

	return hex.EncodeToString(sum[:]), int64(len(in.Body)), nil
}

func checkKeptNamespaceUnit(ns namespace.Namespace, unit identity.Object) error {
	if ns.ID == "" {
		return fmt.Errorf("%w: recovery file namespace ID", job.ErrInvalid)
	}
	if unit.Tool() == "" || unit.UnitID() == "" || unit.Namespace() != ns.Name {
		return fmt.Errorf("%w: recovery file unit", job.ErrInvalid)
	}

	return nil
}

func (u *unstoredStore) putKeptBlob(ctx context.Context, k *unstoredKept) (bool, error) {
	binding := unstoredBinding(k.sha)
	sealed, err := u.sealer.SealPreparedContent(ctx, k.key, binding, bytes.NewReader(k.in.Body))
	if err != nil {
		return false, fmt.Errorf("seal recovery file: %w", err)
	}
	digest := blob.NewMD5()
	counted := &unstoredCountReader{r: io.TeeReader(sealed, digest), n: 0}
	if err := u.blobs.PutUnstoredState(ctx, k.ns.ID, k.in.Claim.Job, k.blobKey, counted); err != nil {
		return true, fmt.Errorf("store recovery file: %w", err)
	}
	k.storedMD5 = hex.EncodeToString(digest.Sum(nil))
	k.storedSize = counted.n

	return true, nil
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
	switch {
	case err == nil:
		return n, nil
	case errors.Is(err, io.EOF):
		return n, io.EOF
	default:
		return n, fmt.Errorf("read recovery file: %w", err)
	}
}

// unstoredReadCloser closes both the opened stream and its blob.
type unstoredReadCloser struct {
	opened io.ReadCloser
	raw    io.ReadCloser
}

func (r *unstoredReadCloser) Read(p []byte) (int, error) {
	n, err := r.opened.Read(p)
	switch {
	case err == nil:
		return n, nil
	case errors.Is(err, io.EOF):
		return n, io.EOF
	default:
		return n, fmt.Errorf("read recovery file stream: %w", err)
	}
}

func (r *unstoredReadCloser) Close() error {
	return errors.Join(r.opened.Close(), r.raw.Close())
}
