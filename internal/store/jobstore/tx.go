// Package jobstore holds the logic of the SQL adapters of job.Store and
// job.FreezeStore that does not depend on the SQL dialect: the encoding of
// the stored job, the rules of a dispatch, the changes of each event and the
// close of a write-back job. An adapter gives it a Runner, which opens the
// transactions, and a Tx, which reads and writes the rows of one
// transaction. So the adapters differ in their queries only, and the checks
// that need one transaction are written once.
package jobstore

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/manuallock"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/secret"
)

// ErrHolderIndex is what a Tx returns from InsertJob or UpdateJob when the
// partial unique index on the unit of the jobs that hold it refuses the row.
// The store turns it into job.ErrUnitBusy. An adapter never returns a driver
// error for this case.
var ErrHolderIndex = errors.New("another job holds the unit for a change")

// ErrUnitNotInInventory is what a Tx returns from CoveringLocks when the
// inventory holds no unit with the ID in the namespace: a unit that left the
// inventory has no lock to read, so the dispatch must not go on.
var ErrUnitNotInInventory = errors.New("the unit is not in the inventory")

// ErrKeyIndex is what a Tx returns from InsertJob when the unique index on
// the idempotency key of a namespace refuses the row: a second create with
// one key committed first. The store reads the first job and answers as it
// does for a repeated key.
var ErrKeyIndex = errors.New("a job with this idempotency key exists")

// Row is one stored job: the columns that a query reads, and the rest of the
// job as a JSON body.
type Row struct {
	ID        job.ID
	Namespace namespace.Name
	// NamespaceID is the stable ID of the namespace of the job, read from
	// the namespace_id column. The ID of a namespace is never given again,
	// so a job whose namespace a restore replaced keeps this ID.
	NamespaceID namespace.ID
	UnitID      string
	// Seq orders the jobs of one namespace, oldest first. The jobs of two
	// namespaces can have the same Seq.
	Seq   int64
	State job.State
	Wait  job.WaitReason
	// Phase is the index of the current phase.
	Phase int
	// Changes is true when the current phase changes resources, state or
	// the code in git.
	Changes bool
	// Operation is the durable operation of the current phase, or empty.
	Operation string
	Key       string
	// clearKey is the explicit signal of an update that clears the stored
	// key. An update without it never sets or changes the key. It is
	// unexported so that a row literal outside this package cannot set it.
	clearKey  bool
	Version   int64
	Body      string
	CreatedMs int64
	UpdatedMs int64
	// StateChangedMs is the time of the last change of State.
	StateChangedMs int64
}

// ClearsKey reports whether an update with r clears the stored key.
func (r *Row) ClearsKey() bool { return r.clearKey }

// MarkClearKey sets the signal that an update with r clears the stored key.
func (r *Row) MarkClearKey() { r.clearKey = true }

// FreezeRow is one stored change freeze. A zero EndsMs means no end.
type FreezeRow struct {
	ID        string
	Namespace namespace.Name
	Reason    string
	StartsMs  int64
	EndsMs    int64
	CreatedBy string
	EndedBy   string
}

// FinalVersion is the last final state version of one unit.
type FinalVersion struct {
	UnitID    string
	VersionID string
	Commit    string
	Job       job.ID
	At        time.Time
}

// OrphanRow is a job that Orphans selects. Missing is true when the
// operation of its current phase does not exist.
type OrphanRow struct {
	Row     Row
	Missing bool
}

// Query selects jobs for List. The order is newest first by Seq, then by job
// ID, so the order is total across namespaces. The adapter applies After as:
// the jobs that come after the job After in this order.
type Query struct {
	Namespace namespace.Name
	UnitID    string
	States    []job.State
	Limit     int
	After     job.ID
	// StateChangedBeforeMs selects the jobs whose state last changed before
	// this time. 0 selects every job.
	StateChangedBeforeMs int64
	// StateChangedAfterMs selects the jobs whose state last changed after
	// this time. 0 selects every job.
	StateChangedAfterMs int64
}

// Tx reads and writes the rows of one transaction. An adapter implements it
// over its queries. Every method runs in the transaction that Runner.Write or
// Runner.Read opened, after the check of the installation state and the
// fence.
//
//nolint:interfacebloat // One adapter contract for one table set: the jobs, the freezes and the state records share a transaction.
type Tx interface {
	// Now returns the time on the clock of the database.
	Now(ctx context.Context) (time.Time, error)

	// SettingValue returns the database value of the installation setting key
	// from the settings table, and false when no row holds the key. It reads
	// the rows of the installation scope only.
	SettingValue(ctx context.Context, key string) (value string, found bool, err error)

	// PrincipalKind returns the kind of the principal with the subject, and
	// false when no principal holds the subject. An unknown stored kind is
	// returned as it is, so a rule that allows only a known kind refuses it.
	PrincipalKind(ctx context.Context, subject string) (kind identity.Kind, found bool, err error)

	// Job returns the job id, and false when none exists.
	Job(ctx context.Context, id job.ID) (Row, bool, error)
	// JobByKey returns the job of the namespace with the key, and false
	// when none exists.
	JobByKey(ctx context.Context, ns namespace.Name, key string) (Row, bool, error)
	// InsertJob stores a new row. It sets Seq. It returns ErrHolderIndex or
	// ErrKeyIndex for a row that an index refuses.
	InsertJob(ctx context.Context, r Row) error
	// UpdateJob replaces the row of version prev with r, and reports false
	// when the stored version is not prev. It returns ErrHolderIndex for a
	// row that the index on the unit refuses.
	UpdateJob(ctx context.Context, r Row, prev int64) (bool, error)
	// CountOpen counts the jobs that are not terminal, of the unit unitID
	// of the namespace ns, or of the whole namespace when unitID is empty.
	CountOpen(ctx context.Context, ns namespace.Name, unitID string) (int, error)
	// HolderOf returns the ID of a job other than except that holds the unit
	// of the namespace ns for a change, and false when none does.
	HolderOf(ctx context.Context, ns namespace.Name, unitID string, except job.ID) (job.ID, bool, error)
	// Awaiting returns the jobs of the unit of the namespace ns that wait for
	// a state version, oldest first.
	Awaiting(ctx context.Context, ns namespace.Name, unitID string) ([]Row, error)
	// List returns the jobs that q selects, newest first.
	List(ctx context.Context, q Query) ([]Row, error)
	// Orphans returns at most limit jobs that hold their unit and whose
	// operation does not exist or ended, oldest first.
	Orphans(ctx context.Context, limit int) ([]OrphanRow, error)

	// ActiveFreeze returns the ID of a freeze of the namespace that is active
	// at t, and false when none is.
	ActiveFreeze(ctx context.Context, ns namespace.Name, t time.Time) (string, bool, error)
	// CoveringLocks returns the manual locks that cover the unit unitID of the
	// namespace ns, the lock of the unit first. It finds the unit by its stable
	// ID, so a rename does not hide a lock. It returns none when no lock
	// covers the unit, and ErrUnitNotInInventory when the inventory holds no
	// such unit.
	CoveringLocks(ctx context.Context, ns namespace.Name, unitID string) ([]manuallock.Lock, error)
	// StateVersion returns the current state version of the unit of the
	// namespace ns, or empty.
	StateVersion(ctx context.Context, ns namespace.Name, unitID string) (string, error)
	// FinalVersion returns the last final state version of the unit of the
	// namespace ns, and false when none was recorded.
	FinalVersion(ctx context.Context, ns namespace.Name, unitID string) (FinalVersion, bool, error)

	// InsertFreeze stores a freeze. It returns job.ErrConflict for an ID
	// that exists.
	InsertFreeze(ctx context.Context, f FreezeRow) error
	// Freeze returns the freeze id, and false when none exists.
	Freeze(ctx context.Context, id string) (FreezeRow, bool, error)
	// SetFreezeEnd sets the end and the ender of the freeze id.
	SetFreezeEnd(ctx context.Context, id string, endsMs int64, by string) error
	// Freezes returns the freezes of ns that end after sinceMs or never end,
	// ordered by start and ID.
	Freezes(ctx context.Context, ns namespace.Name, sinceMs int64) ([]FreezeRow, error)

	// StartOperation starts the durable operation of req with the rules of
	// durable.Store.Start, and returns its ID.
	StartOperation(ctx context.Context, req *durable.StartRequest) (string, error)
	// CancelOperation applies the rules of durable.Store.Cancel to the
	// operation id.
	CancelOperation(ctx context.Context, id durable.ID) error

	// CheckClaim returns durable.ErrClaimLost unless the claim c is the live
	// claim of its operation on the clock of the database. It changes nothing.
	CheckClaim(ctx context.Context, c durable.Claim) error
	// EndOperation ends the durable operation of the claim of end with the
	// rules of durable.Store.Complete, Fail or Release for end.Kind, and
	// checks the token of the claim and its expiry on the clock of the
	// database. It returns durable.ErrClaimLost when the claim is not live,
	// and durable.ErrCanceled for EndComplete while a cancel is requested:
	// the operation then stays as it was, and the caller ends it with
	// EndRelease. On an error it changes nothing.
	EndOperation(ctx context.Context, end *job.OperationEnd) error

	// AppendAudit appends the entries to the audit chain of the namespace.
	AppendAudit(ctx context.Context, e []audit.Entry) error

	ArtifactTx
	RedactionTx

	// ItemKeys returns the item key part of this transaction, under fence, so
	// that the record of the item key of a new plan or log version commits
	// with its row.
	ItemKeys(fence namespace.Fence) secret.ItemKeyTx
}

// CloseTx reads and writes the rows of one transaction, for the close of the
// jobs that wait for a state version. The Tx of every adapter implements it.
// An adapter whose state write opens no job transaction, for example the
// store of a workspace or a stack that publishes a state version, gives the
// close this narrow view of its transaction: the close runs no hand-written
// query, so its queries alone serve it.
type CloseTx interface {
	// Now returns the time on the clock of the database.
	Now(ctx context.Context) (time.Time, error)
	// Awaiting returns the jobs of the unit of the namespace ns that wait for
	// a state version, oldest first.
	Awaiting(ctx context.Context, ns namespace.Name, unitID string) ([]Row, error)
	// UpdateJob replaces the row of version prev with r, and reports false
	// when the stored version is not prev. It returns ErrHolderIndex for a
	// row that the index on the unit refuses.
	UpdateJob(ctx context.Context, r Row, prev int64) (bool, error)
	// StartOperation starts the durable operation of req with the rules of
	// durable.Store.Start, and returns its ID.
	StartOperation(ctx context.Context, req *durable.StartRequest) (string, error)
}

// Runner opens the transactions of an adapter.
type Runner interface {
	// Write runs fn in one write transaction that checks the installation
	// state and fence first. A SQL adapter that does not serialize writes
	// by itself also holds the row of the namespace until the transaction
	// ends, before fn reads any rule. An error of fn rolls the transaction
	// back.
	Write(ctx context.Context, fence namespace.Fence, fn func(Tx) error) error
	// Read runs fn in one read transaction.
	Read(ctx context.Context, fn func(Tx) error) error
	// Logger returns the logger of the adapter, or nil. The store reads it at
	// each use, so the adapter can set its logger after it gives the runner.
	Logger() *slog.Logger
}

// PlanRow is one stored plan: the lookup row of job_plans. Body is the JSON of
// the plan.
type PlanRow struct {
	ID        string
	Job       job.ID
	Body      string
	CreatedMs int64
}

// LogRow is one stored log version: the lookup row of job_logs. It names the
// step record that holds the version.
type LogRow struct {
	ID        string
	Job       job.ID
	Phase     int
	Step      string
	Token     int64
	CreatedMs int64
}

// ArtifactTx reads and writes the rows of plans, log versions and log chunks
// of one transaction. The Tx of every adapter implements it.
type ArtifactTx interface {
	// InsertPlan stores a plan row of the namespace ns.
	InsertPlan(ctx context.Context, ns namespace.Name, r PlanRow) error
	// UpdatePlan replaces the body of the plan row r.ID of the namespace ns.
	UpdatePlan(ctx context.Context, ns namespace.Name, r PlanRow) error
	// Plan returns the plan row id of the namespace ns, and false when none
	// exists.
	Plan(ctx context.Context, ns namespace.Name, id string) (PlanRow, bool, error)
	// InsertLog stores a log version row of the namespace ns.
	InsertLog(ctx context.Context, ns namespace.Name, r LogRow) error
	// Log returns the log version row id of the namespace ns, and false when
	// none exists.
	Log(ctx context.Context, ns namespace.Name, id string) (LogRow, bool, error)
	ChunkTx
}

// RedactionTx reads and writes the rows of a redaction in one transaction. The
// Tx of every adapter implements it.
type RedactionTx interface {
	// RedactionOfItem returns the redaction record of item, and false when the
	// item has none.
	RedactionOfItem(ctx context.Context, item history.ItemRef) (history.Redaction, bool, error)
	// InsertRedaction stores r and one shred row for each of r.Targets. It
	// returns history.ErrRedacted when the item of r has a record.
	InsertRedaction(ctx context.Context, r history.Redaction) error
	// ShredItemKey marks the item key record ref as shredded at at. A record
	// that is shredded already keeps its first shred time.
	ShredItemKey(ctx context.Context, ref secret.ItemRef, at time.Time) error
	// AppendAuditEntry appends e to the audit chain of its namespace and returns
	// the stored entry, with its hash.
	AppendAuditEntry(ctx context.Context, e audit.Entry) (audit.Entry, error)
}

// ChunkKey is the blob key that the row of the confirmed chunk Seq holds.
type ChunkKey struct {
	Seq     int
	BlobKey string
}

// ChunkTx reads and writes the rows of log chunks of one transaction.
type ChunkTx interface {
	// Chunk returns the row of the chunk seq of the log version, and false
	// when none exists.
	Chunk(ctx context.Context, ns namespace.Name, log string, seq int) (job.ChunkRow, bool, error)
	// InsertChunk stores the row of a chunk that is not confirmed. A row that
	// exists stays as it is.
	InsertChunk(ctx context.Context, ns namespace.Name, log string, seq int, c job.ChunkRow) error
	// ConfirmChunk marks the row of the chunk as confirmed and keeps what the
	// attempt that won stored.
	ConfirmChunk(ctx context.Context, ns namespace.Name, log string, seq int, stored StoredChunk) error
	// ChunkKeys returns the blob key of each confirmed chunk of the log
	// version, in the order of the chunk numbers.
	ChunkKeys(ctx context.Context, ns namespace.Name, log string) ([]ChunkKey, error)
	// JobPlanIDs returns the ID of each plan row of the job of the namespace
	// ns, also of a reserved plan.
	JobPlanIDs(ctx context.Context, ns namespace.Name, id job.ID) ([]string, error)
	// JobChunkKeys returns the blob key of each confirmed chunk of each log
	// version of the job of the namespace ns.
	JobChunkKeys(ctx context.Context, ns namespace.Name, id job.ID) ([]string, error)
}

// StoredChunk is what the attempt that won a chunk stored: the size and the
// MD5 of its sealed bytes in the blob store, and the key of its blob.
type StoredChunk struct {
	Digest  blob.Digest
	BlobKey string
}

var _ job.RedactionStore = (*Store)(nil)

// logSpot is the place of one log version in a job: the phase and the step
// record that hold it, the version, and whether it is the current version of
// the step.
type logSpot struct {
	step    *job.StepRecord
	ref     *job.LogRef
	phase   int
	current bool
}

// findLogSpot returns the place of the log version id in j, and false when no
// step record of j holds it.
func findLogSpot(j *job.Job, id string) (logSpot, bool) {
	for i := range j.Phases {
		for k := range j.Phases[i].Steps {
			s := &j.Phases[i].Steps[k]
			if s.Log != nil && s.Log.ID == id {
				return logSpot{step: s, ref: s.Log, phase: i, current: true}, true
			}

			for e := range s.Earlier {
				if s.Earlier[e].ID == id {
					return logSpot{step: s, ref: &s.Earlier[e], phase: i, current: false}, true
				}
			}
		}
	}

	return logSpot{step: nil, ref: nil, phase: 0, current: false}, false
}

// jobHistoryUnit returns the history reference of the unit of j.
func jobHistoryUnit(j *job.Job) history.Unit {
	return history.Unit{Namespace: j.Spec.Unit.Namespace(), Tool: j.Spec.Unit.Tool(), ID: j.Spec.Unit.UnitID()}
}

// PutLogVersion implements job.RedactionStore. One fenced transaction stores
// the new version, its item key, its chunk rows and the job.
func (s *Store) PutLogVersion(ctx context.Context, p job.LogVersionPut) (job.LogRef, error) {
	if err := checkLogVersionPut(&p); err != nil {
		return job.LogRef{}, err
	}

	var out job.LogRef

	err := s.run.Write(ctx, p.Fence, func(tx Tx) error {
		var putErr error

		out, putErr = putLogVersion(ctx, tx, &p)

		return putErr
	})
	if err != nil {
		return job.LogRef{}, err
	}

	return out, nil
}

// checkLogVersionPut is the boundary check of PutLogVersion. It refuses a
// request and never changes it.
//
// Defense in depth: the service builds the request from the same parts, and the
// transaction checks the job and the item key. This check stays so that a new
// caller of the port cannot store a version that the other layers do not
// expect.
func checkLogVersionPut(p *job.LogVersionPut) error {
	switch {
	case p.Fence.Namespace != p.Namespace:
		return fmt.Errorf("put log version: %w", namespace.ErrFenced)
	case p.From == "" || p.Next.Replaces != p.From:
		return fmt.Errorf("%w: the next version must replace the version %q", job.ErrInvalid, p.From)
	case !strings.HasPrefix(p.Next.ID, job.LogVersionIDPrefix) || p.Next.ID == p.From:
		return fmt.Errorf("%w: the next version has no ID of a log version", job.ErrInvalid)
	case p.NewKey == nil:
		return fmt.Errorf("%w: no item key function", job.ErrInvalid)
	case p.Next.ClosedAt.IsZero() || !p.Next.RedactedAt.IsZero():
		return fmt.Errorf("%w: the next version must be closed and not redacted", job.ErrInvalid)
	case len(p.Chunks) != p.Next.Chunks:
		return fmt.Errorf("%w: the next version holds %d chunks and the request has %d rows", job.ErrInvalid,
			p.Next.Chunks, len(p.Chunks))
	}

	for i := range p.Chunks {
		c := &p.Chunks[i]

		if !c.Confirmed || c.Size < 0 {
			return fmt.Errorf("%w: chunk %d is not a confirmed chunk", job.ErrInvalid, i)
		}

		if _, err := blob.ParseKey(c.BlobKey); err != nil {
			return fmt.Errorf("%w: the blob key of chunk %d is not a blob key", job.ErrInvalid, i)
		}
	}

	return nil
}

// checkChunkBlobKeys refuses a chunk row whose blob is not a log blob of job id.
// The transaction runs it after it found the job, so an unknown job stays
// job.ErrNotFound.
func checkChunkBlobKeys(id job.ID, chunks []job.ChunkRow) error {
	prefix := "job/" + string(id) + "/log/"

	for i := range chunks {
		if !strings.HasPrefix(chunks[i].BlobKey, prefix) {
			return fmt.Errorf("%w: the blob key of chunk %d is not a log blob of job %s", job.ErrInvalid, i, id)
		}
	}

	return nil
}

// putLogVersion writes the new log version of p in the transaction tx.
func putLogVersion(ctx context.Context, tx Tx, p *job.LogVersionPut) (job.LogRef, error) {
	j, err := loadJob(ctx, tx, p.Job, p.Namespace)
	if err != nil {
		return job.LogRef{}, err
	}

	spot, found := findLogSpot(&j, p.From)
	if !found {
		return job.LogRef{}, fmt.Errorf("%w: job %s has no log version %s", job.ErrNotFound, j.ID, p.From)
	}

	if err = checkChunkBlobKeys(j.ID, p.Chunks); err != nil {
		return job.LogRef{}, err
	}

	if !spot.current {
		// A retry: the current version replaces From already, so nothing is
		// written. Any other later version of From is a conflict.
		if spot.step.Log != nil && spot.step.Log.Replaces == p.From {
			return *spot.step.Log, nil
		}

		return job.LogRef{}, fmt.Errorf("%w: log version %s is not the current version", job.ErrConflict, p.From)
	}

	if err = checkReplaceable(spot.ref); err != nil {
		return job.LogRef{}, err
	}

	// Defense in depth: the service builds the reference from the same item, and
	// the sealer checks the namespace against the fence. This check stays so that
	// the key of the new version is always the key of an item of the unit of this
	// job.
	want, err := job.LogItem(jobHistoryUnit(&j), p.Next.ID).KeyRef()
	if err != nil || want != p.Ref {
		return job.LogRef{}, fmt.Errorf("%w: the item key reference does not name the new log version %s",
			job.ErrInvalid, p.Next.ID)
	}

	key, err := newItemKey(ctx, tx, p.Fence, &newItem{
		ref: p.Ref, mk: p.NewKey, kind: secret.ItemKindJobLog, id: p.Next.ID,
	})
	if err != nil {
		return job.LogRef{}, err
	}

	next := p.Next
	next.ItemKey = key

	now, err := tx.Now(ctx)
	if err != nil {
		return job.LogRef{}, err
	}

	row := LogRow{
		ID: next.ID, Job: j.ID, Phase: spot.phase, Step: spot.step.Name, Token: spot.step.Token,
		CreatedMs: now.UnixMilli(),
	}
	if err = tx.InsertLog(ctx, p.Namespace, row); err != nil {
		return job.LogRef{}, err
	}

	if err = insertConfirmedChunks(ctx, tx, p.Namespace, &next, p.Chunks); err != nil {
		return job.LogRef{}, err
	}

	spot.step.Earlier = append(spot.step.Earlier, *spot.step.Log)
	spot.step.Log = &next

	if err = save(ctx, tx, &j); err != nil {
		return job.LogRef{}, err
	}

	return next, nil
}

// checkReplaceable returns the error of a log version that cannot be replaced:
// history.ErrInProgress for an open version, and history.ErrRedacted for a
// version that is redacted.
func checkReplaceable(v *job.LogRef) error {
	switch {
	case v.ClosedAt.IsZero():
		return fmt.Errorf("%w: log version %s is open", history.ErrInProgress, v.ID)
	case !v.RedactedAt.IsZero():
		return fmt.Errorf("%w: log version %s", history.ErrRedacted, v.ID)
	default:
		return nil
	}
}

// insertConfirmedChunks stores one confirmed chunk row of the log version next
// for each row of chunks.
func insertConfirmedChunks(
	ctx context.Context, tx Tx, ns namespace.Name, next *job.LogRef, chunks []job.ChunkRow,
) error {
	for i, c := range chunks {
		if err := tx.InsertChunk(ctx, ns, next.ID, i, c); err != nil {
			return err
		}

		stored := StoredChunk{Digest: blob.Digest{Size: c.Size, MD5: [16]byte{}}, BlobKey: c.BlobKey}
		if err := tx.ConfirmChunk(ctx, ns, next.ID, i, stored); err != nil {
			return err
		}
	}

	return nil
}

// redactInput is the request of RedactItem after its boundary check.
type redactInput struct {
	r       history.Redaction
	e       audit.Entry
	f       namespace.Fence
	targets []string
}

// RedactItem implements job.RedactionStore. One fenced transaction marks the
// log version redacted, shreds its item key, appends the record with its
// pending shred rows, and writes the audit entry. An error changes nothing.
func (s *Store) RedactItem(
	ctx context.Context, r history.Redaction, targets []string, e audit.Entry, f namespace.Fence,
) (history.Redaction, error) {
	in := redactInput{r: r, e: e, f: f, targets: targets}

	if err := checkRedactItem(&in); err != nil {
		return history.Redaction{}, err
	}

	var stored history.Redaction

	err := s.run.Write(ctx, f, func(tx Tx) error {
		var redactErr error

		stored, redactErr = redactItem(ctx, tx, &in)

		return redactErr
	})
	if errors.Is(err, history.ErrRedacted) {
		return stored, err
	}

	if err != nil {
		return history.Redaction{}, err
	}

	return stored, nil
}

// checkRedactItem is the boundary check of RedactItem: the record, the names of
// its targets, the fence, the kind of the item and the audit entry. It sets the
// time of the entry to the time of the record.
//
// Defense in depth: the service and the HTTP handler check the same input, and
// the transaction checks the fence version. This check stays so that a new
// caller of the port cannot reach the transaction with a record or an entry of
// another namespace.
func checkRedactItem(in *redactInput) error {
	if err := CheckNewRedaction(in.r, in.targets, in.f); err != nil {
		return err
	}

	if in.r.Item.Kind != secret.ItemKindJobLog {
		return fmt.Errorf("%w: the store redacts log versions only", history.ErrInvalidRedaction)
	}

	in.e.At = in.r.At

	if err := in.e.Validate(); err != nil {
		return fmt.Errorf("audit entry: %w", err)
	}

	if in.e.Namespace != in.f.Namespace {
		return fmt.Errorf("%w: the audit entry names another namespace than the fence", audit.ErrInvalidEntry)
	}

	return nil
}

// redactItem redacts the log version of in in the transaction tx. The error
// texts name IDs only: the store never holds the text of a log, and it never
// copies a field of a log version into an error.
func redactItem(ctx context.Context, tx Tx, in *redactInput) (history.Redaction, error) {
	r := in.r
	ns := in.f.Namespace

	spot, j, err := logVersionOfItem(ctx, tx, &r)
	if err != nil {
		return history.Redaction{}, err
	}

	existing, found, err := tx.RedactionOfItem(ctx, r.Item)
	if err != nil {
		return history.Redaction{}, err
	}

	if found {
		return existing, fmt.Errorf("log version %s: %w", r.Item.Item, history.ErrRedacted)
	}

	if err = job.CheckLogRedaction(spot.ref, spot.current, r.Cause); err != nil {
		return history.Redaction{}, err
	}

	keyRef, err := r.Item.KeyRef()
	if err != nil {
		return history.Redaction{}, fmt.Errorf("item key reference of log version %s: %w", r.Item.Item, err)
	}

	// Defense in depth: the record and the fence name one namespace (the
	// boundary check), and the item key of a version of another namespace is
	// never shredded. This check stays so that the shred is scoped to the fence
	// by itself.
	if keyRef.Scope.Namespace != ns {
		return history.Redaction{}, fmt.Errorf("shred item key of log version %s: %w", r.Item.Item,
			namespace.ErrFenced)
	}

	key, err := tx.ItemKeys(in.f).GetItemKey(ctx, keyRef)
	if err != nil && !errors.Is(err, secret.ErrShredded) {
		return history.Redaction{}, fmt.Errorf("item key of log version %s: %w", r.Item.Item, err)
	}

	// The record names the key that it shreds, and the version names the same
	// key.
	if key.ID != r.ItemKey || spot.ref.ItemKey != r.ItemKey {
		return history.Redaction{}, fmt.Errorf("%w: the record names another item key than log version %s",
			history.ErrInvalidRedaction, r.Item.Item)
	}

	spot.ref.RedactedAt = r.At

	if err = save(ctx, tx, &j); err != nil {
		return history.Redaction{}, err
	}

	if err = tx.ShredItemKey(ctx, keyRef, r.At); err != nil {
		return history.Redaction{}, err
	}

	written, err := tx.AppendAuditEntry(ctx, in.e)
	if err != nil {
		return history.Redaction{}, fmt.Errorf("append audit entry: %w", err)
	}

	r.AuditHash = written.Hash
	r.Targets = PendingTargets(in.targets)

	if err = tx.InsertRedaction(ctx, r); err != nil {
		return history.Redaction{}, err
	}

	return r, nil
}

// logVersionOfItem loads the job that holds the log version of r.Item and
// returns the job and the place of the version in it. It returns
// history.ErrItemNotFound when the namespace has no such version, or when the
// unit of the job is not the unit of the item.
func logVersionOfItem(ctx context.Context, tx Tx, r *history.Redaction) (logSpot, job.Job, error) {
	notFound := func() (logSpot, job.Job, error) {
		return logSpot{}, job.Job{}, fmt.Errorf("%w: log version %s", history.ErrItemNotFound, r.Item.Item)
	}

	row, found, err := tx.Log(ctx, r.Item.Unit.Namespace, r.Item.Item)
	if err != nil {
		return logSpot{}, job.Job{}, err
	}

	if !found {
		return notFound()
	}

	j, err := loadJob(ctx, tx, row.Job, r.Item.Unit.Namespace)
	if errors.Is(err, job.ErrNotFound) {
		return notFound()
	}

	if err != nil {
		return logSpot{}, job.Job{}, err
	}

	spot, ok := findLogSpot(&j, r.Item.Item)
	if !ok || jobHistoryUnit(&j) != r.Item.Unit {
		return notFound()
	}

	return spot, j, nil
}
