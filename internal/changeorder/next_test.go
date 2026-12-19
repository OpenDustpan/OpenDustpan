package changeorder_test

import (
	"fmt"
	"testing"

	"opendustpan.org/opendustpan/internal/changeorder"
)

// adrTable is the table of transitions, written out row by row from the
// architecture decision, apart from the code. Each pair that it does not
// hold is refused.
func adrTable() map[string]string {
	return map[string]string{
		"planning/plans-ready":       "in-review",
		"planning/plan-failed":       "plan-failed",
		"planning/attach":            "planning",
		"plan-failed/attach":         "planning",
		"in-review/attach":           "planning",
		"in-review/requirements-met": "approved",
		"approved/thread-opened":     "in-review",
		"approved/signature-void":    "in-review",

		"planning/thread-opened":          "planning",
		"plan-failed/thread-opened":       "plan-failed",
		"in-review/thread-opened":         "in-review",
		"applying/thread-opened":          "applying",
		"partially-applied/thread-opened": "partially-applied",

		"in-review/signature-void":          "in-review",
		"approved/attach":                   "planning",
		"approved/apply":                    "applying",
		"applying/jobs-ended-all-succeeded": "applied",
		"applying/jobs-ended-some-failed":   "partially-applied",
		"partially-applied/attach":          "planning",

		"planning/reject-and-close":          "closed",
		"plan-failed/reject-and-close":       "closed",
		"in-review/reject-and-close":         "closed",
		"approved/reject-and-close":          "closed",
		"partially-applied/reject-and-close": "closed",

		"planning/close":          "closed",
		"plan-failed/close":       "closed",
		"in-review/close":         "closed",
		"approved/close":          "closed",
		"partially-applied/close": "closed",

		"planning/expire":          "expired",
		"plan-failed/expire":       "expired",
		"in-review/expire":         "expired",
		"approved/expire":          "expired",
		"partially-applied/expire": "expired",
	}
}

func allStates() []string {
	return []string{
		"planning", "plan-failed", "in-review", "approved", "applying",
		"partially-applied", "applied", "closed", "expired",
	}
}

func allEvents() []string {
	return []string{
		"plans-ready", "plan-failed", "attach", "requirements-met", "thread-opened", "signature-void",
		"apply", "jobs-ended-all-succeeded", "jobs-ended-some-failed", "reject-and-close", "close", "expire",
	}
}

// TestNextTable checks each of the 108 pairs of state and event against the
// table of the decision.
func TestNextTable(t *testing.T) {
	t.Parallel()

	if len(changeorder.States()) != len(allStates()) || len(changeorder.Events()) != len(allEvents()) {
		t.Fatalf("the code has %d states and %d events, the decision %d and %d",
			len(changeorder.States()), len(changeorder.Events()), len(allStates()), len(allEvents()))
	}

	pairs := 0

	for _, from := range allStates() {
		for _, ev := range allEvents() {
			pairs++

			t.Run(from+"/"+ev, func(t *testing.T) {
				t.Parallel()
				checkPair(t, from, ev)
			})
		}
	}

	if pairs != 108 {
		t.Fatalf("checked %d pairs, want 108", pairs)
	}
}

// checkPair checks one pair against the table of the decision.
func checkPair(t *testing.T, from, ev string) {
	t.Helper()

	got, err := changeorder.Next(changeorder.State(from), changeorder.Event(ev))
	if err != nil && got != "" {
		t.Fatalf("Next returned the state %q with an error", got)
	}

	if want, ok := adrTable()[from+"/"+ev]; ok {
		if err != nil || string(got) != want {
			t.Fatalf("Next = %q, %v; want %q", got, err, want)
		}

		return
	}

	wantErr(t, err, refusal(from, ev), "")
}

// refusal returns the error of a pair that the table does not hold.
func refusal(from, ev string) error {
	switch {
	case from == "applied" || from == "closed" || from == "expired":
		return changeorder.ErrFinished
	case from == "applying" && (ev == "attach" || ev == "close" || ev == "reject-and-close"):
		return changeorder.ErrApplying
	default:
		return changeorder.ErrTransition
	}
}

// TestNextHostile sends a state and an event that the table does not know.
func TestNextHostile(t *testing.T) {
	t.Parallel()

	cases := []struct {
		from  changeorder.State
		event changeorder.Event
	}{
		{"merged", changeorder.EventClose},
		{"", changeorder.EventClose},
		{"Planning", changeorder.EventClose},
		{changeorder.StatePlanning, "delete"},
		{changeorder.StatePlanning, ""},
		{changeorder.StateClosed, "delete"},
		{changeorder.StatePlanning, "close "},
	}

	for _, tc := range cases {
		t.Run(fmt.Sprintf("%q/%q", tc.from, tc.event), func(t *testing.T) {
			t.Parallel()

			got, err := changeorder.Next(tc.from, tc.event)
			wantErr(t, err, changeorder.ErrTransition, "")

			if got != "" {
				t.Fatalf("Next returned %q", got)
			}
		})
	}
}

func TestStateTerminal(t *testing.T) {
	t.Parallel()

	for _, s := range changeorder.States() {
		want := s == changeorder.StateApplied || s == changeorder.StateClosed || s == changeorder.StateExpired
		if s.Terminal() != want {
			t.Errorf("%q.Terminal() = %v", s, !want)
		}
	}

	if _, err := changeorder.ParseState("merged"); !errorsIs(err, changeorder.ErrInvalid) {
		t.Fatalf("ParseState(merged) = %v", err)
	}
}
