package job

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"time"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/secret"
)

// ArtifactStoreConfig holds the dependencies of ArtifactStores. Every field is
// required but Now.
type ArtifactStoreConfig struct {
	// Records reads the stored plans and log versions.
	Records RecordStore
	// Redactions is the transactional side of the job store: the reserve and the
	// commit of a log version, and the redaction of an item.
	Redactions RedactionStore
	// Jobs reads the job of an item, for the rules of CheckPlanRedaction and
	// CheckLogRedaction, which need the state of the job and the current log
	// version of a step.
	Jobs Store
	// Blobs stores the sealed chunks of a log version.
	Blobs *ArtifactBlobs
	// Sealer seals the content of a log version and makes its item key.
	Sealer secret.ItemSealer
	// Namespaces gives the ID and the current fence of a namespace.
	Namespaces NamespaceReader
	// Now is the time source. The default is time.Now.
	Now func() time.Time
}

// ArtifactStores is the ArtifactStore over a RecordStore, a RedactionStore, the
// blob store and the item keys. It adds no rule of its own: the rules of a
// redaction are CheckPlanRedaction and CheckLogRedaction, and the store applies
// them again in its transaction.
type ArtifactStores struct {
	*ArtifactReads

	records    RecordStore
	redactions RedactionStore
	jobs       Store
	blobs      *ArtifactBlobs
	sealer     secret.ItemSealer
	namespaces NamespaceReader
	now        func() time.Time
}

var _ ArtifactStore = (*ArtifactStores)(nil)

// NewArtifactStore returns the ArtifactStore of c. It fails closed: a missing
// port is ErrInvalid, so a server with no such port builds no store.
func NewArtifactStore(c ArtifactStoreConfig) (*ArtifactStores, error) {
	switch {
	case c.Records == nil:
		return nil, fmt.Errorf("%w: record store", ErrInvalid)
	case c.Redactions == nil:
		return nil, fmt.Errorf("%w: redaction store", ErrInvalid)
	case c.Jobs == nil:
		return nil, fmt.Errorf("%w: job store", ErrInvalid)
	case c.Blobs == nil:
		return nil, fmt.Errorf("%w: artifact blobs", ErrInvalid)
	case c.Sealer == nil:
		return nil, fmt.Errorf("%w: item sealer", ErrInvalid)
	case c.Namespaces == nil:
		return nil, fmt.Errorf("%w: namespace reader", ErrInvalid)
	}

	reader, err := NewArtifactReader(c.Records, c.Blobs, c.Sealer, c.Namespaces)
	if err != nil {
		return nil, err
	}

	now := c.Now
	if now == nil {
		now = time.Now
	}

	return &ArtifactStores{
		ArtifactReads: reader, records: c.Records, redactions: c.Redactions, jobs: c.Jobs, blobs: c.Blobs,
		sealer: c.Sealer, namespaces: c.Namespaces, now: now,
	}, nil
}

// ReplaceLog implements ArtifactStore. The order is the order of the recorder:
// write the wrapped item key of the version to the blob store, reserve the
// version, write its sealed chunks, commit it. A failure after the reserve leaves
// a version that is not current, and the current log does not change.
//
// A retry finishes without a new version. When the current version of the step
// replaces r.From already, the earlier call committed, so the call discards the
// item key blob that it wrote, writes no chunk, skips the conflict of From, and
// returns that version. The caller then redacts r.From only.
func (a *ArtifactStores) ReplaceLog(ctx context.Context, r LogReplacement) (LogRef, error) {
	err := ctx.Err()
	if err != nil {
		return LogRef{}, fmt.Errorf("replace log: %w", err)
	}

	if r.Body == nil || !validIDSegment(r.From, LogVersionIDPrefix) {
		return LogRef{}, fmt.Errorf("%w: a log replacement needs a log version and a body", ErrInvalid)
	}

	n, err := a.resolve(ctx, r.Namespace, r.Fence)
	if err != nil {
		return LogRef{}, err
	}

	rec, err := a.logRecord(ctx, r.Namespace, r.From)
	if err != nil {
		return LogRef{}, err
	}

	next := ident.NewID(LogVersionIDPrefix)

	ref, err := itemRef(&rec, secret.ItemKindJobLog, next)
	if err != nil {
		return LogRef{}, err
	}

	// The wrapped key goes to the blob store before the transaction, so a slow
	// blob store never holds the namespace.
	key, err := a.sealer.PrepareItemKey(ctx, ref, n)
	if err != nil {
		return LogRef{}, fmt.Errorf("item key of the log version after %s: %w", r.From, err)
	}

	reserved, err := a.redactions.ReserveLogVersion(ctx, LogVersionReserve{
		Namespace: r.Namespace, Fence: r.Fence, Job: rec.Job, From: r.From, ID: next, Key: key,
	})
	if err != nil {
		// After an error that does not prove a rollback the commit can be
		// unknown, so the key blob stays. Nothing deletes it now.
		if keyUnused(err) {
			a.sealer.DiscardItemKey(ctx, key)
		}

		return LogRef{}, fmt.Errorf("reserve log version after %s: %w", r.From, err)
	}

	if reserved.ID != next {
		// The retry rule of the port: the version that replaces r.From exists,
		// and the store did not use the new key.
		a.sealer.DiscardItemKey(ctx, key)

		return reserved, nil
	}

	// The namespace ID comes from the namespace that the fence named, never from
	// a field of the request.
	w := &logWrite{ns: n.ID, rec: &rec, version: next, item: ref}

	return a.writeAndCommit(ctx, r, w, reserved)
}

// Redact implements history.Redactor for plans and log versions. It finds the
// item and its job, applies CheckPlanRedaction or CheckLogRedaction, and then
// asks the store to redact the item in one transaction. The store applies the
// same rule again in that transaction.
func (a *ArtifactStores) Redact(
	ctx context.Context, r history.Redaction, targets []string, e audit.Entry, f namespace.Fence,
) (history.Redaction, error) {
	err := ctx.Err()
	if err != nil {
		return history.Redaction{}, fmt.Errorf("redact: %w", err)
	}

	// Defense in depth: the store checks the same in its transaction. This check
	// stays so that a record of another namespace never reaches a read of a row.
	if r.Item.Unit.Namespace != f.Namespace {
		return history.Redaction{}, fmt.Errorf("redact %s: %w", r.Item.Item, namespace.ErrFenced)
	}

	_, err = a.resolve(ctx, f.Namespace, f)
	if err != nil {
		return history.Redaction{}, err
	}

	// Defense in depth: the store refuses any other kind in its transaction. This
	// check stays so that a state item or an unknown kind never reaches a read of
	// a row or a write.
	switch r.Item.Kind {
	case secret.ItemKindJobLog:
		err = a.checkLogItem(ctx, &r)
	case secret.ItemKindPlan:
		err = a.checkPlanItem(ctx, &r)
	case secret.ItemKindState, secret.ItemKindFileSet, secret.ItemKindUnstoredState:
		err = errRedactKind()
	default:
		err = fmt.Errorf("%w: unknown item kind %q", history.ErrInvalidRedaction, r.Item.Kind)
	}

	if err != nil {
		return history.Redaction{}, err
	}

	stored, err := a.redactions.RedactItem(ctx, r, targets, e, f)
	if err != nil {
		return stored, fmt.Errorf("redact %s %s: %w", r.Item.Kind, r.Item.Item, err)
	}

	return stored, nil
}

// errRedactKind is the refusal of an item kind that the store does not redact.
func errRedactKind() error {
	return fmt.Errorf("%w: the store redacts plans and log versions only", history.ErrInvalidRedaction)
}

// logWrite is the version that ReplaceLog writes: where it goes and the item
// key that seals it.
type logWrite struct {
	ns      namespace.ID
	rec     *ArtifactRecord
	version string
	item    secret.ItemRef
}

// chunkSet is what writeChunks wrote: the chunk rows, the size and the MD5 of
// the sealed bytes of each chunk, the references of the blobs, the SHA-256 of
// the plaintext and its size. whole is the running hash.
type chunkSet struct {
	rows   []ChunkRow
	stored []blob.Digest
	refs   []LogChunkRef
	whole  hash.Hash
	sum    string
	size   int64
}

// writtenChunk is one chunk that putChunk wrote: its row, the size and the MD5
// of its sealed bytes and the reference of its blob.
type writtenChunk struct {
	row    ChunkRow
	stored blob.Digest
	ref    LogChunkRef
}

// resolve reads the namespace ns and checks that fence is its current fence.
//
// Defense in depth: the store checks the fence in each transaction. This check
// stays so that a caller with the fence of an old owner reserves no version and
// writes no blob. It does not rely on the store or on the service.
func (a *ArtifactStores) resolve(
	ctx context.Context, ns namespace.Name, fence namespace.Fence,
) (namespace.Namespace, error) {
	if fence.Namespace != ns {
		return namespace.Namespace{}, fmt.Errorf(
			"fence of %s for namespace %s: %w", fence.Namespace, ns, namespace.ErrFenced,
		)
	}

	n, err := a.namespaces.GetNamespace(ctx, ns)
	if err != nil {
		return namespace.Namespace{}, fmt.Errorf("read namespace %s: %w", ns, err)
	}

	if n.Name != ns || n.Fence() != fence {
		return namespace.Namespace{}, fmt.Errorf("namespace %s: %w", ns, namespace.ErrFenced)
	}

	return n, nil
}

// logRecord reads the log version of ns and checks that it belongs to ns.
//
// Defense in depth: the record store reads in the namespace ns, and the store
// checks the namespace again in its transaction. This check stays so that a row
// of another namespace never gives its job, its unit or its blobs to a caller.
func (a *ArtifactStores) logRecord(ctx context.Context, ns namespace.Name, version string) (ArtifactRecord, error) {
	rec, err := a.records.Log(ctx, ns, version)
	if err != nil {
		return ArtifactRecord{}, fmt.Errorf("read log version %s: %w", version, err)
	}

	if rec.Log == nil || rec.Log.ID != version || rec.Unit.Namespace() != ns {
		return ArtifactRecord{}, fmt.Errorf("%w: log version %s of namespace %s", ErrNotFound, version, ns)
	}

	// Defense in depth: ArtifactBlobs and the blob view check each part of a blob
	// key too, and the store checks the blob keys of a commit. This check stays so
	// that a damaged row with a job ID such as "job-../x" reserves no version and
	// writes no blob. It does not rely on those layers.
	if !validIDSegment(string(rec.Job), IDPrefix) {
		return ArtifactRecord{}, fmt.Errorf("%w: job ID of log version %s", ErrInvalid, version)
	}

	return rec, nil
}

// writeAndCommit seals and writes the chunks of the reserved version, and
// commits it.
func (a *ArtifactStores) writeAndCommit(
	ctx context.Context, r LogReplacement, w *logWrite, reserved LogRef,
) (LogRef, error) {
	set, err := a.writeChunks(ctx, w, r.Body)
	if err != nil {
		return LogRef{}, err
	}

	now := a.now().UTC()

	committed, err := a.redactions.CommitLogVersion(ctx, LogVersionCommit{
		Namespace: r.Namespace, Fence: r.Fence, Job: w.rec.Job, From: r.From,
		Next: LogRef{
			ID: w.version, ItemKey: reserved.ItemKey, Version: w.rec.Log.Version + 1, Chunks: len(set.rows),
			SHA256: set.sum, Size: set.size, CreatedAt: now, ClosedAt: now, ExpiresAt: w.rec.Log.ExpiresAt,
			RedactedAt: time.Time{}, ReplacedBy: r.By, Matches: 0, Replaces: r.From,
		},
		Chunks: set.rows, Stored: set.stored,
	})
	if err != nil {
		// An error that does not prove a rollback can follow a commit: the rows may
		// name the blobs, so the blobs stay. Else the artifact sweep deletes them.
		if provesRollback(err) || errors.Is(err, ErrTransition) {
			err = errors.Join(err, a.deleteChunks(ctx, set.refs))
		}

		return LogRef{}, fmt.Errorf("commit log version %s: %w", w.version, err)
	}

	return committed, nil
}

// writeChunks reads body in chunks of at most MaxLogChunk bytes, seals each
// chunk with the item key of the version and writes its blob under a key of its
// own. It holds one chunk. On an error it deletes the blobs that it wrote.
func (a *ArtifactStores) writeChunks(ctx context.Context, w *logWrite, body io.Reader) (chunkSet, error) {
	var set chunkSet

	set.whole = sha256.New()
	buf := make([]byte, MaxLogChunk)

	for seq := 0; ; seq++ {
		n, readErr := io.ReadFull(body, buf)
		if n > 0 {
			err := a.appendChunk(ctx, w, &set, seq, buf[:n])
			if err != nil {
				return chunkSet{}, errors.Join(err, a.deleteChunks(ctx, set.refs))
			}
		}

		if errors.Is(readErr, io.EOF) || errors.Is(readErr, io.ErrUnexpectedEOF) {
			set.sum = hex.EncodeToString(set.whole.Sum(nil))

			return set, nil
		}

		if readErr != nil {
			return chunkSet{}, errors.Join(fmt.Errorf("read the new log: %w", readErr), a.deleteChunks(ctx, set.refs))
		}
	}
}

// appendChunk writes the chunk seq and adds it to set and to its hash of the
// whole log. The count of chunks has a limit.
func (a *ArtifactStores) appendChunk(
	ctx context.Context, w *logWrite, set *chunkSet, seq int, data []byte,
) error {
	if seq >= MaxLogChunks {
		return fmt.Errorf("%w: a log has at most %d chunks", ErrInvalid, MaxLogChunks)
	}

	chunk, err := a.putChunk(ctx, w, seq, data)
	if err != nil {
		return err
	}

	_, _ = set.whole.Write(data)

	set.size += int64(len(data))
	set.rows = append(set.rows, chunk.row)
	set.stored = append(set.stored, chunk.stored)
	set.refs = append(set.refs, chunk.ref)

	return nil
}

// putChunk seals the chunk seq with the item key of the version and writes its
// blob. The key of the blob belongs to this attempt alone.
func (a *ArtifactStores) putChunk(
	ctx context.Context, w *logWrite, seq int, data []byte,
) (writtenChunk, error) {
	key, err := LogChunkAttemptKey(w.rec.Job, w.version, seq, ident.NewID(LogAttemptIDPrefix))
	if err != nil {
		return writtenChunk{}, err
	}

	ref := LogChunkRef{Namespace: w.ns, Job: w.rec.Job, Version: w.version, Seq: seq, BlobKey: key.String()}

	binding, err := chunkBinding(w.rec.Job, w.version, seq, ref.BlobKey)
	if err != nil {
		return writtenChunk{}, err
	}

	sealed, err := a.sealer.SealContent(ctx, w.item, binding, bytes.NewReader(data))
	if err != nil {
		return writtenChunk{}, fmt.Errorf("seal log chunk %d: %w", seq, err)
	}

	measured := blob.NewDigestReader(sealed)

	err = a.blobs.PutLogChunk(ctx, ref, measured)
	if err != nil {
		// The write may have stored a part of the blob. No row names it.
		return writtenChunk{}, errors.Join(
			fmt.Errorf("store log chunk %d: %w", seq, err), a.deleteChunks(ctx, []LogChunkRef{ref}),
		)
	}

	sum := sha256.Sum256(data)

	row := ChunkRow{SHA256: hex.EncodeToString(sum[:]), Size: int64(len(data)), Confirmed: true, BlobKey: ref.BlobKey}

	return writtenChunk{row: row, stored: measured.Digest(), ref: ref}, nil
}

// deleteChunks deletes the blobs of refs, which no row names. It does not stop
// when the context ends. The artifact sweep deletes what stays.
func (a *ArtifactStores) deleteChunks(ctx context.Context, refs []LogChunkRef) error {
	ctx = context.WithoutCancel(ctx)

	var errs []error

	for i := range refs {
		if err := a.blobs.DeleteLogChunk(ctx, refs[i]); err != nil {
			errs = append(errs, fmt.Errorf("delete log chunk %d: %w", refs[i].Seq, err))
		}
	}

	return errors.Join(errs...)
}

// checkLogItem applies CheckLogRedaction to the log version that r names. A
// version that is redacted already passes: the store answers it with the
// stored record.
func (a *ArtifactStores) checkLogItem(ctx context.Context, r *history.Redaction) error {
	rec, err := a.records.Log(ctx, r.Item.Unit.Namespace, r.Item.Item)
	if err != nil {
		return itemError(err, r.Item.Item)
	}

	j, err := a.jobOfItem(ctx, r, rec.Job, recordUnit(&rec))
	if err != nil {
		return err
	}

	v := LogVersionOf(&j, r.Item.Item)
	if v == nil {
		return fmt.Errorf("%w: log version %s", history.ErrItemNotFound, r.Item.Item)
	}

	if !v.RedactedAt.IsZero() {
		return nil
	}

	return CheckLogRedaction(v, j.State, isCurrentLog(&j, r.Item.Item), r.Cause)
}

// checkPlanItem applies CheckPlanRedaction to the plan that r names.
func (a *ArtifactStores) checkPlanItem(ctx context.Context, r *history.Redaction) error {
	rec, err := a.records.Plan(ctx, r.Item.Unit.Namespace, r.Item.Item)
	if err != nil {
		return itemError(err, r.Item.Item)
	}

	if rec.Plan == nil || rec.Plan.ID != r.Item.Item {
		return fmt.Errorf("%w: plan %s", history.ErrItemNotFound, r.Item.Item)
	}

	j, err := a.jobOfItem(ctx, r, rec.Job, recordUnit(&rec))
	if err != nil {
		return err
	}

	if !rec.Plan.RedactedAt.IsZero() {
		return nil
	}

	return CheckPlanRedaction(j.State)
}

// jobOfItem reads the job id of an item and checks that the job and the item
// are in the namespace and the unit that r names.
//
// Defense in depth: the store finds the item by its ID in the namespace and
// checks the unit in its transaction. This check stays so that an item of
// another unit or namespace never gives its job state to a rule.
func (a *ArtifactStores) jobOfItem(
	ctx context.Context, r *history.Redaction, id ID, unit history.Unit,
) (Job, error) {
	if unit != r.Item.Unit {
		return Job{}, fmt.Errorf("%w: %s %s", history.ErrItemNotFound, r.Item.Kind, r.Item.Item)
	}

	j, err := a.jobs.Get(ctx, id)
	if err != nil {
		return Job{}, itemError(err, r.Item.Item)
	}

	if historyUnit(&j) != r.Item.Unit {
		return Job{}, fmt.Errorf("%w: %s %s", history.ErrItemNotFound, r.Item.Kind, r.Item.Item)
	}

	return j, nil
}

// recordUnit returns the history reference of the unit of rec.
func recordUnit(rec *ArtifactRecord) history.Unit {
	return history.Unit{Namespace: rec.Unit.Namespace(), Tool: rec.Unit.Tool(), ID: rec.Unit.UnitID()}
}

// itemError turns ErrNotFound of a read into history.ErrItemNotFound. Any other
// error passes through.
func itemError(err error, item string) error {
	if errors.Is(err, ErrNotFound) {
		return fmt.Errorf("%w: %s: %w", history.ErrItemNotFound, item, err)
	}

	return fmt.Errorf("read %s: %w", item, err)
}

// isCurrentLog reports whether the log version id is the current log of a step
// of j, or a proxy log of j: no later version replaces it.
func isCurrentLog(j *Job, id string) bool {
	if isProxyLog(j, id) {
		return true
	}

	for i := range j.Phases {
		for k := range j.Phases[i].Steps {
			if l := j.Phases[i].Steps[k].Log; l != nil && l.ID == id {
				return true
			}
		}
	}

	return false
}
