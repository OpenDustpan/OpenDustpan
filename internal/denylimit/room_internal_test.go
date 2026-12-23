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

	client := Key{Principal: "198.51.100.7", Action: "a", Kind: "k", Scope: "s", job: "", room: slotSingle}
	normal := Key{Principal: "198.51.100.7", Action: "a", Kind: "k", Scope: "s", job: "", room: slotNormal}
	network := Key{Principal: "net", Action: "a", Kind: networkKindPrefix + "k", Scope: "s", job: "", room: slotNet}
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

			return l.AllowClient(Key{Principal: "c", Action: "a", Kind: "k", Scope: "s", job: "", room: slotNormal}, "net", 0)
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

// TestReleaseOfASweptClientKeyDoesNotCountInTheAggregateOfAPrincipal sweeps the
// key of a client while a principal with the same text holds an aggregate key,
// and then gives back the write of the client. The count of the client is lost,
// as for any swept key. It must not land in the aggregate of the principal.
func TestReleaseOfASweptClientKeyDoesNotCountInTheAggregateOfAPrincipal(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC)
	l := New(Config{
		Window: time.Minute, MaxKeys: 16, MaxFlush: 0, MaxKeysPerPrincipal: 1,
		Now: func() time.Time { return now },
	})

	const text = "198.51.100.7"

	key := func(action string) Key {
		return Key{Principal: text, Action: action, Kind: "k", Scope: "s", job: "", room: slotNormal}
	}

	client := l.AllowClient(key("client"), "net", 0)
	if !client.Write {
		t.Fatalf("client decision %+v, want a write", client)
	}

	now = now.Add(2 * time.Minute)

	// The sweep of this call drops the client key. The next two calls make the
	// key of the principal and then its aggregate key.
	if d := l.Allow(key("one")); !d.Write {
		t.Fatalf("first key of the principal %+v, want a write", d)
	}

	if d := l.Allow(key("two")); !d.Write {
		t.Fatalf("second key of the principal %+v, want a write", d)
	}

	if l.keys[aggregateKey(text, "")] == nil {
		t.Fatal("the principal has no aggregate key, so the test cannot prove the guard")
	}

	l.Release(key("client"), client)

	aggregate := l.keys[aggregateKey(text, "")]
	if aggregate == nil {
		t.Fatal("the release removed the aggregate key of the principal")
	}

	if got := aggregate.suppressed; got != 0 {
		t.Fatalf("aggregate of the principal counted %d after the release of a swept client key, want 0", got)
	}
}

// TestSlotOfRefusesASlotOfAnotherKind puts a slot of the wrong kind under a key
// and asks for the slot of a denial of that key. The answer is no slot.
func TestSlotOfRefusesASlotOfAnotherKind(t *testing.T) {
	t.Parallel()

	l := fixedLimiter()
	client := Key{Principal: "198.51.100.7", Action: "a", Kind: "k", Scope: "s", job: "", room: slotSingle}
	l.keys[client] = &slot{start: time.Time{}, suppressed: 0, window: 0, kind: slotNormal, first: ""}

	if s := l.slotOf(client, newDecision(nil)); s != nil {
		t.Fatalf("slotOf returned a slot of kind %v for a key of the room %v, want nil", s.kind, client.room)
	}
}
