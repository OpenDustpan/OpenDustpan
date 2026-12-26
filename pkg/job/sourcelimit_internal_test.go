package job

import (
	"errors"
	"strconv"
	"testing"
	"time"
)

// TestSourceLimitBoundsItsKeys proves that a full count refuses a new key, takes a
// known one, and has room again after the window.
func TestSourceLimitBoundsItsKeys(t *testing.T) {
	t.Parallel()

	now := time.Unix(1_000, 0)

	for _, full := range []string{"principal", "namespace"} {
		l := emptySourceLimit()

		counts := l.byPrincipal
		if full == "namespace" {
			counts = l.byNamespace
		}

		for i := range maxSourceLimitKeys {
			counts[strconv.Itoa(i)] = []time.Time{now}
		}

		if _, err := l.admit("new", "new", now); !errors.Is(err, ErrSourceLimit) {
			t.Errorf("%s: a new key in a full count = %v, want ErrSourceLimit", full, err)
		}

		if _, err := l.admit("1", "1", now); err != nil {
			t.Errorf("%s: a known key in a full count = %v, want no error", full, err)
		}

		if _, err := l.admit("new", "new", now.Add(FailedSourceStartWindow)); err != nil || len(counts) != 1 {
			t.Errorf("%s: after the window = %v with %d keys, want one key", full, err, len(counts))
		}
	}
}

// TestSourceLimitGiveBack proves that a count given back leaves no key, that it
// takes one start only, and that a second or a late call changes nothing.
func TestSourceLimitGiveBack(t *testing.T) {
	t.Parallel()

	now := time.Unix(1_000, 0)
	l := emptySourceLimit()

	admit := func(at time.Time) func() {
		t.Helper()

		giveBack, err := l.admit("ada", "acme", at)
		if err != nil {
			t.Fatal(err)
		}

		return giveBack
	}

	first, second := admit(now), admit(now.Add(time.Second))

	first()
	first()

	if got := l.byPrincipal["ada"]; len(got) != 1 || !got[0].Equal(now.Add(time.Second)) {
		t.Errorf("the counts after the first = %v, want the second start", got)
	}

	second()

	if len(l.byPrincipal) != 0 || len(l.byNamespace) != 0 {
		t.Errorf("the counts = %v and %v, want none", l.byPrincipal, l.byNamespace)
	}

	late := admit(now)
	admit(now.Add(2 * FailedSourceStartWindow))
	late()

	if len(l.byNamespace["acme"]) != 1 {
		t.Errorf("a late call changed the counts to %v", l.byNamespace)
	}
}
