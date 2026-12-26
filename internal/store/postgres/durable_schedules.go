package postgres

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
)

var _ durable.ScheduleStore = (*DurableOperations)(nil)

// EnsureSchedule implements durable.ScheduleStore. The transaction takes the
// lock of the audit scope @server first, as each writer of an entry of that
// scope does, and then the row of the schedule.
func (d *DurableOperations) EnsureSchedule(
	ctx context.Context, spec durable.ScheduleSpec, by string,
) (durable.EnsuredSchedule, error) {
	if err := spec.ValidateEnsure(by); err != nil {
		return durable.EnsuredSchedule{}, err
	}

	var ensured durable.EnsuredSchedule

	err := runServerAuditTx(ctx, d.store.inMinimumTx, func(tx serverAuditTx) error {
		var ensureErr error

		ensured, ensureErr = ensureSchedule(ctx, tx, spec, by)

		return ensureErr
	})
	if err != nil {
		return durable.EnsuredSchedule{}, err
	}

	return ensured, nil
}

// ensureSchedule creates the schedule of spec or sets its interval in tx, and
// appends the audit entry of a changed interval.
func ensureSchedule(
	ctx context.Context, tx serverAuditTx, spec durable.ScheduleSpec, by string,
) (durable.EnsuredSchedule, error) {
	var ensured durable.EnsuredSchedule

	now, err := tx.q.DatabaseNowMs(ctx)
	if err != nil {
		return ensured, fmt.Errorf("read the database clock: %w", err)
	}

	interval := scheduleMs(spec.Interval)

	created, err := tx.q.InsertDurableSchedule(ctx, db.InsertDurableScheduleParams{
		Name: spec.Name, IntervalMs: interval, NowMs: now,
	})
	if err != nil {
		return ensured, fmt.Errorf("write durable schedule: %w", err)
	}

	if created == 0 {
		ensured.Replaced, err = setScheduleInterval(ctx, tx, db.SetDurableScheduleIntervalParams{
			IntervalMs: interval, NowMs: now, Name: spec.Name,
		})
		if err != nil {
			return ensured, err
		}
	}

	ensured.Schedule, err = readSchedule(ctx, tx.q, spec.Name, now)
	if err != nil || ensured.Replaced == 0 {
		return ensured, err
	}

	_, err = appendServerEntry(ctx, tx, audit.ScheduleIntervalEntry(ensured, by))

	return ensured, err
}

// setScheduleInterval sets the interval of the schedule that set names. It
// answers the interval that it replaced, or 0 when the row held the same one.
func setScheduleInterval(
	ctx context.Context, tx serverAuditTx, set db.SetDurableScheduleIntervalParams,
) (time.Duration, error) {
	row, err := tx.q.LockDurableSchedule(ctx, set.Name)
	if err != nil {
		return 0, fmt.Errorf("lock durable schedule: %w", err)
	}

	if err = tx.q.SetDurableScheduleInterval(ctx, set); err != nil {
		return 0, fmt.Errorf("write durable schedule: %w", err)
	}

	if row.IntervalMs == set.IntervalMs {
		return 0, nil
	}

	return time.Duration(row.IntervalMs) * time.Millisecond, nil
}

// GetSchedule implements durable.ScheduleStore.
func (d *DurableOperations) GetSchedule(ctx context.Context, name string) (durable.Schedule, error) {
	var sc durable.Schedule

	err := d.store.inSnapshotTx(ctx, func(q *db.Queries) error {
		now, err := q.DatabaseNowMs(ctx)
		if err != nil {
			return fmt.Errorf("read the database clock: %w", err)
		}

		sc, err = readSchedule(ctx, q, name, now)

		return err
	})
	if err != nil {
		return durable.Schedule{}, err
	}

	return sc, nil
}

// ClaimTick implements durable.ScheduleStore. One transaction claims the
// tick and starts its operation: the conditional update requires
// next_run_at_ms to be the value that the claim read, so of several
// concurrent claims at most one succeeds.
func (d *DurableOperations) ClaimTick(ctx context.Context, spec durable.ScheduleSpec) (durable.Tick, error) {
	if err := spec.Validate(); err != nil {
		return durable.Tick{}, err
	}

	var (
		tick    durable.Tick
		claimed bool
	)

	err := d.store.inMinimumTx(ctx, func(q *db.Queries) error {
		var claimErr error

		tick, claimed, claimErr = claimTick(ctx, q, spec)

		return claimErr
	})
	if err != nil {
		return durable.Tick{}, err
	}

	if !claimed {
		return tick, durable.ErrNoWork
	}

	return tick, nil
}

// claimTick claims the tick of spec when it is due, and starts its
// operation, in the transaction of q. It reports false, with the schedule,
// when the tick is not due.
func claimTick(ctx context.Context, q *db.Queries, spec durable.ScheduleSpec) (durable.Tick, bool, error) {
	var tick durable.Tick

	now, err := q.DatabaseNowMs(ctx)
	if err != nil {
		return tick, false, fmt.Errorf("read the database clock: %w", err)
	}

	row, err := q.GetDurableSchedule(ctx, spec.Name)
	if errors.Is(err, pgx.ErrNoRows) {
		return tick, false, durable.ErrNotFound
	}

	if err != nil {
		return tick, false, fmt.Errorf("read durable schedule: %w", err)
	}

	if row.NextRunAtMs > now {
		tick.Schedule = scheduleOf(row, now)

		return tick, false, nil
	}

	n, err := q.ClaimDurableScheduleTick(ctx, db.ClaimDurableScheduleTickParams{
		NowMs: now, Name: spec.Name, DueAtMs: row.NextRunAtMs,
	})
	if err != nil {
		return tick, false, fmt.Errorf("claim durable schedule tick: %w", err)
	}

	if n == 0 {
		// Another claim moved the next run first.
		tick.Schedule = scheduleOf(row, now)

		return tick, false, nil
	}

	op, _, err := startOperation(ctx, q, durable.StartRequest{
		Key:     durable.TickKey(spec.Name, codec.FromMillis(row.NextRunAtMs)),
		Kind:    spec.Kind,
		Version: spec.Version,
		Input:   spec.Input,
	})
	if err != nil {
		return tick, false, err
	}

	sc, err := readSchedule(ctx, q, spec.Name, now)
	if err != nil {
		return tick, false, err
	}

	return durable.Tick{Operation: op, Schedule: sc}, true, nil
}

// readSchedule reads the schedule called name at the store time now.
func readSchedule(ctx context.Context, q *db.Queries, name string, now int64) (durable.Schedule, error) {
	row, err := q.GetDurableSchedule(ctx, name)
	if errors.Is(err, pgx.ErrNoRows) {
		return durable.Schedule{}, durable.ErrNotFound
	}

	if err != nil {
		return durable.Schedule{}, fmt.Errorf("read durable schedule: %w", err)
	}

	return scheduleOf(row, now), nil
}

// scheduleOf turns a row into a schedule at the store time now.
func scheduleOf(row db.DurableSchedule, now int64) durable.Schedule {
	var last time.Time
	if row.LastClaimedAtMs.Valid {
		last = codec.FromMillis(row.LastClaimedAtMs.Int64)
	}

	return durable.Schedule{
		Name:          row.Name,
		Interval:      time.Duration(row.IntervalMs) * time.Millisecond,
		NextRunAt:     codec.FromMillis(row.NextRunAtMs),
		LastClaimedAt: last,
		Now:           codec.FromMillis(now),
	}
}

// scheduleMs returns d in whole milliseconds, rounded up, so a positive
// duration below one millisecond is not 0.
func scheduleMs(d time.Duration) int64 {
	if d <= 0 {
		return 0
	}

	return int64((d + time.Millisecond - 1) / time.Millisecond)
}
