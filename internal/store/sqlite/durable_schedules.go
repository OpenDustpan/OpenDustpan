package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"opendustpan.org/opendustpan/internal/store/sqlite/internal/db"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
)

var _ durable.ScheduleStore = (*DurableOperations)(nil)

// EnsureSchedule implements durable.ScheduleStore. The write lock of the
// transaction orders concurrent calls.
func (o *DurableOperations) EnsureSchedule(
	ctx context.Context, spec durable.ScheduleSpec, by string,
) (durable.EnsuredSchedule, error) {
	s := o.store

	if err := spec.ValidateEnsure(by); err != nil {
		return durable.EnsuredSchedule{}, err
	}

	s.mu.RLock()
	defer s.mu.RUnlock()

	var ensured durable.EnsuredSchedule

	err := s.inMinimumTx(ctx, func(q *db.Queries) error {
		var ensureErr error

		ensured, ensureErr = ensureSchedule(ctx, q, spec, by)

		return ensureErr
	})
	if err != nil {
		return durable.EnsuredSchedule{}, err
	}

	return ensured, nil
}

// ensureSchedule creates the schedule of spec or sets its interval in the
// transaction of q, and appends the audit entry of a changed interval.
func ensureSchedule(
	ctx context.Context, q *db.Queries, spec durable.ScheduleSpec, by string,
) (durable.EnsuredSchedule, error) {
	var ensured durable.EnsuredSchedule

	now, err := storeNow(ctx, q)
	if err != nil {
		return ensured, err
	}

	interval := durationMs(spec.Interval)

	// A new schedule is due at once.
	created, err := q.InsertDurableSchedule(ctx, db.InsertDurableScheduleParams{
		Name: spec.Name, IntervalMs: interval, NextRunAtMs: now,
	})
	if err != nil {
		return ensured, fmt.Errorf("write durable schedule: %w", err)
	}

	if created == 0 {
		ensured.Replaced, err = setScheduleInterval(ctx, q, db.SetDurableScheduleIntervalParams{
			IntervalMs: interval, NowMs: now, Name: spec.Name,
		})
		if err != nil {
			return ensured, err
		}
	}

	ensured.Schedule, err = readSchedule(ctx, q, spec.Name, now)
	if err != nil || ensured.Replaced == 0 {
		return ensured, err
	}

	entry := audit.ScheduleIntervalEntry(ensured, by)
	if validErr := validServerEntry(entry); validErr != nil {
		return ensured, validErr
	}

	_, err = appendAuditEntry(ctx, q, entry)

	return ensured, err
}

// setScheduleInterval sets the interval of the schedule that set names. It
// answers the interval that it replaced, or 0 when the row held the same one.
func setScheduleInterval(
	ctx context.Context, q *db.Queries, set db.SetDurableScheduleIntervalParams,
) (time.Duration, error) {
	row, err := q.GetDurableSchedule(ctx, set.Name)
	if err != nil {
		return 0, fmt.Errorf("read durable schedule: %w", err)
	}

	if err = q.SetDurableScheduleInterval(ctx, set); err != nil {
		return 0, fmt.Errorf("write durable schedule: %w", err)
	}

	if row.IntervalMs == set.IntervalMs {
		return 0, nil
	}

	return time.Duration(row.IntervalMs) * time.Millisecond, nil
}

// GetSchedule implements durable.ScheduleStore.
func (o *DurableOperations) GetSchedule(ctx context.Context, name string) (durable.Schedule, error) {
	s := o.store

	s.mu.RLock()
	defer s.mu.RUnlock()

	var sc durable.Schedule

	err := s.inReadTx(ctx, func(q *db.Queries) error {
		now, err := storeNow(ctx, q)
		if err != nil {
			return err
		}

		sc, err = readSchedule(ctx, q, name, now)

		return err
	})
	if err != nil {
		return durable.Schedule{}, err
	}

	return sc, nil
}

// ClaimTick implements durable.ScheduleStore. It runs in one IMMEDIATE
// transaction: the conditional update that claims the tick and the start of
// its operation commit together. The update requires next_run_at_ms to be
// the value that the claim read, so it changes nothing after another claim.
func (o *DurableOperations) ClaimTick(ctx context.Context, spec durable.ScheduleSpec) (durable.Tick, error) {
	s := o.store

	if err := spec.Validate(); err != nil {
		return durable.Tick{}, err
	}

	s.mu.RLock()
	defer s.mu.RUnlock()

	var (
		tick    durable.Tick
		claimed bool
	)

	err := s.inMinimumTx(ctx, func(q *db.Queries) error {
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

	now, err := storeNow(ctx, q)
	if err != nil {
		return tick, false, err
	}

	row, err := q.GetDurableSchedule(ctx, spec.Name)
	if errors.Is(err, sql.ErrNoRows) {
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
		// Another claim moved the next run first. In an IMMEDIATE
		// transaction this cannot happen; the check keeps the rule.
		tick.Schedule = scheduleOf(row, now)

		return tick, false, nil
	}

	op, _, err := startDurable(ctx, q, durable.StartRequest{
		Key:     durable.TickKey(spec.Name, time.UnixMilli(row.NextRunAtMs)),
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
	if errors.Is(err, sql.ErrNoRows) {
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
		last = time.UnixMilli(row.LastClaimedAtMs.Int64).UTC()
	}

	return durable.Schedule{
		Name:          row.Name,
		Interval:      time.Duration(row.IntervalMs) * time.Millisecond,
		NextRunAt:     time.UnixMilli(row.NextRunAtMs).UTC(),
		LastClaimedAt: last,
		Now:           time.UnixMilli(now).UTC(),
	}
}
