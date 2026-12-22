package client

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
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

// TestPostKeepsTheKeysAfterAFailedSecondTry checks that a next key becomes the
// current one only when the server accepted it.
//
// Removal test: call useNext in post after each answer.
func TestPostKeepsTheKeysAfterAFailedSecondTry(t *testing.T) {
	t.Parallel()

	for _, second := range []int{http.StatusUnauthorized, http.StatusInternalServerError, http.StatusTooManyRequests} {
		next := testKey(t)
		l, tr := scriptLoop(t, next, &noStore{calls: 0}, http.StatusUnauthorized, second)
		current := slices.Clone(l.keys.key())

		if _, err := l.post(t.Context(), protocol.PathPoll, nil); err != nil {
			t.Fatalf("post = %v, want nil", err)
		}

		if s := l.keys.state(); len(tr.calls) != 2 || !s.current.Equal(current) || !next.Equal(s.next) || s.unsaved {
			t.Errorf("second answer %d: the ring changed its keys", second)
		}
	}
}

// TestCheckKeysPromotesBeforeANewKey checks that a loop with an accepted key
// that is not stored makes no other key, also when the server asks for one.
//
// Removal test: remove the case unsaved from checkKeys.
func TestCheckKeysPromotesBeforeANewKey(t *testing.T) {
	t.Parallel()

	keys := &noStore{calls: 0}
	next := testKey(t)
	l, tr := scriptLoop(t, next, keys)

	l.useNext(t.Context(), next)
	l.checkKeys(t.Context(), protocol.HeartbeatResponse{Cancel: nil, Lost: nil, RotateKey: true, Draining: false})

	if s := l.keys.state(); keys.calls != 1 || len(tr.calls) != 0 || s.unsaved || s.next != nil ||
		!s.current.Equal(next) {
		t.Fatalf("%d store calls and %d requests, want one Promote and no request", keys.calls, len(tr.calls))
	}

	// A repeat that comes late finds no open rotation and does nothing.
	l.repeatRotation(t.Context())

	if len(tr.calls) != 0 || keys.calls != 1 {
		t.Fatal("a repeat with no open rotation sent a request or made a key")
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
