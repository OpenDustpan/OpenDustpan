package durable

import (
	"context"
	"fmt"
	"log/slog"
	"time"
	"unicode/utf8"

	"opendustpan.org/opendustpan/internal/ident"
)

// maxInstanceIDBytes is the length limit of the instance ID that EnsureSchedule
// takes. The IDs of the server are shorter.
const maxInstanceIDBytes = 128

// ScheduleSpec defines a periodic job: every Interval, one instance starts
// one operation of Kind at Version with Input.
type ScheduleSpec struct {
	Name     string
	Kind     Kind
	Version  int
	Interval time.Duration
	Input    []byte
}

// Validate returns ErrInvalid when spec has an empty name or kind, a
// negative version or an interval below one millisecond. The stores keep
// milliseconds, so a shorter interval would round to 0.
func (spec ScheduleSpec) Validate() error {
	if spec.Name == "" || spec.Kind == "" || spec.Version < 0 || spec.Interval < time.Millisecond {
		return fmt.Errorf("%w: schedule %q needs a name, a kind, a version of 0 or more and an interval of 1 ms "+
			"or more", ErrInvalid, spec.Name)
	}

	return nil
}

// ValidateEnsure returns ErrInvalid when spec fails Validate or by, the
// instance that ensures the schedule, is not a possible instance ID: it is
// empty, is longer than 128 bytes, is not valid UTF-8, or holds a control
// character or another hidden character. The audit entry and the log hold by.
func (spec ScheduleSpec) ValidateEnsure(by string) error {
	if err := spec.Validate(); err != nil {
		return err
	}

	if by == "" {
		return fmt.Errorf("%w: ensure schedule %q needs the ID of the instance", ErrInvalid, spec.Name)
	}

	// The error does not hold by, because by can hold a line feed.
	if len(by) > maxInstanceIDBytes || !utf8.ValidString(by) || ident.HasHidden(by) {
		return fmt.Errorf("%w: ensure schedule %q: the ID of the instance must have at most %d bytes of valid UTF-8, "+
			"with no control character and no hidden character", ErrInvalid, spec.Name, maxInstanceIDBytes)
	}

	return nil
}

// Schedule is the stored state of a schedule. NextRunAt and Now are on the
// clock of the store, so their difference is the wait until the next tick.
type Schedule struct {
	Name     string
	Interval time.Duration
	// NextRunAt is the time from which the next tick is due.
	NextRunAt time.Time
	// LastClaimedAt is the time of the last tick that an instance claimed,
	// or the zero time.
	LastClaimedAt time.Time
	// Now is the clock of the store when it read the schedule.
	Now time.Time
}

// Wait returns the time until the next tick is due, or 0 when it is due.
func (s Schedule) Wait() time.Duration {
	return max(s.NextRunAt.Sub(s.Now), 0)
}

// EnsuredSchedule is the result of EnsureSchedule: the schedule after the
// call, and the stored interval that the call replaced.
type EnsuredSchedule struct {
	Schedule Schedule
	// Replaced is the interval that the store held before the call, or 0 when
	// the call created the schedule or found the interval of the spec.
	Replaced time.Duration
}

// Tick is the result of a claim of a schedule: the operation that the claim
// started, and the schedule after the claim.
type Tick struct {
	Operation Operation
	Schedule  Schedule
}

// TickKey returns the start key of the operation of the tick of the schedule
// called name that was due at dueAt. Two claims of one tick give one key.
func TickKey(name string, dueAt time.Time) string {
	return fmt.Sprintf("schedule:%s@%d", name, dueAt.UnixMilli())
}

// ScheduleStore is the persistence port for schedules. A store adapter that
// implements Store implements it too, in its own SQL, and runs the suite
// durabletest.RunSchedules. Every time comes from the clock of the store.
type ScheduleStore interface {
	// EnsureSchedule creates the schedule of spec, due at once, when it does
	// not exist. When it exists, it keeps NextRunAt, and sets the interval of
	// spec. A shorter interval moves NextRunAt to now plus the interval when
	// that is earlier. by is the instance that calls.
	//
	// When the call replaces an interval with another one, it writes one audit
	// entry in the installation scope, in the same transaction, and answers
	// the old interval. Of several concurrent calls
	// with one new interval, exactly one replaces the old one. The store
	// compares whole milliseconds, rounded up. It returns ErrInvalid for a spec
	// or a by that fails ValidateEnsure.
	EnsureSchedule(ctx context.Context, spec ScheduleSpec, by string) (EnsuredSchedule, error)

	// GetSchedule returns the schedule called name, or ErrNotFound.
	GetSchedule(ctx context.Context, name string) (Schedule, error)

	// ClaimTick claims the tick of the schedule of spec when it is due, and
	// starts its operation, in one transaction. One conditional update
	// claims the tick: it requires NextRunAt to be now or earlier, and sets
	// NextRunAt to now plus the stored interval and LastClaimedAt to now.
	// The stored interval is the one of the last EnsureSchedule, not
	// spec.Interval. So the
	// ticks that no instance ran collapse into one, and of several
	// concurrent claims at most one succeeds. The operation has the key
	// TickKey(spec.Name, the NextRunAt before the claim), and spec.Kind,
	// spec.Version and spec.Input, with the rules of Store.Start. It returns
	// ErrNoWork when the tick is not due, and then the Tick holds the
	// schedule, so that the caller can wait Schedule.Wait(); ErrNotFound for
	// a schedule that does not exist, and ErrInvalid for a spec that fails
	// Validate.
	ClaimTick(ctx context.Context, spec ScheduleSpec) (Tick, error)
}

// Ensure ensures the schedule of spec in store for the instance by, and logs a
// warning when the call replaced another interval. Each start of a server
// ensures its schedules through this function, so that no start changes an
// interval without a line in its log.
func Ensure(ctx context.Context, store ScheduleStore, spec ScheduleSpec, by string, log *slog.Logger) error {
	ensured, err := store.EnsureSchedule(ctx, spec, by)
	if err != nil {
		return fmt.Errorf("ensure schedule %q: %w", spec.Name, err)
	}

	if ensured.Replaced == 0 {
		return nil
	}

	log.WarnContext(ctx, "this start changed the interval of a schedule for all instances",
		slog.String("schedule", spec.Name),
		slog.String("old_interval", ensured.Replaced.String()),
		slog.String("new_interval", ensured.Schedule.Interval.String()),
		slog.String("instance_id", by))

	return nil
}
