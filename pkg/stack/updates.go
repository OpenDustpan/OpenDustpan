package stack

import (
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"crypto/md5" //nolint:gosec // The backup manifest records MD5 of stored bytes, for integrity, not security.
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/internal/scopeaudit"
	"opendustpan.org/opendustpan/internal/token"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/backup/blobguard"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/collection"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/inventory"
	"opendustpan.org/opendustpan/pkg/manuallock"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/secret"
)

const (
	// DefaultMaxCheckpointBytes bounds one checkpoint unless configured otherwise.
	// It stays the bound of a built checkpoint. Measured by
	// BenchmarkJournalBuildChange10000: built checkpoint 2,220,181 bytes for 10,000 resources.
	DefaultMaxCheckpointBytes = 32 << 20

	maxEventsPerBatch = 1000
	// transitionAttempts bounds how often a transition is re-applied after a
	// concurrent change, such as the CLI renewing its lease mid-completion.
	transitionAttempts = 3
	// closeTimeout bounds the server's own cleanup after its caller gave up.
	closeTimeout    = 30 * time.Second
	maxEventBytes   = 1 << 20
	defaultPageSize = 10
	maxPageSize     = 100
)

// LeaseStore persists the changes that the holder of the lease of an update asks
// for, and makes the check of the job that started the update.
type LeaseStore interface {
	// SaveLeasedUpdate works as SaveUpdate for a change that the holder of the
	// lease of u asks for: a renewal or an end. For an update that a job
	// started it makes the check of CheckJobClaim on the stored update in the
	// same transaction, and returns ErrJobClaimEnded, and writes nothing, when
	// the check fails.
	SaveLeasedUpdate(ctx context.Context, u Update, fence namespace.Fence) error
	// CheckJobClaim returns nil when the job u.JobID still has the claim
	// u.JobClaim: the job is of the stack of u and its state allows a live job
	// token, the operation of its current phase is the one of the claim and
	// runs, and the claim has the same claim token and did not expire on the
	// clock of the database. Else it returns ErrJobClaimEnded, also for a job
	// that the store does not know. It returns nil for a u with no JobID.
	CheckJobClaim(ctx context.Context, u Update) error
	// SaveUpdateWithEntry works as SaveLeasedUpdate for a succeeded restore.
	// For cancellation before start it checks that the stored update has
	// not started, since no job claim is bound until the start.
	// It appends the audit entry e of that end in the same transaction. It
	// returns audit.ErrInvalidEntry, and writes nothing, if e fails
	// validation, names another namespace than fence, or is not the entry of
	// the end of u (CheckEndEntry) of the stack that the transaction
	// resolves. Every error of SaveUpdate keeps its meaning.
	SaveUpdateWithEntry(ctx context.Context, u Update, fence namespace.Fence, e audit.Entry) error
}

// UpdateStore persists updates. Writes carry the namespace fence and fail with
// namespace.ErrFenced if it is stale.
type UpdateStore interface {
	// CreateUpdate persists a new, not-started u with its CreatedBy and
	// RestoredFrom as given, and the record of its item key in the same
	// transaction. Every update has an item key, a preview too: it seals the
	// payload of each event. The caller prepares key before the call, and the
	// transaction reaches the database only. It returns ErrNotFound if the
	// stack does not exist, secret.ErrInvalidItemRef when key is not the key
	// that UpdateItem names for the stack ID that the transaction resolves,
	// secret.ErrItemKeyAttemptExpired when the deadline of key passed before
	// the commit, and secret.ErrShredded when the stored key of the item is
	// shredded. On every error it stores nothing.
	CreateUpdate(ctx context.Context, u Update, key secret.PreparedItemKey, fence namespace.Fence) error
	// GetUpdate returns the update with its CreatedBy, RestoredFrom and
	// CheckpointBytes, or ErrUpdateNotFound. CheckpointBytes is the size in
	// bytes of the checkpoint the update saved, or 0 when it saved none. ReadAt
	// is the clock of the store, read in the statement that reads the row.
	GetUpdate(ctx context.Context, ref Ref, id UpdateID) (Update, error)
	// StartUpdate persists the started u and returns it with Version assigned:
	// one more than the highest version of any update of the stack if
	// u.Mutates(), else the stack's current version. A mutating u fails with
	// ErrUpdateConflict while another mutating update of the stack is running:
	// a *UpdateConflictError that names the running update.
	// While a manual lock covers the stack, on the stack, on its collection or
	// on its namespace, a mutating u fails with an error that matches
	// ErrUpdateConflict and manuallock.ErrLocked, and stores nothing. The store
	// reads the lock in the transaction of the start. A job phase that started
	// before the lock passes it: LockPassFrom gives the start of the phase.
	// A mutating u fails with ErrGatesChanged, and stores nothing, when
	// GateRevisionFrom gives a revision and the gate configuration of the stack
	// has another one in the transaction of the start.
	// Any u fails with ErrConcurrentModification unless the store holds
	// u.Revision-1. It keeps the CreatedBy and RestoredFrom of u.
	//
	// For a u with a JobID it reads the claim that the job has now, in the same
	// transaction, and stores it as the JobClaim of u; it ignores the JobClaim
	// that the caller gives. It returns ErrJobNotLive when the store does not
	// know the job, when the job is of another stack, or when the job has no
	// live claim (CheckJobClaim).
	StartUpdate(ctx context.Context, u Update, fence namespace.Fence) (Update, error)
	// SaveUpdate persists a transition of u if the store holds u.Revision-1,
	// else returns ErrConcurrentModification. When a started mutating update
	// ends, the stack's Version becomes u.Version in the same transaction.
	// It keeps the CreatedBy and RestoredFrom of u.
	//
	// It does not check the job that started u, because the caller is not the
	// holder of the lease: a person cancels an update whose job ended with it,
	// or the server closes its own failed import.
	// A change that the holder of the lease asks for uses SaveLeasedUpdate.
	SaveUpdate(ctx context.Context, u Update, fence namespace.Fence) error
	LeaseStore
	// ActiveUpdate returns the stack's running update that Mutates, or ErrUpdateNotFound.
	ActiveUpdate(ctx context.Context, ref Ref) (Update, error)
	// ActiveUpdatesInNamespace returns the running updates that Mutate of
	// every stack in ns, one for each stack that has one, ordered by project,
	// stack name and update ID. Each update carries its Ref. A deleted stack
	// has none. A namespace with no running update, or one that does not
	// exist, yields an empty list. The store reads them with one statement, so
	// the number of reads does not grow with the number of stacks.
	ActiveUpdatesInNamespace(ctx context.Context, ns namespace.Name) ([]Update, error)
	// ListUpdates returns the stack's started updates that Mutates, newest
	// first. A stack without updates, or one that does not exist, yields an
	// empty list. Each entry carries its CreatedBy, its RestoredFrom (0 when
	// the update is not a restore) and its CheckpointBytes: the size in bytes
	// of the checkpoint the update saved, or 0 when it saved none. The size
	// travels on the update itself, read with one join, so history needs no
	// second query and no new port method.
	ListUpdates(ctx context.Context, ref Ref, page Page) ([]Update, error)
}

// SupersededBlob is the mark of one checkpoint blob that a later save of the
// same update replaced: the key of the blob, the size in bytes of the stored
// blob and the time of the save that replaced it.
type SupersededBlob struct {
	Key  blob.Key
	Size int64
	At   time.Time
}

// SupersededMark is one mark of a superseded checkpoint blob, with the stack
// and the namespace that hold it. It is what the sweep of the marked blobs
// reads across every live stack.
type SupersededMark struct {
	StackID     ID
	NamespaceID namespace.ID
	Key         blob.Key
	Size        int64
	At          time.Time
}

// SupersededCursor is the position of a page of superseded marks: the stack
// ID and the blob key of the last mark of the page before.
type SupersededCursor struct {
	StackID ID
	Key     blob.Key
}

// CheckpointReader selects a saved version and reads its checkpoint metadata.
type CheckpointReader interface {
	// LatestOutputCheckpoint returns the highest saved version visible to
	// output readers and the running flag from one snapshot. It skips
	// journals that have not succeeded, and returns ErrNoState for no row.
	LatestOutputCheckpoint(ctx context.Context, ref Ref) (OutputRow, error)
	// LatestCheckpoint returns the checkpoint of the stack's highest version
	// that has one, or ErrNoState.
	LatestCheckpoint(ctx context.Context, ref Ref) (Checkpoint, error)
	// CheckpointByVersion returns the checkpoint of the stack's update with
	// the given version, or ErrNoState when no such update exists or it has
	// no checkpoint. It never falls back to an older version.
	CheckpointByVersion(ctx context.Context, ref Ref, version int64) (Checkpoint, error)
}

// CheckpointStore persists checkpoint metadata, one row for each mutating
// update. Each write of the running update overwrites the row of that update.
// The content lives in the blob store under the row's blob key. The store
// never touches the blob store: callers write the content before they call
// Put and read it back after they read a row.
type CheckpointStore interface {
	// PutCheckpoint saves cp as the state of update cp.Update, in the same
	// transaction as checking that update cp.Update is still running under
	// lease cp.Lease; otherwise it returns ErrWrongUpdateState, so a write
	// authorized before a cancel cannot land after it. For an update that a job
	// started it also makes the check of UpdateStore.CheckJobClaim on the stored
	// update in that transaction, and returns ErrJobClaimEnded when the check
	// fails. It returns
	// ErrWrongUpdateState when the update is a preview or a dry run, which
	// never saves state. For cp.Sequence > 0 the same transaction decides
	// which write wins: if the update's last checkpoint has the same sequence
	// and digest it returns known = true without writing, and the row keeps
	// the blob key of the first write, whatever key cp names. A different
	// digest returns ErrCheckpointConflict, and a lower sequence returns
	// ErrStaleCheckpoint. A write without a sequence number is never known:
	// it replaces the row. The row keeps the blob key with the size, the
	// digest and the sequence, and no content. A checkpoint without a blob
	// key returns ErrCheckpointNoKey. A checkpoint whose AttemptStartedAt
	// fails blob.CheckAttempt against the clock of the database, in the same
	// transaction, returns blob.ErrAttemptExpired and writes nothing, also for
	// a replay. A cp.Expect that is not nil names the state that the write
	// replaces: when the checkpoint of the highest other version of the stack
	// has another digest, or when only one of the two is empty, the same
	// transaction returns ErrStateChanged and writes nothing. When the answer
	// is known or an error that no row followed, no
	// row names the blob of cp, and the caller may delete that blob, which
	// holds the key of its own attempt.
	PutCheckpoint(ctx context.Context, cp Checkpoint, fence namespace.Fence) (known bool, err error)
	CheckpointReader
	// CheckpointByUpdate returns the checkpoint of the stack's update with
	// the given ID, or ErrNoState when the update saved none. It returns no
	// sentinel errors for a missing stack or update: both read as no state.
	CheckpointByUpdate(ctx context.Context, ref Ref, id UpdateID) (Checkpoint, error)
	// ReferencedBlobKeys returns every blob key that a row of the stack
	// names, without duplicates: the blob of each checkpoint and the blob of
	// each journal batch of every update that still holds journal rows. The
	// stack is named by its ID, the key that a sweep lists the blobs by, so
	// a rename between the listing and this read changes nothing. A live
	// stack without such rows yields an empty list. A stack that does not
	// exist, or that is soft-deleted, returns ErrNotFound: an empty keep set
	// would let a sweep delete every blob of the stack. A sweeper compares
	// this set against the stored objects to find blobs that no row
	// references.
	ReferencedBlobKeys(ctx context.Context, stackID ID) ([]blob.Key, error)
	// SupersededBlobs returns the marks of the stack, ordered by key: the
	// blob of a checkpoint that a later save of the same update replaced,
	// with the size of the stored blob and the time of the save that
	// replaced it. The sweep of the marked blobs deletes a marked blob after
	// the grace period of a mark when no row names it. The stack is named by
	// its ID, the key that a sweep lists the blobs by, so a rename between
	// the listing and this read changes nothing. A live stack without such
	// rows yields an empty list. A stack that does not exist, or that is
	// soft-deleted, returns ErrNotFound: an empty mark set would let a sweep
	// delete the marked blobs of the stack without the grace period of a
	// mark.
	SupersededBlobs(ctx context.Context, stackID ID) ([]SupersededBlob, error)
	// SupersededMarks returns at most limit marks of every live stack whose
	// mark time is before olderThan, ordered by stack ID and blob key and
	// after the cursor. A soft-deleted stack has no marks in the result. The
	// sweep of the marked blobs reads the marks page by page and deletes a
	// blob after the grace period of a mark when no row names it.
	SupersededMarks(
		ctx context.Context, after SupersededCursor, olderThan time.Time, limit int,
	) ([]SupersededMark, error)
	// DropSupersededMark deletes the mark of the blob key of the stack in one
	// transaction, and reports whether the blob must stay: keep is true when
	// the mark was missing, because another sweep dropped it and owns the
	// delete, or when a checkpoint row or a journal batch row of the stack
	// still names the key, the rows that ReferencedBlobKeys reads. A missing
	// mark is not an error. It returns the error of the transaction. The
	// sweep deletes the blob only when keep is false.
	DropSupersededMark(ctx context.Context, stackID ID, key blob.Key) (keep bool, err error)
}

// EventStore persists engine events.
type EventStore interface {
	// AppendEvents stores the batch's events, in the same transaction as
	// checking that the update is still running under batch.Lease; otherwise
	// it returns ErrWrongUpdateState. For an update that a job started it also
	// makes the check of UpdateStore.CheckJobClaim on the stored update in that
	// transaction, and returns ErrJobClaimEnded when the check fails. An event whose sequence is already stored
	// for the update is skipped, so retries are harmless.
	AppendEvents(ctx context.Context, batch EventBatch, fence namespace.Fence) error
	// ListEvents returns up to limit events with Sequence greater than after,
	// in order, with each payload as AppendEvents stored it. It returns
	// ErrUpdateNotFound if the update does not exist.
	ListEvents(ctx context.Context, ref Ref, id UpdateID, after int64, limit int) ([]Event, error)
}

// CheckpointStacks resolves a stack reference to its stack. Updates reads
// the stable ID for checkpoint blob keys through it.
type CheckpointStacks interface {
	// GetStack returns the stack identified by ref, or ErrNotFound.
	GetStack(ctx context.Context, ref Ref) (Stack, error)
}

// UpdatesConfig holds the dependencies of Updates.
type UpdatesConfig struct {
	Updates UpdateStore
	// Membership answers which collection holds a stack. Required: the create
	// and the start of an update refuse a stack in no collection, and a nil
	// port is a construction error.
	Membership  Membership
	Checkpoints CheckpointStore
	Events      EventStore
	Namespaces  *namespace.Service
	// Tokens checks the access token that started a running update, on each
	// lease request (ADR 53). Nil refuses every update that an access token
	// started, so the check fails closed.
	Tokens TokenChecker
	// Stacks resolves stack references to their stable IDs for checkpoint
	// blob keys.
	Stacks CheckpointStacks
	// Blobs holds checkpoint content under
	// "namespaces/<namespace ID>/pulumi/<stack ID>/<update ID>/<sequence>-<attempt ID>",
	// gzipped. The service reads and writes it through a scoped view of the
	// namespace of each call.
	Blobs blob.Store
	// Refusals records each refusal of a blob key outside the scope of the
	// namespace of a call.
	Refusals scopeaudit.Recorder
	Now      func() time.Time
	// Logger receives sweep failures; nil discards them.
	Logger *slog.Logger
	// MaxCheckpointBytes bounds one checkpoint; zero means DefaultMaxCheckpointBytes.
	MaxCheckpointBytes int
	// Journal writes the journal batches of an update that started with a
	// journal version above 0. Nil refuses every batch, so the server answers
	// the same as it does for an update without journaling.
	Journal *JournalEntries
	// Replayer builds the checkpoint of a journaled update from its base
	// checkpoint and its stored batches. Nil fails every journaled build
	// with ErrMissingDependency, so an update without a replayer never
	// ends with a built checkpoint.
	Replayer JournalReplayer
	// ManualLocks refuses the start of a mutating update on a stack that a
	// manual lock covers. Nil turns the check off.
	ManualLocks ManualLocks
	// JobWrites answers whether the job of a job token may write the state of
	// a stack. Nil refuses the start of each mutating update that names a job:
	// the service fails closed. A start that names no job never asks it.
	JobWrites jobWrites
	// Sealer creates the item key of each update and seals the payload of
	// each event of the update with it. Required: no event is stored as the
	// CLI sent it.
	Sealer secret.ItemSealer
	// BlobGuard holds the leases of the blob deletes. Every delete of a blob
	// that a backup snapshot or restored data can name takes a lease after
	// the commit that removed the last row that names the blob, and runs only
	// when nothing runs. Nil is a guard that never lets a delete run: the
	// blobs stay for a later sweep.
	BlobGuard blobguard.Leases
	// OnDeleteWait receives the reason of each refused take of BlobGuard, so
	// an operator can see the blob deletes that wait. A nil hook counts
	// nothing.
	OnDeleteWait blobguard.WaitCounter
	// CheckpointSweep names the principal that the sweep of superseded
	// checkpoint blobs acts as, the authorizer that checks it, and the audit
	// log that records its denials. Required: a service with no principal, no
	// authorizer or no audit log is a construction error, and the sweep has no
	// default principal.
	CheckpointSweep SweepAccess
	// SupersededGrace reads the grace period of the sweep of superseded
	// checkpoint blobs at each run, the setting
	// SettingSupersededGraceMinutes. Nil applies
	// DefaultSupersededGraceMinutes. An error stops the sweep before it
	// reads a mark.
	SupersededGrace func(ctx context.Context) (time.Duration, error)
}

// ManualLocks is the read side of the manual locks of the shared core. The
// start of a mutating update asks it before the stack takes its update lease.
type ManualLocks interface {
	// CoveringFor returns the manual lock that covers the unit: a lock on the
	// unit, on the collection that holds it, or on its namespace. jobID is the
	// job whose job token made the request, or empty. The start of an update
	// by a job whose phase started before the lock passes. It returns
	// manuallock.ErrNotLocked when no manual lock covers the unit for the
	// request.
	CoveringFor(ctx context.Context, unit manuallock.Unit, jobID string) (manuallock.Lock, error)
	// NamespaceLock returns the manual lock of the namespace, or
	// manuallock.ErrNotLocked. The restore of a deleted unit asks it: a deleted
	// unit has no inventory entry, so CoveringFor cannot find the lock of its
	// namespace.
	NamespaceLock(ctx context.Context, ns namespace.Name) (manuallock.Lock, error)
	// PhaseStart returns when the current phase of the job jobID on the unit
	// started, or the zero time, which passes no lock, when it cannot tell.
	PhaseStart(ctx context.Context, unit manuallock.Unit, jobID string) time.Time
}

// Updates implements the update cycle of the Pulumi CLI: create and start an
// update, hold its lease, save checkpoints and events, and complete or cancel
// it; plus export, import and history. Lease tokens are checked here, never in
// the stores, and only their digests are persisted.
type Updates struct {
	updates        UpdateStore
	membership     Membership
	checkpoints    CheckpointStore
	events         EventStore
	namespaces     *namespace.Service
	stacks         CheckpointStacks
	blobs          blobAccess
	tokens         TokenChecker
	logger         *slog.Logger
	now            func() time.Time
	maxCheckpoints int
	journal        *JournalEntries
	replayer       JournalReplayer
	manual         ManualLocks
	jobWrites      jobWrites
	guard          blobguard.Leases
	onDeleteWait   blobguard.WaitCounter
	sealer         secret.ItemSealer
	sweep          SweepAccess
	grace          func(ctx context.Context) (time.Duration, error)
	skipMu         sync.Mutex
	skipLogged     string
	stateAt        StateAtReader
	names          inventory.HistoryReader
}

// TokenChecker answers whether an access token still works. It is the port of
// the lease check. accesstoken.Service implements it.
type TokenChecker interface {
	// CheckActive returns nil when the token with the ID id is active, its
	// principal exists and, for a service token, its maker still has the
	// act-as path. A token that does not work wraps
	// identity.ErrUnauthenticated. An error of a store, or of a check that
	// cannot decide, does not wrap it: the token is refused and kept.
	CheckActive(ctx context.Context, id string) error
}

// NewUpdates returns Updates. Every store, Stacks, Blobs, Namespaces and
// Sealer are required.
func NewUpdates(cfg UpdatesConfig) (*Updates, error) {
	if err := checkUpdatesConfig(&cfg); err != nil {
		return nil, err
	}

	access, err := newBlobAccess(cfg.Blobs, cfg.Refusals)
	if err != nil {
		return nil, err
	}

	return buildUpdates(&cfg, access), nil
}

// checkUpdatesConfig returns ErrMissingDependency for a required dependency
// that cfg lacks.
func checkUpdatesConfig(cfg *UpdatesConfig) error {
	switch {
	case cfg.Updates == nil:
		return fmt.Errorf("%w: update store", ErrMissingDependency)
	case cfg.Membership == nil:
		return fmt.Errorf("%w: collection membership", ErrMissingDependency)
	case cfg.Checkpoints == nil:
		return fmt.Errorf("%w: checkpoint store", ErrMissingDependency)
	case cfg.Events == nil:
		return fmt.Errorf("%w: event store", ErrMissingDependency)
	case cfg.Namespaces == nil:
		return fmt.Errorf("%w: namespace service", ErrMissingDependency)
	case cfg.Stacks == nil:
		return fmt.Errorf("%w: stack resolver", ErrMissingDependency)
	case cfg.Sealer == nil:
		return fmt.Errorf("%w: item sealer", ErrMissingDependency)
	}

	return cfg.CheckpointSweep.check("checkpoint sweep")
}

// buildUpdates builds the service of a checked cfg over the blob access.
func buildUpdates(cfg *UpdatesConfig, access blobAccess) *Updates {
	s := &Updates{
		updates:        cfg.Updates,
		membership:     cfg.Membership,
		checkpoints:    cfg.Checkpoints,
		events:         cfg.Events,
		namespaces:     cfg.Namespaces,
		stacks:         cfg.Stacks,
		blobs:          access,
		tokens:         cfg.Tokens,
		logger:         cfg.Logger,
		now:            cfg.Now,
		maxCheckpoints: cfg.MaxCheckpointBytes,
		journal:        cfg.Journal,
		replayer:       cfg.Replayer,
		manual:         cfg.ManualLocks,
		jobWrites:      cfg.JobWrites,
		guard:          cfg.BlobGuard,
		onDeleteWait:   cfg.OnDeleteWait,
		sealer:         cfg.Sealer,
		sweep:          cfg.CheckpointSweep,
		grace:          cfg.SupersededGrace,
		skipMu:         sync.Mutex{},
		skipLogged:     "",
		stateAt:        nil,
		names:          nil,
	}

	// An update store that also finds the state at a time enables ExportAt.
	if reader, ok := cfg.Updates.(StateAtReader); ok {
		s.stateAt = reader
	}

	// An update store that also keeps the inventory change log lets ExportAt
	// name the stack at the time.
	if reader, ok := cfg.Updates.(inventory.HistoryReader); ok {
		s.names = reader
	}

	if s.now == nil {
		s.now = time.Now
	}

	if s.logger == nil {
		s.logger = slog.New(slog.DiscardHandler)
	}

	if s.maxCheckpoints <= 0 {
		s.maxCheckpoints = DefaultMaxCheckpointBytes
	}

	return s
}

// Started is a running update and the lease token its client must present on
// every later write. The token is not stored and cannot be recovered.
type Started struct {
	Token  token.Token
	Update Update
}

// Create records a new update. It does not lock the stack. It records who
// asked in CreatedBy and, for a restore, which version it copies in
// RestoredFrom, both as given in plan.
func (s *Updates) Create(ctx context.Context, ref Ref, plan Plan) (Update, error) {
	if err := s.requirePlaced(ctx, ref); err != nil {
		return Update{}, err
	}

	ns, err := s.writable(ctx, ref)
	if err != nil {
		return Update{}, err
	}

	// The reference of the item key holds the stable ID of the stack.
	st, err := s.stacks.GetStack(ctx, ref)
	if err != nil {
		return Update{}, fmt.Errorf("create %s update of %s: %w", plan.Kind, ref, err)
	}

	u := Update{
		TokenID:        "",
		JournalVersion: 0,
		CreatedAt:      s.clock(),
		StartedAt:      time.Time{},
		EndedAt:        time.Time{},
		ReadAt:         time.Time{},
		Lease:          Lease{ExpiresAt: time.Time{}, Digest: token.Digest{}},
		ID:             UpdateID(ident.NewID("")),
		Kind:           plan.Kind,
		Status:         StatusNotStarted,
		Ref:            ref,
		DryRun:         plan.DryRun,
		Version:        0,
		Revision:       1,
		// Sizes come from the checkpoint rows on read.
		CreatedBy:            plan.CreatedBy,
		createdByPrincipalID: plan.createdByPrincipalID,
		// The job that makes the update is the only job that may start or cancel
		// it. The start replaces the value with the job that starts it, and sets
		// the claim of that job.
		JobID:    JobFrom(ctx),
		JobClaim: JobClaim{Operation: "", Token: 0, Fence: 0},
		// GitHead comes from the body of the create: no later request of the
		// update carries it.
		GitHead:   plan.GitHead,
		GateBasis: plan.GateBasis,
		EndReason: "",
		// The CLI version comes with the start, not with the create.
		CLIVersion:      "",
		RestoredFrom:    plan.RestoredFrom,
		CheckpointBytes: 0,
	}

	item, err := UpdateItem(ref.Namespace, st.ID, u.ID)
	if err != nil {
		return Update{}, fmt.Errorf("create %s update of %s: %w", plan.Kind, ref, err)
	}

	// The wrapped key goes to the blob store before the transaction, so a slow
	// blob store never holds the namespace. The update ID is new, so a create
	// that succeeds used this key.
	key, err := s.sealer.PrepareItemKey(ctx, item, ns)
	if err != nil {
		return Update{}, fmt.Errorf("create %s update of %s: %w", plan.Kind, ref, err)
	}

	if err := s.updates.CreateUpdate(ctx, u, key, ns.Fence()); err != nil {
		// After an error that does not prove a rollback the commit can be
		// unknown, so the blob stays. Nothing deletes it now.
		if createRefused(err) {
			s.sealer.DiscardItemKey(ctx, key)
		}

		if errors.Is(err, secret.ErrInvalidItemRef) {
			// The transaction resolved another stack ID: the stack was deleted
			// and made again after the read above.
			err = fmt.Errorf("%w: the stack was made again: %w", ErrConcurrentModification, err)
		}

		return Update{}, fmt.Errorf("create %s update of %s: %w", plan.Kind, ref, err)
	}

	return u, nil
}

// createRefused reports whether err from CreateUpdate proves that the store did not
// commit the update. Only the errors that the store returns before it commits do.
func createRefused(err error) bool {
	for _, target := range []error{
		namespace.ErrFenced, namespace.ErrNotFound, namespace.ErrInMaintenance, ErrNotFound,
		secret.ErrInvalidItemRef, secret.ErrShredded, blob.ErrAttemptExpired,
	} {
		if errors.Is(err, target) {
			return true
		}
	}

	return false
}

// Start starts the update and hands out its lease. A mutating update fails
// with ErrUpdateConflict while another one runs on the stack. It sweeps the
// stack's orphan checkpoint blobs, best effort: a cleanup failure never fails
// the start, and the blobs stay for the next sweep.
// Start moves an update to running under a new lease. The update keeps journal
// version 0, which means checkpoints.
func (s *Updates) Start(ctx context.Context, ref Ref, id UpdateID) (Started, error) {
	return s.StartWithJournalVersion(ctx, ref, id, 0)
}

// StartWithJournalVersion starts the update like Start, and keeps the journal
// version that the server negotiated for it (ADR 43, decision 1.3). The store
// writes the version in the same fenced transaction as the start. To check
// a gate revision in that transaction, use StartBy.
func (s *Updates) StartWithJournalVersion(
	ctx context.Context, ref Ref, id UpdateID, journalVersion int64,
) (Started, error) {
	return s.StartBy(ctx, ref, id, StartedBy{TokenID: "", JobID: "", CLIVersion: "", GateRevision: ""}, journalVersion)
}

// ErrInvalidCLIVersion reports a StartedBy.CLIVersion that is neither a CLI
// release version nor empty.
var ErrInvalidCLIVersion = errors.New("invalid CLI version")

// ErrGatesChanged reports a start whose gate configuration is not the one that
// the check before the start read. The caller checks the gates again.
var ErrGatesChanged = errors.New("the gates changed before the start")

// StartLifetime is how long an update can wait for its start. A client starts
// its update directly after the create, so an older one belongs to a command
// that ended.
const StartLifetime = 24 * time.Hour

// ErrUpdateExpired reports the start of an update that waited StartLifetime or
// longer. No later start works, so the client creates a new update.
var ErrUpdateExpired = errors.New("the update was not started within 24 hours of its create: run the command again")

// ExpiredError reports the update that expired, when it expired and how to
// make a new one. It matches ErrUpdateExpired.
type ExpiredError struct {
	ID        UpdateID
	ExpiredAt time.Time
}

// Error returns the reason, the expiry time and the command that makes a new
// update.
func (e *ExpiredError) Error() string {
	return fmt.Sprintf(
		"update %s was not started within 24 hours of its create and expired at %s: "+
			"run the command again to create a new update",
		e.ID, e.ExpiredAt.UTC().Format(time.RFC3339),
	)
}

// Unwrap returns ErrUpdateExpired.
func (e *ExpiredError) Unwrap() error {
	return ErrUpdateExpired
}

// maxCLIVersionBytes bounds the CLI version that a start stores.
const maxCLIVersionBytes = 32

// cliVersionPartCount is the number of dot-separated parts of a CLI version:
// major, minor and patch.
const cliVersionPartCount = 3

// ValidCLIVersion reports whether s is a CLI version that a start may store:
// three dot-separated numbers of digits, at most 32 bytes, or the empty
// string for a start that offered none. The HTTP handler holds an allowlist
// of its own, so this check stays even when every current caller sends a
// parsed value.
func ValidCLIVersion(s string) bool {
	if s == "" {
		return true
	}

	if len(s) > maxCLIVersionBytes {
		return false
	}

	parts := strings.Split(s, ".")
	if len(parts) != cliVersionPartCount {
		return false
	}

	for _, part := range parts {
		if part == "" || strings.Trim(part, "0123456789") != "" {
			return false
		}
	}

	return true
}

// StartedBy names who starts an update: the access token, and the job whose job
// token made the request.
type StartedBy struct {
	// TokenID is the ID of the access token. The update keeps it, so each later
	// lease request can check the token (ADR 53). It is empty when the update
	// starts for no access token.
	TokenID string
	// JobID is the job whose job token made the request, or empty. A mutating
	// update that a job starts from a phase that began before a manual lock
	// passes that lock.
	JobID string
	// CLIVersion is the CLI release that started the update, without the
	// leading v, for example "3.268.0", or empty when the start offered none.
	// StartBy stores it on the update and refuses a value that ValidCLIVersion
	// refuses.
	CLIVersion string
	// GateRevision is the revision of the gate configuration that the check of
	// the gates before this start read. StartBy fails with ErrGatesChanged when
	// the store holds another one. It is empty for a start with no such check.
	GateRevision string
}

// StartBy starts the update like StartWithJournalVersion, for the caller by.
// For a mutating update, if by.GateRevision is set and differs from the
// stored revision, it returns ErrGatesChanged and stores nothing.
func (s *Updates) StartBy(
	ctx context.Context, ref Ref, id UpdateID, by StartedBy, journalVersion int64,
) (Started, error) {
	if err := s.requirePlaced(ctx, ref); err != nil {
		return Started{}, err
	}

	ns, err := s.writable(ctx, ref)
	if err != nil {
		return Started{}, err
	}

	fence := ns.Fence()

	u, err := s.getForStart(ctx, ref, id)
	if err != nil {
		return Started{}, err
	}

	tok, err := token.New()
	if err != nil {
		return Started{}, err
	}

	// Defense in depth: the store refuses the start under a manual lock in the
	// transaction of the start, and sees a lock that commits after this check.
	// This check stays so that the refusal does not rely on the store.
	pass := time.Time{}

	if jobErr := s.refuseJobStart(ctx, ref, &u, cmp.Or(by.JobID, JobFrom(ctx))); jobErr != nil {
		return Started{}, fmt.Errorf("start update %s of %s: %w", id, ref, jobErr)
	}

	if u.Mutates() {
		if pass, err = s.checkManualLock(ctx, ref, by.JobID); err != nil {
			return Started{}, err
		}
	}

	u, err = u.start(tok.Digest())
	if err != nil {
		return Started{}, err
	}

	// Previews and dry runs never journal, so they keep journal version 0.
	if !u.Mutates() {
		journalVersion = 0
	}

	// The CLI version carries into the row and the built checkpoint, so the
	// check runs here, where every caller of the port passes: a value that no
	// release version allows cannot reach the store.
	if !ValidCLIVersion(by.CLIVersion) {
		return Started{}, fmt.Errorf("start update %s of %s: %w", id, ref, ErrInvalidCLIVersion)
	}

	u.JournalVersion = journalVersion
	u.TokenID = by.TokenID
	u.JobID = cmp.Or(by.JobID, JobFrom(ctx))
	u.CLIVersion = by.CLIVersion

	// The pass and the gate revision always come from this service: they
	// replace the values that the caller put in the context.
	u, err = s.updates.StartUpdate(WithGateRevision(WithLockPass(ctx, pass), by.GateRevision), u, fence)
	if err != nil {
		return Started{}, fmt.Errorf("start update %s of %s: %w", id, ref, err)
	}

	s.sweepStackOnStart(ctx, ns.ID, ref)

	return Started{Token: tok, Update: u}, nil
}

// RefuseExpired returns ErrUpdateExpired when nobody started u within
// StartLifetime of its create, and nil for each other update. It changes
// nothing: the caller can end the update with EndUnstarted.
func (s *Updates) RefuseExpired(u Update) error {
	if u.waitedTooLong(s.clock()) {
		return fmt.Errorf("start update %s of %s: %w", u.ID, u.Ref, &ExpiredError{
			ID: u.ID, ExpiredAt: u.ExpiredAt(),
		})
	}

	return nil
}

// EndUnstarted ends an update that did not start as canceled and stores the
// reason. The end and its audit entry commit in one transaction, also when the
// caller gives up. e is the template of the entry: an entry of the kind change
// with the outcome success, which the caller fills with the facts of the
// request. The service adds the time, the stack ID and the change update. It
// holds no lock, so nothing is freed. It returns ErrUpdateNotFound,
// ErrWrongUpdateState for an update that started or ended,
// ErrConcurrentModification when another request changed the update, and
// audit.ErrInvalidEntry for a template that does not fit.
func (s *Updates) EndUnstarted(
	ctx context.Context, ref Ref, id UpdateID, reason string, e audit.Entry,
) (Update, error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), closeTimeout)
	defer cancel()

	fence, err := s.fence(ctx, ref)
	if err != nil {
		return Update{}, err
	}

	u, err := s.Get(ctx, ref, id)
	if err != nil {
		return Update{}, err
	}

	st, err := s.stacks.GetStack(ctx, ref)
	if err != nil {
		return Update{}, fmt.Errorf("end update %s of %s before its start: %w", id, ref, err)
	}

	if u, err = u.endUnstarted(reason); err != nil {
		return Update{}, err
	}

	if err = s.updates.SaveUpdateWithEntry(ctx, u, fence, unstartedEntry(e, st.ID, u)); err != nil {
		return Update{}, fmt.Errorf("end update %s of %s before its start: %w", id, ref, err)
	}

	return u, nil
}

// Renew extends the update's lease to d from now, on the clock of the database.
func (s *Updates) Renew(ctx context.Context, ref Ref, id UpdateID, tok token.Token, d time.Duration) (Update, error) {
	return s.leaseTransition(ctx, ref, id, tok, func(u Update) (Update, error) {
		return u.renew(tok, d)
	})
}

// Complete ends the update with the status its client reports. A journaled
// update builds and stores its checkpoint first, so the update ends with
// state like any other update. A failed build keeps the journal and ends
// nothing.
func (s *Updates) Complete(
	ctx context.Context, ref Ref, id UpdateID, tok token.Token, status UpdateStatus,
) (Update, error) {
	return s.completeJournaled(ctx, ref, id, tok, status)
}

// Cancel ends the update without its lease, as `pulumi cancel` does. It is the
// only way to release a stack whose client vanished. A journaled update
// builds and stores its checkpoint first, with unfinished operations as
// pending operations. A failed build keeps the journal and ends nothing. It
// returns ErrJobWrite when ctx names a job that may not write the stack.
func (s *Updates) Cancel(ctx context.Context, ref Ref, id UpdateID) (Update, error) {
	return s.cancelJournaled(ctx, ref, id)
}

// checkpointSave groups one checkpoint save after the lease and idempotency
// checks: the row parts with the blob key to write.
type checkpointSave struct {
	ref     Ref
	id      UpdateID
	stackID ID
	fence   namespace.Fence
	lease   token.Digest
	in      CheckpointInput
	digest  [sha256.Size]byte
	key     blob.Key
	// origin is the writer of the state version that the save publishes: the
	// one of the update.
	origin identity.StateOrigin
	// blobs is the scoped blob access of the namespace of this save.
	blobs *scopedBlobs
	// current names the state that the save must replace, or is nil when the
	// save expects none.
	current *StateDigest
}

// SaveCheckpoint stores the stack's state as of now in the update. Previews
// do not save state.
//
// The content goes to the blob store first, gzipped, under
// namespaces/<namespace ID>/pulumi/<stack ID>/<update ID>/<sequence>-<attempt ID>; then the fenced SQL row names it.
// A row never names a missing blob: a crash between the blob write and the
// commit leaves only an unreferenced blob, which the sweep below collects.
// After the commit, the blob of the previous save of the same update stays in
// the store: the store marks the blob of the row that a save replaces, and the
// sweep of the marked blobs deletes a marked blob after the grace period of a
// mark. The deployment bytes travel exactly as received: the server never
// decodes and encodes them again. The save path holds one decompressed copy
// (the input) with one compressed copy (the gzip buffer).
func (s *Updates) SaveCheckpoint(
	ctx context.Context, ref Ref, id UpdateID, tok token.Token, in CheckpointInput,
) error {
	return s.saveExpected(ctx, ref, id, tok, expectedSave{in: in, current: nil})
}

// expectedSave is a checkpoint and the state that it replaces. A nil current
// means that the save expects no state.
type expectedSave struct {
	in      CheckpointInput
	current *StateDigest
}

// DeleteStackBlobs removes every checkpoint blob of the purged stack stackID
// of the namespace with the ID ns, with a retry for each blob (ADR 47).
// Journal batches of the stack are under the same stack directory, so they go
// too. The caller takes ns from the namespace row of the purge, never from a
// request field. The purge runs it after the rows are gone, so no save can
// still commit a row naming these blobs. It returns an error when a blob may
// remain, so the caller keeps the blob purge record for the sweep. No log
// line and no error names a blob key.
func (s *Updates) DeleteStackBlobs(ctx context.Context, ns namespace.ID, stackID ID) error {
	bl, err := s.blobs.scope(ns, stackID)
	if err != nil {
		return fmt.Errorf("delete checkpoint blobs of stack %s: %w", stackID, err)
	}

	failed := 0

	// The walk deletes each blob as its page arrives, so the purge never holds
	// the keys of the whole stack. A key sorts after the cursor of the walk, so
	// a delete does not move the walk.
	var guardErr error

	err = blob.Walk(ctx, bl, bl.stackPrefix(stackID), func(obj blob.Object) error {
		// The lease comes after the commit of the purge and before each
		// delete: a restore that starts during the walk keeps the blobs that
		// are left. A backup or a restore that runs, or a failed read, stops
		// the walk. The error keeps the blob purge record, and the retention
		// sweep tries again. The holder is new for each delete, so the lease
		// row names the delete that holds it.
		leaseCtx, release, holdErr := blobguard.HoldLease(ctx, s.guard, ident.NewID("dlt-"), s.now)
		if holdErr != nil {
			s.onDeleteWait.Count(holdErr)

			guardErr = holdErr

			return holdErr
		}

		blobErr := s.deleteBlobRetried(leaseCtx, bl, obj.Key)

		if releaseErr := release(ctx); releaseErr != nil {
			s.logger.WarnContext(ctx, "blob delete lease not released",
				slog.String("stack_id", stackID.String()), slog.String("error", releaseErr.Error()))
		}

		if blobErr != nil {
			failed++
		}

		return nil
	})
	if guardErr != nil {
		return fmt.Errorf("delete checkpoint blobs of stack %s: %w", stackID, guardErr)
	}

	if err != nil {
		return fmt.Errorf("list checkpoint blobs of stack %s: %w", stackID, err)
	}

	if failed > 0 {
		return fmt.Errorf("%w: %d checkpoint blobs of stack %s", ErrBlobsRemain, failed, stackID)
	}

	return nil
}

// AppendEvents stores a batch of engine events for the update.
func (s *Updates) AppendEvents(ctx context.Context, ref Ref, id UpdateID, tok token.Token, events []Event) error {
	if len(events) > maxEventsPerBatch {
		return fmt.Errorf("%w: %d events in one batch, limit %d", ErrTooLarge, len(events), maxEventsPerBatch)
	}

	for _, e := range events {
		switch {
		case e.Sequence < 0:
			return fmt.Errorf("%w: event sequence %d", ErrInvalidUpdate, e.Sequence)
		case len(e.Payload) == 0, len(e.Payload) > maxEventBytes:
			return fmt.Errorf("%w: event of %d bytes, want 1 to %d", ErrInvalidUpdate, len(e.Payload), maxEventBytes)
		}
	}

	u, fence, err := s.authorized(ctx, ref, id, tok)
	if err != nil {
		return err
	}

	item, err := s.updateItem(ctx, ref, id)
	if err != nil {
		return fmt.Errorf("append events to update %s: %w", id, err)
	}

	// The payload of an event can hold a secret value in plain text, for
	// example a diagnostic message that the program printed. So each payload
	// is sealed before the row write.
	sealed, err := sealEvents(ctx, s.sealer, item, id, events)
	if err != nil {
		return fmt.Errorf("append events to update %s: %w", id, err)
	}

	batch := EventBatch{Events: sealed, Ref: ref, Update: id, Lease: u.Lease.Digest}
	if err := s.events.AppendEvents(ctx, batch, fence); err != nil {
		return fmt.Errorf("append events to update %s: %w", id, err)
	}

	return nil
}

// ErrNotJournaled refuses a journal batch for an update that saves checkpoints
// (journal version 0). It is an ErrWrongUpdateState, so the route answers 409
// as it does for the other update states, and its message is the one the
// Pulumi CLI shows to the operator.
var ErrNotJournaled error = notJournaledError{}

type notJournaledError struct{}

// Error returns the message that the route sends to the caller.
func (notJournaledError) Error() string {
	return "This update does not use journaling. Send checkpoints."
}

// Is reports that the refusal is an update state refusal.
func (notJournaledError) Is(target error) bool {
	return target == ErrWrongUpdateState
}

// AppendJournal stores one journal batch of the update (ADR 43, decision 6).
// The lease must be held. A version 0 update refuses the batch with
// ErrNotJournaled and stores nothing. The writer checks the batch against the
// update's journal version and refuses an invalid batch with ErrJournalBatch.
// A batch over MaxJournalBatchBytes is refused with ErrTooLarge, unless it
// holds one entry and fits MaxCheckpointBytes, because the CLI cannot split
// one entry.
func (s *Updates) AppendJournal(ctx context.Context, ref Ref, id UpdateID, tok token.Token, content []byte) error {
	u, ns, err := s.authorizedIn(ctx, ref, id, tok)
	if err != nil {
		return err
	}

	if u.JournalVersion == 0 {
		return ErrNotJournaled
	}

	if !u.Mutates() {
		return fmt.Errorf("%w: a preview does not save state", ErrWrongUpdateState)
	}

	// A body over both bounds is refused before any read of the stack. The
	// journal writer refuses a body over the batch bound that does not hold
	// exactly one entry when it reads the batch.
	if len(content) > MaxJournalBatchBytes && len(content) > s.maxCheckpoints {
		return fmt.Errorf(
			"append journal to update %s: %w",
			id,
			&batchLimitError{size: len(content), limit: MaxJournalBatchBytes},
		)
	}

	if s.journal == nil {
		return fmt.Errorf("journal writer of update %s: %w", id, ErrMissingDependency)
	}

	st, err := s.stacks.GetStack(ctx, ref)
	if err != nil {
		return fmt.Errorf("append journal to update %s: %w", id, err)
	}

	batch := JournalBatch{
		Ref:       ref,
		Namespace: ns.ID,
		StackID:   st.ID,
		Update:    id,
		Lease:     u.Lease.Digest,
		Content:   content,
		Version:   int(u.JournalVersion),
		StartedAt: s.clock(),
		beforeCommit: func(ctx context.Context) error {
			return refuseJobWrite(ctx, s.jobWrites, s.stacks, ref, u.JobID)
		},
	}

	if err := s.journal.Append(ctx, batch, ns.Fence()); err != nil {
		return fmt.Errorf("append journal to update %s: %w", id, err)
	}

	return nil
}

// Import replaces the stack's state with a deployment the user supplies, as
// `pulumi stack import` does. It runs as an update of kind "import" so it
// shows in history and respects the stack lock. It records subject as the
// creator.
//
// Invalid input is rejected before any update exists. Once the import update
// starts, only this call holds its lease, so it is always ended, even when ctx
// is canceled: otherwise the stack would stay locked until `pulumi cancel`.
func (s *Updates) Import(ctx context.Context, ref Ref, subject string, in CheckpointInput) (Update, error) {
	return s.importState(ctx, ref, subject, in, nil)
}

// Restore copies the checkpoint of version into a new update of kind
// "restore" and completes it. It follows the rules of Import: the restore
// update shows in history with RestoredFrom set, respects the stack lock,
// and always ends, even when ctx is canceled. A version without a checkpoint
// fails with ErrNoState before any update exists. A restore changes no
// infrastructure; it writes old state as a new version. The deployment stays
// opaque: the service never reads secret content.
//
// The end of a restore that saved its checkpoint and the audit entry of the
// restore commit in one transaction. e is the template of that entry: an
// entry of the kind change with the outcome success in the namespace of the
// stack, which the caller fills with the facts of the request. The service
// adds the time, the stack ID, the new version, and the changes restored-from,
// state-version and update. A template that does not fit gives
// audit.ErrInvalidEntry before any update exists. A restore that ends failed
// writes no entry.
func (s *Updates) Restore(ctx context.Context, ref Ref, version int64, subject string, e audit.Entry) (Update, error) {
	return s.restoreState(ctx, ref, version, subject, restoreWrite{entry: e, source: nil, current: nil})
}

// Export returns the stack's latest checkpoint, or ErrNoState. While a
// journaled update runs, it returns the checkpoint built from its stored
// batches, without storing it.
// A sequenced save keeps the versioned bytes the CLI sent, so the export serves the
// inner deployment they wrap, while the digest still names the stored row.
// A checkpoint whose blob cannot be read fails with ErrCheckpointUnavailable
// and one whose bytes do not match its record with ErrCheckpointMismatch;
// both still return the stored row identity (Update and Digest) with no
// deployment, so the caller can name the checkpoint it could not read.
func (s *Updates) Export(ctx context.Context, ref Ref) (Checkpoint, error) {
	if built, ok, err := s.journaledState(ctx, ref); err != nil {
		return Checkpoint{}, err
	} else if ok {
		return built, nil
	}

	cp, err := s.checkpoints.LatestCheckpoint(ctx, ref)
	if err != nil {
		return Checkpoint{}, fmt.Errorf("export %s: %w", ref, err)
	}

	bl, err := s.blobs.scope(cp.NamespaceID, cp.StackID)
	if err != nil {
		return cp, fmt.Errorf("export %s: %w", ref, err)
	}

	resolved, err := s.resolveCheckpoint(ctx, bl, cp)
	if err != nil {
		return cp, fmt.Errorf("export %s: %w", ref, err)
	}

	return innerDeployment(resolved), nil
}

// LatestStateVersion returns the version of the update that saved the stack's
// latest checkpoint, or ErrNoState. It reads the checkpoint row and the update
// row and never the blob of the checkpoint, so it costs the same for a small
// and for a large deployment. A journaled update that still runs counts only
// after it saved a checkpoint: the batches of its journal are not replayed.
func (s *Updates) LatestStateVersion(ctx context.Context, ref Ref) (int64, error) {
	cp, err := s.checkpoints.LatestCheckpoint(ctx, ref)
	if err != nil {
		return 0, fmt.Errorf("latest state of %s: %w", ref, err)
	}

	u, err := s.Get(ctx, ref, cp.Update)
	if err != nil {
		return 0, err
	}

	return u.Version, nil
}

// ExportVersion returns the checkpoint of the stack's update with the given
// version, or ErrNoState when no such update exists or it has no checkpoint.
// It never falls back to an older version. While a journaled update runs, a
// read of its version returns the checkpoint built from its stored batches,
// without storing it.
// A sequenced save keeps the
// versioned bytes the CLI sent, so the export serves the inner deployment
// they wrap.
func (s *Updates) ExportVersion(ctx context.Context, ref Ref, version int64) (Checkpoint, error) {
	if built, ok, err := s.journaledVersion(ctx, ref, version); err != nil {
		return Checkpoint{}, err
	} else if ok {
		return built, nil
	}

	cp, err := s.checkpoints.CheckpointByVersion(ctx, ref, version)
	if err != nil {
		return Checkpoint{}, fmt.Errorf("export %s version %d: %w", ref, version, err)
	}

	bl, err := s.blobs.scope(cp.NamespaceID, cp.StackID)
	if err != nil {
		return Checkpoint{}, fmt.Errorf("export %s version %d: %w", ref, version, err)
	}

	resolved, err := s.resolveCheckpoint(ctx, bl, cp)
	if err != nil {
		return Checkpoint{}, fmt.Errorf("export %s version %d: %w", ref, version, err)
	}

	return innerDeployment(resolved), nil
}

// verbatimEnvelope is the versioned shape the CLI sends on verbatim saves:
// the inner deployment with its schema version. Sequenced saves keep these
// bytes exactly, because later deltas apply to that text and hash it.
type verbatimEnvelope struct {
	Deployment json.RawMessage `json:"deployment"`
}

// innerDeployment returns the checkpoint to serve for cp: the inner
// deployment of a sequenced save, or cp unchanged. A sequenced save keeps
// the versioned bytes, so reads unwrap them without decoding and encoding
// them again: the inner bytes stay exactly as the CLI sent them. Anything
// else, including a save that carries no envelope, serves as stored.
func innerDeployment(cp Checkpoint) Checkpoint {
	cp.Deployment = innerDeploymentBytes(cp.Deployment, cp.Sequence)

	return cp
}

// innerDeploymentBytes returns the inner deployment of a sequenced save:
// the deployment a versioned envelope wraps. Anything else, including a
// save that carries no envelope, serves as stored. The delete guard counts
// through this same path, so a sequenced save counts its resources, not
// the envelope, which holds no resources array.
func innerDeploymentBytes(deployment []byte, seq int64) []byte {
	if seq <= 0 || len(deployment) == 0 {
		return deployment
	}

	var env verbatimEnvelope
	if err := json.Unmarshal(deployment, &env); err != nil || len(env.Deployment) == 0 {
		return deployment
	}

	return []byte(env.Deployment)
}

// MaxCheckpointBytes returns the largest checkpoint SaveCheckpoint accepts.
func (s *Updates) MaxCheckpointBytes() int {
	return s.maxCheckpoints
}

// MaxJournalBatchBytes returns the largest journal batch AppendJournal accepts.
func (s *Updates) MaxJournalBatchBytes() int {
	return MaxJournalBatchBytes
}

// Get returns one update.
func (s *Updates) Get(ctx context.Context, ref Ref, id UpdateID) (Update, error) {
	u, err := s.updates.GetUpdate(ctx, ref, id)
	if err != nil {
		return Update{}, fmt.Errorf("get update %s of %s: %w", id, ref, err)
	}

	return u, nil
}

// CheckLease returns the subject that started the update, when tok is the lease
// token of the update. The subject is empty when the update has none. It reads
// the update with Get and matches tok against the stored digest, as the
// complete retry does. It ignores the expiry and the status: the digest stays
// after the update ends, so the check only proves that the caller holds the
// token of this update. It writes nothing. An unknown update returns the same
// error that Get returns. It does not ask whether the job of the update may still
// use the lease: each method that uses the lease asks that itself.
func (s *Updates) CheckLease(ctx context.Context, ref Ref, id UpdateID, tok token.Token) (string, error) {
	u, err := s.Get(ctx, ref, id)
	if err != nil {
		return "", err
	}

	if !u.Lease.Digest.Matches(tok) {
		return "", fmt.Errorf("update %s of %s: %w", id, ref, ErrLeaseInvalid)
	}

	return u.CreatedBy, nil
}

// Active returns the stack's running mutating update, or ErrUpdateNotFound.
func (s *Updates) Active(ctx context.Context, ref Ref) (Update, error) {
	u, err := s.updates.ActiveUpdate(ctx, ref)
	if err != nil {
		return Update{}, fmt.Errorf("active update of %s: %w", ref, err)
	}

	return u, nil
}

// ActiveInNamespace returns the running mutating updates of every stack in ns
// with one store read. Each update carries its Ref.
func (s *Updates) ActiveInNamespace(ctx context.Context, ns namespace.Name) ([]Update, error) {
	list, err := s.updates.ActiveUpdatesInNamespace(ctx, ns)
	if err != nil {
		return nil, fmt.Errorf("active updates of namespace %q: %w", ns, err)
	}

	return list, nil
}

// History returns the stack's updates, newest first. Previews are not history.
// It returns ErrNotFound when the stack does not exist.
func (s *Updates) History(ctx context.Context, ref Ref, page Page) ([]Update, error) {
	if page.Limit <= 0 {
		page.Limit = defaultPageSize
	}

	page.Limit = min(page.Limit, maxPageSize)
	page.Offset = max(page.Offset, 0)

	// The store answers an empty list for a stack that does not exist, so the
	// service reads the stack first: a caller must not read "no updates" for
	// "no such stack".
	//
	// Defense in depth: the route reads the stack before it calls History, so
	// it answers with the error of the stack route. This check stays so that a
	// new caller cannot read an empty history for a stack that is missing.
	if _, err := s.stacks.GetStack(ctx, ref); err != nil {
		return nil, fmt.Errorf("history of %s: %w", ref, err)
	}

	list, err := s.updates.ListUpdates(ctx, ref, page)
	if err != nil {
		return nil, fmt.Errorf("history of %s: %w", ref, err)
	}

	if len(list) == 0 {
		// The stack can be deleted between the two reads above. The store
		// answers an empty list for a stack that does not exist, so an empty
		// list reads the stack again.
		//
		// Defense in depth: the route reads the stack before it calls History,
		// so it answers with the error of the stack route. This check stays
		// for the same reason as the read above: a new caller cannot read an
		// empty history for a stack that is missing.
		if _, stackErr := s.stacks.GetStack(ctx, ref); stackErr != nil {
			return nil, fmt.Errorf("history of %s: %w", ref, stackErr)
		}
	}

	return list, nil
}

// Events returns up to limit events of the update after the given sequence.
func (s *Updates) Events(ctx context.Context, ref Ref, id UpdateID, after int64, limit int) ([]Event, error) {
	if limit <= 0 || limit > maxEventsPerBatch {
		limit = maxEventsPerBatch
	}

	events, err := s.events.ListEvents(ctx, ref, id, after, limit)
	if err != nil {
		return nil, fmt.Errorf("events of update %s: %w", id, err)
	}

	if len(events) == 0 {
		return events, nil
	}

	item, err := s.updateItem(ctx, ref, id)
	if err != nil {
		return nil, fmt.Errorf("events of update %s: %w", id, err)
	}

	if err := openEvents(ctx, s.sealer, item, id, events); err != nil {
		return nil, fmt.Errorf("events of update %s: %w", id, err)
	}

	return events, nil
}

// saveExpected is SaveCheckpoint, for the current state that save expects.
func (s *Updates) saveExpected(
	ctx context.Context, ref Ref, id UpdateID, tok token.Token, save expectedSave,
) error {
	in, err := s.validate(save.in)
	if err != nil {
		return err
	}

	u, ns, err := s.authorizedIn(ctx, ref, id, tok)
	if err != nil {
		return err
	}

	if !u.Mutates() {
		return fmt.Errorf("%w: a preview does not save state", ErrWrongUpdateState)
	}

	st, err := s.stacks.GetStack(ctx, ref)
	if err != nil {
		return fmt.Errorf("save checkpoint of update %s: %w", id, err)
	}

	bl, err := s.blobs.scope(ns.ID, st.ID)
	if err != nil {
		return fmt.Errorf("save checkpoint of update %s: %w", id, err)
	}

	digest := sha256.Sum256(in.Deployment)

	prev, err := s.previousCheckpoint(ctx, ref, id)
	if err != nil {
		return fmt.Errorf("save checkpoint of update %s: %w", id, err)
	}

	known, err := checkpointKnown(prev, in.Sequence, digest)
	if err != nil {
		return err
	}

	if known {
		// A retried save of the same content: nothing to write. The sweep
		// still runs, so a retry also collects orphans of the update.
		s.sweepUpdateBlobs(ctx, bl, ref, st.ID, id)

		return nil
	}

	key, err := checkpointBlobKey(bl, st.ID, id, in.Sequence)
	if err != nil {
		return fmt.Errorf("save checkpoint of update %s: %w", id, err)
	}

	return s.storeNewCheckpoint(ctx, checkpointSave{
		ref: ref, id: id, stackID: st.ID, fence: ns.Fence(), lease: u.Lease.Digest,
		in: in, digest: digest, key: key, origin: u.Origin(), blobs: bl, current: save.current,
	})
}

// importState is Import. A current that is not nil names the state that must
// still be current when the import saves its state.
func (s *Updates) importState(
	ctx context.Context, ref Ref, subject string, in CheckpointInput, current *StateDigest,
) (Update, error) {
	in, err := s.validate(in)
	if err != nil {
		return Update{}, err
	}

	u, err := s.Create(
		ctx,
		ref,
		Plan{
			Kind:                 KindImport,
			DryRun:               false,
			CreatedBy:            subject,
			RestoredFrom:         0,
			GitHead:              "",
			GateBasis:            "",
			createdByPrincipalID: "",
		},
	)
	if err != nil {
		return Update{}, err
	}

	closing, cancel := context.WithTimeout(context.WithoutCancel(ctx), closeTimeout)
	defer cancel()

	started, err := s.Start(ctx, ref, u.ID)
	if err != nil {
		// Do not leave a not-started update behind for every conflicting attempt.
		_, cancelErr := s.Cancel(closing, ref, u.ID)

		return Update{}, errors.Join(err, cancelErr)
	}

	err = s.saveExpected(ctx, ref, u.ID, started.Token, expectedSave{in: in, current: current})
	if err == nil {
		var done Update

		done, err = s.Complete(closing, ref, u.ID, started.Token, StatusSucceeded)
		if !errors.Is(err, ErrJobWrite) && !errors.Is(err, ErrJobClaimEnded) {
			return done, err
		}
	}

	// The job can also end after the save. Keep that checkpoint, but
	// release the stack and return the original refusal to the caller.
	done, endErr := s.failImport(closing, ref, u.ID, started.Token)

	return done, errors.Join(err, endErr)
}

// restoreState is Restore, for the states that want expects.
func (s *Updates) restoreState(
	ctx context.Context, ref Ref, version int64, subject string, want restoreWrite,
) (Update, error) {
	// Defense in depth: the adapter refuses a job too. This check stays so that a
	// new caller cannot let a job make an older state current.
	if JobFrom(ctx) != "" {
		return Update{}, fmt.Errorf("restore %s: %w", ref, ErrJobNotOwn)
	}

	in, stackID, err := s.restoreInput(ctx, ref, version, want.source)
	if err != nil {
		return Update{}, err
	}

	if entryErr := checkRestoreTemplate(want.entry, ref.Namespace, stackID, s.clock()); entryErr != nil {
		return Update{}, fmt.Errorf("restore %s: %w", ref, entryErr)
	}

	u, err := s.Create(
		ctx,
		ref,
		Plan{
			Kind:                 KindRestore,
			DryRun:               false,
			CreatedBy:            subject,
			RestoredFrom:         version,
			GitHead:              "",
			GateBasis:            "",
			createdByPrincipalID: "",
		},
	)
	if err != nil {
		return Update{}, err
	}

	closing, cancel := context.WithTimeout(context.WithoutCancel(ctx), closeTimeout)
	defer cancel()

	started, err := s.Start(ctx, ref, u.ID)
	if err != nil {
		// Do not leave a not-started update behind for every conflicting attempt.
		_, cancelErr := s.Cancel(closing, ref, u.ID)

		return Update{}, errors.Join(err, cancelErr)
	}

	saveErr := s.saveExpected(ctx, ref, u.ID, started.Token, expectedSave{in: in, current: want.current})
	if saveErr != nil {
		done, err := s.Complete(closing, ref, u.ID, started.Token, StatusFailed)

		return done, errors.Join(saveErr, err)
	}

	return s.completeAudited(closing, ref, u.ID, started.Token, func(done Update) audit.Entry {
		return restoreEntry(want.entry, stackID, done)
	})
}

// updateItem returns the reference of the item key of the update id of the
// stack ref.
func (s *Updates) updateItem(ctx context.Context, ref Ref, id UpdateID) (secret.ItemRef, error) {
	st, err := s.stacks.GetStack(ctx, ref)
	if err != nil {
		return secret.ItemRef{}, err
	}

	return UpdateItem(ref.Namespace, st.ID, id)
}

// leaseGet reads one update for a lease request. A token-started update must
// still pass the access token check, and the job that started an update must
// still have the claim that it had at the start. The lease token tok is checked against
// the digest of the update first: the access token check can revoke a service
// token and writes an audit entry, so only a caller that holds the lease may
// start it, and a caller with a wrong lease learns nothing of the maker or of
// the job.
//
// Defense in depth: the callers check tok again, with the expiry and the
// status, after this read. Those checks stay so that a new caller of
// leaseGet never skips the lease check, and this check does not rely on them.
// The check uses the token ID of this read, so a lease request costs one read
// of the update.
func (s *Updates) leaseGet(ctx context.Context, ref Ref, id UpdateID, tok token.Token) (Update, error) {
	u, err := s.Get(ctx, ref, id)
	if err != nil {
		return Update{}, err
	}

	if u.TokenID == "" && u.JobID == "" {
		return u, nil
	}

	if !u.Lease.Digest.Matches(tok) {
		return Update{}, fmt.Errorf("update %s of %s: %w", id, ref, ErrLeaseInvalid)
	}

	if err := s.checkStartToken(ctx, u); err != nil {
		return Update{}, err
	}

	// Defense in depth: the store checks the claim again in the transaction of
	// each write that a lease holder makes. This check stays so that a request
	// of a job that ended writes no blob, and it does not rely on the store
	// transaction.
	if err := s.updates.CheckJobClaim(ctx, u); err != nil {
		return Update{}, fmt.Errorf("job of update %s of %s: %w", id, ref, err)
	}

	// Only a holder of the original phase claim can reach the job policy check.
	if err := refuseJobLease(ctx, s.jobWrites, s.stacks, u); err != nil {
		return Update{}, fmt.Errorf("update %s of %s: %w", id, ref, err)
	}

	return u, nil
}

// checkStartToken checks the access token that started u. An update that no
// access token started passes.
func (s *Updates) checkStartToken(ctx context.Context, u Update) error {
	if u.TokenID == "" {
		return nil
	}

	if s.tokens == nil {
		return fmt.Errorf("%w: update %s", ErrAccessTokenUnchecked, u.ID)
	}

	if err := s.tokens.CheckActive(ctx, u.TokenID); err != nil {
		return fmt.Errorf("access token of update %s: %w", u.ID, err)
	}

	return nil
}

// storeNewCheckpoint writes the blob of save under the key of its attempt,
// then its row. The row decides: a save that repeats the sequence and digest
// of the row, or that conflicts with it, deletes its own blob.
func (s *Updates) storeNewCheckpoint(ctx context.Context, save checkpointSave) error {
	return s.writeCheckpoint(ctx, checkpointWrite{
		op: "save checkpoint", ref: save.ref, id: save.id, blobs: save.blobs, stackID: save.stackID,
		key: save.key, deployment: save.in.Deployment,
		commit: func(ctx context.Context, size int64, sum [md5.Size]byte, started time.Time) (bool, error) {
			// The write of the blob can take long, and the job can end in this time. So
			// the commit asks about the job again. The update of an import and of a
			// restore names no job, so the context names it.
			err := refuseJobWrite(ctx, s.jobWrites, s.stacks, save.ref, cmp.Or(save.origin.Job, JobFrom(ctx)))
			if err != nil {
				return false, fmt.Errorf("save checkpoint of update %s: %w", save.id, err)
			}

			return s.commitCheckpoint(ctx, save, size, sum, started)
		},
	})
}

// commitCheckpoint commits the row of save, then cleans up after the save.
// known is true when the row already holds the sequence and digest of save:
// the first write keeps its blob, nothing else changes and no cleanup runs. A
// failed commit leaves the blob without a row that names it; the sweep
// collects it once it is older than the grace period.
func (s *Updates) commitCheckpoint(
	ctx context.Context, save checkpointSave, size int64, sum [md5.Size]byte, started time.Time,
) (bool, error) {
	known, err := s.commitCheckpointRow(ctx, save, size, sum, started)
	if err != nil {
		return false, fmt.Errorf("save checkpoint of update %s: %w", save.id, err)
	}

	if known {
		return true, nil
	}

	s.afterCheckpointSave(ctx, save)

	return false, nil
}

// commitCheckpointRow writes the fenced SQL row of save naming its blob, with
// the start of the attempt that wrote the blob.
func (s *Updates) commitCheckpointRow(
	ctx context.Context, save checkpointSave, size int64, sum [md5.Size]byte, started time.Time,
) (bool, error) {
	cp := Checkpoint{
		NamespaceID: "", StackID: "",
		SavedAt:       s.clock(),
		Features:      slices.Clone(save.in.Features),
		Deployment:    save.in.Deployment,
		Update:        save.id,
		Ref:           save.ref,
		Lease:         save.lease,
		SchemaVersion: save.in.SchemaVersion,
		Sequence:      save.in.Sequence,
		Digest:        save.digest,
		Invalid:       save.in.Invalid,
		BlobKey:       save.key,
		BlobSize:      size, Size: 0,
		BlobMD5: sum,
		Origin:  save.origin,
		Expect:  save.current,

		AttemptStartedAt: started,
	}

	return s.checkpoints.PutCheckpoint(ctx, cp, save.fence)
}

// afterCheckpointSave sweeps the orphan blobs of the update. The sweep is
// best effort: a failure never fails the save, and the rows stay for the next
// sweep. No log line names a blob key. The blob of the previous save of the
// same update is not deleted here: the store marks the blob of the row that a
// save replaces, and the sweep of the marked blobs deletes a marked blob after
// the grace period of a mark.
func (s *Updates) afterCheckpointSave(ctx context.Context, save checkpointSave) {
	s.sweepUpdateBlobs(ctx, save.blobs, save.ref, save.stackID, save.id)
}

// previousCheckpoint returns the checkpoint the update saved before, or nil
// when it saved none.
func (s *Updates) previousCheckpoint(ctx context.Context, ref Ref, id UpdateID) (*Checkpoint, error) {
	prev, err := s.checkpoints.CheckpointByUpdate(ctx, ref, id)
	if errors.Is(err, ErrNoState) {
		return nil, nil //nolint:nilnil // Nil without an error means the update saved no checkpoint yet.
	}

	if err != nil {
		return nil, err
	}

	return &prev, nil
}

// putCheckpointBlob gzips deployment and stores it under key, returning the
// size and MD5 of the stored bytes for backups. It compresses at the fastest
// level: a checkpoint save is latency sensitive, and the default level costs
// about one second for a 24 MiB deployment, over 15 seconds under the race
// detector, while the fastest level costs under one second in both. Stored
// bytes stay larger, but readers decompress any level, so the change needs
// no migration. It holds one decompressed copy (deployment) with one
// compressed copy (the gzip buffer). No error text names the key: callers
// match ErrExists and redact the rest.
func (s *Updates) putCheckpointBlob(
	ctx context.Context, bl *scopedBlobs, key blob.Key, deployment []byte,
) (int64, [md5.Size]byte, error) {
	var zipped bytes.Buffer

	w, err := gzip.NewWriterLevel(&zipped, gzip.BestSpeed)
	if err != nil {
		return 0, [md5.Size]byte{}, fmt.Errorf("compress checkpoint: %w", err)
	}

	if _, err := w.Write(deployment); err != nil {
		return 0, [md5.Size]byte{}, fmt.Errorf("compress checkpoint: %w", err)
	}

	if err := w.Close(); err != nil {
		return 0, [md5.Size]byte{}, fmt.Errorf("compress checkpoint: %w", err)
	}

	gave := zipped.Bytes()

	size, sum := storedAttrs(gave)

	if err := bl.Put(ctx, key, bytes.NewReader(gave)); err != nil {
		if errors.Is(err, blob.ErrExists) {
			// The retry compares these against the stored bytes without
			// decompressing anything; other errors carry no attributes.
			return size, sum, fmt.Errorf("store checkpoint: %w", err)
		}

		return 0, [md5.Size]byte{}, fmt.Errorf("store checkpoint: %w", err)
	}

	return size, sum, nil
}

// storedLimit bounds one stored checkpoint blob: the uncompressed limit with
// slack for gzip overhead.
func (s *Updates) storedLimit() int64 {
	return int64(s.maxCheckpoints) + storedBlobSlack
}

// deleteBlobRetried removes the object under key, retrying a transient
// failure after a short backoff (blob.DeleteRetried). Deleting a missing key
// is not an error. A context that ended deletes nothing: the check comes
// before the first attempt, and blob.DeleteRetried watches the context before
// each retry.
func (s *Updates) deleteBlobRetried(ctx context.Context, bl *scopedBlobs, key blob.Key) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("delete blob: %w", err)
	}

	if err := blob.DeleteRetried(ctx, bl, key); err != nil {
		return fmt.Errorf("delete blob: %w", err)
	}

	return nil
}

// sweepDeleter names the sweep for a log line: the update sweep when id names
// an update, else the stack sweep.
func sweepDeleter(id UpdateID) string {
	if id != "" {
		return "update sweep"
	}

	return "stack sweep"
}

// takeDeleteLease takes the lease of one blob delete of deleter and returns
// the context of the delete and the function that releases it, or nil
// contexts and false when the delete must not run now. The delete runs only
// under the returned context, and it deletes nothing more once that context
// ends. It fails closed: a backup or a restore that runs, a guard that
// fails and a guard that is not set all keep the blob. The blobs stay, and a
// later sweep deletes them. The holder is new for each delete, so the lease
// row names the delete that holds it. The first skip for each running backup
// or restore logs at INFO and the next ones at DEBUG, because a checkpoint
// save asks on each save. No log line names a blob key.
func (s *Updates) takeDeleteLease(
	ctx context.Context, deleter string, ref Ref,
) (context.Context, func(context.Context) error, bool) {
	leaseCtx, release, err := blobguard.HoldLease(ctx, s.guard, ident.NewID("dlt-"), s.now)
	if err == nil {
		return leaseCtx, release, true
	}

	s.onDeleteWait.Count(err)

	wait, isWait := errors.AsType[*blobguard.WaitError](err)
	if !isWait {
		s.logger.WarnContext(ctx, "blob delete skipped: the guard failed",
			slog.String("deleter", deleter), slog.String("stack", ref.String()),
			slog.String("error_kind", inventory.ErrorKind(err)))

		return nil, nil, false
	}

	level := slog.LevelDebug

	s.skipMu.Lock()

	if s.skipLogged != wait.Work.String() {
		s.skipLogged = wait.Work.String()
		level = slog.LevelInfo
	}

	s.skipMu.Unlock()

	s.logger.Log(ctx, level, "blob delete skipped: a backup or restore runs",
		slog.String("deleter", deleter), slog.String("stack", ref.String()),
		slog.String("running", wait.Work.String()))

	return nil, nil, false
}

// sweepUpdateBlobs deletes the blobs of one update that no row names and that
// are older than the grace period: saves whose SQL commit never landed,
// previous saves whose delete never ran, and journal batches of a closed
// journal. The listing covers one update prefix, so it stays small no matter
// how many updates the stack holds. It is best effort: a cleanup failure
// never fails the save, and the rows stay for the next sweep. No log line
// names a blob key.
func (s *Updates) sweepUpdateBlobs(ctx context.Context, bl *scopedBlobs, ref Ref, stackID ID, id UpdateID) {
	listed, err := bl.listAll(ctx, bl.updatePrefix(stackID, id))
	if err != nil {
		s.logger.WarnContext(ctx, "sweep checkpoint blobs", slog.String("stack", ref.String()))

		return
	}

	s.sweepOrphans(ctx, bl, sweepTarget{ref: ref, stackID: stackID, update: id}, listed)
}

// sweepTarget names what a sweep covers: the stack by its reference (for log
// lines) and by its ID (for the keep set), and one update, or none for the
// whole stack.
type sweepTarget struct {
	ref     Ref
	stackID ID
	update  UpdateID
}

// sweepNow returns the time that a sweep takes as now: the clock of the
// database, which the checkpoint store reads. It returns blob.ErrClockSkew
// when the store cannot read it, or when the clock of the instance differs
// from it by more than blob.AttemptSkew.
func (s *Updates) sweepNow(ctx context.Context) (time.Time, error) {
	// A store with no clock leaves clock nil, and SweepNow refuses nil.
	var clock blob.DatabaseClock
	if c, ok := s.checkpoints.(blob.DatabaseClock); ok {
		clock = c
	}

	now, err := blob.SweepNow(ctx, clock, s.clock())
	if err != nil {
		return time.Time{}, fmt.Errorf("sweep clock: %w", err)
	}

	return now, nil
}

// graceCandidates returns the objects of listed that are older than the grace
// period at now. An object with no modification time is never a candidate.
func graceCandidates(listed []blob.Object, now time.Time) []blob.Object {
	candidates := make([]blob.Object, 0, len(listed))

	for _, obj := range listed {
		if blob.OldEnough(obj.ModifiedAt, now) {
			candidates = append(candidates, obj)
		}
	}

	return candidates
}

// unnamed returns the objects of candidates that no row names, read by the
// stack ID of the target. It returns false, and logs, when the read fails.
func (s *Updates) unnamed(ctx context.Context, target sweepTarget, candidates []blob.Object) ([]blob.Object, bool) {
	refs, err := s.checkpoints.ReferencedBlobKeys(ctx, target.stackID)
	if err != nil {
		s.logger.WarnContext(ctx, "sweep checkpoint blobs", slog.String("stack", target.ref.String()))

		return nil, false
	}

	named := make(map[blob.Key]struct{}, len(refs))

	for _, key := range refs {
		named[key] = struct{}{}
	}

	doomed := make([]blob.Object, 0, len(candidates))

	for _, obj := range candidates {
		if _, ok := named[obj.Key]; !ok {
			doomed = append(doomed, obj)
		}
	}

	return doomed, true
}

// sweepOrphans deletes the objects of listed that are older than the grace
// period and that no row names. The keep set is ReferencedBlobKeys: a
// checkpoint blob and a journal batch blob of a running journaled update both
// stay, whatever prefix holds them. The sweep reads the keys only when old
// candidates remain, so a start with only fresh blobs pays for one listing
// and no row read. A read failure deletes nothing, also when the stack row is
// gone. The keep set is read by the stack ID that the listing used, so a
// rename between the two reads cannot empty it. A running backup or restore
// keeps every blob: the guard is read after the listing and after the keys,
// and before each delete. The update ID is empty for a sweep over the
// whole stack.
func (s *Updates) sweepOrphans(
	ctx context.Context, bl *scopedBlobs, target sweepTarget, listed []blob.Object,
) {
	ref, id := target.ref, target.update

	// The clock of the database costs a round trip, so the sweep reads it only
	// when a blob could be old. When the clocks agree to AttemptSkew, the
	// database is at most AttemptSkew ahead of this instance, so a blob that is
	// not old by the instance clock plus AttemptSkew is not old by the clock of
	// the database. When the clocks do not agree, sweepNow refuses the run and
	// nothing is deleted, so skipping it changes only the log line.
	if len(graceCandidates(listed, s.clock().Add(blob.AttemptSkew))) == 0 {
		return
	}

	now, err := s.sweepNow(ctx)
	if err != nil {
		// The grace period holds only when the clocks agree, so a run with a
		// clock that it cannot trust deletes nothing.
		s.logger.WarnContext(ctx, "blob delete skipped: the clocks of the instance and the database do not agree",
			slog.String("deleter", sweepDeleter(id)), slog.String("stack", ref.String()),
			slog.String("error", err.Error()))

		return
	}

	candidates := graceCandidates(listed, now)
	if len(candidates) == 0 {
		return
	}

	doomed, ok := s.unnamed(ctx, target, candidates)
	if !ok || len(doomed) == 0 {
		return
	}

	failed := 0

	for _, obj := range doomed {
		// The lease comes after the listing and after the read of the named
		// keys. A blob that is unnamed here lost its last name in a commit
		// before that read, so a backup that the guard does not see cannot name
		// it. A lease is taken again before each delete, so a restore that
		// starts during the loop keeps the blobs that are left. A running
		// backup or restore keeps them for the next sweep.
		leaseCtx, release, ok := s.takeDeleteLease(ctx, sweepDeleter(id), ref)
		if !ok {
			return
		}

		blobErr := s.deleteBlobRetried(leaseCtx, bl, obj.Key)

		if releaseErr := release(ctx); releaseErr != nil {
			s.logger.WarnContext(ctx, "blob delete lease not released",
				slog.String("deleter", sweepDeleter(id)), slog.String("stack", ref.String()),
				slog.String("error", releaseErr.Error()))
		}

		if blobErr != nil {
			failed++
		}
	}

	if failed > 0 {
		attrs := []any{slog.String("stack", ref.String()), slog.Int("failed", failed)}
		if id != "" {
			attrs = append(attrs, slog.String("update", id.String()))
		}

		s.logger.WarnContext(ctx, "sweep checkpoint blobs", attrs...)
	}
}

// sweepStackOnStart resolves the stack ID and sweeps its orphan blobs. It is
// best effort: a cleanup failure never fails the start, and the blobs stay
// for the next sweep. No log line names a blob key.
func (s *Updates) sweepStackOnStart(ctx context.Context, ns namespace.ID, ref Ref) {
	st, err := s.stacks.GetStack(ctx, ref)
	if err != nil {
		s.logger.WarnContext(ctx, "sweep checkpoint blobs", slog.String("stack", ref.String()))

		return
	}

	bl, err := s.blobs.scope(ns, st.ID)
	if err != nil {
		s.logger.WarnContext(ctx, "sweep checkpoint blobs", slog.String("stack", ref.String()))

		return
	}

	s.sweepStackBlobs(ctx, bl, ref, st.ID)
}

// sweepStackBlobs deletes the blobs of one stack that no row names and that
// are older than the grace period: orphans of an update that never saves
// again, such as a crash between the blob write and the SQL commit, the blob
// of a save that the row refused, or a delete race loser. The next update that starts on the
// stack collects them. Blobs younger than the grace period stay, so a save
// that still commits is never collected: every new blob is fresh, and the row
// names it only after the bytes land. A blob that a row names stays at any
// age, also a journal batch of a journaled update that runs for more than the
// grace period while a preview starts on the stack. It is best effort: a
// cleanup failure never fails the start, and the blobs stay for the next
// sweep. No log line names a blob key.
func (s *Updates) sweepStackBlobs(ctx context.Context, bl *scopedBlobs, ref Ref, stackID ID) {
	// The sweep goes page by page: each page is listed, then the keep set is
	// read for the page, then the orphans of the page go. So the sweep never
	// holds the blobs of the whole stack.
	target := sweepTarget{ref: ref, stackID: stackID, update: ""}

	err := blob.WalkPages(ctx, bl, bl.stackPrefix(stackID), func(page []blob.Object) error {
		s.sweepOrphans(ctx, bl, target, page)

		return nil
	})
	if err != nil {
		s.logger.WarnContext(ctx, "sweep checkpoint blobs", slog.String("stack", ref.String()))
	}
}

// resolveCheckpoint fills the deployment of a checkpoint row: it reads and
// decompresses the blob of the row. The bytes match the stored digest, so a
// blob with other content fails instead of serving foreign state. The read
// holds one decompressed copy.
func (s *Updates) resolveCheckpoint(ctx context.Context, bl *scopedBlobs, cp Checkpoint) (Checkpoint, error) {
	return s.resolveBy(ctx, bl, cp, s.gunzipCheckpoint)
}

// resolveBy is resolveCheckpoint with the function that decompresses the blob.
func (s *Updates) resolveBy(
	ctx context.Context, bl *scopedBlobs, cp Checkpoint, gunzip func(io.ReadCloser) ([]byte, error),
) (Checkpoint, error) {
	// The key comes from a row. It must name a save of the update of the row
	// in the stack of bl, so the read is narrowed to that directory.
	prefix := bl.updatePrefix(bl.stack, cp.Update)

	raw, err := bl.narrow(prefix).Get(ctx, cp.BlobKey)
	if err != nil {
		if cerr := ctx.Err(); cerr != nil {
			return Checkpoint{}, fmt.Errorf("resolve checkpoint: %w", cerr)
		}

		// A row that names a blob outside the scope of its namespace shows a
		// fault or an attack. The caller sees the refusal itself, and the
		// view wrote the security entry.
		if errors.Is(err, blob.ErrOutOfScope) {
			return Checkpoint{}, blob.ErrOutOfScope
		}

		return Checkpoint{}, ErrCheckpointUnavailable
	}

	deployment, err := gunzip(raw)
	if err != nil {
		return Checkpoint{}, ErrCheckpointMismatch
	}

	if sha256.Sum256(deployment) != cp.Digest {
		return Checkpoint{}, ErrCheckpointMismatch
	}

	// The number in the key is the sequence of the row. A row whose key names
	// another save is a corrupt record, and its blob is not served. The scoped
	// read comes first, so a key outside the scope gets its own refusal.
	//
	// Defense in depth: the row store checks the key of a write, and the write
	// path builds it from the sequence. This check stays so that a row that
	// reached the store by other means cannot serve the blob of another save.
	name, named := parseCheckpointName(strings.TrimPrefix(cp.BlobKey.String(), prefix))
	if !named || strconv.FormatUint(name.number, 10) != strconv.FormatInt(cp.Sequence, 10) {
		return Checkpoint{}, ErrCheckpointMismatch
	}

	cp.Deployment = deployment

	return cp, nil
}

// gunzipCheckpoint decompresses one checkpoint blob, bounded by the
// checkpoint size limit, so a corrupt blob cannot exhaust memory.
func (s *Updates) gunzipCheckpoint(raw io.ReadCloser) ([]byte, error) {
	gave, err := readStoredBlob(raw, s.storedLimit())
	if err != nil {
		return nil, err
	}

	return gunzipBytes(gave, s.maxCheckpoints)
}

// validate checks a checkpoint's input without touching any store, and returns
// it with its features. A sequenced save names them in its envelope, so the row
// of each save holds them in the same place.
func (s *Updates) validate(in CheckpointInput) (CheckpointInput, error) {
	switch {
	case in.SchemaVersion < 1:
		return in, fmt.Errorf("%w: deployment schema version %d", ErrInvalidUpdate, in.SchemaVersion)
	case in.Sequence < 0:
		return in, fmt.Errorf("%w: checkpoint sequence %d", ErrInvalidUpdate, in.Sequence)
	case len(in.Deployment) > s.maxCheckpoints:
		return in, fmt.Errorf("%w: checkpoint of %d bytes, limit %d", ErrTooLarge, len(in.Deployment), s.maxCheckpoints)
	default:
	}

	if err := checkFeatures(in.Features); err != nil {
		return in, err
	}

	// The size is within the limit, so the scan of the shape is bounded.
	features, err := checkDeploymentShape(in.Deployment, in.Sequence)
	if err != nil {
		return in, err
	}

	if in.Sequence > 0 {
		in.Features = features
	}

	return in, nil
}

// restoreInput returns the checkpoint input that restores version of ref: a
// copy of that version's checkpoint. It returns ErrNoState when the version
// has no checkpoint, before any update exists. A sequenced save keeps the
// versioned bytes the CLI sent, so the copy holds the inner deployment they
// wrap, as a new unsequenced save.
//
// A source that is not nil names the checkpoint that the version must hold. A
// version with another one fails with ErrStateChanged.
func (s *Updates) restoreInput(
	ctx context.Context, ref Ref, version int64, source *StateDigest,
) (CheckpointInput, ID, error) {
	src, err := s.checkpoints.CheckpointByVersion(ctx, ref, version)
	if err != nil {
		return CheckpointInput{}, "", fmt.Errorf("restore %s version %d: %w", ref, version, err)
	}

	if source != nil && StateDigestOf(src.Digest) != *source {
		return CheckpointInput{}, "", fmt.Errorf("restore %s version %d: %w", ref, version, ErrStateChanged)
	}

	bl, err := s.blobs.scope(src.NamespaceID, src.StackID)
	if err != nil {
		return CheckpointInput{}, "", fmt.Errorf("restore %s version %d: %w", ref, version, err)
	}

	resolved, err := s.resolveSource(ctx, bl, src, source)
	if err != nil {
		return CheckpointInput{}, "", fmt.Errorf("restore %s version %d: %w", ref, version, err)
	}

	inner := innerDeployment(resolved)

	in := CheckpointInput{
		Features:      inner.Features,
		Deployment:    inner.Deployment,
		SchemaVersion: inner.SchemaVersion,
		Sequence:      0,
		Invalid:       inner.Invalid,
	}

	in, err = s.validate(in)

	return in, src.StackID, err
}

// transition applies change to the stored update and saves the result. The
// CLI renews its lease from a background loop, so a renewal can win the
// compare-and-swap while a completion is in flight. change is a pure function
// of the stored update, so it is re-applied to a fresh read: a completion that
// raced a cancel then fails for the right reason.
// transitionOp is one change of an update: the read that loads it, and the
// change that moves it on.
type transitionOp struct {
	read   func(context.Context, Ref, UpdateID) (Update, error)
	change func(Update) (Update, error)
	// save writes the changed update. A lease request saves with
	// SaveLeasedUpdate, and a cancel, which needs no lease, with SaveUpdate.
	save func(context.Context, Update, namespace.Fence) error
}

func (s *Updates) transition(
	ctx context.Context, ref Ref, id UpdateID, change func(Update) (Update, error),
) (Update, error) {
	return s.transitionFrom(ctx, ref, id, transitionOp{read: s.Get, change: change, save: s.updates.SaveUpdate})
}

// leaseTransition is transition for a lease request: the update it changes
// must still pass the access token check and the job check of leaseGet.
func (s *Updates) leaseTransition(
	ctx context.Context, ref Ref, id UpdateID, tok token.Token, change func(Update) (Update, error),
) (Update, error) {
	read := func(ctx context.Context, ref Ref, id UpdateID) (Update, error) {
		return s.leaseGet(ctx, ref, id, tok)
	}

	return s.transitionFrom(ctx, ref, id, transitionOp{
		read: read, change: change, save: s.updates.SaveLeasedUpdate,
	})
}

func (s *Updates) transitionFrom(ctx context.Context, ref Ref, id UpdateID, op transitionOp) (Update, error) {
	fence, err := s.fence(ctx, ref)
	if err != nil {
		return Update{}, err
	}

	for attempt := 1; ; attempt++ {
		u, err := s.applyOnce(ctx, ref, id, op, fence)
		if !errors.Is(err, ErrConcurrentModification) || attempt == transitionAttempts {
			return u, err
		}
	}
}

func (s *Updates) applyOnce(
	ctx context.Context, ref Ref, id UpdateID, op transitionOp, fence namespace.Fence,
) (Update, error) {
	u, err := op.read(ctx, ref, id)
	if err != nil {
		return Update{}, err
	}

	before := u.Revision

	u, err = op.change(u)
	if err != nil {
		return Update{}, fmt.Errorf("update %s of %s: %w", id, ref, err)
	}

	if u.Revision == before {
		// A retried complete or cancel: nothing changed, nothing to write.
		return u, nil
	}

	if err := op.save(ctx, u, fence); err != nil {
		return Update{}, fmt.Errorf("save update %s of %s: %w", id, ref, err)
	}

	return u, nil
}

// authorized loads a running update and checks tok against its lease.
func (s *Updates) authorized(
	ctx context.Context, ref Ref, id UpdateID, tok token.Token,
) (Update, namespace.Fence, error) {
	u, ns, err := s.authorizedIn(ctx, ref, id, tok)
	if err != nil {
		return Update{}, namespace.Fence{}, err
	}

	return u, ns.Fence(), nil
}

// authorizedIn is authorized, and it also returns the namespace row that it
// resolved. A call that touches blobs takes the namespace ID from that row for
// the scoped blob view.
func (s *Updates) authorizedIn(
	ctx context.Context, ref Ref, id UpdateID, tok token.Token,
) (Update, namespace.Namespace, error) {
	ns, err := s.writable(ctx, ref)
	if err != nil {
		return Update{}, namespace.Namespace{}, err
	}

	u, err := s.leaseGet(ctx, ref, id, tok)
	if err != nil {
		return Update{}, namespace.Namespace{}, err
	}

	if err := u.authorize(tok); err != nil {
		return Update{}, namespace.Namespace{}, fmt.Errorf("update %s of %s: %w", id, ref, err)
	}

	return u, ns, nil
}

// writable returns the namespace row of ref, which must be homed here.
func (s *Updates) writable(ctx context.Context, ref Ref) (namespace.Namespace, error) {
	ns, err := s.namespaces.WritableHere(ctx, ref.Namespace)
	if err != nil {
		return namespace.Namespace{}, fmt.Errorf("write to %s: %w", ref, err)
	}

	return ns, nil
}

// fence returns the fence for writes to ref's namespace, which must be homed here.
func (s *Updates) fence(ctx context.Context, ref Ref) (namespace.Fence, error) {
	ns, err := s.writable(ctx, ref)
	if err != nil {
		return namespace.Fence{}, err
	}

	return ns.Fence(), nil
}

func (s *Updates) clock() time.Time {
	return s.now().UTC()
}

// checkpointKnown reports whether a save with sequence and digest repeats the
// previous checkpoint or conflicts with it. It returns true for a retried
// save of the same content, which writes nothing. The store rechecks in its
// own transaction; this only avoids a wasted blob write.
func checkpointKnown(prev *Checkpoint, seq int64, digest [sha256.Size]byte) (bool, error) {
	if prev == nil {
		return false, nil
	}

	if seq > 0 {
		switch {
		case seq < prev.Sequence:
			return false, ErrStaleCheckpoint
		case seq == prev.Sequence && digest != prev.Digest:
			return false, ErrCheckpointConflict
		case seq == prev.Sequence:
			return true, nil
		default:
			return false, nil
		}
	}

	return digest == prev.Digest, nil
}

// checkpointBlobKey returns the blob key of one save in the scope of bl:
// namespaces/<namespace ID>/pulumi/<stack ID>/<update ID>/<sequence>-<attempt ID>.
// The attempt ID is new for each write attempt, so no two writes of the
// same update share a key, also not two saves without a sequence number. No
// error text names a key.
func checkpointBlobKey(bl *scopedBlobs, stackID ID, id UpdateID, seq int64) (blob.Key, error) {
	key, err := blob.ParseKey(bl.updatePrefix(stackID, id) + strconv.FormatInt(seq, 10) + "-" + newAttemptID())
	if err != nil {
		return "", ErrCheckpointMismatch
	}

	return key, nil
}

// newAttemptID returns the attempt ID of one blob write: 20 random lowercase
// letters and digits that the writer makes before the write.
func newAttemptID() string {
	return ident.NewID("")
}

// storedAttrs returns the size and MD5 of stored gzip bytes, for backups.
func storedAttrs(gave []byte) (int64, [md5.Size]byte) {
	digest := blob.DigestBytes(gave)

	return digest.Size, digest.MD5
}

// storedBlobSlack bounds how much larger the stored gzip bytes may be than
// the uncompressed size limit: the server writes compressed bytes, so they
// stay near the deployment size.
const storedBlobSlack = 1 << 20

// readStoredBlob reads the stored gzip bytes of raw, bounded so a foreign
// object under the key cannot exhaust memory. It closes raw. A body over the
// limit is a corrupt record, which fails with ErrCheckpointMismatch.
func readStoredBlob(raw io.ReadCloser, limit int64) ([]byte, error) {
	gave, readErr := io.ReadAll(io.LimitReader(raw, limit+1))
	closeErr := raw.Close()

	if readErr != nil {
		return nil, errors.Join(readErr, closeErr)
	}

	if closeErr != nil {
		return nil, fmt.Errorf("close checkpoint: %w", closeErr)
	}

	if int64(len(gave)) > limit {
		return nil, ErrCheckpointMismatch
	}

	return gave, nil
}

// gunzipBytes decompresses stored gzip bytes, bounded by limit, so a corrupt
// blob cannot exhaust memory.
func gunzipBytes(gave []byte, limit int) ([]byte, error) {
	gz, err := gzip.NewReader(bytes.NewReader(gave))
	if err != nil {
		return nil, fmt.Errorf("decompress checkpoint: %w", err)
	}

	deployment, readErr := io.ReadAll(io.LimitReader(gz, int64(limit)+1))
	closeErr := gz.Close()

	if readErr != nil {
		return nil, errors.Join(readErr, closeErr)
	}

	if closeErr != nil {
		return nil, fmt.Errorf("close checkpoint: %w", closeErr)
	}

	if len(deployment) > limit {
		return nil, fmt.Errorf("%w: checkpoint of %d bytes, limit %d", ErrTooLarge, len(deployment), limit)
	}

	return deployment, nil
}

// completeJournaled ends the update with the status its client reports,
// building the checkpoint of a journaled update first. A missing update
// fails here, like the transition would. The lease token and the requested
// status are checked before the build, with the same checks the completion
// uses, so a refused completion keeps the journal and stores no checkpoint.
func (s *Updates) completeJournaled(
	ctx context.Context, ref Ref, id UpdateID, tok token.Token, status UpdateStatus,
) (Update, error) {
	if _, err := s.fence(ctx, ref); err != nil {
		return Update{}, err
	}

	u, err := s.leaseGet(ctx, ref, id, tok)
	if err != nil {
		return Update{}, err
	}

	if _, err := u.complete(tok, status); err != nil {
		return Update{}, fmt.Errorf("update %s of %s: %w", id, ref, err)
	}

	if status == StatusSucceeded {
		if err := s.checkJournalComplete(ctx, ref, id, u); err != nil {
			return Update{}, err
		}
	}

	if err := s.buildBeforeEnd(ctx, ref, id, u); err != nil {
		return Update{}, err
	}

	return s.leaseTransition(ctx, ref, id, tok, func(u Update) (Update, error) {
		return u.complete(tok, status)
	})
}

// failImport releases the stack after the save failed or the job lost its lease.
// This is server cleanup. The job can no longer use its lease when it ends,
// but the server must still close the import. The only possible change is
// to mark this import failed. A successful import still uses Complete.
func (s *Updates) failImport(ctx context.Context, ref Ref, id UpdateID, tok token.Token) (Update, error) {
	return s.transition(ctx, ref, id, func(u Update) (Update, error) {
		// Defense in depth: check the stored update and the private lease
		// even though Import creates the update and keeps its token.
		if u.Kind != KindImport || u.JobID != JobFrom(ctx) || u.ID != id || u.Ref != ref || u.JournalVersion != 0 {
			return Update{}, ErrWrongUpdateState
		}

		return u.complete(tok, StatusFailed)
	})
}

// completeAudited ends the update with the status succeeded, as Complete does,
// and appends the audit entry that entry builds from the ended update in the
// transaction of the end. A retried end that changes nothing writes no entry.
func (s *Updates) completeAudited(
	ctx context.Context, ref Ref, id UpdateID, tok token.Token, entry func(Update) audit.Entry,
) (Update, error) {
	if _, err := s.fence(ctx, ref); err != nil {
		return Update{}, err
	}

	u, err := s.leaseGet(ctx, ref, id, tok)
	if err != nil {
		return Update{}, err
	}

	if _, err := u.complete(tok, StatusSucceeded); err != nil {
		return Update{}, fmt.Errorf("update %s of %s: %w", id, ref, err)
	}

	if err := s.checkJournalComplete(ctx, ref, id, u); err != nil {
		return Update{}, err
	}

	if err := s.buildBeforeEnd(ctx, ref, id, u); err != nil {
		return Update{}, err
	}

	read := func(ctx context.Context, ref Ref, id UpdateID) (Update, error) {
		return s.leaseGet(ctx, ref, id, tok)
	}

	return s.transitionFrom(ctx, ref, id, transitionOp{
		read: read,
		change: func(u Update) (Update, error) {
			return u.complete(tok, StatusSucceeded)
		},
		// The holder of the lease of the restore makes this save, so the store
		// checks the job as SaveLeasedUpdate does.
		save: func(ctx context.Context, u Update, fence namespace.Fence) error {
			return s.updates.SaveUpdateWithEntry(ctx, u, fence, entry(u))
		},
	})
}

// getForStart reads the update and checks its lifetime for every caller.
func (s *Updates) getForStart(ctx context.Context, ref Ref, id UpdateID) (Update, error) {
	u, err := s.Get(ctx, ref, id)
	if err != nil {
		return Update{}, err
	}

	// Defense in depth: the HTTP adapter calls RefuseExpired before it asks the
	// gates. This check does not rely on that. It stays so that no caller
	// starts an update that waited too long.
	if ageErr := s.RefuseExpired(u); ageErr != nil {
		return Update{}, ageErr
	}

	return u, nil
}

// refuseJobStart returns an error that matches ErrJobWrite when the job jobID may
// not start the update u of the stack ref: another caller made the update, or the
// update writes state and the job may not write the stack. It returns nil when
// jobID is empty.
//
// Defense in depth: the adapter compares the job too. This check stays so that a
// new caller cannot start the update of another job.
func (s *Updates) refuseJobStart(ctx context.Context, ref Ref, u *Update, jobID string) error {
	if err := refuseUpdateOfOther(u, jobID); err != nil {
		return err
	}

	if !u.Mutates() {
		return nil
	}

	return refuseJobWrite(ctx, s.jobWrites, s.stacks, ref, jobID)
}

// cancelJournaled ends the update without its lease, building the checkpoint
// of a journaled update first. A missing update fails here, like the
// transition would.
func (s *Updates) cancelJournaled(ctx context.Context, ref Ref, id UpdateID) (Update, error) {
	if err := refuseJobWrite(ctx, s.jobWrites, s.stacks, ref, JobFrom(ctx)); err != nil {
		return Update{}, err
	}

	u, err := s.Get(ctx, ref, id)
	if err != nil {
		return Update{}, err
	}

	// Defense in depth: the adapter compares the job too. This check stays so that
	// a new caller cannot cancel the update of another job.
	if err := refuseUpdateOfOther(&u, JobFrom(ctx)); err != nil {
		return Update{}, fmt.Errorf("cancel update %s of %s: %w", id, ref, err)
	}

	if err := s.buildBeforeEnd(ctx, ref, id, u); err != nil {
		return Update{}, err
	}

	return s.transition(ctx, ref, id, func(u Update) (Update, error) {
		// A start between the read above and this one can give the update to
		// another caller, so the check runs again on the row that ends.
		if err := refuseUpdateOfOther(&u, JobFrom(ctx)); err != nil {
			return Update{}, fmt.Errorf("cancel update %s of %s: %w", id, ref, err)
		}

		return u.cancel()
	})
}

// checkManualLock refuses the start of a mutating update on the stack ref while
// a manual lock covers it. The error matches ErrUpdateConflict and
// manuallock.ErrLocked, and names the holder and the reason of the manual lock.
// It returns the start of the phase of the job jobID for the check of the
// store, or the zero time, which passes no lock, when there is no job.
func (s *Updates) checkManualLock(ctx context.Context, ref Ref, jobID string) (time.Time, error) {
	if s.manual == nil {
		return time.Time{}, nil
	}

	st, err := s.stacks.GetStack(ctx, ref)
	if err != nil {
		return time.Time{}, fmt.Errorf("read stack %s: %w", ref, err)
	}

	if err := refuseManualLock(ctx, s.manual, st, jobID); err != nil {
		return time.Time{}, err
	}

	if jobID == "" {
		return time.Time{}, nil
	}

	return s.manual.PhaseStart(ctx, lockUnitOf(st), jobID), nil
}

// lockUnitOf returns the stack st as the manual locks name it.
func lockUnitOf(st Stack) manuallock.Unit {
	return manuallock.Unit{
		Ref: collection.UnitRef{
			Namespace: st.Ref.Namespace, Tool: InventoryTool,
			Name: st.Ref.Project.String() + "/" + st.Ref.Stack.String(),
		},
		NamespaceID: st.NamespaceID,
		UnitID:      st.ID.String(),
	}
}

// refuseManualLock returns an error that matches ErrUpdateConflict and
// manuallock.ErrLocked while a manual lock covers the stack st, and nil when
// locks is nil or no lock covers the stack for the request. A lock that cannot
// be read refuses the request: the check fails closed.
func refuseManualLock(ctx context.Context, locks ManualLocks, st Stack, jobID string) error {
	if locks == nil {
		return nil
	}

	unit := lockUnitOf(st)

	l, err := locks.CoveringFor(ctx, unit, jobID)
	if errors.Is(err, manuallock.ErrNotLocked) {
		return nil
	}

	if err != nil {
		return fmt.Errorf("read manual lock of %s: %w", st.Ref, err)
	}

	return fmt.Errorf("%w: %w", ErrUpdateConflict, &manuallock.LockedError{
		Lock: l, Unit: unit.Ref, Noun: "stack", Name: st.Ref.String(),
	})
}
