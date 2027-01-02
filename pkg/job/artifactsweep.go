package job

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/backup/blobguard"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// The name, the kind and the interval of the schedule of the artifact sweep.
// The name and the kind match, as for the other schedules of the server.
const (
	// ArtifactSweepName is the name of the schedule of the artifact sweep.
	ArtifactSweepName = "job.artifact-sweep"
	// KindArtifactSweep is the durable kind of the operation that one tick of
	// the schedule starts.
	KindArtifactSweep durable.Kind = "job.artifact-sweep"
	// ArtifactSweepVersion is the version of KindArtifactSweep.
	ArtifactSweepVersion = 1
	// ArtifactSweepInterval is the time between two ticks of the schedule.
	ArtifactSweepInterval = time.Hour
	// ArtifactSweepAuditAction is the action of the audit entry that each run
	// of the sweep writes.
	ArtifactSweepAuditAction = "job:artifact-sweep"
	// ArtifactSweepReason is the reason of each delete of the sweep, as its
	// audit entry gives it.
	ArtifactSweepReason = "unnamed job artifact older than the grace period"
	// MaxSweptKeys is the largest number of deleted keys that the result of
	// one run lists. The result sets Truncated when the run deleted more.
	MaxSweptKeys = 1000
	// ArtifactSweepWindow is how long after its last change of state an ended
	// job is still swept. Only a job that runs writes artifact blobs, but for
	// the last proxy records, which can come LateProxyRecords after the end. So the
	// last blob of an ended job is older than the grace period soon after
	// blob.UnnamedGracePeriod. The window gives each ended job about 24 runs.
	ArtifactSweepWindow = 24*time.Hour + blob.UnnamedGracePeriod
)

// Limits of one run of the artifact sweep.
const (
	// artifactSweepBatch is the number of jobs that one query of the sweep
	// reads.
	artifactSweepBatch = 200
	// maxArtifactSweepPages bounds the pages of jobs that one run reads in
	// each pass, so a very long list of jobs cannot hold a run for longer than
	// a tick. The first two passes of the next run start from the newest jobs
	// again. The walk continues from its stored place.
	maxArtifactSweepPages      = 10
	artifactSweepRecordTimeout = 5 * time.Second
)

// Reasons of a walk that starts again at the newest job.
const (
	// walkRestartDamaged is the reason of a walk that starts at the newest job
	// because the stored place is not a job ID.
	walkRestartDamaged = "the stored place of the walk is not a job ID"
)

// ArtifactNames is what the rows of one job name in the blob store.
type ArtifactNames struct {
	// Plans holds the ID of each plan row of the job: a stored plan, a plan
	// that a replan or a later claim cleared and a reserved plan with no part yet.
	Plans []string
	// Parts holds, for each stored plan of Plans, the kinds of the parts that
	// its manifest names. A plan that is not in Parts, or that has no kind in
	// it, is a reserved plan: no row names a blob of it.
	Parts map[string][]OutputKind
	// ChunkKeys holds the blob key of each confirmed chunk of each log version
	// of the job, as ChunkBlobKey reads it.
	ChunkKeys []string
}

// ArtifactKeyStore reads what the rows of a job name in the blob store, for
// the sweep of its artifact blobs, and keeps the place of the walk of the
// sweep between two runs. Each SQL store adapter implements it and
// runs the conformance suite in package jobtest.
type ArtifactKeyStore interface {
	// ArtifactNames returns the names of the job id of the namespace ns. It
	// returns ErrNotFound for an unknown job and for a job of another
	// namespace, so the sweep never reads an empty set for a job that it
	// cannot find.
	ArtifactNames(ctx context.Context, ns namespace.Name, id ID) (ArtifactNames, error)
	// ArtifactSweepCursor returns the stored place of the walk of the sweep:
	// the ID of the last job that the walk of a run read. It returns "" when
	// none is stored: the walk then starts at the newest job. It returns
	// ErrDamaged, wrapped, for a stored value that is not a job ID. Each run
	// reads at most maxArtifactSweepPages pages of jobs in the walk, from that
	// place, so the walk reaches each job over a number of runs.
	ArtifactSweepCursor(ctx context.Context) (ID, error)
	// SetArtifactSweepCursor stores after as the place of the walk. An empty
	// after removes the place, so the next walk starts at the newest job. It
	// returns ErrInvalid, wrapped, for a value that is not empty and is not a
	// job ID, and stores nothing.
	SetArtifactSweepCursor(ctx context.Context, after ID) error
}

// ValidID reports whether id has the form of a job ID: IDPrefix followed by
// lowercase letters, digits and dashes.
func ValidID(id ID) bool {
	return validIDSegment(string(id), IDPrefix)
}

// PhaseOperations is the part of durable.Store that the sweep reads: the
// operation of a phase, with its claim.
type PhaseOperations interface {
	// Get returns the operation id, or durable.ErrNotFound.
	Get(ctx context.Context, id durable.ID) (durable.Operation, error)
}

// ArtifactSweeperConfig configures an ArtifactSweeper. Every field but Logger
// and Now is required.
type ArtifactSweeperConfig struct {
	// Jobs lists the jobs to sweep.
	Jobs Store
	// Names reads the blob keys that the rows of a job name.
	Names ArtifactKeyStore
	// Blobs lists and deletes the artifact blobs.
	Blobs *ArtifactBlobs
	// Namespaces gives the ID of the namespace of a job.
	Namespaces NamespaceReader
	// Guard holds the leases of the blob deletes. The sweep deletes nothing
	// while a backup or a restore runs.
	Guard blobguard.Leases
	// OnDeleteWait receives the reason of each refused take of the guard, so
	// an operator can see the blob deletes that wait. A nil hook counts
	// nothing.
	OnDeleteWait blobguard.WaitCounter
	// Clock reads the clock of the database. The sweep takes now from it.
	Clock blob.DatabaseClock
	// Operations reads the durable operation of a plan phase, to tell whether
	// the claim that uploads the parts of a plan is still live.
	Operations PhaseOperations
	// Audit takes the audit entry of each run, in the scope of the server.
	Audit audit.ServerStore
	// Principal is the identity that the sweep acts as, and that its audit
	// entries and its run record name. It is required and has no default.
	Principal identity.Principal
	// Authorizer decides, for each run, whether Principal may sweep the
	// artifact blobs. It is required and has no default.
	Authorizer identity.Authorizer
	// Unstored purges reconciled recovery files whose retention period ended.
	// Nil keeps the recovery files: a server that does not wire it deletes no
	// recovery file in the artifact sweep.
	Unstored UnstoredRetention
	// Logger is the logger of the sweep. The default discards.
	Logger *slog.Logger
	// Now is the clock of the instance, which the sweep compares with the
	// clock of the database. The default is time.Now.
	Now func() time.Time
}

// ArtifactSweepResult is what one run of the sweep did. The durable step of
// the schedule stores it, in JSON, as its output.
type ArtifactSweepResult struct {
	// Skipped is the reason when the run deleted nothing because it could
	// not trust its clock, or because a backup or a restore runs. It is empty
	// for a run that swept.
	Skipped string `json:"skipped,omitempty"`
	// Principal is the subject of the principal that the run acted as, also for
	// a run that the authorizer denied.
	Principal string `json:"principal"`
	// DeletedKeys holds the full key of each deleted blob, in the order of
	// the deletes, at most MaxSweptKeys of them.
	DeletedKeys []string `json:"deletedKeys"`
	// Jobs is the number of jobs that the run swept.
	Jobs int `json:"jobs"`
	// Deleted is the number of blobs that the run deleted.
	Deleted int `json:"deleted"`
	// Unknown is the number of old blobs that the run kept because their key
	// is not an artifact blob key, or because the store gives no modification
	// time for them.
	Unknown int `json:"unknown"`
	// Failed is the number of jobs whose sweep failed.
	Failed int `json:"failed"`
	// Held is true when a running backup or restore stopped the run.
	Held bool `json:"held"`
	// Truncated is true when the run deleted more than MaxSweptKeys blobs, so
	// DeletedKeys does not list all of them.
	Truncated bool `json:"truncated"`
	// Capped is true when the pass of the live jobs or the pass of the recent
	// jobs read maxArtifactSweepPages pages of jobs and more jobs were left.
	// Those two passes of the next run start again from the newest jobs. The
	// walk reaches the jobs after the cap in a later run.
	Capped bool `json:"capped"`
	// WalkFrom is the place where the walk of the run started: the ID of the
	// last job that the walk of an earlier run read. It is empty when the
	// walk started at the newest job.
	WalkFrom ID `json:"walkFrom"`
	// WalkNext is the place that the run stored for the walk of the next run.
	// It is empty when the walk reached the oldest job, so the next walk
	// starts at the newest job again.
	WalkNext ID `json:"walkNext"`
	// WalkRestarted is the reason when the walk started at the newest job
	// because it could not use the stored place. It is empty otherwise.
	WalkRestarted string `json:"walkRestarted,omitempty"`
}

// add counts one more deleted key, and lists it while the list has room.
func (r *ArtifactSweepResult) add(key string) {
	r.Deleted++

	if len(r.DeletedKeys) < MaxSweptKeys {
		r.DeletedKeys = append(r.DeletedKeys, key)
	} else {
		r.Truncated = true
	}
}

// merge adds the result of the sweep of one job.
func (r *ArtifactSweepResult) merge(one *ArtifactSweepResult) {
	r.Unknown += one.Unknown

	for _, key := range one.DeletedKeys {
		r.add(key)
	}

	// The deletes of one that its list does not hold.
	if extra := one.Deleted - len(one.DeletedKeys); extra > 0 {
		r.Deleted += extra
		r.Truncated = true
	}
}

// ArtifactSweeper deletes the plan and log blobs of jobs that no row names and
// that are older than blob.UnnamedGracePeriod: the blob of a chunk attempt
// that lost to another attempt or whose confirm never committed, and the parts
// of a plan whose row is gone. The commit of each attempt is refused after
// blob.AttemptDeadline, so a blob older than the grace period can never get a
// row. The sweep reads the backups registry after the listing and after the
// read of the names, and again before each delete: a running backup or
// restore, or a failed read, keeps every blob for the next run.
type ArtifactSweeper struct {
	jobs         Store
	names        ArtifactKeyStore
	blobs        *ArtifactBlobs
	namespaces   NamespaceReader
	guard        blobguard.Leases
	onDeleteWait blobguard.WaitCounter
	clock        blob.DatabaseClock
	operations   PhaseOperations
	audit        audit.ServerStore
	principal    identity.Principal
	authorizer   identity.Authorizer
	unstored     UnstoredRetention
	logger       *slog.Logger
	now          func() time.Time
}

// checkSweeperPorts returns ErrInvalid, wrapped, for the first port of cfg
// that is missing.
func checkSweeperPorts(cfg *ArtifactSweeperConfig) error {
	switch {
	case cfg.Jobs == nil:
		return fmt.Errorf("%w: job store", ErrInvalid)
	case cfg.Names == nil:
		return fmt.Errorf("%w: artifact key store", ErrInvalid)
	case cfg.Blobs == nil:
		return fmt.Errorf("%w: artifact blobs", ErrInvalid)
	case cfg.Namespaces == nil:
		return fmt.Errorf("%w: namespace reader", ErrInvalid)
	case cfg.Guard == nil:
		return fmt.Errorf("%w: blob delete guard", ErrInvalid)
	case cfg.Clock == nil:
		return fmt.Errorf("%w: database clock", ErrInvalid)
	case cfg.Operations == nil:
		return fmt.Errorf("%w: operation reader", ErrInvalid)
	case cfg.Audit == nil:
		return fmt.Errorf("%w: audit store", ErrInvalid)
	}

	return nil
}

// NewArtifactSweeper returns the sweep of the artifact blobs.
func NewArtifactSweeper(cfg ArtifactSweeperConfig) (*ArtifactSweeper, error) {
	if err := checkSweeperPorts(&cfg); err != nil {
		return nil, err
	}

	if err := checkHousekeepingIdentity(cfg.Principal, cfg.Authorizer); err != nil {
		return nil, err
	}

	logger := cfg.Logger
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}

	now := cfg.Now
	if now == nil {
		now = time.Now
	}

	return &ArtifactSweeper{
		jobs:         cfg.Jobs,
		names:        cfg.Names,
		blobs:        cfg.Blobs,
		namespaces:   cfg.Namespaces,
		guard:        cfg.Guard,
		onDeleteWait: cfg.OnDeleteWait,
		clock:        cfg.Clock,
		operations:   cfg.Operations,
		audit:        cfg.Audit,
		principal:    cfg.Principal,
		authorizer:   cfg.Authorizer,
		unstored:     cfg.Unstored,
		logger:       logger,
		now:          now,
	}, nil
}

// errHeld stops a run when a backup or a restore runs, or when the guard
// cannot tell.
var errHeld = errors.New("blob deletes are held")

// heldReason is the reason of a run that a backup, a restore or a failed
// read of the guard stopped.
const heldReason = "a backup or a restore runs, or the read of the backups registry failed"

// Sweep runs the sweep once: first over each job that has not ended, then
// over each job whose state changed in the last ArtifactSweepWindow, then the
// walk: at most maxArtifactSweepPages pages of all jobs, from the place that
// the walk of the run before stored. The run stores the place where its walk
// stopped, so the walk reaches each job over a number of runs, also a job that
// the first two passes do not reach. A job in more than one pass is swept more
// than one time, which deletes nothing more. A failure of one
// job is logged and counted, and the run goes on. The run takes now from the
// clock of the database. When the clock of the instance differs from it by
// more than blob.AttemptSkew, or when it cannot be read, the run deletes
// nothing and Skipped gives the reason. Each run, also one that deletes
// nothing, appends one audit entry with its counts and its reason. It returns
// an error when a list of jobs or the audit append fails.
//
// Before it acts, the run asks the authorizer whether its principal may do
// identity.ActionServerSweepArtifacts on the installation. A denial, or an
// authorizer that cannot decide, changes nothing: the run appends one audit
// entry with the outcome denied that names the principal, and returns an error
// that wraps identity.ErrDenied.
func (s *ArtifactSweeper) Sweep(ctx context.Context) (ArtifactSweepResult, error) {
	res := ArtifactSweepResult{
		Skipped: "", Principal: s.principal.Subject, DeletedKeys: []string{}, Jobs: 0, Deleted: 0, Unknown: 0,
		Failed: 0, Held: false, Truncated: false, Capped: false, WalkFrom: "", WalkNext: "", WalkRestarted: "",
	}

	at := s.now()

	if denyErr := s.authorize(ctx); denyErr != nil {
		outcome := audit.OutcomeDenied
		res.Skipped = s.deniedReason(denyErr)
		if ctx.Err() != nil {
			res.Skipped = ctx.Err().Error()
			outcome = audit.OutcomeFailure
		}

		if auditErr := s.record(ctx, at, &res, outcome); auditErr != nil {
			return res, errors.Join(denyErr, auditErr)
		}

		return res, denyErr
	}

	outcome := audit.OutcomeSuccess
	now, err := blob.SweepNow(ctx, s.clock, at)

	var runErr error

	if err != nil {
		res.Skipped = err.Error()
		outcome = audit.OutcomeFailure
	} else {
		at = now
		runErr = s.run(ctx, now, &res)
		if runErr != nil || res.Failed > 0 || ctx.Err() != nil {
			outcome = audit.OutcomeFailure
		}
	}

	if auditErr := s.record(ctx, at, &res, outcome); auditErr != nil {
		return res, errors.Join(runErr, auditErr)
	}

	return res, runErr
}

// SweepJob deletes the artifact blobs of j that no row names and that are
// older than the grace period, at now from the clock of the database. It
// returns blob.ErrClockSkew, wrapped, when the clocks do not agree, errHeld,
// wrapped, when a backup or a restore runs or the guard cannot tell, and the
// error of a read. No log line and no error names a blob key. An allowed run
// writes no audit entry. A run that the authorizer denies, or that it cannot
// decide, changes nothing, appends one audit entry with the outcome denied
// that names the principal, and returns an error that wraps
// identity.ErrDenied.
func (s *ArtifactSweeper) SweepJob(ctx context.Context, j *Job) (ArtifactSweepResult, error) {
	var res ArtifactSweepResult

	res.Principal = s.principal.Subject

	// Defense in depth: Sweep authorizes for its own run too. This public
	// method checks on its own, so a caller that does not use Sweep cannot
	// delete a blob for a principal that the authorizer denies.
	if denyErr := s.authorize(ctx); denyErr != nil {
		res.Skipped = s.deniedReason(denyErr)

		if auditErr := s.record(ctx, s.now(), &res, audit.OutcomeDenied); auditErr != nil {
			return res, errors.Join(denyErr, auditErr)
		}

		return res, denyErr
	}

	now, err := blob.SweepNow(ctx, s.clock, s.now())
	if err != nil {
		return res, fmt.Errorf("sweep the artifact blobs of job %s: %w", j.ID, err)
	}

	err = s.sweepOne(ctx, j, now, &res)

	return res, err
}

// run sweeps the two passes and the walk at now.
func (s *ArtifactSweeper) run(ctx context.Context, now time.Time, res *ArtifactSweepResult) error {
	if err := s.purgeExpiredUnstored(ctx, now, res); err != nil {
		return heldOrError(res, err)
	}

	passes := []Filter{
		{
			Namespace: "", UnitID: "", States: liveStates(), Limit: artifactSweepBatch, After: "",
			StateChangedBefore: time.Time{}, StateChangedAfter: time.Time{},
		},
		{
			Namespace: "", UnitID: "", States: nil, Limit: artifactSweepBatch, After: "",
			StateChangedBefore: time.Time{}, StateChangedAfter: now.Add(-ArtifactSweepWindow),
		},
	}

	for i := range passes {
		left, err := s.sweepPass(ctx, now, passes[i], res)
		if err != nil {
			return heldOrError(res, err)
		}

		// The pass stopped at the page cap and a row is left after the last
		// page, so the result reports that jobs are left.
		if left != "" {
			res.Capped = true
		}
	}

	return heldOrError(res, s.walk(ctx, now, res))
}

// walkReason returns the part of the audit reason that names the place where
// the walk of res started and the place that it stored.
func walkReason(res *ArtifactSweepResult) string {
	from, next := string(res.WalkFrom), string(res.WalkNext)
	if from == "" {
		from = "the newest job"
	}

	if next == "" {
		next = "none, the next walk starts at the newest job"
	}

	out := ", walk from " + from + ", next place " + next
	if res.WalkRestarted != "" {
		out += ", walk started again: " + res.WalkRestarted
	}

	return out
}

// artifactSweepUnstoredBatch is the most recovery files that one run tries to
// purge.
const artifactSweepUnstoredBatch = 200

// purgeExpiredUnstored deletes the reconciled recovery files whose retention
// period ended and that no open change hold protects. Each file is deleted
// under a blob delete lease, so a backup or a restore keeps the row and the
// file for the next run. A failed row or blob is logged and counted, and the
// run goes on.
func (s *ArtifactSweeper) purgeExpiredUnstored(ctx context.Context, now time.Time, res *ArtifactSweepResult) error {
	if s.unstored == nil {
		return nil
	}
	items, err := s.unstored.ListExpiredUnstoredStates(ctx, now, artifactSweepUnstoredBatch)
	if err != nil {
		return fmt.Errorf("list expired recovery files: %w", err)
	}
	for i := range items {
		item := items[i]
		if item.Receipt.Job == "" || item.Receipt.Attempt == "" || item.Receipt.Invocation == "" {
			res.Failed++

			continue
		}
		rec, purgeErr := s.purgeOneUnstored(ctx, item)
		if errors.Is(purgeErr, errHeld) {
			return purgeErr
		}
		s.recordUnstoredPurge(ctx, item, rec, purgeErr, res)
	}

	return nil
}

func (s *ArtifactSweeper) purgeOneUnstored(
	ctx context.Context, item UnstoredExpired,
) (UnstoredReceipt, error) {
	leaseCtx, release, holdErr := blobguard.HoldLease(ctx, s.guard, ident.NewID("dlt-"), s.now)
	if holdErr != nil {
		s.onDeleteWait.Count(holdErr)

		return UnstoredReceipt{}, fmt.Errorf("%w: %w", errHeld, holdErr)
	}
	rec, purgeErr := s.unstored.PurgeExpiredUnstoredState(leaseCtx, item.Fence, item)
	if purgeErr == nil && rec.Result == UnstoredKept {
		purgeErr = s.deleteUnstoredBlob(leaseCtx, rec)
	}
	if releaseErr := release(ctx); releaseErr != nil {
		s.logger.WarnContext(ctx, "blob delete lease not released",
			slog.String("job_id", string(item.Receipt.Job)), slog.String("error", releaseErr.Error()))
	}

	return rec, purgeErr
}

func (s *ArtifactSweeper) recordUnstoredPurge(
	ctx context.Context, item UnstoredExpired, rec UnstoredReceipt, purgeErr error, res *ArtifactSweepResult,
) {
	switch {
	case purgeErr == nil:
		countUnstoredPurged(rec, res)
	case errors.Is(purgeErr, ErrUnstoredNotReady), errors.Is(purgeErr, ErrNotFound):
		// An open hold, a changed receipt or another run was first.
	default:
		res.Failed++

		s.logger.WarnContext(ctx, "purge an expired recovery file",
			slog.String("job", string(item.Receipt.Job)), slog.String("error", purgeErr.Error()))
	}
}

func countUnstoredPurged(rec UnstoredReceipt, res *ArtifactSweepResult) {
	res.Jobs++
	if rec.Result != UnstoredKept || rec.BlobKey == "" {
		return
	}
	rel, ok := strings.CutPrefix(rec.BlobKey, "job/"+string(rec.Job)+"/")
	if ok && rel != "" {
		res.add("namespaces/" + rec.NamespaceID.String() + "/" + rec.BlobKey)

		return
	}
	res.Deleted++
}

// deleteUnstoredBlob deletes the sealed recovery file of rec under the delete
// lease of its caller.
func (s *ArtifactSweeper) deleteUnstoredBlob(ctx context.Context, rec UnstoredReceipt) error {
	if rec.BlobKey == "" {
		return nil
	}
	key, err := blob.ParseKey(rec.BlobKey)
	if err != nil {
		return fmt.Errorf("%w: recovery file blob key", ErrInvalid)
	}

	return s.blobs.DeleteUnstoredState(ctx, rec.NamespaceID, rec.Job, key)
}

// heldOrError returns nil and marks res held when err is errHeld, and err
// otherwise.
func heldOrError(res *ArtifactSweepResult, err error) error {
	if errors.Is(err, errHeld) {
		res.Held = true
		res.Skipped = heldReason

		return nil
	}

	return err
}

// walk sweeps at most maxArtifactSweepPages pages of all jobs, newest first,
// from the stored place, and stores the place where it stopped. A stored
// place that is not a job ID starts the walk at the newest job, and the result
// gives the reason. A stored place that names a job that no longer exists
// reads an empty page, so the walk ends and the next walk starts at the
// newest job. A held run stores no new place.
func (s *ArtifactSweeper) walk(ctx context.Context, now time.Time, res *ArtifactSweepResult) error {
	from, err := s.names.ArtifactSweepCursor(ctx)

	switch {
	case errors.Is(err, ErrDamaged):
		res.WalkRestarted = walkRestartDamaged
		from = ""

		s.logger.WarnContext(ctx, "sweep job artifact blobs starts the walk at the newest job",
			slog.String("reason", walkRestartDamaged))
	case err != nil:
		return fmt.Errorf("read the place of the walk: %w", err)
	case from != "" && !ValidID(from):
		// Defense in depth: the store refuses a stored value that is not a job
		// ID. This check stays so that the walk does not rely on the store.
		res.WalkRestarted = walkRestartDamaged
		from = ""
	default:
	}

	res.WalkFrom = from

	f := Filter{
		Namespace: "", UnitID: "", States: nil, Limit: artifactSweepBatch, After: from,
		StateChangedBefore: time.Time{}, StateChangedAfter: time.Time{},
	}

	next, err := s.sweepPass(ctx, now, f, res)
	if err != nil {
		return err
	}

	if err = s.names.SetArtifactSweepCursor(ctx, next); err != nil {
		return fmt.Errorf("store the place of the walk: %w", err)
	}

	res.WalkNext = next

	return nil
}

// sweepOne sweeps the blobs of j at now into res.
func (s *ArtifactSweeper) sweepOne(ctx context.Context, j *Job, now time.Time, res *ArtifactSweepResult) error {
	ns := j.Spec.Unit.Namespace()

	nsID, err := namespaceIDOf(ctx, s.namespaces, ns)
	if err != nil {
		return err
	}

	at := sweepAt{ns: ns, nsID: nsID, job: j.ID, now: now, current: j}

	err = s.blobs.WalkJob(ctx, nsID, j.ID, func(page []ArtifactBlob) error {
		return s.sweepPage(ctx, at, page, res)
	})
	if err != nil {
		return fmt.Errorf("sweep the artifact blobs of job %s: %w", j.ID, err)
	}

	return nil
}

// sweepPass sweeps each job that f selects, at most maxArtifactSweepPages
// pages of them. A damaged row holds no readable job, so there is nothing to
// sweep: the pass reports it and goes on. It returns the ID of the last row of
// the last page when the pass stopped at the page cap with rows left, and ""
// when the pass reached the end of the list.
func (s *ArtifactSweeper) sweepPass(
	ctx context.Context, now time.Time, f Filter, res *ArtifactSweepResult,
) (ID, error) {
	for range maxArtifactSweepPages {
		page, err := s.jobs.List(ctx, f)
		if err != nil {
			return "", fmt.Errorf("list jobs: %w", err)
		}

		for i := range page.Damaged {
			s.logger.WarnContext(ctx, "sweep job artifact blobs skipped a damaged job row",
				slog.String("job", string(page.Damaged[i].ID)), slog.String("reason", page.Damaged[i].Reason))
		}

		for i := range page.Jobs {
			var one ArtifactSweepResult

			sweepErr := s.sweepOne(ctx, &page.Jobs[i], now, &one)
			res.Jobs++
			res.merge(&one)

			switch {
			case errors.Is(sweepErr, errHeld):
				return "", sweepErr
			case sweepErr != nil:
				res.Failed++

				s.logger.WarnContext(ctx, "sweep job artifact blobs", slog.String("job", string(page.Jobs[i].ID)),
					slog.String("error", sweepErr.Error()))
			default:
			}
		}

		// An empty cursor means that the page reached the end of the list.
		if page.After == "" {
			return "", nil
		}

		f.After = page.After
	}

	return f.After, nil
}

// liveStates returns the states of a job that has not ended.
func liveStates() []State {
	var out []State

	for _, st := range States() {
		if !st.Terminal() {
			out = append(out, st)
		}
	}

	return out
}

// sweepAt names the job of a sweep, its namespace by name and by ID, and the
// time of the run on the clock of the database.
type sweepAt struct {
	now  time.Time
	ns   namespace.Name
	nsID namespace.ID
	job  ID
	// current is the job as the sweep read it, for the claim of its phase.
	current *Job
}

// sweepPage deletes the blobs of one page that are older than the grace
// period and that no row names. It reads the names after the listing, and only
// when old blobs remain.
func (s *ArtifactSweeper) sweepPage(
	ctx context.Context,
	at sweepAt,
	page []ArtifactBlob,
	res *ArtifactSweepResult,
) error {
	old := make([]ArtifactBlob, 0, len(page))

	for _, b := range page {
		switch {
		case b.ModifiedAt.IsZero():
			// The store did not say when it wrote the blob, so the blob is
			// never old: the sweep keeps it and counts it.
			res.Unknown++
		case blob.OldEnough(b.ModifiedAt, at.now):
			old = append(old, b)
		default:
		}
	}

	if len(old) == 0 {
		return nil
	}

	named, live, err := s.readNames(ctx, &at)
	if err != nil {
		return err
	}

	for _, b := range old {
		key, parseErr := ParseArtifactKey(at.job, b.Rel)
		if parseErr != nil {
			// The sweep deletes only the keys that it knows.
			res.Unknown++

			continue
		}

		if named.has(key, b.Rel, live) {
			continue
		}

		if delErr := s.deleteUnderLease(ctx, at, b.Rel); delErr != nil {
			return delErr
		}

		res.add("namespaces/" + at.nsID.String() + "/" + b.Rel)
	}

	return nil
}

// deleteUnderLease deletes the artifact blob rel of the job of at, with the
// lease of one blob delete around it. The lease comes after the listing and
// after the read of the names: a blob that is unnamed here lost its row, or
// never had one, before that read, so a backup that the guard does not see
// cannot name it. A lease is taken again before each delete, so a restore
// that starts during the loop keeps the blobs that are left. The holder is new
// for each delete, so the lease row names the delete that holds it. The delete
// runs only under the context of the lease, so it deletes nothing once that
// context ends.
func (s *ArtifactSweeper) deleteUnderLease(ctx context.Context, at sweepAt, rel string) error {
	leaseCtx, release, holdErr := blobguard.HoldLease(ctx, s.guard, ident.NewID("dlt-"), s.now)
	if holdErr != nil {
		s.onDeleteWait.Count(holdErr)

		return fmt.Errorf("%w: %w", errHeld, holdErr)
	}

	delErr := s.blobs.DeleteJobBlob(leaseCtx, at.nsID, at.job, rel)

	if releaseErr := release(ctx); releaseErr != nil {
		s.logger.WarnContext(ctx, "blob delete lease not released",
			slog.String("job_id", string(at.job)), slog.String("error", releaseErr.Error()))
	}

	if delErr != nil {
		return fmt.Errorf("delete an artifact blob: %w", delErr)
	}

	return nil
}

// readNames reads what the rows of the job name, and the plan of its live claim.
// The live plan comes before the names. A claim that is not live now never
// stores a plan later, so the names that follow show its final state. A claim
// that is live now keeps its plan, also if it commits after the read of the
// names. A failed read deletes nothing, also for a job that is gone.
func (s *ArtifactSweeper) readNames(ctx context.Context, at *sweepAt) (artifactNameSet, string, error) {
	live, err := s.liveClaimPlan(ctx, at)
	if err != nil {
		return artifactNameSet{}, "", err
	}

	names, err := s.names.ArtifactNames(ctx, at.ns, at.job)
	if err != nil {
		return artifactNameSet{}, "", fmt.Errorf("read the names of the artifact blobs: %w", err)
	}

	return namedSet(names), live, nil
}

// liveClaimPlan returns the ID of the plan that the live claim of the job
// stores, or an empty ID when no claim stores one. A claim stores a plan only in
// a plan phase of a job that has not ended, while its operation runs and its
// lease has not passed at the time of the run. The ID comes from the claim, as
// PlanIDOf makes it. A failed read of the operation is an error, so the sweep
// does not take a claim for lost when it cannot tell.
func (s *ArtifactSweeper) liveClaimPlan(ctx context.Context, at *sweepAt) (string, error) {
	j := at.current
	if j == nil || j.State.Terminal() || j.Current < 0 || j.Current >= len(j.Phases) {
		return "", nil
	}

	phase := &j.Phases[j.Current]
	if phase.Kind != PhasePlan || phase.Operation == "" {
		return "", nil
	}

	op, err := s.operations.Get(ctx, durable.ID(phase.Operation))
	if errors.Is(err, durable.ErrNotFound) {
		return "", nil
	}

	if err != nil {
		return "", fmt.Errorf("read the operation of the plan phase of job %s: %w", j.ID, err)
	}

	if op.State != durable.StateRunning || !at.now.Before(op.Claim.ExpiresAt) {
		return "", nil
	}

	claim := PhaseClaim{
		Job: j.ID, Phase: j.Current, Claim: op.Claim, Fence: namespace.Fence{Namespace: "", FailoverVersion: 0},
	}

	return PlanIDOf(claim), nil
}

// artifactNameSet is the set of the plans, the parts of the stored plans and the
// chunk keys that the rows of a job name.
type artifactNameSet struct {
	plans  map[string]struct{}
	parts  map[string]map[OutputKind]struct{}
	chunks map[string]struct{}
}

// namedSet returns the set of names.
func namedSet(names ArtifactNames) artifactNameSet {
	set := artifactNameSet{
		plans:  make(map[string]struct{}, len(names.Plans)),
		parts:  make(map[string]map[OutputKind]struct{}, len(names.Parts)),
		chunks: make(map[string]struct{}, len(names.ChunkKeys)),
	}

	for _, p := range names.Plans {
		set.plans[p] = struct{}{}
	}

	for plan, kinds := range names.Parts {
		set.parts[plan] = make(map[OutputKind]struct{}, len(kinds))

		for _, k := range kinds {
			set.parts[plan][k] = struct{}{}
		}
	}

	for _, k := range names.ChunkKeys {
		set.chunks[k] = struct{}{}
	}

	return set
}

// has reports whether the sweep keeps the blob rel, which key parsed. A row
// names a log chunk by its blob key. A stored plan names the parts of its
// manifest and no other blob. A reserved plan names none: the blobs of the plan
// of the live claim stay, as the claim can still store the plan, and the blobs
// of any other reserved plan go, because their claim ended and none stores
// them.
func (n artifactNameSet) has(key ArtifactKey, rel, live string) bool {
	if key.Plan == "" {
		_, ok := n.chunks[rel]

		return ok
	}

	if _, ok := n.plans[key.Plan]; !ok {
		return false
	}

	if kinds := n.parts[key.Plan]; len(kinds) > 0 {
		_, ok := kinds[key.Kind]

		return ok
	}

	return key.Plan == live
}

// authorize asks the authorizer whether the principal of the sweep may sweep
// the artifact blobs of the installation. It returns nil for an allow. It
// returns an error that wraps identity.ErrDenied for a denial and for an
// authorizer that fails: an unknown answer is a denial.
func (s *ArtifactSweeper) authorize(ctx context.Context) error {
	return authorizeHousekeeping(ctx, s.authorizer, s.principal, identity.ActionServerSweepArtifacts,
		identity.ServerObject())
}

// deniedReason returns the reason of a run that authorize denied.
func (s *ArtifactSweeper) deniedReason(err error) string {
	return deniedReason(s.principal.Subject, identity.ActionServerSweepArtifacts, err)
}

// record appends the audit entry of one run at the time at: the sweep, its
// counts and the reason of its deletes, or the reason that it deleted nothing.
// The entry names no blob key: the output of the step lists them.
func (s *ArtifactSweeper) record(
	ctx context.Context,
	at time.Time,
	res *ArtifactSweepResult,
	outcome audit.Outcome,
) error {
	reason := fmt.Sprintf("%s: %d jobs swept, %d blobs deleted, %d kept unknown, %d jobs failed",
		ArtifactSweepReason, res.Jobs, res.Deleted, res.Unknown, res.Failed)
	if res.Skipped != "" {
		reason = "deleted nothing: " + res.Skipped
	}

	if res.Skipped == "" && res.Capped {
		reason += ", capped at the page limit"
	}

	if res.Skipped == "" {
		reason += walkReason(res)
	}

	if len([]rune(reason)) > audit.MaxReasonLen {
		reason = string([]rune(reason)[:audit.MaxReasonLen])
	}

	entry := audit.Entry{
		At: at.UTC(), Namespace: audit.ServerScope, Subject: s.principal.Subject, IDPSubject: "", TokenID: "",
		Action: ArtifactSweepAuditAction, Object: ArtifactSweepName, Version: "", ValuePath: "",
		ValueCount: nil, Changes: nil, SourceIP: "", UserAgent: "", Channel: audit.ChannelFrom(ctx),
		Kind: audit.KindChange, Outcome: outcome, RequestID: "", ObjectID: "", PrevHash: "",
		Hash: "", Sequence: 0, FenceVersion: 0, PrincipalKind: audit.PrincipalKindService, JobID: "",
		Reason: reason,
		Origin: nil,
	}

	recordCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), artifactSweepRecordTimeout)
	defer cancel()

	if _, err := s.audit.AppendServer(recordCtx, entry); err != nil {
		return fmt.Errorf("append the audit entry of the artifact sweep: %w", err)
	}

	return nil
}
