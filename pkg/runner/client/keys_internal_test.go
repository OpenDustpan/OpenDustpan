package client

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/launcher/session"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

var errNoSave = errors.New("no save")

func testKey(t *testing.T) ed25519.PrivateKey {
	t.Helper()

	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}

	return key
}

// scriptTransport gives the answers of a script, in order.
type scriptTransport struct {
	statuses []int
	calls    []string
}

func (s *scriptTransport) Do(_ context.Context, req *session.Request) (*Answer, error) {
	status := s.statuses[len(s.calls)]
	s.calls = append(s.calls, req.Path)
	if status == 0 {
		return nil, errNoSave
	}

	body := `{"code":"` + protocol.ErrorBadProof + `"}`

	if status != http.StatusUnauthorized {
		body = `{}`
	}

	return &Answer{Status: status, RetryAfter: 0, Body: io.NopCloser(strings.NewReader(body))}, nil
}

// noStore fails each call: a test that gives it wants no call.
type noStore struct{ calls int }

func (n *noStore) SaveNext(context.Context, ed25519.PrivateKey) error {
	n.calls++

	return errNoSave
}

func (n *noStore) Promote(context.Context, ed25519.PrivateKey) error {
	n.calls++

	return nil
}

func scriptLoop(t *testing.T, next ed25519.PrivateKey, keys KeyStore, statuses ...int) (*Loop, *scriptTransport) {
	t.Helper()

	tr := &scriptTransport{statuses: statuses, calls: nil}

	l, err := New(Config{
		Server:    "https://dustpan.example",
		Transport: tr,
		RunnerID:  "rn-1",
		Key:       testKey(t),
		NextKey:   next,
		Keys:      keys,
		Release:   "0.0.1",
		Lease:     runner.DefaultLease,
		Wait:      time.Second,
		Ticker:    nil,
		Now:       func() time.Time { return time.Unix(1_800_000_000, 0) },
		Random:    nil,
		Logger:    slog.New(slog.DiscardHandler),
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	return l, tr
}

// TestOnlyAHeartbeatEndsARotation checks that no answer to another request makes
// the loop drop a key, also a success with the next key.
//
// Removal test: end the rotation in post or in rotate.
func TestOnlyAHeartbeatEndsARotation(t *testing.T) {
	t.Parallel()

	for _, second := range []int{
		http.StatusNoContent, http.StatusOK, http.StatusUnauthorized, http.StatusInternalServerError,
		http.StatusTooManyRequests,
	} {
		next := testKey(t)
		keys := &noStore{calls: 0}
		l, tr := scriptLoop(t, next, keys, http.StatusUnauthorized, second, http.StatusUnauthorized)
		current := slices.Clone(l.keys.key())

		if _, err := l.post(t.Context(), protocol.PathPoll, nil); err != nil {
			t.Fatalf("post = %v, want nil", err)
		}

		tries := 2
		if second == http.StatusUnauthorized {
			tries = 3
		}

		s := l.keys.state()
		if len(tr.calls) != tries || !s.current.Equal(current) || !next.Equal(s.next) || keys.calls != 0 {
			t.Errorf("second answer %d: the loop dropped a key", second)
		}

		want := current
		if second == http.StatusNoContent || second == http.StatusOK {
			want = next
		}

		if !l.keys.key().Equal(want) {
			t.Errorf("second answer %d: the wrong key signs the next request", second)
		}
	}
}

// TestPostRepeatsOnlyABadProof checks that another refusal is not sent again: the
// server could have done a part of the work.
//
// Removal test: remove the check of ErrBadProof from postSigned.
func TestPostRepeatsOnlyABadProof(t *testing.T) {
	t.Parallel()

	for _, status := range []int{
		http.StatusBadRequest, http.StatusNotFound, http.StatusConflict, http.StatusTooManyRequests,
		http.StatusInternalServerError, 0,
	} {
		l, tr := scriptLoop(t, testKey(t), &noStore{calls: 0}, status, http.StatusOK)

		_, err := l.post(t.Context(), protocol.PathPoll, nil)
		if len(tr.calls) != 1 || (err != nil) != (status == 0) {
			t.Errorf("status %d: %d requests, %v; want 1", status, len(tr.calls), err)
		}
	}
}

// TestCheckKeysNeedsTheNextKeyAsSigner checks that a heartbeat of the old key
// does not promote the next one, and that a heartbeat of the next key promotes
// it and starts no other rotation.
//
// Removal test: remove the check of signer from checkKeys.
func TestCheckKeysNeedsTheNextKeyAsSigner(t *testing.T) {
	t.Parallel()

	keys := &noStore{calls: 0}
	next := testKey(t)
	l, tr := scriptLoop(t, next, keys)
	current := l.keys.key()
	hr := protocol.HeartbeatResponse{Cancel: nil, Lost: nil, RotateKey: false, Draining: false}

	l.checkKeys(t.Context(), hr, current)

	if s := l.keys.state(); keys.calls != 0 || !next.Equal(s.next) {
		t.Fatal("a heartbeat of the old key ended the rotation")
	}

	hr.RotateKey = true
	l.checkKeys(t.Context(), hr, next)

	if s := l.keys.state(); keys.calls != 1 || len(tr.calls) != 0 || s.next != nil || !s.current.Equal(next) {
		t.Fatalf("%d store calls and %d requests, want one Promote and no request", keys.calls, len(tr.calls))
	}

	// A repeat that comes late finds no open rotation and does nothing.
	l.repeatRotation(t.Context())

	if len(tr.calls) != 0 || keys.calls != 1 {
		t.Fatal("a repeat with no open rotation sent a request or made a key")
	}
}

// slowStore waits for the end of the context of each call.
type slowStore struct{ deadlines int }

func (s *slowStore) SaveNext(ctx context.Context, _ ed25519.PrivateKey) error { return s.wait(ctx) }

func (s *slowStore) Promote(ctx context.Context, _ ed25519.PrivateKey) error { return s.wait(ctx) }

func (s *slowStore) wait(ctx context.Context) error {
	if _, ok := ctx.Deadline(); ok {
		s.deadlines++
	}

	return errNoSave
}

// TestStoreCallsHaveADeadline checks that each call of the store has one, so
// that a store that hangs does not stop the heartbeats for ever.
//
// Removal test: give the context of the loop to the store.
func TestStoreCallsHaveADeadline(t *testing.T) {
	t.Parallel()

	store := &slowStore{deadlines: 0}
	next := testKey(t)
	hr := protocol.HeartbeatResponse{Cancel: nil, Lost: nil, RotateKey: true, Draining: false}

	pending, _ := scriptLoop(t, next, store)
	pending.checkKeys(t.Context(), hr, next)

	fresh, _ := scriptLoop(t, nil, store)
	fresh.checkKeys(t.Context(), hr, fresh.keys.key())

	if store.deadlines != 2 {
		t.Fatalf("%d calls with a deadline, want 2", store.deadlines)
	}
}

// TestStoreErrorHidesTheText checks that the log gets no text of the store: it
// could hold a key.
//
// Removal test: write err.Error() in storeError.
func TestStoreErrorHidesTheText(t *testing.T) {
	t.Parallel()

	err := fmt.Errorf("write SECRET: %w", &fs.PathError{Op: "write", Path: "SECRET", Err: syscall.ENOSPC})

	got := storeError(err).Value.String()
	if strings.Contains(got, "SECRET") || !strings.Contains(got, syscall.ENOSPC.Error()) {
		t.Fatalf("storeError = %q, want the system error only", got)
	}
}

// TestNewDropsADamagedNextKey checks that a next key that is not whole is not
// used, and that a damaged current key is refused.
//
// Removal test: check only the length in wholeKey.
func TestNewDropsADamagedNextKey(t *testing.T) {
	t.Parallel()

	good := testKey(t)

	for name, flip := range map[string]int{"seed": 0, "public half": ed25519.PrivateKeySize - 1} {
		bad := slices.Clone(good)
		bad[flip] ^= 1

		if l, _ := scriptLoop(t, bad, &noStore{calls: 0}); l.keys.state().next != nil {
			t.Errorf("damaged %s: the loop uses the next key", name)
		}

		l, _ := scriptLoop(t, nil, nil)
		cfg := l.cfg
		cfg.Key = bad

		if _, err := New(cfg); !errors.Is(err, ErrInvalid) {
			t.Errorf("damaged %s of the current key: New = %v, want ErrInvalid", name, err)
		}
	}

	if l, _ := scriptLoop(t, good[:10], &noStore{calls: 0}); l.keys.state().next != nil {
		t.Error("a short key: the loop uses the next key")
	}
}

// TestRepeatRotationAfterALostAnswer checks that a rotation with no answer goes
// out again, and a refused one does not.
//
// Removal test: remove a call of setRepeat from rotate.
func TestRepeatRotationAfterALostAnswer(t *testing.T) {
	t.Parallel()

	l, tr := scriptLoop(t, testKey(t), &noStore{calls: 0}, 0, http.StatusUnauthorized)

	l.keys.setRepeat(false)

	s := l.keys.state()
	l.rotate(t.Context(), s.current, s.next)

	for range 3 {
		l.repeatRotation(t.Context())
	}

	if len(tr.calls) != 2 || l.keys.state().next == nil {
		t.Fatalf("%d rotations, want 2 and an open rotation", len(tr.calls))
	}
}
