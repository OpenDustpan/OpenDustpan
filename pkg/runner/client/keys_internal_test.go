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
	"sync/atomic"
	"syscall"
	"testing"
	"testing/synctest"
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
		Server:      "https://dustpan.example",
		Transport:   tr,
		RunnerID:    "rn-1",
		Key:         testKey(t),
		NextKey:     next,
		Keys:        keys,
		Release:     "0.0.1",
		Lease:       runner.DefaultLease,
		Concurrency: 0,
		Wait:        time.Second,
		Ticker:      nil,
		Now:         func() time.Time { return time.Unix(1_800_000_000, 0) },
		Random:      nil,
		Logger:      slog.New(slog.DiscardHandler),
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
		current := slices.Clone(l.keys.key().key)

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

		if !l.keys.key().key.Equal(want) {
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
	current := l.keys.key().key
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

// stuckStore ignores its context until open is closed, as a write to a disk that
// hangs.
type stuckStore struct {
	open  chan struct{}
	calls atomic.Int64
}

func (s *stuckStore) SaveNext(context.Context, ed25519.PrivateKey) error { return s.wait() }

func (s *stuckStore) Promote(context.Context, ed25519.PrivateKey) error { return s.wait() }

func (s *stuckStore) wait() error {
	s.calls.Add(1)

	<-s.open

	return nil
}

// TestAStuckStoreDoesNotStopTheHeartbeats checks that the loop waits a short time
// for a store that ignores its context, and starts no other call before the late
// one ended.
//
// Removal test: call the store in the goroutine of the heartbeats, remove
// storeTimeout, or remove storeFree.
func TestAStuckStoreDoesNotStopTheHeartbeats(t *testing.T) {
	t.Parallel()

	hr := protocol.HeartbeatResponse{Cancel: nil, Lost: nil, RotateKey: true, Draining: false}

	for name, next := range map[string]ed25519.PrivateKey{"SaveNext": nil, "Promote": testKey(t)} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) { heartbeatsWithAStuckStore(t, hr, next) })
		})
	}
}

func heartbeatsWithAStuckStore(t *testing.T, hr protocol.HeartbeatResponse, next ed25519.PrivateKey) {
	t.Helper()

	store := &stuckStore{open: make(chan struct{}), calls: atomic.Int64{}}
	l, tr := scriptLoop(t, next, store, http.StatusNoContent)

	signedBy := next
	if next == nil {
		signedBy = l.keys.key().key
	}

	tooLate := startTimer(10*time.Second + 1)

	for range 3 {
		l.checkKeys(t.Context(), hr, signedBy)
	}

	if late := tooLate(); late || store.calls.Load() != 1 || len(tr.calls) != 0 {
		t.Errorf("above 10s = %v, %d calls and %d requests; want 10s at most, 1 call and no request",
			late, store.calls.Load(), len(tr.calls))
	}

	close(store.open)
	synctest.Wait()

	l.checkKeys(t.Context(), hr, signedBy)

	if store.calls.Load() != 2 {
		t.Error("the loop did not call the store again after the late call ended")
	}
}

// TestAStopWaitsForTheStore checks that a stop of the loop does not leave a write
// of the key store behind: a new start would read the keys before it.
//
// Removal test: end the wait of callStore at the end of its context.
func TestAStopWaitsForTheStore(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		store := &stuckStore{open: make(chan struct{}), calls: atomic.Int64{}}
		l, _ := scriptLoop(t, nil, store)
		ctx, cancel := context.WithCancel(t.Context())
		storeEnded, tooLate := startTimer(2*time.Second), startTimer(2*time.Second+1)

		time.AfterFunc(time.Second, cancel)
		time.AfterFunc(2*time.Second, func() { close(store.open) })

		if _, err := l.newKey(ctx); err != nil || !storeEnded() || tooLate() {
			t.Fatalf("newKey = %v, want nil at the end of the call of the store, after 2s", err)
		}
	})
}

// startTimer returns a function that reports whether d passed after this call.
// Call it in a synctest bubble.
func startTimer(d time.Duration) func() bool {
	timer := time.NewTimer(d)

	return func() bool {
		select {
		case <-timer.C:
			return true
		default:
			return false
		}
	}
}

// hangingTransport gives no answer before the end of the context.
type hangingTransport struct{}

func (hangingTransport) Do(ctx context.Context, _ *session.Request) (*Answer, error) {
	<-ctx.Done()

	return nil, fmt.Errorf("the server: %w", ctx.Err())
}

// TestAStuckRotationHasADeadline checks that a rotation with no answer holds the
// other requests for a short time only, and that the loop sends it again.
//
// Removal test: remove rotateTimeout, or do not report its end as ErrUnavailable.
func TestAStuckRotationHasADeadline(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		l, _ := scriptLoop(t, testKey(t), &noStore{calls: 0})
		l.cfg.Transport = hangingTransport{}
		tooLate := startTimer(10*time.Second + 1)

		l.repeatRotation(t.Context())

		if late := tooLate(); late || !l.keys.state().repeat {
			t.Fatalf("above 10s = %t, repeat = %t; want 10s at most and a repeat", late, l.keys.state().repeat)
		}
	})
}

// TestAnOldRefusalGetsTheCurrentKey checks a request with the next key that the
// server refused before it had that key, when the rotation ended before the
// answer came. The refusal says nothing about the current key.
//
// Removal test: remove the check of ended from other.
func TestAnOldRefusalGetsTheCurrentKey(t *testing.T) {
	t.Parallel()

	next := testKey(t)
	l, tr := scriptLoop(t, next, &noStore{calls: 0}, http.StatusUnauthorized, http.StatusNoContent)
	l.keys.prefer(next)

	l.cfg.Transport = transportFunc(func(ctx context.Context, req *session.Request) (*Answer, error) {
		if len(tr.calls) == 0 {
			l.keys.promoted(next)
		}

		return tr.Do(ctx, req)
	})

	resp, by, err := l.postSigned(t.Context(), protocol.PathPoll, nil)
	if err != nil || resp.Status != http.StatusNoContent || !by.Equal(next) || len(tr.calls) != 2 {
		t.Fatalf(
			"answer %d after %d requests, %v; want 204 after 2 with the current key",
			resp.Status,
			len(tr.calls),
			err,
		)
	}

	// With no open rotation, a refused key gets no other try.
	tr.statuses = append(tr.statuses, http.StatusUnauthorized)

	resp, _, err = l.postSigned(t.Context(), protocol.PathPoll, nil)
	if err != nil || resp.Status != http.StatusUnauthorized || len(tr.calls) != 3 {
		t.Fatalf("answer %d after %d requests, %v; want one refusal", resp.Status, len(tr.calls)-2, err)
	}
}

type transportFunc func(ctx context.Context, req *session.Request) (*Answer, error)

func (f transportFunc) Do(ctx context.Context, req *session.Request) (*Answer, error) {
	return f(ctx, req)
}

// wipeStore clears each key that it gets, and fails with an error that holds it.
type wipeStore struct{ err bool }

func (s wipeStore) SaveNext(_ context.Context, key ed25519.PrivateKey) error { return s.wipe(key) }

func (s wipeStore) Promote(_ context.Context, key ed25519.PrivateKey) error { return s.wipe(key) }

func (s wipeStore) wipe(key ed25519.PrivateKey) error {
	text := fmt.Sprintf("SECRET %x", []byte(key))

	clear(key)

	if s.err {
		return fmt.Errorf("%s: %w", text, errNoSave)
	}

	return nil
}

// TestStoreGetsACopyOfTheKey checks that a store that clears its argument does
// not clear the key of the loop.
//
// Removal test: give the key of the ring to the store.
func TestStoreGetsACopyOfTheKey(t *testing.T) {
	t.Parallel()

	hr := protocol.HeartbeatResponse{Cancel: nil, Lost: nil, RotateKey: true, Draining: false}
	l, _ := scriptLoop(t, nil, wipeStore{err: false}, http.StatusNoContent)

	l.checkKeys(t.Context(), hr, l.keys.key().key)

	next := l.keys.state().next
	if !wholeKey(next) {
		t.Fatal("SaveNext cleared the next key of the loop")
	}

	l.checkKeys(t.Context(), hr, next)

	if s := l.keys.state(); s.next != nil || !wholeKey(s.current) {
		t.Fatal("Promote cleared the current key of the loop")
	}
}

// TestRotationLogsNoStoreText checks the log records of both failed calls.
//
// Removal test: log the error with errorAttr in promote or in checkKeys.
func TestRotationLogsNoStoreText(t *testing.T) {
	t.Parallel()

	hr := protocol.HeartbeatResponse{Cancel: nil, Lost: nil, RotateKey: true, Draining: false}

	for name, next := range map[string]ed25519.PrivateKey{"SaveNext": nil, "Promote": testKey(t)} {
		var out strings.Builder

		l, _ := scriptLoop(t, next, wipeStore{err: true})
		l.log = slog.New(slog.NewTextHandler(&out, nil))

		signedBy := next
		if next == nil {
			signedBy = l.keys.key().key
		}

		l.checkKeys(t.Context(), hr, signedBy)

		if got := out.String(); strings.Contains(got, "SECRET") || !strings.Contains(got, "*errors.errorString") {
			t.Errorf("%s: log = %q, want the type of the error only", name, got)
		}
	}
}

// TestRingTakesTheSameKeyOnce checks the keys that a store gives after a crash in
// Promote.
//
// Removal test: remove the comparison of the keys from newKeyRing.
func TestRingTakesTheSameKeyOnce(t *testing.T) {
	t.Parallel()

	key := testKey(t)

	if s := newKeyRing(key, key).state(); s.next != nil || s.repeat {
		t.Fatal("the same key opened a rotation")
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
	if strings.Contains(got, "SECRET") || !strings.Contains(got, "syscall.Errno: "+syscall.ENOSPC.Error()) {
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
