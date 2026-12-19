package claimdenial

import (
	"strconv"
	"testing"

	"opendustpan.org/opendustpan/internal/denylimit"
)

// TestHoldIsBounded proves that the counter keeps at most
// denylimit.DefaultMaxKeys held items, and that the counts beyond the bound,
// and the overflow counts, join one overflow count with no count lost.
func TestHoldIsBounded(t *testing.T) {
	t.Parallel()

	const extra = 10

	c := New(nil)

	pending := make([]denylimit.Pending, 0, denylimit.DefaultMaxKeys+extra+1)
	for i := range denylimit.DefaultMaxKeys + extra {
		pending = append(pending, denylimit.Pending{
			Key: denylimit.Key{
				Principal: "job-" + strconv.Itoa(i),
				Action:    kind,
				Kind:      kind,
				Scope:     "job-unread",
			},
			Suppressed: 1,
			Overflow:   false,
			Network:    "",
			First:      "",
		})
	}

	pending = append(pending, denylimit.Pending{
		Key: denylimit.Key{Principal: "", Action: "", Kind: "", Scope: ""}, Suppressed: 5, Overflow: true,
		Network: "", First: "",
	})

	c.hold(pending)

	if len(c.held) != denylimit.DefaultMaxKeys || c.heldOverflow != extra+5 {
		t.Fatalf("held %d items and overflow %d, want %d and %d",
			len(c.held), c.heldOverflow, denylimit.DefaultMaxKeys, extra+5)
	}

	got := c.takeHeld()

	total := 0
	for _, p := range got {
		total += p.Suppressed
	}

	if total != denylimit.DefaultMaxKeys+extra+5 || len(c.held) != 0 || c.heldOverflow != 0 {
		t.Fatalf("took %d give-backs and left %d items, overflow %d", total, len(c.held), c.heldOverflow)
	}
}
