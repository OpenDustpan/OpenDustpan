package stack_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"

	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/secret"
	"opendustpan.org/opendustpan/pkg/stack"
)

// eventSecret is a secret value that a program printed. No stored event may
// hold it.
const eventSecret = "s3cr3t-printed-by-the-program"

// printed returns the payload of a diagnostic event that holds eventSecret,
// as the Pulumi CLI sends a line that the program printed.
func printed() []byte {
	return []byte(`{"sequence":0,"diagnosticEvent":{"message":"stdout ` + eventSecret + `\n","severity":"info"}}`)
}

// itemOf returns the item key reference of the update id of the fixture.
func (f updatesFixture) itemOf(t *testing.T, id stack.UpdateID) secret.ItemRef {
	t.Helper()

	ref, err := stack.UpdateItem(f.ref.Namespace, "stk-test", id)
	if err != nil {
		t.Fatalf("item of update %s: %v", id, err)
	}

	return ref
}

// TestEventsAreSealed proves that AppendEvents stores each payload sealed
// under the item key of the update, and that Events opens it.
func TestEventsAreSealed(t *testing.T) {
	t.Parallel()

	f := newUpdates(t)
	ctx := t.Context()

	for _, kind := range []stack.UpdateKind{stack.KindUpdate, stack.KindPreview} {
		s := f.started(t, kind)

		if !f.sealer.Has(f.itemOf(t, s.Update.ID)) {
			t.Fatalf("%s %s has no item key", kind, s.Update.ID)
		}

		sent := stack.Event{Timestamp: f.clock.Now(), Payload: printed(), Sequence: 0}
		if err := f.svc.AppendEvents(ctx, f.ref, s.Update.ID, s.Token, []stack.Event{sent}); err != nil {
			t.Fatalf("append events: %v", err)
		}

		stored, err := f.store.ListEvents(ctx, f.ref, s.Update.ID, -1, 10)
		if err != nil || len(stored) != 1 {
			t.Fatalf("stored events = %d, %v; want 1", len(stored), err)
		}

		if bytes.Contains(stored[0].Payload, []byte(eventSecret)) || bytes.Equal(stored[0].Payload, sent.Payload) {
			t.Fatalf("the stored payload of the %s holds the plain text", kind)
		}

		got, err := f.svc.Events(ctx, f.ref, s.Update.ID, -1, 10)
		if err != nil || len(got) != 1 || !bytes.Equal(got[0].Payload, sent.Payload) {
			t.Fatalf("events = %v, %v; want the sent payload", got, err)
		}
	}
}

// TestEventsAppendDoesNotChangeTheBatch proves that the seal works on a copy:
// the batch of the caller keeps its plain payloads.
func TestEventsAppendDoesNotChangeTheBatch(t *testing.T) {
	t.Parallel()

	f := newUpdates(t)
	s := f.started(t, stack.KindUpdate)

	batch := []stack.Event{{Timestamp: f.clock.Now(), Payload: printed(), Sequence: 0}}
	if err := f.svc.AppendEvents(t.Context(), f.ref, s.Update.ID, s.Token, batch); err != nil {
		t.Fatalf("append events: %v", err)
	}

	if !bytes.Equal(batch[0].Payload, printed()) {
		t.Fatal("AppendEvents changed the batch of the caller")
	}
}

// TestEventsFailClosedWithoutTheKey proves that a shredded or a missing item
// key fails the write and the read, and that no payload is stored or answered
// as the CLI sent it.
func TestEventsFailClosedWithoutTheKey(t *testing.T) {
	t.Parallel()

	f := newUpdates(t)
	ctx := t.Context()
	s := f.started(t, stack.KindUpdate)

	sent := []stack.Event{{Timestamp: f.clock.Now(), Payload: printed(), Sequence: 0}}
	if err := f.svc.AppendEvents(ctx, f.ref, s.Update.ID, s.Token, sent); err != nil {
		t.Fatalf("append events: %v", err)
	}

	f.sealer.Shred(f.itemOf(t, s.Update.ID))

	more := []stack.Event{{Timestamp: f.clock.Now(), Payload: printed(), Sequence: 1}}
	if err := f.svc.AppendEvents(ctx, f.ref, s.Update.ID, s.Token, more); !errors.Is(err, secret.ErrShredded) {
		t.Fatalf("append after a shred: err = %v, want ErrShredded", err)
	}

	if got, err := f.svc.Events(ctx, f.ref, s.Update.ID, -1, 10); !errors.Is(err, secret.ErrShredded) || got != nil {
		t.Fatalf("events after a shred = %v, %v; want ErrShredded and none", got, err)
	}

	stored, err := f.store.ListEvents(ctx, f.ref, s.Update.ID, -1, 10)
	if err != nil || len(stored) != 1 {
		t.Fatalf("stored events after a shred = %d, %v; want the first one only", len(stored), err)
	}
}

// TestEventsOfAnUpdateWithNoKey proves that an update whose key the sealer
// never made, for example a row that another path stored, takes no event and
// answers none.
func TestEventsOfAnUpdateWithNoKey(t *testing.T) {
	t.Parallel()

	f := newUpdates(t)
	ctx := t.Context()
	s := f.started(t, stack.KindUpdate)

	// The row exists with no item key: the fake store takes it directly.
	other := s.Update
	other.ID = "u-without-key"

	f.store.mu.Lock()
	f.store.updates[other.ID] = other
	f.store.events[other.ID] = []stack.Event{{Timestamp: f.clock.Now(), Payload: printed(), Sequence: 0}}
	f.store.mu.Unlock()

	sent := []stack.Event{{Timestamp: f.clock.Now(), Payload: printed(), Sequence: 1}}
	if err := f.svc.AppendEvents(ctx, f.ref, other.ID, s.Token, sent); !errors.Is(err, secret.ErrKeyNotFound) {
		t.Fatalf("append to an update with no key: err = %v, want ErrKeyNotFound", err)
	}

	if _, err := f.svc.Events(ctx, f.ref, other.ID, -1, 10); !errors.Is(err, secret.ErrKeyNotFound) {
		t.Fatalf("events of an update with no key: err = %v, want ErrKeyNotFound", err)
	}
}

// TestEventsOpenOnlyAtTheirSequence proves that a stored payload opens only
// for its own update and sequence.
func TestEventsOpenOnlyAtTheirSequence(t *testing.T) {
	t.Parallel()

	f := newUpdates(t)
	ctx := t.Context()
	first := f.started(t, stack.KindPreview)
	second := f.started(t, stack.KindPreview)

	for _, s := range []stack.Started{first, second} {
		batch := []stack.Event{
			{Timestamp: f.clock.Now(), Payload: []byte(`{"a":0}`), Sequence: 0},
			{Timestamp: f.clock.Now(), Payload: []byte(`{"a":1}`), Sequence: 1},
		}
		if err := f.svc.AppendEvents(ctx, f.ref, s.Update.ID, s.Token, batch); err != nil {
			t.Fatalf("append events: %v", err)
		}
	}

	f.store.mu.Lock()
	ev, ev2 := f.store.events[first.Update.ID], f.store.events[second.Update.ID]

	if len(ev) != 2 || len(ev2) != 2 {
		f.store.mu.Unlock()
		t.Fatalf("stored events = %d and %d, want 2 each", len(ev), len(ev2))
	}

	ev[0].Payload, ev[1].Payload = ev[1].Payload, ev[0].Payload
	ev2[0].Payload = ev[1].Payload
	f.store.mu.Unlock()

	for _, id := range []stack.UpdateID{first.Update.ID, second.Update.ID} {
		if _, err := f.svc.Events(ctx, f.ref, id, -1, 10); !errors.Is(err, secret.ErrDecrypt) {
			t.Fatalf("events of %s with a moved payload: err = %v, want ErrDecrypt", id, err)
		}
	}
}

// TestNewUpdatesNeedsASealer proves that the service never starts without a
// sealer, so no payload is stored as the CLI sent it.
func TestNewUpdatesNeedsASealer(t *testing.T) {
	t.Parallel()

	f := newUpdates(t)

	cfg := updatesConfigFor(t, f, f.blobs, f.refusals)
	cfg.Sealer = nil

	if _, err := stack.NewUpdates(cfg); !errors.Is(err, stack.ErrMissingDependency) {
		t.Fatalf("NewUpdates with no sealer: err = %v, want ErrMissingDependency", err)
	}
}

// TestUpdateItem sends parts that are not valid to the reference that the
// service and the stores build.
func TestUpdateItem(t *testing.T) {
	t.Parallel()

	got, err := stack.UpdateItem("acme", "stk-1", "u1")
	if err != nil {
		t.Fatalf("item: %v", err)
	}

	if got.Kind != secret.ItemKindState || got.Item != "u1" || got.Scope.ID != "stk-1" ||
		got.Scope.Namespace != "acme" {
		t.Fatalf("reference = %s, want the state item u1 of stk-1 in acme", got)
	}

	for name, tc := range map[string]struct {
		ns  namespace.Name
		id  stack.ID
		upd stack.UpdateID
	}{
		"a bad namespace": {"", "stk-1", "u1"},
		"a bad stack ID":  {"acme", "stk 1", "u1"},
		"an empty stack":  {"acme", "", "u1"},
		"a bad update ID": {"acme", "stk-1", "u/1"},
		"an empty update": {"acme", "stk-1", ""},
	} {
		if ref, err := stack.UpdateItem(tc.ns, tc.id, tc.upd); err == nil {
			t.Errorf("UpdateItem with %s = %s, want an error", name, ref)
		}
	}
}

// remadeStacks answers the ID that a stack had before another request deleted
// it and made it again.
type remadeStacks struct{ stack.CheckpointStacks }

func (m remadeStacks) GetStack(ctx context.Context, ref stack.Ref) (stack.Stack, error) {
	st, err := m.CheckpointStacks.GetStack(ctx, ref)
	st.ID = "stk-before"

	return st, err
}

// TestCreateOnRemadeStack checks that an update whose key names the stack that
// was deleted does not land on the new stack of the same name. The client can
// try again.
func TestCreateOnRemadeStack(t *testing.T) {
	t.Parallel()

	f := newUpdates(t)
	svc := withManualLocksAndStacks(t, f, answering(), nil, remadeStacks{CheckpointStacks: f.store})

	_, err := svc.Create(t.Context(), f.ref, planOf(stack.KindUpdate, false))
	if !errors.Is(err, stack.ErrConcurrentModification) || !errors.Is(err, secret.ErrInvalidItemRef) {
		t.Fatalf("Create on a stack that was made again = %v, want ErrConcurrentModification", err)
	}
}

// countingKeys counts the item keys that an update prepares and discards.
type countingKeys struct {
	secret.ItemSealer

	prepared  atomic.Int64
	discarded atomic.Int64
}

func (c *countingKeys) DiscardItemKey(ctx context.Context, p secret.PreparedItemKey) {
	c.discarded.Add(1)
	c.ItemSealer.DiscardItemKey(ctx, p)
}

func (c *countingKeys) PrepareItemKey(
	ctx context.Context, ref secret.ItemRef, ns namespace.Namespace,
) (secret.PreparedItemKey, error) {
	c.prepared.Add(1)

	return c.ItemSealer.PrepareItemKey(ctx, ref, ns)
}

// TestCreateAwayFromHomeWritesNoKey checks that the create of an update in a
// namespace that another installation took over prepares no item key, so it
// leaves no key blob. The create reads the fence itself and has no claim.
func TestCreateAwayFromHomeWritesNoKey(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		installation namespace.InstallationName
		want         error
		prepared     int64
	}{
		"at home":                 {"local", nil, 1},
		"at another installation": {"remote", namespace.ErrNotHome, 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newUpdates(t)

			namespaces, err := namespace.NewService(
				namespace.Config{Store: f.nsStore, Now: f.clock.Now, Installation: tc.installation},
			)
			if err != nil {
				t.Fatalf("namespace service: %v", err)
			}

			keys := &countingKeys{ItemSealer: f.sealer, prepared: atomic.Int64{}, discarded: atomic.Int64{}}
			cfg := updatesConfigFor(t, f, f.blobs, f.refusals)
			cfg.Namespaces, cfg.Sealer, cfg.Now = namespaces, keys, f.clock.Now

			svc, err := stack.NewUpdates(cfg)
			if err != nil {
				t.Fatalf("NewUpdates = %v", err)
			}

			if _, err = svc.Create(t.Context(), f.ref, planOf(stack.KindUpdate, false)); !errors.Is(err, tc.want) {
				t.Errorf("Create = %v, want %v", err, tc.want)
			}

			if n := keys.prepared.Load(); n != tc.prepared {
				t.Errorf("Create prepared %d item keys, want %d", n, tc.prepared)
			}
		})
	}
}

// errCreateLost is an answer of the store that says nothing about the commit.
var errCreateLost = errors.New("lost the connection in the commit")

// answeringUpdates answers each create with err.
type answeringUpdates struct {
	stack.UpdateStore

	err error
}

func (a answeringUpdates) CreateUpdate(
	context.Context, stack.Update, secret.PreparedItemKey, namespace.Fence,
) error {
	return fmt.Errorf("create update: %w", a.err)
}

// TestCreateDiscardsTheKeyOfARefusal proves that Create discards the prepared key
// after an answer that proves a rollback, and keeps it after an answer that does not.
func TestCreateDiscardsTheKeyOfARefusal(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		answer error
		want   int64
	}{
		{namespace.ErrFenced, 1},
		{namespace.ErrNotFound, 1},
		{namespace.ErrInMaintenance, 1},
		{stack.ErrNotFound, 1},
		{secret.ErrInvalidItemRef, 1},
		{secret.ErrShredded, 1},
		{blob.ErrAttemptExpired, 1},
		// The commit can come after the deadline, so this error proves nothing.
		{secret.ErrItemKeyAttemptExpired, 0},
		{namespace.ErrUnavailable, 0},
		{context.Canceled, 0},
		{context.DeadlineExceeded, 0},
		{errCreateLost, 0},
	} {
		f := newUpdates(t)
		keys := &countingKeys{ItemSealer: f.sealer, prepared: atomic.Int64{}, discarded: atomic.Int64{}}
		cfg := updatesConfigFor(t, f, f.blobs, f.refusals)
		cfg.Updates, cfg.Sealer, cfg.Now = answeringUpdates{UpdateStore: f.store, err: tc.answer}, keys, f.clock.Now

		svc, err := stack.NewUpdates(cfg)
		if err != nil {
			t.Fatalf("NewUpdates = %v", err)
		}

		if _, err = svc.Create(t.Context(), f.ref, planOf(stack.KindUpdate, false)); !errors.Is(err, tc.answer) {
			t.Errorf("Create = %v, want %v", err, tc.answer)
		}

		if p, d := keys.prepared.Load(), keys.discarded.Load(); p != 1 || d != tc.want {
			t.Errorf("Create with the answer %v prepared %d and discarded %d item keys, want 1 and %d",
				tc.answer, p, d, tc.want)
		}
	}
}
