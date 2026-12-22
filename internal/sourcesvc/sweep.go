package sourcesvc

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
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
	SweepInterval = 6 * time.Hour
	// Retention is how long a snapshot stays after the end of the last job that
	// names it, and how long a blob stays that no snapshot names.
	Retention = 7 * 24 * time.Hour
	// SweepAction is the action of each audit entry of the sweep.
	SweepAction = "source:sweep"
	// MaxSweptIDs is the largest number of snapshot IDs that the result lists.
	MaxSweptIDs = 1000
	// sweepPage is the number of snapshots that one query gives.
	sweepPage = 100
)

// errSweepHeld stops a run while a backup or a restore runs, or when the guard cannot
// tell.
var errSweepHeld = errors.New("a backup or a restore runs, or the read of the backups registry failed")

// errUndecided reports an authorizer that could not decide.
var errUndecided = errors.New("the authorizer could not decide")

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
// OnDeleteWait.
type SweepConfig struct {
	Store      source.SweepStore
	Blobs      *Blobs
	Namespaces SweepNamespaces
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
	// Failed is the number of snapshots and directories that the run could not delete.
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
	case cfg.Clock == nil, cfg.Audit == nil, cfg.Logger == nil, cfg.Now == nil:
		return nil, fmt.Errorf("%w: the sweep needs the clocks, the audit log and a logger", ErrMissingDependency)
	case cfg.Principal.Subject == "" || cfg.Authorizer == nil:
		return nil, fmt.Errorf("%w: the sweep needs its principal and an authorizer", ErrMissingDependency)
	default:
		return &Sweeper{cfg: cfg}, nil
	}
}

// Sweep runs one time. It first deletes each snapshot that no job used in the
// Retention, and then each directory of blobs that no snapshot names and that is older
// than the Retention. A snapshot that it cannot delete is counted, and the run goes on.
//
// Each run first asks the authorizer for identity.ActionServerSweepSource on the
// installation. A run that is refused deletes nothing, writes a denied entry and returns
// an error that wraps identity.ErrDenied. A run also deletes nothing when the clocks do
// not agree, and it stops when a backup or a restore runs. Each run writes one entry
// with its counts, and each delete has an entry of its own in its namespace.
func (s *Sweeper) Sweep(ctx context.Context) (SweepResult, error) {
	res := SweepResult{
		Skipped: "", Principal: s.cfg.Principal.Subject, SnapshotIDs: []string{}, Snapshots: 0, Orphans: 0, Blobs: 0,
		Unknown: 0, Failed: 0, Truncated: false,
	}

	at := s.cfg.Now()

	if err := s.authorize(ctx); err != nil {
		res.Skipped = "denied: " + res.Principal + " may not " + string(identity.ActionServerSweepSource)
		if errors.Is(err, errUndecided) {
			res.Skipped = "denied: " + errUndecided.Error() + " for " + res.Principal
		}

		err = errors.Join(err, s.record(ctx, at, &res, audit.OutcomeDenied))

		return res, err
	}

	now, err := blob.SweepNow(ctx, s.cfg.Clock, at)
	if err != nil {
		res.Skipped = err.Error()

		err = s.record(ctx, at, &res, audit.OutcomeSuccess)

		return res, err
	}

	err = s.run(ctx, now, &res)
	if errors.Is(err, errSweepHeld) {
		res.Skipped = errSweepHeld.Error()
		err = nil
	}

	outcome := audit.OutcomeSuccess
	if err != nil {
		outcome = audit.OutcomeFailure
	}

	err = errors.Join(err, s.record(ctx, now, &res, outcome))

	return res, err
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

// run deletes what is older than the retention at now.
func (s *Sweeper) run(ctx context.Context, now time.Time, res *SweepResult) error {
	list, err := s.cfg.Namespaces.List(ctx)
	if err != nil {
		return fmt.Errorf("list the namespaces: %w", err)
	}

	before := now.Add(-Retention)

	if err := s.snapshots(ctx, now, before, list, res); err != nil {
		return err
	}

	for i := range list {
		if err := s.orphans(ctx, now, before, &list[i], res); err != nil {
			return err
		}
	}

	return nil
}

// snapshots deletes each snapshot that nothing used since before.
func (s *Sweeper) snapshots(
	ctx context.Context, now, before time.Time, list []namespace.Namespace, res *SweepResult,
) error {
	byID := make(map[namespace.ID]*namespace.Namespace, len(list))
	for i := range list {
		byID[list[i].ID] = &list[i]
	}

	for after := ""; ; {
		page, err := s.cfg.Store.Expired(ctx, before, after, sweepPage)
		if err != nil {
			return fmt.Errorf("read the old snapshots: %w", err)
		}

		for i := range page {
			// The next page starts after this snapshot, also when its delete fails.
			after = page[i].ID

			blobs, err := s.snapshot(ctx, now, before, byID[page[i].NamespaceID], page[i].ID)
			res.Blobs += blobs

			switch {
			case errors.Is(err, source.ErrConflict), errors.Is(err, source.ErrNotFound):
				// A job uses the snapshot again, or another run deleted it.
			case err != nil:
				if stop := s.failed(ctx, page[i].ID, err, res); stop != nil {
					return stop
				}
			default:
				res.Snapshots++
				res.add(page[i].ID)
			}
		}

		if len(page) < sweepPage {
			return nil
		}
	}
}

// failed counts the delete of id that ended with err. It returns the error of a run
// that must stop.
func (s *Sweeper) failed(ctx context.Context, id string, err error, res *SweepResult) error {
	if errors.Is(err, errSweepHeld) || errors.Is(err, maintenance.ErrInMaintenance) || ctx.Err() != nil {
		return err
	}

	res.Failed++

	s.cfg.Logger.WarnContext(ctx, "cannot delete old code of runner jobs, the next sweep tries again",
		slog.String("snapshot", id), slog.String("error", durable.ErrorClass(err)))

	return nil
}

// errNoNamespace reports a snapshot whose namespace is not in the list.
var errNoNamespace = errors.New("the namespace of the snapshot does not exist")

// snapshot deletes one snapshot and returns the number of deleted blobs. Each step can
// run again after a crash: Expired gives a snapshot that Retire ended until Delete
// removes its record.
func (s *Sweeper) snapshot(
	ctx context.Context, now, before time.Time, ns *namespace.Namespace, id string,
) (int, error) {
	if ns == nil {
		return 0, errNoNamespace
	}

	fence := namespace.Fence{Namespace: ns.Name, FailoverVersion: ns.FailoverVersion}

	// No job can start with the snapshot after this step.
	if err := s.cfg.Store.Retire(ctx, id, before, fence); err != nil {
		return 0, fmt.Errorf("retire the snapshot: %w", err)
	}

	n, err := s.blobs(ctx, ns, id)
	if err != nil {
		return n, err
	}

	// The entry comes before the delete of the record. A crash between the two gives a
	// second entry, and never a delete with no entry.
	reason := fmt.Sprintf("no job used the code of the snapshot for 7 days: %d blobs deleted", n)

	err = s.entry(ctx, now, fence, id, reason)
	if err != nil {
		return n, err
	}

	if err = s.cfg.Store.Delete(ctx, id, fence); err != nil {
		return n, fmt.Errorf("delete the record of the snapshot: %w", err)
	}

	return n, nil
}

// blobs deletes each blob in the directory of the snapshot id.
func (s *Sweeper) blobs(ctx context.Context, ns *namespace.Namespace, id string) (int, error) {
	n := 0

	err := s.cfg.Blobs.walk(ctx, ns.ID, id, func(key blob.Key, _ time.Time) error {
		if err := s.underLease(ctx, ns.ID, id, key); err != nil {
			return err
		}

		n++

		return nil
	})

	return n, err
}

// underLease deletes one blob while it holds a lease of the guard. A take of the lease
// fails while a backup or a restore runs. Each delete takes a new one, so a backup that
// starts keeps the blobs that are left.
func (s *Sweeper) underLease(ctx context.Context, ns namespace.ID, id string, key blob.Key) error {
	held, release, err := blobguard.HoldLease(ctx, s.cfg.Guard, ident.NewID("dlt-"), s.cfg.Now)
	if err != nil {
		s.cfg.OnDeleteWait.Count(err)

		return fmt.Errorf("%w: %w", errSweepHeld, err)
	}

	err = s.cfg.Blobs.remove(held, ns, id, key)

	if releaseErr := release(ctx); releaseErr != nil {
		s.cfg.Logger.WarnContext(ctx, "the lease of a blob delete was not released",
			slog.String("snapshot", id), slog.String("error", durable.ErrorClass(releaseErr)))
	}

	return err
}

// directory is what the walk of the blobs of a namespace knows about one directory.
type directory struct {
	id string
	// blobs is the number of its blobs, and newest the time of the newest one.
	blobs  int
	newest time.Time
	// unknown is the number of its blobs for which the store gives no time.
	unknown int
}

// add counts one more blob of the directory.
func (d *directory) add(modified time.Time) {
	d.blobs++

	if modified.IsZero() {
		d.unknown++
	}

	if modified.After(d.newest) {
		d.newest = modified
	}
}

// directories calls fn with each directory of a snapshot in the namespace ns. It
// returns the number of blobs whose key names no snapshot.
func (b *Blobs) directories(ctx context.Context, ns namespace.ID, fn func(directory) error) (int, error) {
	var (
		dir   directory
		other int
	)

	err := b.walk(ctx, ns, "", func(key blob.Key, modified time.Time) error {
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

			dir = directory{id: id, blobs: 0, newest: time.Time{}, unknown: 0}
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
func (s *Sweeper) orphans(
	ctx context.Context, now, before time.Time, ns *namespace.Namespace, res *SweepResult,
) error {
	other, err := s.cfg.Blobs.directories(ctx, ns.ID, func(dir directory) error {
		res.Unknown += dir.unknown

		if dir.unknown != 0 || !dir.newest.Before(before) {
			return nil
		}

		deleted, err := s.orphan(ctx, now, ns, dir)
		res.Blobs += deleted

		if err != nil {
			return s.failed(ctx, dir.id, err, res)
		}

		if deleted != 0 {
			res.Orphans++
			res.add(dir.id)
		}

		return nil
	})

	// The sweep deletes only the keys that it knows.
	res.Unknown += other

	return err
}

// orphan deletes the blobs of dir when no snapshot names it.
func (s *Sweeper) orphan(
	ctx context.Context, now time.Time, ns *namespace.Namespace, dir directory,
) (int, error) {
	exists, err := s.cfg.Store.Exists(ctx, dir.id)
	if err != nil {
		return 0, fmt.Errorf("read the record of the snapshot: %w", err)
	}

	if exists {
		return 0, nil
	}

	// The entry comes first: after the delete, nothing shows that the blobs existed. A
	// delete that fails gives a second entry in the next run.
	fence := namespace.Fence{Namespace: ns.Name, FailoverVersion: ns.FailoverVersion}
	reason := fmt.Sprintf("no snapshot names %d blobs that are older than 7 days: the server deletes them", dir.blobs)

	if err := s.entry(ctx, now, fence, dir.id, reason); err != nil {
		return 0, err
	}

	return s.blobs(ctx, ns, dir.id)
}

// entry writes the audit entry of the delete of the snapshot id.
func (s *Sweeper) entry(ctx context.Context, at time.Time, fence namespace.Fence, id, reason string) error {
	e := s.newEntry(ctx, at, fence.Namespace, audit.OutcomeSuccess, reason)
	e.Object = id

	if _, err := s.cfg.Audit.Append(ctx, fence, e); err != nil {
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

	if text := []rune(reason); len(text) > audit.MaxReasonLen {
		reason = string(text[:audit.MaxReasonLen])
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
