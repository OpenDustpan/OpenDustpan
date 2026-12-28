package sourcesvc

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/internal/source"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/backup/blobguard"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/maintenance"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// The schedule of the sweep of old snapshots.
const (
	// SweepName is the name of the schedule.
	SweepName = "source.sweep"
	// KindSweep is the durable kind of the operation that one tick starts.
	KindSweep durable.Kind = "source.sweep"
	// SweepVersion is the version of KindSweep.
	SweepVersion = 1
	// SweepInterval is the time between two ticks.
	SweepInterval = time.Hour
	// SweepLimit is the longest time of one run. Other schedules of the instance wait
	// for a run, so it is short. The next run goes on.
	SweepLimit = time.Minute
	// Retention is how long a snapshot stays after the end of the last job that
	// names it, and how long a blob stays that no snapshot names.
	Retention = 7 * 24 * time.Hour
	// SweepAction is the action of each audit entry of the sweep.
	SweepAction = "source:sweep"
	// MaxSweptIDs is the largest number of snapshot IDs that the result lists.
	MaxSweptIDs = 1000
	// releaseTimeout is the longest time that the release of a lease takes.
	releaseTimeout = 5 * time.Second
	// snapshotShare is the part of a run that the snapshots can use: 1 / snapshotShare.
	snapshotShare = 2
	// maxBroken is the number of deletes in a row that can fail before
	// a part of the run ends. Each one writes two audit entries.
	maxBroken = 3
	// sweepPage is the number of snapshots that one query gives.
	sweepPage = 100
)

// errSweepHeld stops a run while a backup or a restore runs, or when the guard cannot
// tell.
var errSweepHeld = errors.New("a backup or a restore runs, or the read of the backups registry failed")

// errSweepBroken stops a part of a run when the blob store or the database refuses each
// delete.
var errSweepBroken = errors.New("several deletes in a row failed")

// errUndecided reports an authorizer that could not decide.
var errUndecided = errors.New("the authorizer could not decide")

// SweepModes reads the state of the installation.
type SweepModes interface {
	// GetState has the contract of maintenance.Store.GetState.
	GetState(ctx context.Context) (maintenance.State, error)
}

// SweepNamespaces lists the namespaces of the installation.
type SweepNamespaces interface {
	List(ctx context.Context) ([]namespace.Namespace, error)
}

// SweepAudit takes the entry of each delete, in its namespace, and the entry of each
// run, in the scope of the server.
type SweepAudit interface {
	audit.ServerStore

	// Append has the contract of audit.Store.Append.
	Append(ctx context.Context, fence namespace.Fence, e audit.Entry) (audit.Entry, error)
}

// SweepConfig holds the dependencies of the sweep. Each one is required, except
// OnDeleteWait and Limit.
type SweepConfig struct {
	Store      source.SweepStore
	Blobs      *Blobs
	Namespaces SweepNamespaces
	Modes      SweepModes
	// Guard holds the leases of the blob deletes.
	Guard blobguard.Leases
	// OnDeleteWait counts each refused lease. A nil hook counts nothing.
	OnDeleteWait blobguard.WaitCounter
	// Clock is the clock of the database. The sweep takes its time from it.
	Clock blob.DatabaseClock
	Audit SweepAudit
	// Principal is who the sweep acts as.
	Principal  identity.Principal
	Authorizer identity.Authorizer
	Logger     *slog.Logger
	// Now is the clock of the instance.
	Now func() time.Time
	// Limit is the longest time of one run. Zero means SweepLimit.
	Limit time.Duration
}

// SweepResult is what one run did. The step of the schedule stores it as its output.
type SweepResult struct {
	// Skipped is the reason of a run that deleted nothing or that stopped early.
	Skipped string `json:"skipped,omitempty"`
	// Principal is the subject that the run acted as.
	Principal string `json:"principal"`
	// SnapshotIDs lists the deleted snapshots, and the directories with no snapshot, at
	// most MaxSweptIDs.
	SnapshotIDs []string `json:"snapshotIDs"`
	// Snapshots is the number of deleted snapshots.
	Snapshots int `json:"snapshots"`
	// Orphans is the number of deleted directories that no snapshot names.
	Orphans int `json:"orphans"`
	// Blobs is the number of deleted blobs.
	Blobs int `json:"blobs"`
	// Unknown is the number of blobs that the run kept because their key has another
	// form, or because the store gives no time for them.
	Unknown int `json:"unknown"`
	// Failed is the number of snapshots and directories that the run could not delete,
	// and of namespaces whose blobs it could not list.
	Failed int `json:"failed"`
	// Truncated is true when SnapshotIDs does not list each delete.
	Truncated bool `json:"truncated"`
}

// add lists one more deleted ID, while the list has room.
func (r *SweepResult) add(id string) {
	if len(r.SnapshotIDs) < MaxSweptIDs {
		r.SnapshotIDs = append(r.SnapshotIDs, id)
	} else {
		r.Truncated = true
	}
}

// Sweeper deletes the code that no job needs any more.
type Sweeper struct{ cfg SweepConfig }

// NewSweeper returns the sweep.
func NewSweeper(cfg SweepConfig) (*Sweeper, error) {
	switch {
	case cfg.Store == nil, cfg.Blobs == nil, cfg.Namespaces == nil, cfg.Guard == nil:
		return nil, fmt.Errorf("%w: the sweep needs the snapshots, the packs, the namespaces and the guard",
			ErrMissingDependency)
	case cfg.Clock == nil, cfg.Modes == nil, cfg.Audit == nil, cfg.Logger == nil, cfg.Now == nil:
		return nil, fmt.Errorf("%w: the sweep needs the clocks, the audit log and a logger", ErrMissingDependency)
	case cfg.Principal.Subject == "" || cfg.Authorizer == nil:
		return nil, fmt.Errorf("%w: the sweep needs its principal and an authorizer", ErrMissingDependency)
	case cfg.Limit < 0:
		return nil, fmt.Errorf("%w: the limit of the sweep is less than zero", ErrMissingDependency)
	}

	cfg.Limit = orDefault(cfg.Limit)

	return &Sweeper{cfg: cfg}, nil
}

// orDefault returns limit, or SweepLimit for zero.
func orDefault(limit time.Duration) time.Duration {
	if limit == 0 {
		return SweepLimit
	}

	return limit
}

// Sweep runs one time. It first deletes each snapshot that no job used in the
// Retention, and then each directory of blobs that no snapshot names and that is older
// than the Retention. It counts and logs what it cannot delete, and goes on.
//
// A run ends after the limit of its time. The snapshots have the first half of it at most,
// and each part starts at a random ID. So the deletes that fail at each run do not stop
// the others for ever. A part also ends when maxBroken deletes fail in a
// row. A run that has no time for all blobs of a namespace starts at another one the next
// time, so several runs together reach all of them.
//
// Each run first asks the authorizer for identity.ActionServerSweepSource on the
// installation. A run that is refused deletes nothing, writes a denied entry and returns
// an error that wraps identity.ErrDenied. The error is durable.Permanent when the
// authorizer decided and the entry is stored. In maintenance mode, and when the read of
// the state fails, a run returns an error and writes nothing. A run also deletes nothing
// when the clocks do not agree. It stops when maintenance mode, a backup or a restore
// starts. Each other run writes one entry with its counts, and each delete has an entry of its own in its namespace.
func (s *Sweeper) Sweep(ctx context.Context) (SweepResult, error) {
	res := SweepResult{
		Skipped: "", Principal: s.cfg.Principal.Subject, SnapshotIDs: []string{}, Snapshots: 0, Orphans: 0, Blobs: 0,
		Unknown: 0, Failed: 0, Truncated: false,
	}

	// The runner tries again and again in maintenance mode, so this check comes before
	// the first entry.
	state, err := s.cfg.Modes.GetState(ctx)
	if err != nil {
		return res, fmt.Errorf("read the state of the installation: %w", err)
	}

	if state != maintenance.StateNormal {
		return res, fmt.Errorf("source sweep: %w", maintenance.ErrInMaintenance)
	}

	at := s.cfg.Now()

	if err = s.authorize(ctx); err != nil {
		err = s.denied(ctx, at, &res, err)

		return res, err
	}

	now, err := blob.SweepNow(ctx, s.cfg.Clock, at)
	if err != nil {
		s.cfg.Logger.WarnContext(ctx, "the source sweep has no time", slog.String("error", durable.ErrorClass(err)))

		res.Skipped = "the clocks of the server and the database do not agree, or the read of the database clock failed"
		err = s.record(ctx, at, &res, audit.OutcomeSuccess)

		return res, err
	}

	err = s.limited(ctx, now, &res)

	outcome := audit.OutcomeSuccess
	if err != nil || res.Failed != 0 {
		outcome = audit.OutcomeFailure
	}

	err = errors.Join(err, s.record(ctx, now, &res, outcome))

	return res, err
}

// denied writes the entry of a run that the authorizer refused with err. The error that it
// returns is final only when another try has nothing to add: the authorizer decided, and
// the entry is stored.
func (s *Sweeper) denied(ctx context.Context, at time.Time, res *SweepResult, err error) error {
	undecided := errors.Is(err, errUndecided)

	res.Skipped = "denied: " + res.Principal + " may not " + string(identity.ActionServerSweepSource)
	if undecided {
		res.Skipped = "denied: " + errUndecided.Error() + " for " + res.Principal
	}

	if recordErr := s.record(ctx, at, res, audit.OutcomeDenied); recordErr != nil {
		return errors.Join(err, recordErr)
	}

	if undecided {
		return err
	}

	return durable.Permanent(err)
}

// limited runs the deletes for at most the limit of a run.
func (s *Sweeper) limited(ctx context.Context, now time.Time, res *SweepResult) error {
	limited, cancel := context.WithTimeout(ctx, s.cfg.Limit)
	defer cancel()

	r := &sweepRun{Sweeper: s, now: now, before: now.Add(-Retention), res: res, broken: 0}
	err := r.run(limited)

	switch {
	case errors.Is(err, errSweepHeld):
		r.stopped(errSweepHeld.Error())

		return nil
	case err != nil && ctx.Err() == nil && limited.Err() != nil:
		r.stopped(fmt.Sprintf("the run reached its limit of %s, the next run goes on", s.cfg.Limit))

		return nil
	default:
		return err
	}
}

// authorize returns nil only for an allow. An authorizer that fails is a denial.
func (s *Sweeper) authorize(ctx context.Context) error {
	p := s.cfg.Principal

	err := s.cfg.Authorizer.Authorize(ctx, p, identity.ActionServerSweepSource, identity.ServerObject())

	switch {
	case err == nil:
		return nil
	case errors.Is(err, identity.ErrDenied):
		return fmt.Errorf("%s may not %s: %w", p.Subject, identity.ActionServerSweepSource, err)
	default:
		return fmt.Errorf("%s may not %s: %w: %w: %w", p.Subject, identity.ActionServerSweepSource,
			identity.ErrDenied, errUndecided, err)
	}
}

// sweepRun is one run of the sweep.
type sweepRun struct {
	*Sweeper

	// now is the time of the database, and before is what is older than the retention.
	now, before time.Time
	res         *SweepResult
	// broken is the number of snapshots and directories in a row whose delete failed. One
	// that is deleted as a whole sets it to 0.
	broken int
}

// stopped adds a reason why the run did not do all its work.
func (r *sweepRun) stopped(reason string) {
	if r.res.Skipped != "" {
		r.res.Skipped += "; "
	}

	r.res.Skipped += reason
}

// part runs fn, one part of the run, for at most limit. A part that needs more time, or
// that the blob store refuses, ends with no error, so that the next part still runs.
func (r *sweepRun) part(ctx context.Context, name string, limit time.Duration, fn func(context.Context) error) error {
	limited, cancel := context.WithTimeout(ctx, limit)
	defer cancel()

	r.broken = 0
	err := fn(limited)

	switch {
	case errors.Is(err, errSweepHeld), errors.Is(err, maintenance.ErrInMaintenance):
		return err
	case errors.Is(err, errSweepBroken):
		r.stopped(name + ": " + errSweepBroken.Error() + ", the next run tries again")

		return nil
	case err != nil && ctx.Err() == nil && limited.Err() != nil:
		r.stopped(fmt.Sprintf("%s: the work reached its limit of %s, the next run goes on", name, limit))

		return nil
	default:
		return err
	}
}

// run deletes what is older than the retention.
func (r *sweepRun) run(ctx context.Context) error {
	list, err := r.cfg.Namespaces.List(ctx)
	if err != nil {
		return fmt.Errorf("list the namespaces: %w", err)
	}

	byID := make(map[namespace.ID]*namespace.Namespace, len(list))
	for i := range list {
		byID[list[i].ID] = &list[i]
	}

	err = r.part(ctx, "snapshots", r.cfg.Limit/snapshotShare, func(ctx context.Context) error {
		// The part goes from a random ID to the last one, and then from the first one.
		start := ident.NewID(source.SnapshotIDPrefix)

		if first := r.snapshots(ctx, byID, start, ""); first != nil {
			return first
		}

		return r.snapshots(ctx, byID, "", start)
	})
	if err != nil {
		return err
	}

	return r.part(ctx, "blobs with no snapshot", r.cfg.Limit, func(ctx context.Context) error {
		return r.allOrphans(ctx, list)
	})
}

// allOrphans calls orphans for each namespace, from a random one.
func (r *sweepRun) allOrphans(ctx context.Context, list []namespace.Namespace) error {
	from := ident.NewID("ns-")

	slices.SortFunc(list, func(a, b namespace.Namespace) int {
		return cmp.Or(
			cmp.Compare(turn(a.ID.String(), from), turn(b.ID.String(), from)),
			cmp.Compare(a.ID.String(), b.ID.String()),
		)
	})

	for i := range list {
		if err := r.orphans(ctx, &list[i]); err != nil {
			if stop := r.failed(ctx, list[i].ID.String(), err); stop != nil {
				return stop
			}
		}
	}

	return nil
}

// turn returns 0 for an ID that a run that starts at from visits first, and 1 for one
// that it visits after the last ID.
func turn(id, from string) int {
	if id > from {
		return 0
	}

	return 1
}

// snapshots deletes each snapshot that nothing used since before, from the ID after to
// the ID last. An empty last is the end of the list.
func (r *sweepRun) snapshots(
	ctx context.Context, byID map[namespace.ID]*namespace.Namespace, after, last string,
) error {
	for {
		page, err := r.cfg.Store.Expired(ctx, r.before, after, sweepPage)
		if err != nil {
			return fmt.Errorf("read the old snapshots: %w", err)
		}

		next, err := r.page(ctx, byID, page, last)
		if err != nil {
			return err
		}

		if len(page) < sweepPage || next == "" {
			return nil
		}

		after = next
	}
}

// page deletes the snapshots of one page up to the ID last. It returns the ID after which
// the next page starts, or no ID when the walk is at its end.
func (r *sweepRun) page(
	ctx context.Context, byID map[namespace.ID]*namespace.Namespace, page []source.Expired, last string,
) (string, error) {
	next := ""

	for i := range page {
		id := page[i].ID
		if last != "" && id > last {
			return "", nil
		}

		// The next page starts after this snapshot, also when its delete fails. The
		// store takes only a valid ID as the start of a page.
		if source.ValidID(id) {
			next = id
		}

		if err := r.expired(ctx, byID[page[i].NamespaceID], id); err != nil {
			return "", err
		}
	}

	return next, nil
}

// expired deletes one snapshot and counts it. It returns the error of a run that must
// stop.
func (r *sweepRun) expired(ctx context.Context, ns *namespace.Namespace, id string) error {
	err := r.snapshot(ctx, ns, id)

	switch {
	case errors.Is(err, source.ErrConflict), errors.Is(err, source.ErrNotFound):
		// A job uses the snapshot again, or another run deleted it.
		return nil
	case err != nil:
		return r.failed(ctx, id, err)
	default:
		r.broken = 0
		r.res.Snapshots++
		r.res.add(id)

		return nil
	}
}

// failed counts the delete of id, a snapshot or a namespace, that ended with err. It
// returns the error of a run that must stop.
func (r *sweepRun) failed(ctx context.Context, id string, err error) error {
	if errors.Is(err, errSweepHeld) || errors.Is(err, errSweepBroken) ||
		errors.Is(err, maintenance.ErrInMaintenance) || ctx.Err() != nil {
		return err
	}

	r.res.Failed++

	r.cfg.Logger.WarnContext(ctx, "cannot delete old code of runner jobs, the next sweep tries again",
		slog.String("object", id), slog.String("error", durable.ErrorClass(err)))

	if r.broken >= maxBroken {
		return errSweepBroken
	}

	return nil
}

// errBadSnapshot reports a snapshot that the sweep cannot delete: its namespace is not in
// the list, or its ID has another form.
var errBadSnapshot = errors.New("the namespace of the snapshot does not exist, or its ID is not valid")

// The reasons of the entries of a delete. The entry comes before the first delete, so
// that no blob goes with no entry. It names no number, because the delete can stop.
const (
	reasonUnused = "no job used the code of the snapshot for 7 days: the server deletes it"
	reasonOrphan = "no snapshot names these blobs, and they are older than 7 days: the server deletes them"
	reasonFailed = "the server could not delete all blobs or the record of the snapshot, the next sweep tries again"
)

// snapshot deletes one snapshot. Each step can run again after a crash: Expired gives a
// snapshot that Retire ended until Delete removes its record.
func (r *sweepRun) snapshot(ctx context.Context, ns *namespace.Namespace, id string) error {
	if ns == nil || !source.ValidID(id) {
		return errBadSnapshot
	}

	fence := namespace.Fence{Namespace: ns.Name, FailoverVersion: ns.FailoverVersion}

	// No job can start with the snapshot after this step. It checks again that nothing
	// used the snapshot since before.
	if err := r.cfg.Store.Retire(ctx, id, r.before, fence); err != nil {
		return fmt.Errorf("retire the snapshot: %w", err)
	}

	n, err := r.blobs(ctx, ns, id, reasonUnused)
	if err != nil {
		return err
	}

	if n == 0 {
		// A fetch that failed left no blob. The delete of the record has an entry too.
		if noted := r.entry(ctx, fence, id, audit.OutcomeSuccess, reasonUnused); noted != nil {
			return noted
		}
	}

	err = r.cfg.Store.Delete(ctx, id, fence)

	switch {
	case err == nil:
		return nil
	case errors.Is(err, source.ErrConflict), errors.Is(err, source.ErrNotFound):
		// Another run deleted the record, so nothing is left to do or to report.
		return fmt.Errorf("delete the record of the snapshot: %w", err)
	default:
		return r.incomplete(ctx, fence, id, fmt.Errorf("delete the record of the snapshot: %w", err))
	}
}

// blobs deletes each blob in the directory of the snapshot id and returns their number.
// It writes an entry with reason before the first delete, when it holds the lease for it.
// A delete that fails has a second entry with the outcome failure.
func (r *sweepRun) blobs(ctx context.Context, ns *namespace.Namespace, id, reason string) (int, error) {
	fence := namespace.Fence{Namespace: ns.Name, FailoverVersion: ns.FailoverVersion}
	n, told := 0, false

	err := r.cfg.Blobs.walk(ctx, ns.ID, id, "", func(key blob.Key, _ time.Time) error {
		return r.underLease(ctx, id, func(held context.Context) error {
			if !told {
				if err := r.entry(held, fence, id, audit.OutcomeSuccess, reason); err != nil {
					return err
				}

				told = true
			}

			if err := r.cfg.Blobs.remove(held, ns.ID, id, key); err != nil {
				return err
			}

			n++
			r.res.Blobs++

			return nil
		})
	})
	if err == nil || !told {
		return n, err
	}

	return n, r.incomplete(ctx, fence, id, err)
}

// incomplete counts and records a delete that stopped with err after its first entry, and
// returns err.
func (r *sweepRun) incomplete(ctx context.Context, fence namespace.Fence, id string, err error) error {
	r.broken++

	// The time of the run can be at its end, and the entry must still say what happened.
	late, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
	defer cancel()

	return errors.Join(err, r.entry(late, fence, id, audit.OutcomeFailure, reasonFailed))
}

// underLease calls fn while it holds a lease of the guard. A take of the lease fails
// while a backup or a restore runs. Each delete takes a new one, so a backup that starts
// keeps the blobs that are left.
func (r *sweepRun) underLease(ctx context.Context, id string, fn func(held context.Context) error) error {
	held, release, err := blobguard.HoldLease(ctx, r.cfg.Guard, ident.NewID("dlt-"), r.cfg.Now)
	if err != nil {
		if ctx.Err() != nil {
			return fmt.Errorf("take the lease of a blob delete: %w", err)
		}

		r.cfg.OnDeleteWait.Count(err)

		return fmt.Errorf("%w: %w", errSweepHeld, err)
	}

	// Defense in depth: the start of a restore waits for the lease too; this check stays
	// so that no delete starts in maintenance mode, whatever changed the state.
	state, err := r.cfg.Modes.GetState(held)

	switch {
	case err != nil:
		err = fmt.Errorf("read the state of the installation: %w", err)
	case state != maintenance.StateNormal:
		err = fmt.Errorf("source sweep: %w", maintenance.ErrInMaintenance)
	default:
		err = fn(held)
	}

	// A lease that stays makes a backup or a restore wait.
	late, cancel := context.WithTimeout(context.WithoutCancel(ctx), releaseTimeout)
	defer cancel()

	if releaseErr := release(late); releaseErr != nil {
		r.cfg.Logger.WarnContext(ctx, "the lease of a blob delete was not released",
			slog.String("snapshot", id), slog.String("error", durable.ErrorClass(releaseErr)))
	}

	return err
}

// directory is what the walk of the blobs of a namespace knows about one directory.
type directory struct {
	id string
	// newest is the time of its newest blob.
	newest time.Time
	// unknown is the number of its blobs for which the store gives no time.
	unknown int
}

// add counts one more blob of the directory.
func (d *directory) add(modified time.Time) {
	if modified.IsZero() {
		d.unknown++
	}

	if modified.After(d.newest) {
		d.newest = modified
	}
}

// span is a part of the blobs of a namespace, in the order of the keys: those after the
// key after and up to the key last. An empty key is the start or the end of the list.
type span struct {
	after, last blob.Key
}

// errSpanEnd ends a walk at the last key of its span.
var errSpanEnd = errors.New("the walk is at the end of its span")

// walkSpan calls fn with each blob of the code of the namespace ns in the span in.
func (b *Blobs) walkSpan(
	ctx context.Context, ns namespace.ID, in span, fn func(blob.Key, time.Time) error,
) error {
	err := b.walk(ctx, ns, "", in.after, func(key blob.Key, modified time.Time) error {
		if in.last != "" && key > in.last {
			return errSpanEnd
		}

		return fn(key, modified)
	})
	if errors.Is(err, errSpanEnd) {
		return nil
	}

	return err
}

// directories calls fn with each directory of a snapshot in the span in of the namespace
// ns. It returns the number of blobs whose key names no snapshot.
func (b *Blobs) directories(
	ctx context.Context, ns namespace.ID, in span, fn func(directory) error,
) (int, error) {
	var (
		dir   directory
		other int
	)

	err := b.walkSpan(ctx, ns, in, func(key blob.Key, modified time.Time) error {
		id, ok := snapshotOf(key)
		if !ok {
			other++

			return nil
		}

		if id != dir.id {
			if dir.id != "" {
				if err := fn(dir); err != nil {
					return err
				}
			}

			dir = directory{id: id, newest: time.Time{}, unknown: 0}
		}

		dir.add(modified)

		return nil
	})
	if err != nil || dir.id == "" {
		return other, err
	}

	return other, fn(dir)
}

// orphans deletes the directories of ns that no snapshot names and whose newest blob is
// older than before.
//
// A worker that comes late can write a blob after the delete of its snapshot, and a
// restore leaves no snapshot. The order is safe: the walk lists the blobs before it asks
// for the record. The record comes before the first blob, and an ID is never used again,
// so a directory with no record never gets one.
//
// The list itself starts at a random ID, goes to its end, and then from its start to the
// ID. So also when no run has the time for the whole list, several runs together reach
// each directory.
func (r *sweepRun) orphans(ctx context.Context, ns *namespace.Namespace) error {
	// The key is that of a directory, so no directory is in both parts.
	from := blob.Key(packDir + ident.NewID(source.SnapshotIDPrefix))

	for _, in := range []span{{after: from, last: ""}, {after: "", last: from}} {
		if err := r.someOrphans(ctx, ns, in); err != nil {
			return err
		}
	}

	return nil
}

// someOrphans does the work of orphans for the directories in the span in.
func (r *sweepRun) someOrphans(ctx context.Context, ns *namespace.Namespace, in span) error {
	other, err := r.cfg.Blobs.directories(ctx, ns.ID, in, func(dir directory) error {
		r.res.Unknown += dir.unknown

		if dir.unknown != 0 || !dir.newest.Before(r.before) {
			return nil
		}

		exists, err := r.cfg.Store.Exists(ctx, dir.id)
		if err != nil {
			return r.failed(ctx, dir.id, fmt.Errorf("read the record of the snapshot: %w", err))
		}

		if exists {
			return nil
		}

		n, err := r.blobs(ctx, ns, dir.id, reasonOrphan)
		if err != nil {
			return r.failed(ctx, dir.id, err)
		}

		if n != 0 {
			r.broken = 0
			r.res.Orphans++
			r.res.add(dir.id)
		}

		return nil
	})
	// The sweep deletes only the keys that it knows.
	r.res.Unknown += other

	return err
}

// entry writes an audit entry of the delete of the snapshot id.
func (r *sweepRun) entry(
	ctx context.Context, fence namespace.Fence, id string, outcome audit.Outcome, reason string,
) error {
	e := r.newEntry(ctx, r.now, fence.Namespace, outcome, reason)
	e.Object = id

	if _, err := r.cfg.Audit.Append(ctx, fence, e); err != nil {
		return fmt.Errorf("append the audit entry of a deleted snapshot: %w", err)
	}

	return nil
}

// record writes the audit entry and the log line of one run.
func (s *Sweeper) record(ctx context.Context, at time.Time, res *SweepResult, outcome audit.Outcome) error {
	reason := fmt.Sprintf(
		"old code of runner jobs: %d snapshots, %d directories with no snapshot and %d blobs deleted, "+
			"%d blobs kept unknown, %d failed", res.Snapshots, res.Orphans, res.Blobs, res.Unknown, res.Failed,
	)
	if res.Skipped != "" {
		reason += "; stopped: " + res.Skipped
	}

	e := s.newEntry(ctx, at, audit.ServerScope, outcome, reason)
	e.Object = SweepName

	s.cfg.Logger.InfoContext(ctx, "source sweep", slog.String("outcome", string(outcome)),
		slog.Int("snapshots", res.Snapshots), slog.Int("orphans", res.Orphans), slog.Int("blobs", res.Blobs),
		slog.Int("unknown", res.Unknown), slog.Int("failed", res.Failed), slog.String("skipped", res.Skipped))

	if _, err := s.cfg.Audit.AppendServer(ctx, e); err != nil {
		return fmt.Errorf("append the audit entry of the source sweep: %w", err)
	}

	return nil
}

// newEntry returns an entry of the principal of the sweep.
func (s *Sweeper) newEntry(
	ctx context.Context, at time.Time, scope namespace.Name, outcome audit.Outcome, reason string,
) audit.Entry {
	return audit.Entry{
		At: at.UTC(), Namespace: scope, Subject: s.cfg.Principal.Subject, IDPSubject: "", TokenID: "",
		Action: SweepAction, Object: "", Version: "", ValuePath: "", ValueCount: nil, Changes: nil, SourceIP: "",
		UserAgent: "", Channel: audit.ChannelFrom(ctx), Kind: audit.KindChange, Outcome: outcome, RequestID: "",
		ObjectID: "", PrevHash: "", Hash: "", Sequence: 0, FenceVersion: 0,
		PrincipalKind: audit.PrincipalKindService, JobID: "", Reason: reason, Origin: nil,
	}
}
