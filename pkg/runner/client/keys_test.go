package client_test

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/launcher/session"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/runner/client"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

var (
	errDisk    = errors.New("the disk is full")
	errCrashed = errors.New("the runner crashed")
	proofForm  = regexp.MustCompile(`^v1 sub=(\S+) t=(\d+) n=(\S+) sig=(\S+)$`)
)

// diskKeys is the key store of a runner that can fail and crash. Its fields
// survive a crash.
type diskKeys struct {
	mu            sync.Mutex
	current, next ed25519.PrivateKey
	saves         int
	// failSaves and failPromotes count the calls that fail next.
	failSaves, failPromotes int
	// crash runs in a call: "save" after the write of the next key, "promote"
	// before the write. It returns an error when the runner is gone.
	crash func(at string) error
}

// SaveNext implements client.KeyStore.
func (d *diskKeys) SaveNext(_ context.Context, next ed25519.PrivateKey) error {
	d.mu.Lock()
	defer d.mu.Unlock()

	if d.failSaves > 0 {
		d.failSaves--

		return errDisk
	}

	d.next = slices.Clone(next)
	d.saves++

	return d.crash("save")
}

// Promote implements client.KeyStore.
func (d *diskKeys) Promote(_ context.Context, key ed25519.PrivateKey) error {
	d.mu.Lock()
	defer d.mu.Unlock()

	if d.failPromotes > 0 {
		d.failPromotes--

		return errDisk
	}

	if err := d.crash("promote"); err != nil {
		return err
	}

	d.current, d.next = slices.Clone(key), nil

	return nil
}

// diskState is a copy of the keys of the disk and the number of keys made.
type diskState struct {
	current, next ed25519.PrivateKey
	saves         int
}

func (d *diskKeys) state() diskState {
	d.mu.Lock()
	defer d.mu.Unlock()

	return diskState{current: d.current, next: d.next, saves: d.saves}
}

// keyServer is a server that keeps one runner and applies the real rules of the
// domain to each proof and each rotation.
type keyServer struct {
	mu     sync.Mutex
	runner runner.Runner
	now    time.Time
	// rotations counts the changes of the key.
	rotations  int
	heartbeats int
	// first is the path of the first request after a start of the runner.
	first string
	// loseRotation drops that many answers of the rotation after its commit.
	loseRotation int
	// forget answers that many rotations with a success and stores nothing, as a
	// server that loses its last write.
	forget int
	// faults holds the status that the server gives to the next requests of a
	// path after the check of the proof.
	faults map[string][]int
	// onRotate runs after the commit of a rotation.
	onRotate func()
	// crashed makes each call fail: the process of the runner is gone.
	crashed bool
}

// Do implements client.Transport.
func (s *keyServer) Do(ctx context.Context, req *session.Request) (*client.Answer, error) {
	if req.Path == protocol.PathPoll {
		// An idle poll must not take the processor.
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("poll: %w", ctx.Err())
		case <-time.NewTimer(time.Millisecond).C:
		}
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if s.crashed {
		return nil, errCrashed
	}

	if s.first == "" {
		s.first = req.Path
	}

	keys := s.runner.ProofKeys(s.now)
	if req.Path == protocol.PathRotate {
		keys = s.runner.RotationKeys(s.now)
	}

	signer, ok := s.signer(keys, req)
	if !ok {
		return refuse(http.StatusUnauthorized, protocol.ErrorBadProof)
	}

	if ans := s.fault(req.Path); ans != 0 {
		return refuse(ans, "internal")
	}

	switch req.Path {
	case protocol.PathRotate:
		return s.rotate(signer, req.Body)
	case protocol.PathHeartbeat:
		s.heartbeats++

		return answerOf(http.StatusOK, protocol.HeartbeatResponse{
			Cancel: nil, Lost: nil, Draining: false,
			RotateKey: s.now.Sub(s.runner.Key.CreatedAt) > runner.RotateKeyAfter,
		})
	default:
		return &client.Answer{Status: http.StatusNoContent, RetryAfter: 0, Body: nil}, nil
	}
}

func (s *keyServer) signer(keys []runner.Key, req *session.Request) (runner.Key, bool) {
	none := runner.Key{Public: nil, CreatedAt: time.Time{}}

	m := proofForm.FindStringSubmatch(req.Header[protocol.HeaderProof])
	if m == nil {
		return none, false
	}

	at, atErr := strconv.ParseInt(m[2], 10, 64)
	sig, sigErr := base64.RawURLEncoding.DecodeString(m[4])

	if atErr != nil || sigErr != nil {
		return none, false
	}

	sum := sha256.Sum256(req.Body)
	proof := runner.Proof{Subject: m[1], At: time.UnixMilli(at), Nonce: m[3], Signature: sig}

	for _, k := range keys {
		if runner.CheckProof(k, proof, runner.Signed{
			Method: http.MethodPost, PathQuery: req.Path, BodySHA256: sum[:],
		}, s.now) == nil {
			return k, true
		}
	}

	return none, false
}

func (s *keyServer) rotate(signer runner.Key, body []byte) (*client.Answer, error) {
	var req protocol.RotateRequest
	if err := json.Unmarshal(body, &req); err != nil {
		return nil, fmt.Errorf("decode the rotation: %w", err)
	}

	next := runner.Key{Public: req.PublicKey, CreatedAt: s.now}
	if !ed25519.Verify(next.Public, runner.RotateChallenge(s.runner.ID, next), req.NextProof) {
		return refuse(http.StatusUnauthorized, protocol.ErrorBadProof)
	}

	replace, err := s.runner.CheckRotation(signer.ID(), next, s.now)
	if err != nil {
		return refuse(http.StatusUnauthorized, protocol.ErrorBadProof)
	}

	if s.forget > 0 {
		s.forget--

		return &client.Answer{Status: http.StatusNoContent, RetryAfter: 0, Body: nil}, nil
	}

	if replace {
		s.runner.PreviousKey, s.runner.RotatedAt, s.runner.Key = s.runner.Key, s.now, next
		s.rotations++
	}

	s.onRotate()

	if s.crashed || s.loseRotation > 0 {
		s.loseRotation--

		return nil, errNoAnswer
	}

	return &client.Answer{Status: http.StatusNoContent, RetryAfter: 0, Body: nil}, nil
}

func (s *keyServer) fault(path string) int {
	left := s.faults[path]
	if len(left) == 0 {
		return 0
	}

	s.faults[path] = left[1:]

	return left[0]
}

func refuse(status int, code string) (*client.Answer, error) {
	return answerOf(status, protocol.Error{Code: code, Message: "no", Supported: ""})
}

func answerOf(status int, body any) (*client.Answer, error) {
	raw, err := json.Marshal(body)
	if err != nil {
		return nil, fmt.Errorf("encode the answer: %w", err)
	}

	return &client.Answer{Status: status, RetryAfter: 0, Body: io.NopCloser(strings.NewReader(string(raw)))}, nil
}

// rotation is a runner whose key is old enough for a rotation, with its disk and
// its server.
type rotation struct {
	srv  *keyServer
	disk *diskKeys
	logs logCapture
	// old is the key at the start.
	old ed25519.PrivateKey
}

func newRotation(t *testing.T) *rotation {
	t.Helper()

	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}

	var rn runner.Runner

	rn.ID = testRunner
	rn.Key = runner.Key{Public: public, CreatedAt: testNow().Add(-runner.RotateKeyAfter - time.Hour)}

	return &rotation{
		srv: &keyServer{
			mu:           sync.Mutex{},
			runner:       rn,
			now:          testNow(),
			first:        "",
			rotations:    0,
			heartbeats:   0,
			loseRotation: 0,
			forget:       0,
			faults:       map[string][]int{},
			onRotate:     func() {},
			crashed:      false,
		},
		disk: &diskKeys{
			mu: sync.Mutex{}, current: private, next: nil, saves: 0, failSaves: 0, failPromotes: 0,
			crash: func(string) error { return nil },
		},
		logs: newLogCapture(),
		old:  private,
	}
}

// loop starts the program of the runner with the keys of the disk. It sends
// heartbeats all the time.
func (r *rotation) loop(t *testing.T) (*client.Loop, context.Context, context.CancelFunc) {
	t.Helper()

	keys := r.disk.state()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)

	r.srv.mu.Lock()
	r.srv.crashed, r.srv.first = false, ""
	r.srv.mu.Unlock()

	l, err := client.New(client.Config{
		Server: testServer, Transport: r.srv, RunnerID: testRunner, Key: keys.current, NextKey: keys.next, Keys: r.disk,
		Release: "0.0.1", Concurrency: 0, Lease: runner.DefaultLease, Wait: time.Second,
		BeforePoll: nil, Ticker: func(time.Duration) (<-chan time.Time, func()) {
			tick := time.NewTicker(time.Millisecond)

			return tick.C, tick.Stop
		},
		Now: r.now, Random: nil, Logger: slog.New(r.logs),
	})
	if err != nil {
		cancel()
		t.Fatalf("New: %v", err)
	}

	return l, ctx, cancel
}

// run runs the loop until done is true or the loop ends.
func (r *rotation) run(t *testing.T, done func() bool) error {
	t.Helper()

	l, ctx, cancel := r.loop(t)
	defer cancel()

	stopped := make(chan bool, 1)

	go func() {
		stopped <- waitFor(ctx, done)

		cancel()
	}()

	err := l.Run(ctx, func(context.Context, protocol.Work) error { return nil })

	cancel()

	if ok := <-stopped; !ok && err == nil {
		t.Fatal("the condition did not become true")
	}

	if err != nil {
		return fmt.Errorf("run: %w", err)
	}

	return nil
}

func (r *rotation) now() time.Time {
	r.srv.mu.Lock()
	defer r.srv.mu.Unlock()

	return r.srv.now
}

// complete reports whether the disk holds only the key that the server holds,
// and that key is a new one.
func (r *rotation) complete() bool {
	keys := r.disk.state()

	r.srv.mu.Lock()
	defer r.srv.mu.Unlock()

	return r.srv.rotations > 0 && keys.next == nil &&
		publicOf(keys.current).Equal(ed25519.PublicKey(r.srv.runner.Key.Public))
}

func publicOf(key ed25519.PrivateKey) ed25519.PublicKey {
	public, ok := key.Public().(ed25519.PublicKey)
	if !ok {
		return nil
	}

	return public
}

// checkOneRotation checks that the runner made one key and changed its key once,
// and that no private key is in the log.
func (r *rotation) checkOneRotation(t *testing.T) {
	t.Helper()

	keys := r.disk.state()
	if keys.saves != 1 || r.srv.rotations != 1 {
		t.Errorf("%d keys and %d rotations, want 1 and 1", keys.saves, r.srv.rotations)
	}

	r.logs.mu.Lock()
	defer r.logs.mu.Unlock()

	for _, rec := range *r.logs.records {
		text := fmt.Sprint(rec)

		for _, key := range []ed25519.PrivateKey{r.old, keys.current} {
			// The base64 of the first 30 bytes is the same for the seed and the key.
			for _, form := range []string{
				hex.EncodeToString(key.Seed()), base64.StdEncoding.EncodeToString(key[:30]),
				base64.RawURLEncoding.EncodeToString(key[:30]), strings.Trim(fmt.Sprintf("%d", key.Seed()), "[]"),
			} {
				if strings.Contains(text, form) {
					t.Fatal("the log holds a private key")
				}
			}
		}
	}
}

// TestLoopRotatesItsKey checks the rotation with no fault: no request is
// refused, and the disk ends with the new key only.
func TestLoopRotatesItsKey(t *testing.T) {
	t.Parallel()

	r := newRotation(t)

	if err := r.run(t, r.complete); err != nil {
		t.Fatal(err)
	}

	r.checkOneRotation(t)
}

// TestLoopRotationSurvivesEachCrash stops the runner at each step of a rotation
// and starts it again with the keys of the disk, at once and after the time in
// which the server accepts the old key for a repeat. The runner must never be
// locked out.
//
// Removal test: send the rotation before SaveNext, give up the old key at
// SaveNext, or remove the second try of post.
func TestLoopRotationSurvivesEachCrash(t *testing.T) {
	t.Parallel()

	for _, at := range []string{"save", "commit", "promote"} {
		for _, later := range []time.Duration{0, runner.RotateGrace + time.Second, 2 * time.Hour} {
			t.Run(fmt.Sprintf("%s, restart after %v", at, later), func(t *testing.T) {
				t.Parallel()

				r := newRotation(t)
				crashed := r.crashAt(at)

				if err := r.run(t, crashed); err != nil {
					t.Fatalf("before the crash: %v", err)
				}

				r.srv.mu.Lock()
				r.srv.now = r.srv.now.Add(later)
				r.srv.mu.Unlock()

				if err := r.run(t, r.complete); err != nil {
					t.Fatalf("after the restart: %v", err)
				}

				r.checkOneRotation(t)

				// The repeat goes out before each other request, so the server
				// can take it from the old key.
				if r.srv.first != protocol.PathRotate {
					t.Errorf("the first request = %s, want the rotation", r.srv.first)
				}
			})
		}
	}
}

// crashAt makes the runner lose its server at the first time that the step at
// comes, and returns a function that reports it.
func (r *rotation) crashAt(at string) func() bool {
	var once sync.Once

	done := make(chan struct{})
	crash := func() {
		once.Do(func() {
			r.srv.crashed = true

			close(done)
		})
	}

	r.srv.onRotate = func() {
		if at == "commit" {
			crash()
		}
	}
	r.disk.crash = func(step string) error {
		r.srv.mu.Lock()
		defer r.srv.mu.Unlock()

		if step == at {
			crash()
		}

		if r.srv.crashed {
			return errCrashed
		}

		return nil
	}

	return func() bool {
		select {
		case <-done:
			return true
		default:
			return false
		}
	}
}

// TestLoopRotationRepeatsWithTheSameKey checks a lost answer with no restart:
// the runner makes no second key.
func TestLoopRotationRepeatsWithTheSameKey(t *testing.T) {
	t.Parallel()

	r := newRotation(t)
	r.srv.loseRotation = 3

	if err := r.run(t, r.complete); err != nil {
		t.Fatal(err)
	}

	r.checkOneRotation(t)
}

// TestLoopRotationSurvivesALostWrite checks a server that accepts a rotation and
// then does not have it.
//
// Removal test: drop the old key after the answer to the rotation.
func TestLoopRotationSurvivesALostWrite(t *testing.T) {
	t.Parallel()

	r := newRotation(t)
	r.srv.forget = 3

	if err := r.run(t, r.complete); err != nil {
		t.Fatal(err)
	}

	r.checkOneRotation(t)
}

// TestLoopRotationWithManyRequests rotates the key while the program sends its
// own requests: no caller gets a refusal.
//
// Removal test: remove the lock from a method of keyRing, or the second try.
func TestLoopRotationWithManyRequests(t *testing.T) {
	t.Parallel()

	r := newRotation(t)
	r.srv.loseRotation = 2

	l, ctx, stop := r.loop(t)
	defer stop()

	var (
		wg      sync.WaitGroup
		refused atomic.Int64
	)

	for range 8 {
		wg.Go(func() {
			for ctx.Err() == nil {
				resp, err := l.Send(ctx, protocol.PathPoll, nil)
				if err == nil && resp.Status != http.StatusNoContent {
					refused.Add(1)
				}
			}
		})
	}

	wg.Go(func() {
		waitFor(ctx, r.complete)
		stop()
	})

	if err := l.Run(ctx, func(context.Context, protocol.Work) error { return nil }); err != nil {
		t.Errorf("Run = %v, want nil", err)
	}

	stop()
	wg.Wait()

	if refused.Load() != 0 || !r.complete() {
		t.Errorf("%d refused requests, want none and a complete rotation", refused.Load())
	}

	r.checkOneRotation(t)
}

// TestLoopKeepsBothKeysAfterARefusal checks that only a success ends a rotation:
// a refused rotation keeps the old key, and so does a failed request with the
// next key.
//
// Removal test: take each answer as a success in sendRotation or in post.
func TestLoopKeepsBothKeysAfterARefusal(t *testing.T) {
	t.Parallel()

	for name, status := range map[string]int{
		"server error": http.StatusInternalServerError, "too many": http.StatusTooManyRequests, "no change": http.StatusOK,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			r := newRotation(t)
			r.srv.faults[protocol.PathRotate] = []int{status, status}

			if err := r.run(t, r.complete); err != nil {
				t.Fatal(err)
			}

			r.checkOneRotation(t)
		})
	}
}

// TestLoopRotationWithABrokenStore checks that the runner sends no rotation when
// it cannot store the key, and goes on when it cannot promote it.
//
// Removal test: ignore the error of SaveNext.
func TestLoopRotationWithABrokenStore(t *testing.T) {
	t.Parallel()

	r := newRotation(t)
	r.disk.failSaves, r.disk.failPromotes = 3, 3

	if err := r.run(t, func() bool { return r.beats() > 1 }); err != nil {
		t.Fatal(err)
	}

	if keys := r.disk.state(); keys.saves == 0 && (keys.next != nil || r.srv.rotations != 0) {
		t.Fatal("the server has a key that the disk does not have")
	}

	if err := r.run(t, r.complete); err != nil {
		t.Fatal(err)
	}

	r.checkOneRotation(t)
}

func (r *rotation) beats() int {
	r.srv.mu.Lock()
	defer r.srv.mu.Unlock()

	return r.srv.heartbeats
}

// TestLoopEndsWhenNoKeyWorks checks that a runner whose keys the server both
// refuses ends with ErrBadProof and makes no other key.
func TestLoopEndsWhenNoKeyWorks(t *testing.T) {
	t.Parallel()

	r := newRotation(t)

	other, next, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}

	r.disk.next = next
	r.srv.runner.Key.Public = slices.Concat(other[1:], other[:1])

	if err = r.run(t, func() bool { return false }); !errors.Is(err, client.ErrBadProof) {
		t.Fatalf("Run = %v, want ErrBadProof", err)
	}

	if r.disk.saves != 0 || r.srv.rotations != 0 {
		t.Fatalf("%d keys and %d rotations, want none", r.disk.saves, r.srv.rotations)
	}
}

// TestLoopRefusesANextKey checks the configuration of the next key.
func TestLoopRefusesANextKey(t *testing.T) {
	t.Parallel()

	r := newRotation(t)

	noStore := testConfig(t, newFakeServer(nil), newFakeTicks())
	noStore.NextKey = r.disk.current

	if _, err := client.New(noStore); !errors.Is(err, client.ErrInvalid) {
		t.Errorf("no key store: New = %v, want ErrInvalid", err)
	}
}

// TestLoopWithNoKeyStoreKeepsItsKey checks that a loop with no store never sends
// a rotation, and says that the runner must join again.
//
// Removal test: remove the check of Keys from checkKeys.
func TestLoopWithNoKeyStoreKeepsItsKey(t *testing.T) {
	t.Parallel()

	srv := newFakeServer(map[string][]answer{
		protocol.PathHeartbeat: {
			ok(protocol.HeartbeatResponse{Cancel: nil, Lost: nil, Draining: false, RotateKey: true}),
		},
	})
	ticks := newFakeTicks()
	cfg := testConfig(t, srv, ticks)
	logs := newLogCapture()
	cfg.Logger = slog.New(logs)

	l, err := client.New(cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	const text = "the server asks for a new key, and the runner has no key store: " +
		"the key expires and the runner must join again"

	go func() {
		defer cancel()

		if ticks.fireErr(ctx, runner.HeartbeatEvery) != nil {
			return
		}

		waitFor(ctx, func() bool { return logs.has(slog.LevelWarn, text, "") })
	}()

	if err = l.Run(ctx, func(context.Context, protocol.Work) error { return nil }); err != nil {
		t.Fatalf("Run = %v, want nil", err)
	}

	if !logs.has(slog.LevelWarn, text, "") || srv.count(protocol.PathRotate) != 0 {
		t.Fatalf("%d rotations, want none and a log record", srv.count(protocol.PathRotate))
	}
}
