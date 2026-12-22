package sinks_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/notify"
	"opendustpan.org/opendustpan/pkg/notify/sinks"
)

// firstKey returns the ID of the oldest signing key of s.
func firstKey(t *testing.T, s notify.Sink) string {
	t.Helper()

	ids := s.SigningKeyIDs()
	if len(ids) == 0 {
		t.Fatalf("sink %s has no signing key", s.ID)

		return ""
	}

	return ids[0]
}

// TestRotateSigningKey follows a rotation: a second key, a request that both
// keys sign, then the delete of the first key.
func TestRotateSigningKey(t *testing.T) {
	t.Parallel()

	f := newFixture(t, nil)
	hook := makeHook(t, f)
	oldID := firstKey(t, hook.Sink)

	added, err := f.svc.AddSigningKey(t.Context(), f.caller, shop, hook.Sink.ID)
	if err != nil {
		t.Fatalf("AddSigningKey = %v", err)
	}

	if ids := added.Sink.SigningKeyIDs(); !slices.Equal(ids, []string{oldID, added.ID}) ||
		added.Value == hook.SigningKey ||
		len(added.Value) != 64 ||
		added.Sink.Version != 2 {
		t.Fatalf(
			"added = keys %v at version %d, want the old key, then the new one, at version 2",
			ids,
			added.Sink.Version,
		)
	}

	checkKeysOfTest(t, f, hook.Sink.ID, hook.SigningKey, added.Value)

	if err = f.svc.DeleteSigningKey(t.Context(), f.caller, shop, hook.Sink.ID, oldID); err != nil {
		t.Fatalf("DeleteSigningKey = %v", err)
	}

	got, err := f.svc.Get(t.Context(), shop, hook.Sink.ID)
	if err != nil || !slices.Equal(got.SigningKeyIDs(), []string{added.ID}) ||
		got.SecretRefs[0] != hook.Sink.SecretRefs[0] {
		t.Fatalf("sink after the rotation = %+v (%v), want the URL and the new key", got, err)
	}

	checkKeyEntries(t, f, hook, added, oldID)
}

// checkKeysOfTest checks that a test message of the sink id carries the keys
// want, in order.
func checkKeysOfTest(t *testing.T, f fixture, id string, want ...string) {
	t.Helper()

	if _, err := f.svc.SendTest(t.Context(), f.caller, shop, id); err != nil {
		t.Fatalf("SendTest = %v", err)
	}

	m := f.hook.got[len(f.hook.got)-1]

	keys := make([]string, 0, len(m.Secrets))
	for _, k := range m.Secrets {
		keys = append(keys, string(k))
	}

	if !slices.Equal(keys, want) {
		t.Fatalf("the message has %d keys, want the %d keys of the sink", len(keys), len(want))
	}
}

// checkKeyEntries checks that each change of a key has one audit entry that
// names the key by its ID and holds no key.
func checkKeyEntries(t *testing.T, f fixture, hook sinks.Created, added sinks.AddedSigningKey, oldID string) {
	t.Helper()

	want := map[string]string{"sink:add-signing-key": added.ID, "sink:delete-signing-key": oldID}

	for i := range f.store.entries {
		e := f.store.entries[i]

		text := fmt.Sprintf("%+v", e)
		if strings.Contains(text, added.Value) || strings.Contains(text, hook.SigningKey) {
			t.Errorf("the entry %s holds a signing key", e.Action)
		}

		if key, ok := want[e.Action]; ok {
			if e.Reason != "signing key: "+key || e.ObjectID != hook.Sink.ID ||
				e.Subject != f.caller.Principal.Subject {
				t.Errorf(
					"entry %s = reason %q of %s by %s, want key %s of %s",
					e.Action,
					e.Reason,
					e.ObjectID,
					e.Subject,
					key,
					hook.Sink.ID,
				)
			}

			delete(want, e.Action)
		}
	}

	if len(want) != 0 {
		t.Errorf("no audit entry for %v", want)
	}
}

// refusal is a request that the service must refuse. The key is empty for a
// request that adds one, and else it is the ID to delete.
type refusal struct {
	sink, key string
}

// refusalCases returns the sink and the key of each request, by name, with the
// error that the request must get.
func refusalCases() map[string]struct {
	setUp func(t *testing.T, f fixture) refusal
	want  error
} {
	return map[string]struct {
		setUp func(t *testing.T, f fixture) refusal
		want  error
	}{
		"a third key": {func(t *testing.T, f fixture) refusal {
			t.Helper()

			return refusal{sink: twoKeys(t, f).ID, key: ""}
		}, sinks.ErrSigningKeyLimit},
		"a key of a chat sink": {func(t *testing.T, f fixture) refusal {
			t.Helper()

			return refusal{sink: makeChat(t, f).ID, key: ""}
		}, sinks.ErrNoSigningKeys},
		"a key of an unknown sink": {func(t *testing.T, _ fixture) refusal {
			t.Helper()

			return refusal{sink: "snk-none", key: ""}
		}, notify.ErrNotFound},
		"a delete of the only key": {func(t *testing.T, f fixture) refusal {
			t.Helper()

			s := makeHook(t, f).Sink

			return refusal{sink: s.ID, key: firstKey(t, s)}
		}, sinks.ErrSigningKeyLast},
		"a delete of the URL item": {func(t *testing.T, f fixture) refusal {
			t.Helper()

			s := twoKeys(t, f)

			return refusal{sink: s.ID, key: s.SecretRefs[0]}
		}, sinks.ErrSigningKeyNotFound},
		"a delete of a key of another sink": {func(t *testing.T, f fixture) refusal {
			t.Helper()

			return refusal{sink: twoKeys(t, f).ID, key: firstKey(t, makeHook(t, f).Sink)}
		}, sinks.ErrSigningKeyNotFound},
		"a delete of the access token of a chat sink": {func(t *testing.T, f fixture) refusal {
			t.Helper()

			s := makeChat(t, f)

			return refusal{sink: s.ID, key: s.SecretRefs[0]}
		}, sinks.ErrNoSigningKeys},
	}
}

// twoKeys returns a webhook sink with two signing keys.
func twoKeys(t *testing.T, f fixture) notify.Sink {
	t.Helper()

	added, err := f.svc.AddSigningKey(t.Context(), f.caller, shop, makeHook(t, f).Sink.ID)
	if err != nil {
		t.Fatalf("second key: %v", err)
	}

	return added.Sink
}

// TestSigningKeyRefusals sends each request that the service must refuse, and
// proves that it writes nothing.
func TestSigningKeyRefusals(t *testing.T) {
	t.Parallel()

	for name, tc := range refusalCases() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t, nil)
			r := tc.setUp(t, f)
			puts, entries := f.store.puts, len(f.store.entries)

			var err error
			if r.key == "" {
				_, err = f.svc.AddSigningKey(t.Context(), f.caller, shop, r.sink)
			} else {
				err = f.svc.DeleteSigningKey(t.Context(), f.caller, shop, r.sink, r.key)
			}

			if !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}

			if f.store.puts != puts || len(f.store.entries) != entries {
				t.Error("a refused request wrote a change")
			}
		})
	}
}

// TestSigningKeyOnAnotherInstallation proves that an installation that is not
// the primary installation of the namespace changes no key.
func TestSigningKeyOnAnotherInstallation(t *testing.T) {
	t.Parallel()

	f := newFixture(t, nil)
	hook := makeHook(t, f)

	away, err := sinks.NewService(config(f.store, fakeNamespaces{notHome: true}, f.hook))
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}

	puts := f.store.puts

	if _, err = away.AddSigningKey(t.Context(), f.caller, shop, hook.Sink.ID); !errors.Is(err, namespace.ErrNotHome) {
		t.Errorf("AddSigningKey = %v, want ErrNotHome", err)
	}

	if f.store.puts != puts {
		t.Error("a refused change of a key wrote the sink")
	}
}

// TestReceiverAcceptsBothKeysDuringARotation proves the point of the second
// key: a receiver with either key accepts the request that both keys sign, and
// a receiver with another key refuses it.
func TestReceiverAcceptsBothKeysDuringARotation(t *testing.T) {
	t.Parallel()

	f := newFixture(t, nil)
	hook := makeHook(t, f)

	added, err := f.svc.AddSigningKey(t.Context(), f.caller, shop, hook.Sink.ID)
	if err != nil {
		t.Fatalf("AddSigningKey = %v", err)
	}

	now, body := time.Unix(1_790_000_000, 0), []byte(`{"id":"ntf-1"}`)

	signature, err := notify.Sign([][]byte{[]byte(hook.SigningKey), []byte(added.Value)}, "ntf-1", now.Unix(), body)
	if err != nil {
		t.Fatalf("Sign = %v", err)
	}

	h := notify.Headers{
		NotificationID: "ntf-1", Timestamp: strconv.FormatInt(now.Unix(), 10), Signature: signature,
	}

	for _, key := range []string{hook.SigningKey, added.Value} {
		if err = notify.Verify([][]byte{[]byte(key)}, h, body, now); err != nil {
			t.Errorf("Verify with one key of the rotation = %v, want nil", err)
		}
	}

	if err = notify.Verify([][]byte{[]byte("another key")}, h, body, now); !errors.Is(err, notify.ErrSignature) {
		t.Errorf("Verify with another key = %v, want ErrSignature", err)
	}
}

// errSinkRead is a short fault of the database.
var errSinkRead = errors.New("the database does not answer")

// overtakenStore changes the sink one time, before the first write or before
// the first read of the secrets, as another person who rotates the keys.
type overtakenStore struct {
	*fakeStore

	atSecrets bool
	// readErr, when set, is the error of each read of the sinks after the
	// change.
	readErr error
	once    sync.Once
	done    bool
}

func (s *overtakenStore) Sinks(ctx context.Context, scope notify.Scope) ([]notify.Sink, error) {
	if s.done && s.readErr != nil {
		return nil, s.readErr
	}

	return s.fakeStore.Sinks(ctx, scope)
}

func (s *overtakenStore) PutSink(
	ctx context.Context, sink notify.Sink, secrets []notify.SealedSecret, fence namespace.Fence, e audit.Entry,
) error {
	if !s.atSecrets {
		s.overtake(sink.ID)
	}

	return s.fakeStore.PutSink(ctx, sink, secrets, fence, e)
}

func (s *overtakenStore) SinkSecrets(
	ctx context.Context,
	scope notify.Scope,
	id string,
) ([]notify.SealedSecret, error) {
	if s.atSecrets {
		s.overtake(id)
	}

	return s.fakeStore.SinkSecrets(ctx, scope, id)
}

func (s *overtakenStore) overtake(id string) {
	s.once.Do(func() {
		s.mu.Lock()
		defer s.mu.Unlock()

		sink := s.sinks[id]
		sink.Version++
		sink.SecretRefs = append(slices.Clone(sink.SecretRefs), "itm-other")
		s.sinks[id] = sink
		s.secrets[id] = nil
		s.done = true
	})
}

// TestOvertakenRotationIsAConflict proves that a change of the keys never
// undoes a change that another person made at the same time, and that a test
// during a rotation says so and does not blame the URL.
func TestOvertakenRotationIsAConflict(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		atSecrets bool
		readErr   error
		want      error
		call      func(svc *sinks.Service, c *sinks.Caller, id string) error
	}{
		"add a key": {false, nil, notify.ErrConflict, func(svc *sinks.Service, c *sinks.Caller, id string) error {
			_, err := svc.AddSigningKey(t.Context(), c, shop, id)

			return err
		}},
		"replace at a guessed version": {
			false, nil, notify.ErrConflict,
			func(svc *sinks.Service, c *sinks.Caller, id string) error {
				_, err := svc.Replace(t.Context(), c, shop, id, change(2, "Renamed"))

				return err
			},
		},
		"send a test and lose the database": {
			true, errSinkRead, errSinkRead,
			func(svc *sinks.Service, c *sinks.Caller, id string) error {
				_, err := svc.SendTest(t.Context(), c, shop, id)

				return err
			},
		},
		"send a test": {true, nil, notify.ErrConflict, func(svc *sinks.Service, c *sinks.Caller, id string) error {
			_, err := svc.SendTest(t.Context(), c, shop, id)

			return err
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t, nil)
			hook := makeHook(t, f)

			cfg := config(f.store, fakeNamespaces{notHome: false}, f.hook)
			cfg.Store = &overtakenStore{
				fakeStore: f.store,
				atSecrets: tc.atSecrets,
				readErr:   tc.readErr,
				once:      sync.Once{},
				done:      false,
			}

			svc, err := sinks.NewService(cfg)
			if err != nil {
				t.Fatalf("NewService: %v", err)
			}

			if err = tc.call(svc, f.caller, hook.Sink.ID); !errors.Is(err, tc.want) || errors.Is(err, notify.ErrNoURL) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
		})
	}
}
