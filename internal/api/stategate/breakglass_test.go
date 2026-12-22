package stategate_test

import (
	"strings"
	"sync"
	"testing"

	"opendustpan.org/opendustpan/internal/api/stategate"
	"opendustpan.org/opendustpan/pkg/gate"
)

// TestAdmitGivesThePassToTheGuard checks that the one value of the header goes
// to the guard as it came, and that a write with no header names no pass.
func TestAdmitGivesThePassToTheGuard(t *testing.T) {
	t.Parallel()

	id := gate.NewPassID()

	for name, tc := range map[string]struct {
		values []string
		want   string
	}{
		"no header": {nil, ""},
		"one pass":  {[]string{id}, id},
	} {
		guard := &fakeGuard{mu: sync.Mutex{}, decision: decision(gate.ResultAllow, ""), err: nil, got: nil}
		rec := &recorder{mu: sync.Mutex{}, reasons: nil}

		w := write(t, gate.OperationLock, principal("", ""))
		w.BreakGlass = tc.values

		if out := newAdmitter(t, guard).Admit(t.Context(), w, rec.record); !out.Allowed {
			t.Errorf("%s: outcome = %+v, want allowed", name, out)
		}

		if got := guard.asked(); len(got) != 1 || got[0].BreakGlass != tc.want {
			t.Errorf("%s: the guard saw %+v, want the pass %q", name, got, tc.want)
		}
	}
}

// TestAdmitRefusesABadPassHeader sends hostile values of the header straight to
// the Admitter, with a guard that allows each write. Each one is refused with
// one audit entry, the guard is not asked, and no text of the value is in the
// answer.
func TestAdmitRefusesABadPassHeader(t *testing.T) {
	t.Parallel()

	good := gate.NewPassID()

	for name, values := range map[string][]string{
		"an empty value":   {""},
		"two passes":       {good, gate.NewPassID()},
		"one pass twice":   {good, good},
		"a list in one":    {good + "," + good},
		"another prefix":   {"gdr-aaaaaaaaaaaaaaaaaaaa"},
		"upper case":       {strings.ToUpper(good)},
		"too short":        {good[:len(good)-1]},
		"too long":         {good + "a"},
		"leading space":    {" " + good},
		"a line break":     {good + "\r\nX-Evil: 1"},
		"NUL":              {good[:len(good)-1] + "\x00"},
		"SQL text":         {"bgp-' OR '1'='1' --aaaa"},
		"invalid UTF-8":    {"bgp-aaaaaaaaaaaaaaaaaaa\xff"},
		"a very long text": {strings.Repeat("bgp-", 100_000)},
	} {
		guard := &fakeGuard{mu: sync.Mutex{}, decision: decision(gate.ResultAllow, ""), err: nil, got: nil}
		rec := &recorder{mu: sync.Mutex{}, reasons: nil}

		w := write(t, gate.OperationLock, principal("", ""))
		w.BreakGlass = values

		out := newAdmitter(t, guard).Admit(t.Context(), w, rec.record)
		if out.Allowed || out.Refusal == nil {
			t.Errorf("%s: outcome = %+v, want a refusal", name, out)

			continue
		}

		checkRefused(t, out, rec, "gate.invalid")

		if !strings.HasPrefix(out.Detail, stategate.BadPassText) || len(out.Detail) > 2*len(stategate.BadPassText) {
			t.Errorf("%s: detail = %q, want the fixed text", name, out.Detail)
		}

		if len(guard.asked()) != 0 {
			t.Errorf("%s: the guard was asked", name)
		}
	}
}
