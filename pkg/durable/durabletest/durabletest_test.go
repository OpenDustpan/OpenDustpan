// Tests for the conformance suite. TestMemStore runs the whole suite against
// a reference store in memory, so the cases themselves run on each change.
// The sensitivity tests run one case in a child process against a store that
// breaks one rule, and check that the case fails. The child re-executes the
// same test with durabletestFake set, so the real case code does the
// checking.
package durabletest_test

import (
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/testchild"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/durable/durabletest"
)

// durabletestFake selects the broken rule of the store that the child
// process serves to the suite.
const durabletestFake = "OPENDUSTPAN_TEST_DURABLETEST_FAKE"

func TestMemStore(t *testing.T) {
	t.Parallel()

	durabletest.Run(t, func(t *testing.T) durabletest.Harness {
		t.Helper()

		return durabletest.NewMem().Harness()
	})
}

// TestMemRestartEndsTheAvoidance proves that an owner that the run before avoided can
// claim the operation after Restart.
func TestMemRestartEndsTheAvoidance(t *testing.T) {
	t.Parallel()

	const kind durable.Kind = "job.runner.restart"

	mem := durabletest.NewMem()
	store := mem.Store()

	_, _, err := store.Start(t.Context(), durable.StartRequest{Key: "restart/0", Kind: kind, Version: 1, Input: nil})
	if err != nil {
		t.Fatalf("Start = %v", err)
	}

	claim := func(owner string) durable.Claim {
		t.Helper()

		op, err := store.Claim(t.Context(), durable.ClaimRequest{
			Owner: owner, Kinds: []durable.Kind{kind}, MaxVersions: nil, Lease: time.Hour, TakeCanceled: false,
		})
		if err != nil {
			t.Fatalf("Claim of %s = %v", owner, err)
		}

		return op.Claim
	}

	avoid := durable.Avoidance{Owners: []string{"runner-1"}, For: time.Hour}
	if err := store.ReleaseAvoiding(t.Context(), claim("runner-1"), avoid); err != nil {
		t.Fatalf("ReleaseAvoiding = %v", err)
	}

	done := claim("runner-2")
	if err := errors.Join(store.Complete(t.Context(), done), mem.Restart(done.Operation, done.Token)); err != nil {
		t.Fatalf("complete and restart = %v", err)
	}

	claim("runner-1")
}

func TestMemSchedules(t *testing.T) {
	t.Parallel()

	durabletest.RunSchedules(t, func(t *testing.T) durabletest.ScheduleHarness {
		t.Helper()

		return durabletest.NewMem().ScheduleHarness()
	})
}

func TestMemHeartbeats(t *testing.T) {
	t.Parallel()

	durabletest.RunHeartbeats(t, func(t *testing.T) durabletest.HeartbeatHarness {
		t.Helper()

		return durabletest.NewMem().HeartbeatHarness()
	})
}

// TestMemAtTakesTimesFromItsClock proves that a store from NewMemAt stamps
// and checks each time with its injected clock: a retry waits until a move of
// that clock passes the delay.
func TestMemAtTakesTimesFromItsClock(t *testing.T) {
	t.Parallel()

	at := time.Date(2026, time.March, 4, 5, 6, 7, 0, time.UTC)
	store := durabletest.NewMemAt(func() time.Time { return at }).Store()
	ctx := t.Context()
	req := durable.ClaimRequest{
		Owner: "a", Kinds: []durable.Kind{"k"}, MaxVersions: nil, Lease: time.Minute,
		TakeCanceled: false,
	}

	op, _, err := store.Start(ctx, durable.StartRequest{Key: "op", Kind: "k", Version: 0, Input: nil})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}

	if !op.CreatedAt.Equal(at) {
		t.Fatalf("CreatedAt = %v, want the injected time %v", op.CreatedAt, at)
	}

	held, err := store.Claim(ctx, req)
	if err != nil {
		t.Fatalf("Claim: %v", err)
	}

	err = store.Fail(ctx, held.Claim, durable.Failure{Message: "timeout", Final: false, RetryAfter: time.Hour})
	if err != nil {
		t.Fatalf("Fail with a retry: %v", err)
	}

	if _, err := store.Claim(ctx, req); !errors.Is(err, durable.ErrNoWork) {
		t.Fatalf("Claim before the clock passes the retry delay: error = %v, want ErrNoWork", err)
	}

	at = at.Add(time.Hour)

	if _, err := store.Claim(ctx, req); err != nil {
		t.Fatalf("Claim after the clock passes the retry delay: %v", err)
	}
}

// TestMemBeatPrunesStaleOwners proves that a beat deletes the beats that are
// older than the retention time, and keeps the others.
func TestMemBeatPrunesStaleOwners(t *testing.T) {
	t.Parallel()

	m := durabletest.NewMem()
	m.OldBeat("dead", durable.HeartbeatRetention+time.Minute)
	m.OldBeat("alive", durable.HeartbeatRetention-time.Minute)

	if err := m.HeartbeatHarness().Open(t, 0).Beat(t.Context(), "new", time.Minute); err != nil {
		t.Fatalf("Beat: %v", err)
	}

	if got := m.BeatOwners(); !slices.Equal(got, []string{"alive", "new"}) {
		t.Errorf("owners after a beat = %q, want [alive new]", got)
	}
}

// TestHeartbeatSuiteSensitivity runs, for each broken store, the heartbeat
// case that must catch it, and checks that this case fails.
func TestHeartbeatSuiteSensitivity(t *testing.T) {
	t.Parallel()

	if rule := os.Getenv(durabletestFake); rule != "" {
		durabletest.RunHeartbeats(t, func(t *testing.T) durabletest.HeartbeatHarness {
			t.Helper()

			return durabletest.BrokenHeartbeatHarness(rule)
		})

		return
	}

	for rule, catcher := range map[string]string{
		durabletest.BreakClock:     "an_instance_clock_ahead_or_behind_cannot_move_a_beat",
		durabletest.BreakBeatEqual: "a_beat_at_the_time_of_an_expiry_does_not_take_the_expiry_back",
	} {
		t.Run(rule, func(t *testing.T) {
			t.Parallel()

			out := runSuiteCaseAgainstFake(t, "TestHeartbeatSuiteSensitivity", rule, catcher)

			if !strings.Contains(out, "--- FAIL: TestHeartbeatSuiteSensitivity/"+catcher+" ") {
				t.Fatalf("the case %s did not fail against the store that breaks %q:\n%s", catcher, rule, out)
			}
		})
	}
}

// TestScheduleSuiteSensitivity runs, for each broken store, the schedule
// case that must catch it, and checks that this case fails.
func TestScheduleSuiteSensitivity(t *testing.T) {
	t.Parallel()

	if rule := os.Getenv(durabletestFake); rule != "" {
		durabletest.RunSchedules(t, func(t *testing.T) durabletest.ScheduleHarness {
			t.Helper()

			return durabletest.BrokenScheduleHarness(rule)
		})

		return
	}

	cases := []struct {
		rule, catcher string
	}{
		{durabletest.BreakTickBacklog, "missed_ticks_collapse_into_one_run"},
		{durabletest.BreakClock, "an_instance_clock_ahead_cannot_claim_a_tick_early"},
		{durabletest.BreakNoSchedule, "an_instance_clock_ahead_cannot_claim_a_tick_early"},
		{durabletest.BreakSilent, "a_changed_interval_gives_one_entry_with_both_intervals"},
		{durabletest.BreakNoSchedule, "a_new_schedule_is_due_at_once_and_ensure_keeps_its_next_run"},
	}

	for _, tc := range cases {
		t.Run(tc.rule+"/"+tc.catcher, func(t *testing.T) {
			t.Parallel()

			out := runSuiteCaseAgainstFake(t, "TestScheduleSuiteSensitivity", tc.rule, tc.catcher)

			if !strings.Contains(out, "--- FAIL: TestScheduleSuiteSensitivity/"+tc.catcher+" ") {
				t.Fatalf("the case %s did not fail against the store that breaks %q:\n%s", tc.catcher, tc.rule, out)
			}
		})
	}
}

// TestSuiteSensitivity runs, for each broken store, the case that must
// catch it, and checks that this case fails.
func TestSuiteSensitivity(t *testing.T) {
	t.Parallel()

	if rule := os.Getenv(durabletestFake); rule != "" {
		durabletest.Run(t, func(t *testing.T) durabletest.Harness {
			t.Helper()

			return durabletest.BrokenHarness(rule)
		})

		return
	}

	cases := []struct {
		rule, catcher string
	}{
		{durabletest.BreakToken, "a_replaced_claim_cannot_write"},
		{durabletest.BreakExpiry, "an_expired_claim_cannot_write"},
		{durabletest.BreakEndExpiry, "an_expired_claim_cannot_write"},
		{durabletest.BreakTakeoverSteps, "a_recorded_step_stays_done_after_a_takeover"},
		{durabletest.BreakClock, "an_instance_clock_ahead_or_behind_cannot_move_a_claim"},
		{durabletest.BreakTokenStays, "another_instance_claims_an_expired_operation_with_a_new_token"},
		{durabletest.BreakLive, "a_live_claim_blocks_another_claim"},
		{durabletest.BreakTxStart, "a_claim_that_expires_inside_a_step_transaction_cannot_write"},
		{durabletest.BreakExpiryCount, "only_a_takeover_of_an_expired_claim_counts_an_expiry"},
		{durabletest.BreakGapCount, "an_expiry_does_not_count_when_its_holder_beat_after_it"},
		{durabletest.BreakBeatBefore, "an_expiry_counts_when_its_holder_beat_only_before_it"},
		{durabletest.BreakBeatOwner, "an_expiry_counts_when_only_another_owner_beat_after_it"},
		{durabletest.BreakRecheck, "a_second_check_takes_back_an_expiry_whose_holder_beat_after_the_takeover"},
		{durabletest.BreakRecheckBefore, "a_second_check_keeps_the_expiry_of_a_holder_that_beat_only_before_it"},
		{durabletest.BreakLivingCount, "a_runner_ends_an_operation_at_20_living_expiries"},
		{durabletest.BreakLivingEnd, "the_record_of_a_failure_keeps_the_living_expiries"},
		{durabletest.BreakLivingReset, "a_recorded_step_sets_the_living_expiries_to_0"},
		{durabletest.BreakLivingDead, "a_stopped_holder_does_not_change_the_living_expiries"},
		{durabletest.BreakRecheckLiving, "a_second_check_adds_a_living_expiry_of_the_open_step_only"},
		{durabletest.BreakMaxVersions, "a_claim_skips_a_version_above_its_limit"},
		{durabletest.BreakAvoid, "an_avoided_owner_does_not_get_the_operation,_and_another_owner_does"},
	}

	for _, tc := range cases {
		t.Run(tc.rule, func(t *testing.T) {
			t.Parallel()

			out := runSuiteCaseAgainstFake(t, "TestSuiteSensitivity", tc.rule, tc.catcher)

			if !strings.Contains(out, "--- FAIL: TestSuiteSensitivity/"+tc.catcher+" ") {
				t.Fatalf("the case %s did not fail against the store that breaks %q:\n%s", tc.catcher, tc.rule, out)
			}
		})
	}
}

// runSuiteCaseAgainstFake runs the case catcher of the test top in a child
// process against the store that breaks rule, and returns the output of the
// child.
func runSuiteCaseAgainstFake(t *testing.T, top, rule, catcher string) string {
	t.Helper()

	out, err := testchild.Run(t, "^"+top+"$/^"+catcher+"$", durabletestFake+"="+rule)
	if err == nil {
		t.Fatalf("the case %s passed against the store that breaks %q, want failure:\n%s", catcher, rule, out)
	}

	return out
}
