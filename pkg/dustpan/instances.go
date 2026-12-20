package dustpan

import (
	"context"
	"fmt"
	"log/slog"
	"sync/atomic"
	"time"

	"opendustpan.org/opendustpan/internal/instance"
	"opendustpan.org/opendustpan/pkg/installation"
)

// instanceStopWait bounds the delete of the instance version row at a clean
// stop. The delete runs after the context of Run ended, so it has a deadline
// of its own: a database that does not answer must not hold the stop.
const instanceStopWait = 5 * time.Second

// WithInstanceStore sets the store that keeps the instance version rows. With
// it, Start writes one row for this process with its instance ID, its binary
// version (WithVersion) and its start time, and Run deletes the row when it
// returns at a clean stop. The installation API lists the rows and lets an
// administrator delete the row of a process that died. Without it, the server
// writes no row and the instance routes answer 501.
//
// The row is not a liveness lease: nothing renews it, and nothing reads it to
// decide that an instance is live. A process that dies leaves its row.
func WithInstanceStore(store installation.InstanceStore) Option {
	return func(o *settings) { o.instanceStore = store }
}

// WithInstanceName sets a stable name for this server process. The version
// row of the process then uses the name in place of the instance ID, so a
// process that starts again with the same name after a crash replaces its own
// row: no stale row blocks a later contract migration. The leases and the
// claims of the process keep the instance ID of each start (WithInstanceID),
// so a name never makes two processes share a lease.
//
// Two live processes must not share a name: the start of one replaces the row
// of the other, and its clean stop deletes it. Give each process its own name,
// for example its pod name. An empty name means the instance ID. NewServer
// answers ErrInvalidOption for a name that instance.CheckName refuses.
func WithInstanceName(name string) Option {
	return func(o *settings) { o.instanceName = name }
}

// checkInstanceName refuses an instance name that is not allowed. An empty
// name is valid: the version row then uses the instance ID.
//
// Defense in depth: the serve command checks the flag, and the store checks
// the row ID too; this check stays so that a program that embeds the server
// cannot skip the allowlist.
func checkInstanceName(name string) error {
	if name == "" {
		return nil
	}

	if err := instance.CheckName(name); err != nil {
		return fmt.Errorf("%w: WithInstanceName: %w", ErrInvalidOption, err)
	}

	return nil
}

// instanceState is the version row of this server process and the store that
// keeps it. The store is nil for a server that writes no row.
type instanceState struct {
	store installation.InstanceStore
	// id and version are the fields of the row. The ID is the instance name
	// when the program sets one, else the instance ID of the server, else a
	// new instance ID.
	id string
	// named is true when id is an instance name, so a row of an earlier
	// start can hold it.
	named   bool
	version string
	// registered is true from the write of the row to its delete, so the
	// stop deletes a row that this process wrote and no other.
	registered *atomic.Bool
}

// newInstanceState returns the row that the server writes for itself. An empty
// version is a dev build, as in the backup manifest.
func newInstanceState(cfg *settings) instanceState {
	id, named := cfg.instanceName, cfg.instanceName != ""
	if !named {
		id = cfg.instanceID
	}

	if id == "" {
		id = instance.NewID()
	}

	version := cfg.version
	if version == "" {
		version = "dev"
	}

	return instanceState{store: cfg.instanceStore, id: id, version: version, named: named, registered: &atomic.Bool{}}
}

// registerInstance writes the version row of this process. It is a start-up
// step that follows the claim of the installation kind, so a database of
// another kind gets no row. A row that cannot be written stops the start: an
// instance that the contract-migration check cannot see could let a migration
// run under it.
func (s *Server) registerInstance(ctx context.Context) error {
	if s.instances.store == nil {
		return nil
	}

	row := installation.Instance{
		StartedAt:     s.now().UTC(),
		ID:            s.instances.id,
		BinaryVersion: s.instances.version,
	}

	s.reportReplacedRow(ctx)

	if err := s.instances.store.RegisterInstance(ctx, row); err != nil {
		return fmt.Errorf("write instance version row: %w", err)
	}

	s.instances.registered.Store(true)

	s.logger.InfoContext(ctx, "instance version row written",
		slog.String("instance_id", row.ID), slog.String("binary_version", row.BinaryVersion))

	return nil
}

// reportReplacedRow logs the row that the write of the version row replaces:
// the row of an earlier start with the same instance name. A restart after a
// crash replaces its own row so. When another live process uses the same name,
// the line names the start time and the version of that row, so the operator
// can find the conflict. The report reads the rows outside the write, so it is
// a report only, never a check. A failed read only logs: the write that follows
// still stops the start when the database fails.
func (s *Server) reportReplacedRow(ctx context.Context) {
	if !s.instances.named {
		return
	}

	rows, err := s.instances.store.ListInstances(ctx)
	if err != nil {
		s.logger.WarnContext(ctx, "instance version rows not read before the write",
			slog.String("instance_id", s.instances.id), slog.String("reason", err.Error()))

		return
	}

	for _, r := range rows {
		if r.ID != s.instances.id {
			continue
		}

		s.logger.InfoContext(ctx, "instance version row of an earlier start with the same instance name replaced",
			slog.String("instance_id", r.ID), slog.String("binary_version", r.BinaryVersion),
			slog.Time("started_at", r.StartedAt))
	}
}

// unregisterInstance deletes the version row of this process at a clean stop.
// A failed delete only logs: the process stops anyway, and an administrator
// can delete the row with DELETE /api/server/instances/{id}.
func (s *Server) unregisterInstance(ctx context.Context) {
	if s.instances.store == nil || !s.instances.registered.Swap(false) {
		return
	}

	stopCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), instanceStopWait)
	defer cancel()

	if err := s.instances.store.UnregisterInstance(stopCtx, s.instances.id); err != nil {
		s.logger.WarnContext(ctx, "instance version row not deleted at stop",
			slog.String("instance_id", s.instances.id), slog.String("reason", err.Error()))

		return
	}

	s.logger.InfoContext(ctx, "instance version row deleted at stop", slog.String("instance_id", s.instances.id))
}

// minimumChecker is the check of the binary version against the minimum
// binary version of the live schema. Both SQL adapters meet it.
type minimumChecker = installation.MinimumChecker

// errNoMinimumCheck reports a store that cannot check the binary minimum.
var errNoMinimumCheck = fmt.Errorf("the namespace store has no check of the binary minimum "+
	"(installation.MinimumChecker): %w", ErrMissingOption)

// restoreMinimumAdmit returns the start check of a restore: it refuses a
// restore on a binary below the minimum binary version of the live schema. The
// swap checks the minimum again in its own transaction. A store without the
// check returns errNoMinimumCheck, so the server does not start.
func restoreMinimumAdmit(store any) (func(context.Context) error, error) {
	// Defense in depth: the restore service checks that the store is a
	// backup.RestoreLive, which holds the check. This check stays so that a
	// new caller cannot skip the minimum.
	checker, ok := store.(minimumChecker)
	if !ok || checker == nil {
		return nil, errNoMinimumCheck
	}

	return func(ctx context.Context) error {
		if err := checker.CheckBinaryMinimum(ctx); err != nil {
			return fmt.Errorf("restore start: %w", err)
		}

		return nil
	}, nil
}

// admitBoth returns the check that passes only when first and second pass. A
// nil check admits.
func admitBoth(first, second func(context.Context) error) func(context.Context) error {
	if first == nil {
		return second
	}

	if second == nil {
		return first
	}

	return func(ctx context.Context) error {
		if err := first(ctx); err != nil {
			return err
		}

		return second(ctx)
	}
}
