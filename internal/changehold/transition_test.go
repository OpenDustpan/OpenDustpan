package changehold_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/pkg/audit"
)

func TestReleaseOpenHold(t *testing.T) {
	t.Parallel()

	const person = "user:omar"
	for _, now := range []time.Time{at(3), at(4)} {
		h := opened()
		reason := strings.Repeat("ö", audit.MaxReasonLen)
		got, err := h.Release(person, reason, now)
		if err != nil {
			t.Fatal(err)
		}
		want := released()
		want.EndedAt, want.EndReason = now, reason
		if got != want || h != opened() {
			t.Fatalf("release = %+v from %+v, want %+v from the original hold", got, h, want)
		}
		if err := got.Validate(); err != nil {
			t.Fatal(err)
		}
		var write changehold.Write
		var standing changehold.Standing
		standing.Now = now
		if got.Blocks(write, standing) {
			t.Fatal("the released hold still blocks a write")
		}
	}
}

func TestRefuseHoldRelease(t *testing.T) {
	t.Parallel()

	const person, reason = "user:omar", "checked"
	damaged := opened()
	damaged.OpenCode = "unknown"
	partial := opened()
	partial.EndedBy = person
	invalid := changehold.ErrInvalidRelease

	for name, tc := range map[string]struct {
		hold    changehold.Hold
		subject string
		reason  string
		now     time.Time
		want    error
	}{
		"no opening":              {running(), person, reason, at(4), invalid},
		"confirmed":               {confirmed(), person, reason, at(4), changehold.ErrNone},
		"already released":        {released(), "user:second", "another reason", at(5), changehold.ErrNone},
		"bad opening":             {damaged, person, reason, at(4), changehold.ErrInvalid},
		"partial end":             {partial, person, reason, at(4), changehold.ErrInvalid},
		"no clock":                {opened(), person, reason, time.Time{}, invalid},
		"before opening":          {opened(), person, reason, at(2), invalid},
		"no person":               {opened(), "", reason, at(4), invalid},
		"blank person":            {opened(), "  ", reason, at(4), invalid},
		"hidden person":           {opened(), "user:\u200bomar", reason, at(4), invalid},
		"invalid person encoding": {opened(), "\xff", reason, at(4), invalid},
		"blank reason":            {opened(), person, "  ", at(4), invalid},
		"hidden reason":           {opened(), person, "a\u200bb", at(4), invalid},
		"invalid reason encoding": {opened(), person, "\xff", at(4), invalid},
		"long reason":             {opened(), person, strings.Repeat("ö", audit.MaxReasonLen+1), at(4), invalid},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			var zero changehold.Hold
			before := tc.hold
			got, err := tc.hold.Release(tc.subject, tc.reason, tc.now)
			if !errors.Is(err, tc.want) || got != zero || tc.hold != before {
				t.Fatalf("release = %+v, %v, want no change and %v", got, err, tc.want)
			}
		})
	}
}
