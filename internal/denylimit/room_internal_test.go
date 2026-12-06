package denylimit

import (
	"testing"
	"time"
)

// fixedLimiter returns a limiter with a clock that does not move.
func fixedLimiter() *Limiter {
	at := time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC)

	return New(
		Config{
			Window:              time.Minute,
			MaxKeys:             16,
			MaxFlush:            0,
			MaxKeysPerPrincipal: 0,
			Now:                 func() time.Time { return at },
		},
	)
}

// TestACallRefusesASlotOfAnotherKind puts a slot of the wrong kind under the key
// that a call uses, as if the room were not part of the key. Each call must
// send the denial to the overflow and leave the slot as it is.
func TestACallRefusesASlotOfAnotherKind(t *testing.T) {
	t.Parallel()

	client := Key{Principal: "198.51.100.7", Action: "a", Kind: "k", Scope: "s", room: slotSingle}
	normal := Key{Principal: "198.51.100.7", Action: "a", Kind: "k", Scope: "s", room: slotNormal}
	network := Key{Principal: "net", Action: "a", Kind: networkKindPrefix + "k", Scope: "s", room: slotNet}
	at := time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC)

	for _, tc := range []struct {
		name  string
		held  Key
		kind  slotKind
		allow func(l *Limiter) Decision
	}{
		{"AllowWindow finds a slot of a client", normal, slotSingle, func(l *Limiter) Decision { return l.AllowWindow(normal, 0) }},
		{"AllowClient finds a slot of a principal", client, slotNormal, func(l *Limiter) Decision {
			return l.AllowClient(normal, "net", 0)
		}},
		{"AllowClient finds a network slot of a principal", network, slotNormal, func(l *Limiter) Decision {
			l.singles = l.maxSingle

			return l.AllowClient(Key{Principal: "c", Action: "a", Kind: "k", Scope: "s", room: slotNormal}, "net", 0)
		}},
	} {
		l := fixedLimiter()
		l.keys[tc.held] = &slot{start: at, suppressed: 0, window: 0, kind: tc.kind, first: ""}

		if d := tc.allow(l); !d.Overflow {
			t.Fatalf("%s: %+v, want the overflow", tc.name, d)
		}

		if got := l.keys[tc.held].suppressed; got != 0 {
			t.Fatalf("%s: the call counted a denial in the slot of another kind (%d)", tc.name, got)
		}
	}
}
