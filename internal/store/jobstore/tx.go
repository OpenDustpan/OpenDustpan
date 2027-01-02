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
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/internal/jobexpiry"
	"opendustpan.org/opendustpan/internal/source"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/manuallock"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/notify"
	"opendustpan.org/opendustpan/pkg/profile"
	"opendustpan.org/opendustpan/pkg/secret"
	"opendustpan.org/opendustpan/pkg/workspace"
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

// FreezeAfter is the position after one freeze in the order of Tx.Freezes: a
// row is after it when its start is later, or when its start is equal and its
// ID is greater. The position before the first row is math.MinInt64 and an
// empty ID. No freeze has such a start, so no row sorts before it.
type FreezeAfter struct {
	StartsMs int64
	ID       string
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

// AnyClaim is the last claim of Tx.RestartOperation for a phase that changes
// nothing, which may run again after each of its claims.
const AnyClaim int64 = -1

// KnowsClaim reports whether an operation may run again for a caller that knows
// the claim last. token is the token of the last claim of the operation. An
// operation with no claim has the token 0 and passes.
func KnowsClaim(token, last int64) bool {
	return last == AnyClaim || token == 0 || token == last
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

	// FreshWindow reads the installation session window in this transaction.
	FreshWindow(ctx context.Context) (time.Duration, error)

	// SettingValue returns the database value of the installation setting key
	// from the settings table, and false when no row holds the key. It reads
	// the rows of the installation scope only.
	SettingValue(ctx context.Context, key string) (value string, found bool, err error)

	// PrincipalKind returns the kind of the principal with the subject, and
	// false for a missing or disabled principal. A nonempty expectedID must
	// match the stored ID. The caller checks the returned kind.
	PrincipalKind(ctx context.Context, subject, expectedID string) (kind identity.Kind, found bool, err error)

	// Classified reports whether the principal with the stable ID principalID
	// has a classification as a service principal. An unknown principal has none.
	Classified(ctx context.Context, principalID string) (bool, error)

	// UnitNamespace returns the namespace of the live unit with the stable ID
	// unitID, and false when no live unit has the ID.
	UnitNamespace(ctx context.Context, unitID string) (namespace.Name, bool, error)

	// ProfileLive reports that the namespace ns has the live profile id.
	ProfileLive(ctx context.Context, ns namespace.Name, id profile.ID) (bool, error)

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
	// WithUnitClaims locks the claims of the live workspace with the stable ID
	// unitID for this transaction, checks fence, and calls fn with them. It
	// returns the error of fn, and workspace.ErrNotFound for a workspace that is
	// gone.
	WithUnitClaims(
		ctx context.Context, fence namespace.Fence, unitID string, fn func(tx workspace.ClaimTx) error,
	) error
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
	// ordered by start and ID. It skips the freezes up to the cursor after, and
	// returns at most limit rows. The caller checks the page first, so limit is
	// from 1 to job.MaxFreezePage.
	Freezes(ctx context.Context, ns namespace.Name, sinceMs int64, after FreezeAfter, limit int) ([]FreezeRow, error)

	// StartOperation starts the durable operation of req with the rules of
	// durable.Store.Start, and returns its ID.
	StartOperation(ctx context.Context, req *durable.StartRequest) (string, error)
	// BeginSource applies the rules of source.Store.Begin in this transaction,
	// so that a job, its link and the fetch commit together. The isolation of a
	// PostgreSQL transaction must be READ COMMITTED.
	BeginSource(ctx context.Context, r *source.Request, id job.ID, fence namespace.Fence) (source.Snapshot, bool, error)
	// RestartOperation makes the succeeded operation id pending again, for the
	// next run of its phase. The claim token stays, so the next claim gets a
	// larger one and no earlier claim is live again. It removes the recorded
	// steps of the operation, so that the next run skips none. It changes
	// nothing for an operation that is pending or runs. It returns
	// durable.ErrFinished for a failed or canceled operation, and
	// durable.ErrNotFound for an unknown one. last is the
	// token of the last claim that the caller knows, or 0 when it knows none.
	// When another claim took the operation, the store returns
	// durable.ErrFinished in every state of the operation. An operation that
	// had no claim passes. AnyClaim turns this check off.
	RestartOperation(ctx context.Context, id durable.ID, last int64) error
	// AppendNotice appends n as CloseTx.AppendNotice does.
	AppendNotice(ctx context.Context, ns namespace.Name, n notify.Notification) error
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
	// FinishCompletion stores the answer of the idempotency.Completion that ctx
	// carries, for the result of the write. It must be the last step of the
	// transaction. A context with no Completion changes nothing. It returns
	// idempotency.ErrLost when the pending record of the request is not in place.
	FinishCompletion(ctx context.Context, result any) error

	ArtifactTx
	HoldTx
	RedactionTx

	// ItemKeys returns the item key part of this transaction, under fence, so
	// that the record of the item key of a new plan or log version commits
	// with its row.
	ItemKeys(fence namespace.Fence) ItemKeyTx
}

// ItemKeyTx is the item key part of one open transaction. Its writes commit or
// roll back with every other write of that transaction, so a record never exists
// without its item, and an item never exists without its record. The caller
// prepares the key with secret.ItemSealer.PrepareItemKey before the transaction.
// An ItemKeyTx is valid only inside the function that gets the transaction. It
// reaches the database only.
//
// CreateItemKey checks the namespace of its record against the fence that the
// caller gave to Tx.ItemKeys. The reads do not check the fence.
type ItemKeyTx interface {
	// CreateItemKey stores the record of p unless a record for p.Ref exists,
	// and returns the stored record either way. The caller compares the ID of
	// the returned record with the ID of p to learn which one is stored. It
	// returns secret.ErrShredded with the stored record when the record for
	// p.Ref is shredded, namespace.ErrFenced when the namespace of p is not the
	// namespace of the fence, and secret.ErrItemKeyAttemptExpired when the
	// deadline of p passed or the start of p is outside the attempt window by
	// the clock of the database. The transaction must roll back on an error. From this call on, the deadline of p
	// bounds the
	// transaction: a commit after it fails with
	// secret.ErrItemKeyAttemptExpired. For a p that is Stored, it writes
	// nothing, and returns secret.ErrKeyNotFound when the record is gone.
	CreateItemKey(ctx context.Context, p secret.PreparedItemKey) (secret.ItemKey, error)
	// GetItemKey returns the record of ref, with the errors of
	// secret.ItemKeyIndex.GetItemKey.
	GetItemKey(ctx context.Context, ref secret.ItemRef) (secret.ItemKey, error)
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
	// AppendNotice sets the scope of n to the live namespace ns and appends n
	// to the outbox, in this transaction, with the rules of
	// notify.Outbox.Append. It returns namespace.ErrNotFound when no live
	// namespace has the name.
	AppendNotice(ctx context.Context, ns namespace.Name, n notify.Notification) error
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
	// ExpiresMs is the end of the retention period, or 0 for a plan with no
	// content: a reserve or a redacted plan.
	ExpiresMs int64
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
	// ExpiresMs is the end of the retention period, or 0 for a version that is
	// reserved or redacted.
	ExpiresMs int64
}

// HoldTx writes the change holds of one transaction. The Tx of every adapter
// implements it.
type HoldTx interface {
	// HoldForOpening returns the unopened hold of the authorized live unit,
	// or false after a conflicting change.
	HoldForOpening(ctx context.Context, in changehold.Opening) (*changehold.Hold, bool, error)
	// ExpiredHolds finds unopened holds whose claim is no longer live at now.
	ExpiredHolds(ctx context.Context, after changehold.Key, limit int32, now time.Time) ([]changehold.Candidate, error)
	// InsertHold stores the hold h in the namespace ns. The parameter tool names the
	// tool of the unit. It changes nothing when a hold with the key of h exists.
	InsertHold(ctx context.Context, ns namespace.Name, tool string, h *changehold.Hold) error
	// StandingHolds returns the holds of the unit unitID that did not end, as
	// they are at now.
	StandingHolds(ctx context.Context, unitID string, now time.Time) ([]changehold.Row, error)
	// ConfirmHold ends the unopened hold of key that claim began, at the
	// time at, only when the attempt stored a durable final state version and
	// the server recorded no refused state write after that. It reports the
	// reason when the hold stays unopened for a person.
	ConfirmHold(
		ctx context.Context,
		key changehold.Key,
		claim durable.Claim,
		at time.Time,
	) (changehold.ConfirmResult, error)
	// RecordHoldResult keeps the first accepted result for an open hold of
	// this phase and claim. It never opens, confirms or releases a hold.
	RecordHoldResult(ctx context.Context, key changehold.Key, claim durable.Claim, state job.State) error
	// OpenHold opens the hold of key with code at the time at. It reports
	// false, and changes nothing, for a hold that opened, that ended or that
	// does not exist.
	OpenHold(ctx context.Context, key changehold.Key, code changehold.OpenCode, at time.Time) (bool, error)
}

// ArtifactTx reads and writes the rows of plans, log versions and log chunks
// of one transaction. The Tx of every adapter implements it.
type ArtifactTx interface {
	// InsertPlan stores a plan row of the namespace ns.
	InsertPlan(ctx context.Context, ns namespace.Name, r PlanRow) error
	// UpdatePlan replaces the body and the end of the retention period of the
	// plan row r.ID of the namespace ns.
	UpdatePlan(ctx context.Context, ns namespace.Name, r PlanRow) error
	// Plan returns the plan row id of the namespace ns, and false when none
	// exists.
	Plan(ctx context.Context, ns namespace.Name, id string) (PlanRow, bool, error)
	// InsertLog stores a log version row of the namespace ns.
	InsertLog(ctx context.Context, ns namespace.Name, r LogRow) error
	// Log returns the log version row id of the namespace ns, and false when
	// none exists.
	Log(ctx context.Context, ns namespace.Name, id string) (LogRow, bool, error)
	ExpiryTx
	ChunkTx
}

// ExpiryTx reads and writes the end of the retention period of plans and log
// versions in one transaction. The Tx of every adapter implements it.
type ExpiryTx interface {
	// SetLogExpiry sets the end of the retention period of the log version row
	// id of the namespace ns. The value 0 takes the version out of Expired. It
	// returns job.ErrNotFound when no row has the ID.
	SetLogExpiry(ctx context.Context, ns namespace.Name, id string, expiresMs int64) error
	// Expired returns the rows that q selects, as jobexpiry.Store.ListExpired
	// defines.
	Expired(ctx context.Context, q *jobexpiry.Query) ([]jobexpiry.Item, error)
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
// the step. A proxy log has no step record: step is nil.
type logSpot struct {
	step    *job.StepRecord
	ref     *job.LogRef
	phase   int
	current bool
}

// findLogSpot returns the place of the log version id in j, and false when no
// step record and no proxy log of j holds it.
func findLogSpot(j *job.Job, id string) (logSpot, bool) {
	for i := range j.Phases {
		if l := findProxyLog(&j.Phases[i], id); l != nil {
			return logSpot{step: nil, ref: l, phase: i, current: true}, true
		}

		for k := range j.Phases[i].Steps {
			if spot, ok := findStepLog(&j.Phases[i].Steps[k], i, id); ok {
				return spot, true
			}
		}
	}

	return logSpot{step: nil, ref: nil, phase: 0, current: false}, false
}

// findStepLog returns the place of the log version id in the step s of the
// phase, and false when s does not hold it.
func findStepLog(s *job.StepRecord, phase int, id string) (logSpot, bool) {
	if s.Log != nil && s.Log.ID == id {
		return logSpot{step: s, ref: s.Log, phase: phase, current: true}, true
	}

	for e := range s.Earlier {
		if s.Earlier[e].ID == id {
			return logSpot{step: s, ref: &s.Earlier[e], phase: phase, current: false}, true
		}
	}

	return logSpot{step: nil, ref: nil, phase: 0, current: false}, false
}

// findProxyLog returns the log version id in the proxy logs of p, or nil.
func findProxyLog(p *job.Phase, id string) *job.LogRef {
	for i := range p.ProxyLogs {
		if l := p.ProxyLogs[i].Log; l != nil && l.ID == id {
			return l
		}
	}

	return nil
}

// jobHistoryUnit returns the history reference of the unit of j.
func jobHistoryUnit(j *job.Job) history.Unit {
	return history.Unit{Namespace: j.Spec.Unit.Namespace(), Tool: j.Spec.Unit.Tool(), ID: j.Spec.Unit.UnitID()}
}

// ReserveLogVersion implements job.RedactionStore. One fenced transaction
// stores the version row of the next log and its item key record. The job body
// does not change, so the version is not current and the job read does not show
// it.
func (s *Store) ReserveLogVersion(ctx context.Context, p job.LogVersionReserve) (job.LogRef, error) {
	if err := checkLogVersionReserve(&p); err != nil {
		return job.LogRef{}, err
	}

	var out job.LogRef

	err := s.run.Write(ctx, p.Fence, func(tx Tx) error {
		var reserveErr error

		out, reserveErr = reserveLogVersion(ctx, tx, &p)

		return reserveErr
	})
	if err != nil {
		return job.LogRef{}, err
	}

	return out, nil
}

// CommitLogVersion implements job.RedactionStore. One fenced transaction
// stores the confirmed chunk rows of the reserved version, moves the current
// log of the step to the earlier versions and makes the reserved version
// current.
func (s *Store) CommitLogVersion(ctx context.Context, c job.LogVersionCommit) (job.LogRef, error) {
	if err := checkLogVersionCommit(&c); err != nil {
		return job.LogRef{}, err
	}

	var out job.LogRef

	err := s.run.Write(ctx, c.Fence, func(tx Tx) error {
		var commitErr error

		out, commitErr = commitLogVersion(ctx, tx, &c)

		return commitErr
	})
	if err != nil {
		return job.LogRef{}, err
	}

	return out, nil
}

// checkLogVersionReserve is the boundary check of ReserveLogVersion. It refuses
// a request and never changes it.
//
// Defense in depth: the service builds the request from the same parts, and the
// transaction checks the job and the item key. This check stays so that a new
// caller of the port cannot reserve a version that the other layers do not
// expect.
func checkLogVersionReserve(p *job.LogVersionReserve) error {
	switch {
	case p.Fence.Namespace != p.Namespace:
		return fmt.Errorf("reserve log version: %w", namespace.ErrFenced)
	case p.From == "":
		return fmt.Errorf("%w: the next version must replace a version", job.ErrInvalid)
	case !strings.HasPrefix(p.ID, job.LogVersionIDPrefix) || p.ID == p.From:
		return fmt.Errorf("%w: the next version has no ID of a log version", job.ErrInvalid)
	case p.Key.Ref().Kind != secret.ItemKindJobLog || p.Key.Ref().Item != p.ID:
		// Defense in depth: the transaction compares the whole reference with
		// the unit of the job. This check stays so that a request with no key
		// opens no transaction.
		return fmt.Errorf("%w: %w: the item key is not the key of the next version", job.ErrInvalid,
			secret.ErrInvalidItemRef)
	}

	return nil
}

// checkLogVersionCommit is the boundary check of CommitLogVersion. It refuses a
// request and never changes it.
//
// Defense in depth: the service builds the request from the same parts, and the
// transaction checks the job, the reserved row and the item key. This check
// stays so that a new caller of the port cannot commit a version that the other
// layers do not expect.
func checkLogVersionCommit(c *job.LogVersionCommit) error {
	switch {
	case c.Fence.Namespace != c.Namespace:
		return fmt.Errorf("commit log version: %w", namespace.ErrFenced)
	case c.From == "" || c.Next.Replaces != c.From:
		return fmt.Errorf("%w: the next version must replace the version %q", job.ErrInvalid, c.From)
	case !strings.HasPrefix(c.Next.ID, job.LogVersionIDPrefix) || c.Next.ID == c.From:
		return fmt.Errorf("%w: the next version has no ID of a log version", job.ErrInvalid)
	case c.Next.ClosedAt.IsZero() || !c.Next.RedactedAt.IsZero():
		return fmt.Errorf("%w: the next version must be closed and not redacted", job.ErrInvalid)
	case len(c.Chunks) != c.Next.Chunks:
		return fmt.Errorf("%w: the next version holds %d chunks and the request has %d rows", job.ErrInvalid,
			c.Next.Chunks, len(c.Chunks))
	}

	if err := checkCommitChunks(c.Chunks); err != nil {
		return err
	}

	return checkStoredChunks(len(c.Chunks), c.Stored)
}

// checkStoredChunks refuses a list that does not hold one entry for each of the
// chunks of a commit, and an entry with no size or no MD5.
//
// Defense in depth: the artifact store measures the bytes that it writes. This
// check stays so that a new caller of the port cannot record a chunk that each
// later backup finds damaged.
func checkStoredChunks(chunks int, stored []blob.Digest) error {
	if len(stored) != chunks {
		return fmt.Errorf("%w: the request has %d chunk rows and %d entries for their stored bytes", job.ErrInvalid,
			chunks, len(stored))
	}

	var none blob.Digest

	for i := range stored {
		if stored[i].Size <= 0 || stored[i].MD5 == none.MD5 {
			return fmt.Errorf("%w: chunk %d has no size or no MD5 of its stored bytes", job.ErrInvalid, i)
		}
	}

	return nil
}

// checkCommitChunks refuses a chunk row that is not confirmed, has a negative
// size or does not hold a blob key.
func checkCommitChunks(chunks []job.ChunkRow) error {
	for i := range chunks {
		row := &chunks[i]

		if !row.Confirmed || row.Size < 0 {
			return fmt.Errorf("%w: chunk %d is not a confirmed chunk", job.ErrInvalid, i)
		}

		if _, err := blob.ParseKey(row.BlobKey); err != nil {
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

// reserveLogVersion writes the version row and the item key of p in the
// transaction tx. It does not save the job.
func reserveLogVersion(ctx context.Context, tx Tx, p *job.LogVersionReserve) (job.LogRef, error) {
	j, err := loadJob(ctx, tx, p.Job, p.Namespace)
	if err != nil {
		return job.LogRef{}, err
	}

	spot, found := findLogSpot(&j, p.From)
	if !found {
		return job.LogRef{}, fmt.Errorf("%w: job %s has no log version %s", job.ErrNotFound, j.ID, p.From)
	}

	if spot.step == nil {
		return job.LogRef{}, fmt.Errorf("%w: log version %s is a proxy log, which has no later version", job.ErrInvalid,
			p.From)
	}

	if !spot.current {
		// The retry rule: the current version replaces From already, so the
		// commit ran before. Nothing is written, and the caller redacts From
		// only. Any other later version of From is a conflict.
		if spot.step.Log != nil && spot.step.Log.Replaces == p.From {
			return *spot.step.Log, nil
		}

		return job.LogRef{}, fmt.Errorf("%w: log version %s is not the current version", job.ErrConflict, p.From)
	}

	if replaceErr := checkReplaceable(spot.ref); replaceErr != nil {
		return job.LogRef{}, replaceErr
	}

	return storeReservation(ctx, tx, p, &j, &spot)
}

// storeReservation writes the version row and the item key of p, for the step of
// spot of the job j.
func storeReservation(
	ctx context.Context, tx Tx, p *job.LogVersionReserve, j *job.Job, spot *logSpot,
) (job.LogRef, error) {
	// The write of the key does not fail for a key that exists, so the row of the ID
	// is the check that a version is reserved or stored only once.
	_, taken, err := tx.Log(ctx, p.Namespace, p.ID)
	if err != nil {
		return job.LogRef{}, err
	}

	if taken {
		return job.LogRef{}, fmt.Errorf("%w: log version %s exists already", job.ErrConflict, p.ID)
	}

	key, err := newItemKey(ctx, tx, p.Fence, job.LogItem(jobHistoryUnit(j), p.ID), p.Key)
	if err != nil {
		return job.LogRef{}, err
	}

	now, err := tx.Now(ctx)
	if err != nil {
		return job.LogRef{}, err
	}

	row := LogRow{
		ID: p.ID, Job: j.ID, Phase: spot.phase, Step: spot.step.Name, Token: spot.step.Token,
		// A reserve has no content. The commit sets the end of the period.
		CreatedMs: now.UnixMilli(), ExpiresMs: 0,
	}
	if insertErr := tx.InsertLog(ctx, p.Namespace, row); insertErr != nil {
		return job.LogRef{}, insertErr
	}

	return job.LogRef{
		ID: p.ID, ItemKey: key, Version: 0, Chunks: 0, SHA256: "", Size: 0, CreatedAt: time.Time{},
		ClosedAt: time.Time{}, ExpiresAt: time.Time{}, RedactedAt: time.Time{}, ReplacedBy: "", Matches: 0,
		Replaces: p.From,
	}, nil
}

// commitLogVersion confirms the chunk rows of the reserved version of c and
// makes it the current log of its step, in the transaction tx.
func commitLogVersion(ctx context.Context, tx Tx, c *job.LogVersionCommit) (job.LogRef, error) {
	j, err := loadJob(ctx, tx, c.Job, c.Namespace)
	if err != nil {
		return job.LogRef{}, err
	}

	spot, found := findLogSpot(&j, c.From)
	if !found {
		return job.LogRef{}, fmt.Errorf("%w: job %s has no log version %s", job.ErrNotFound, j.ID, c.From)
	}

	if spot.step == nil {
		return job.LogRef{}, fmt.Errorf("%w: log version %s is a proxy log, which has no later version", job.ErrInvalid,
			c.From)
	}

	// A second commit of the version that is current: nothing is written.
	if cur := spot.step.Log; cur != nil && cur.ID == c.Next.ID {
		return *cur, nil
	}

	if keyErr := checkChunkBlobKeys(j.ID, c.Chunks); keyErr != nil {
		return job.LogRef{}, keyErr
	}

	if reservedErr := checkReservedVersion(ctx, tx, &j, &spot, c); reservedErr != nil {
		return job.LogRef{}, reservedErr
	}

	if replaceErr := checkReplaceable(spot.ref); replaceErr != nil {
		return job.LogRef{}, replaceErr
	}

	next := c.Next
	if chunkErr := insertConfirmedChunks(ctx, tx, c); chunkErr != nil {
		return job.LogRef{}, chunkErr
	}

	if expiryErr := tx.SetLogExpiry(ctx, c.Namespace, next.ID, next.ExpiresAt.UnixMilli()); expiryErr != nil {
		return job.LogRef{}, expiryErr
	}

	spot.step.Earlier = append(spot.step.Earlier, *spot.step.Log)
	spot.step.Log = &next

	if saveErr := save(ctx, tx, &j); saveErr != nil {
		return job.LogRef{}, saveErr
	}

	return next, nil
}

// checkReservedVersion returns job.ErrTransition unless the version c.Next is
// reserved for the step of spot, names the reserved item key, and replaces the
// current log of the step.
func checkReservedVersion(ctx context.Context, tx Tx, j *job.Job, spot *logSpot, c *job.LogVersionCommit) error {
	row, reserved, err := tx.Log(ctx, c.Namespace, c.Next.ID)
	if err != nil {
		return err
	}

	if !reserved || row.Job != j.ID || row.Phase != spot.phase || row.Step != spot.step.Name {
		return fmt.Errorf("%w: log version %s is not reserved for this step", job.ErrTransition, c.Next.ID)
	}

	if _, named := findLogSpot(j, c.Next.ID); named || !spot.current {
		return fmt.Errorf("%w: the current log of the step is not log version %s", job.ErrTransition, c.From)
	}

	keyRef, err := job.LogItem(jobHistoryUnit(j), c.Next.ID).KeyRef()
	if err != nil {
		return fmt.Errorf("item key reference of log version %s: %w", c.Next.ID, err)
	}

	// Defense in depth: the boundary check and the row of the reserve name the
	// version, and the sealer wrote its chunks with the reserved key. This check
	// stays so that a commit never names another key than the one of the reserve.
	key, err := tx.ItemKeys(c.Fence).GetItemKey(ctx, keyRef)
	if err != nil {
		return fmt.Errorf("item key of log version %s: %w", c.Next.ID, err)
	}

	if key.ID != c.Next.ItemKey {
		return fmt.Errorf("%w: log version %s names another item key than its reserve", job.ErrTransition,
			c.Next.ID)
	}

	return nil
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

// insertConfirmedChunks stores one confirmed chunk row of the log version of c
// for each of its chunks, with the size and the MD5 of the stored bytes.
func insertConfirmedChunks(ctx context.Context, tx Tx, c *job.LogVersionCommit) error {
	for i, row := range c.Chunks {
		if err := tx.InsertChunk(ctx, c.Namespace, c.Next.ID, i, row); err != nil {
			return err
		}

		stored := StoredChunk{Digest: c.Stored[i], BlobKey: row.BlobKey}
		if err := tx.ConfirmChunk(ctx, c.Namespace, c.Next.ID, i, stored); err != nil {
			return err
		}
	}

	return nil
}

// RedactInput is the request of a redaction. A store calls Check before it opens
// a transaction.
type RedactInput struct {
	// Entry is the audit entry of the redaction.
	Entry audit.Entry
	Fence namespace.Fence
	// Targets holds the names of the backup targets.
	Targets   []string
	Redaction history.Redaction
}

// RedactItem implements job.RedactionStore. One fenced transaction marks the
// log version redacted, shreds its item key, appends the record with its
// pending shred rows, and writes the audit entry. An error changes nothing.
func (s *Store) RedactItem(
	ctx context.Context, r history.Redaction, targets []string, e audit.Entry, f namespace.Fence,
) (history.Redaction, error) {
	in := RedactInput{Redaction: r, Entry: e, Fence: f, Targets: targets}

	if err := in.Check(secret.ItemKindJobLog, secret.ItemKindPlan); err != nil {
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

// ListExpired implements jobexpiry.Store.
func (s *Store) ListExpired(ctx context.Context, q jobexpiry.Query) ([]jobexpiry.Item, error) {
	if q.Kind != secret.ItemKindPlan && q.Kind != secret.ItemKindJobLog {
		return nil, fmt.Errorf("%w: item kind %q has no retention period", job.ErrInvalid, q.Kind)
	}

	if q.Limit < 1 || q.Limit > jobexpiry.MaxLimit || q.Now.IsZero() {
		return nil, fmt.Errorf("%w: a list of expired items needs a time and a limit from 1 to %d",
			job.ErrInvalid, jobexpiry.MaxLimit)
	}

	var out []jobexpiry.Item

	err := s.run.Read(ctx, func(tx Tx) error {
		var readErr error

		out, readErr = tx.Expired(ctx, &q)

		return readErr
	})
	if err != nil {
		return nil, err
	}

	return out, nil
}

// Check is the boundary check of a redaction: the record, the names of its
// targets, the fence, the kind of the item and the audit entry. The item must
// have one of the kinds. It sets the time of the entry to the time of the record.
//
// Defense in depth: the service and the HTTP handler check the same input, and
// the transaction checks the fence version. This check stays so that a new
// caller of the port cannot reach the transaction with a record or an entry of
// another namespace.
func (in *RedactInput) Check(kinds ...secret.ItemKind) error {
	if err := CheckNewRedaction(in.Redaction, in.Targets, in.Fence); err != nil {
		return err
	}

	if !slices.Contains(kinds, in.Redaction.Item.Kind) {
		return fmt.Errorf("%w: the store redacts items of the kinds %v only", history.ErrInvalidRedaction, kinds)
	}

	in.Entry.At = in.Redaction.At

	if err := in.Entry.Validate(); err != nil {
		return fmt.Errorf("audit entry: %w", err)
	}

	if in.Entry.Namespace != in.Fence.Namespace {
		return fmt.Errorf("%w: the audit entry names another namespace than the fence", audit.ErrInvalidEntry)
	}

	return nil
}

// RedactTarget is the item that a redaction names, found in the transaction:
// what it is, the item key that it names, the rule of its model for it, and the
// write that marks it redacted. Every kind of item shares the rest of the
// redaction.
type RedactTarget struct {
	// Rule returns the error of the rule of the model for the item, for example
	// job.CheckPlanRedaction.
	Rule func() error
	// Mark writes the redaction time of the item, in the rows that hold it.
	Mark func() error
	// What names the item in errors. The caller includes the ID only when
	// it is safe to print. The ID of a file set is a private digest.
	What string
	// ItemKey is the ID of the item key that the item names.
	ItemKey secret.ItemKeyID
}

// RedactItemTx is the transaction of a redaction.
type RedactItemTx interface {
	RedactionTx
	// ItemKeys returns the item key records of the transaction under fence.
	ItemKeys(fence namespace.Fence) ItemKeyTx
}

// redactItem redacts the plan or the log version that in names, in the
// transaction tx. The error texts name IDs only: the store never holds the text
// of a plan or a log, and it never copies a field of one into an error.
func redactItem(ctx context.Context, tx Tx, in *RedactInput) (history.Redaction, error) {
	target, err := redactTargetOf(ctx, tx, in)
	if err != nil {
		return history.Redaction{}, err
	}

	return RedactIn(ctx, tx, in, &target)
}

// RedactIn redacts the item target that in names, in the transaction tx. The
// caller checked in with Check and found the item in the same transaction. It
// returns the earlier record with history.ErrRedacted for a redacted item.
func RedactIn(
	ctx context.Context, tx RedactItemTx, in *RedactInput, target *RedactTarget,
) (history.Redaction, error) {
	r := in.Redaction

	existing, found, err := tx.RedactionOfItem(ctx, r.Item)
	if err != nil {
		return history.Redaction{}, err
	}

	// A record with no target came from a backup and removed nothing. The new
	// record takes its place (see InsertRedaction).
	if found && len(existing.Targets) > 0 {
		return existing, fmt.Errorf("%s: %w", target.What, history.ErrRedacted)
	}

	if ruleErr := target.Rule(); ruleErr != nil {
		return history.Redaction{}, ruleErr
	}

	keyRef, err := redactedKeyRef(ctx, tx, in, target)
	if err != nil {
		return history.Redaction{}, err
	}

	if markErr := target.Mark(); markErr != nil {
		return history.Redaction{}, markErr
	}

	if shredErr := tx.ShredItemKey(ctx, keyRef, r.At); shredErr != nil {
		return history.Redaction{}, shredErr
	}

	written, err := tx.AppendAuditEntry(ctx, in.Entry)
	if err != nil {
		return history.Redaction{}, fmt.Errorf("append audit entry: %w", err)
	}

	r.AuditHash = written.Hash
	r.Targets = PendingTargets(in.Targets, r.At)

	if insertErr := tx.InsertRedaction(ctx, r); insertErr != nil {
		return history.Redaction{}, insertErr
	}

	return r, nil
}

// redactedKeyRef returns the reference of the item key that the redaction in
// shreds, after it checks that the key is in the namespace of the fence and
// that the record and the item t name the same key.
func redactedKeyRef(
	ctx context.Context, tx RedactItemTx, in *RedactInput, t *RedactTarget,
) (secret.ItemRef, error) {
	r := &in.Redaction

	keyRef, err := r.Item.KeyRef()
	if err != nil {
		return secret.ItemRef{}, fmt.Errorf("item key reference of %s: %w", t.What, err)
	}

	// Defense in depth: the record and the fence name one namespace (the
	// boundary check), and the item key of an item of another namespace is
	// never shredded. This check stays so that the shred is scoped to the fence
	// by itself.
	if keyRef.Scope.Namespace != in.Fence.Namespace {
		return secret.ItemRef{}, fmt.Errorf("shred item key of %s: %w", t.What,
			namespace.ErrFenced)
	}

	key, err := tx.ItemKeys(in.Fence).GetItemKey(ctx, keyRef)
	if err != nil && !errors.Is(err, secret.ErrShredded) {
		return secret.ItemRef{}, fmt.Errorf("item key of %s: %w", t.What, err)
	}

	// The record names the key that it shreds, and the item names the same key.
	if key.ID != r.ItemKey || t.ItemKey != r.ItemKey {
		return secret.ItemRef{}, fmt.Errorf("%w: the record names another item key than %s",
			history.ErrInvalidRedaction, t.What)
	}

	return keyRef, nil
}

// redactTargetOf finds the item that in names, by its ID in the namespace of the
// fence, and returns it with its rule and its mark. It returns
// history.ErrItemNotFound when the namespace has no such item.
func redactTargetOf(ctx context.Context, tx Tx, in *RedactInput) (RedactTarget, error) {
	if in.Redaction.Item.Kind == secret.ItemKindPlan {
		return planTargetOf(ctx, tx, in)
	}

	return logTargetOf(ctx, tx, in)
}

// logTargetOf returns the target of a log version. The mark sets the redaction
// time in the job body.
func logTargetOf(ctx context.Context, tx Tx, in *RedactInput) (RedactTarget, error) {
	r := in.Redaction

	spot, j, err := logVersionOfItem(ctx, tx, &r)
	if err != nil {
		return RedactTarget{}, err
	}

	return RedactTarget{
		What: "log version " + r.Item.Item, ItemKey: spot.ref.ItemKey,
		Rule: func() error { return job.CheckLogRedaction(spot.ref, j.State, spot.current, r.Cause) },
		Mark: func() error {
			spot.ref.RedactedAt = r.At

			if expiryErr := tx.SetLogExpiry(ctx, in.Fence.Namespace, spot.ref.ID, 0); expiryErr != nil {
				return expiryErr
			}

			return save(ctx, tx, &j)
		},
	}, nil
}

// planTargetOf returns the target of a plan. The plan row and the job that the
// row names decide the namespace and the unit of the plan: the namespace is the
// one of the fence, and the job must be of the unit that the item names. The
// rule is job.CheckPlanRedaction for the state of that job. The mark sets the
// redaction time in the body of the plan row, and in the plan of the job when
// the job still holds the plan.
func planTargetOf(ctx context.Context, tx Tx, in *RedactInput) (RedactTarget, error) {
	r := in.Redaction

	notFound := func() (RedactTarget, error) {
		return RedactTarget{}, fmt.Errorf("%w: plan %s", history.ErrItemNotFound, r.Item.Item)
	}

	row, found, err := tx.Plan(ctx, in.Fence.Namespace, r.Item.Item)
	if err != nil {
		return RedactTarget{}, err
	}

	if !found {
		return notFound()
	}

	j, err := loadJob(ctx, tx, row.Job, in.Fence.Namespace)
	if errors.Is(err, job.ErrNotFound) {
		return notFound()
	}

	if err != nil {
		return RedactTarget{}, err
	}

	// Defense in depth: the lookup is scoped to the namespace of the fence, and
	// the record names a unit. This check stays so that a plan of another unit
	// is never redacted under the name of a unit that does not own it.
	if jobHistoryUnit(&j) != r.Item.Unit {
		return notFound()
	}

	var body planBody
	if err = json.Unmarshal([]byte(row.Body), &body); err != nil {
		return RedactTarget{}, fmt.Errorf("%w: plan %s: %w", ErrDamaged, row.ID, err)
	}

	// A plan with no part is a reserve. No plan is stored yet.
	if body.ID != row.ID || len(body.Parts) == 0 {
		return notFound()
	}

	return RedactTarget{
		What: "plan " + r.Item.Item, ItemKey: secret.ItemKeyID(body.ItemKey),
		Rule: func() error { return job.CheckPlanRedaction(j.State) },
		Mark: func() error {
			return markPlanRedacted(ctx, tx, &planMark{ns: in.Fence.Namespace, row: row, body: body, j: &j, at: r.At})
		},
	}, nil
}

// planMark is what markPlanRedacted writes: the plan row and its decoded body,
// the job that names the plan, the namespace of the fence, and the time.
type planMark struct {
	j    *job.Job
	body planBody
	row  PlanRow
	ns   namespace.Name
	at   time.Time
}

// markPlanRedacted sets the redaction time in the body of the plan row, and in
// the plan of the job when the job still names the plan.
func markPlanRedacted(ctx context.Context, tx Tx, m *planMark) error {
	m.body.RedactedAt = m.at

	raw, err := json.Marshal(&m.body)
	if err != nil {
		return fmt.Errorf("encode plan %s: %w", m.row.ID, err)
	}

	updated := PlanRow{ID: m.row.ID, Job: m.row.Job, Body: string(raw), CreatedMs: m.row.CreatedMs, ExpiresMs: 0}
	if updateErr := tx.UpdatePlan(ctx, m.ns, updated); updateErr != nil {
		return updateErr
	}

	for i := range m.j.Phases {
		if p := m.j.Phases[i].Plan; p != nil && p.ID == m.row.ID {
			p.RedactedAt = m.at

			return save(ctx, tx, m.j)
		}
	}

	return nil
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
