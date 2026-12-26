package client

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"syscall"
	"time"

	"opendustpan.org/opendustpan/pkg/launcher/session"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// storeTimeout bounds one call of the key store. The calls run between two
// heartbeats, and a server marks a runner with no heartbeat as offline.
const storeTimeout = 10 * time.Second

// rotateTimeout bounds one rotation request. It goes out before the first poll
// and before a heartbeat, so a route that hangs must not hold them.
const rotateTimeout = 10 * time.Second

// proofTries is how many times the loop sends one request whose proof the server
// refuses, with the other key each time, while a rotation is open.
const proofTries = 3

// KeyStore keeps the keys of a runner where they survive a restart. It holds
// at most two: the current key, and the next key of a rotation that is not
// complete. After a restart, the program gives both to the loop as Config.Key
// and Config.NextKey, in that order.
//
// The loop calls one method at a time. Each method must end when its context
// ends. The loop does not wait for longer, and it starts no other call before
// the late one ends, so a rotation cannot go on. A method that returned an error
// must write nothing later. Each write must be atomic: after a crash, the
// current key is the old one or the new one, never a part of one. No method may
// put a key in its error. The loop logs only the type and the system error of
// it.
type KeyStore interface {
	// SaveNext stores next beside the current key, in place of an older next
	// key. When it returns nil, next must survive a crash: the server can
	// replace the key of the runner at once after that. The loop sends no
	// rotation after an error.
	SaveNext(ctx context.Context, next ed25519.PrivateKey) error
	// Promote makes key, which SaveNext stored, the current key and removes
	// the old one. The loop calls it only after the server accepted a heartbeat
	// with key. After an error, the loop calls it again, so it must succeed when
	// key is the current key already. No new rotation starts before it succeeds.
	Promote(ctx context.Context, key ed25519.PrivateKey) error
}

// keyRing holds the keys of the loop. The server changes the key of a runner in
// one write, and its answer can get lost, so for a time only the server knows
// which of two keys is right. The ring keeps both until a heartbeat with the
// next key succeeds and the store promoted it. Only the goroutine of the
// heartbeats changes the two keys.
type keyRing struct {
	mu      sync.Mutex
	current ed25519.PrivateKey
	// next is the key of an open rotation, or nil.
	next ed25519.PrivateKey
	// repeat is true when the loop must send the rotation to next again, because
	// it does not know whether the server has it.
	repeat bool
	// preferNext is true when next signs the first try of a request. It is only
	// a hint: the other key signs the next try.
	preferNext bool
	// ended counts the rotations that ended.
	ended int
}

// signer is a key for one try of a request.
type signer struct {
	key ed25519.PrivateKey
	// ended is the number of ended rotations at the time of the choice.
	ended int
}

func newKeyRing(current, next ed25519.PrivateKey) *keyRing {
	r := &keyRing{
		mu: sync.Mutex{}, current: slices.Clone(current), next: nil, repeat: false, preferNext: false,
		ended: 0,
	}

	// A store that crashed in Promote can give the same key two times.
	if len(next) != 0 && !next.Equal(current) {
		r.next, r.repeat = slices.Clone(next), true
	}

	return r
}

// key returns the key for the first try of a request.
func (r *keyRing) key() signer {
	r.mu.Lock()
	defer r.mu.Unlock()

	if r.preferNext && r.next != nil {
		return signer{key: r.next, ended: r.ended}
	}

	return signer{key: r.current, ended: r.ended}
}

// other returns the key to try after the server refused the proof of used. It
// reports false when there is none.
//
// The refusal can be old: the rotation ended while the request was on its way,
// and the server did not have the next key yet when it refused it. That key is
// the current key now, so it gets one more try.
func (r *keyRing) other(used signer) (signer, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()

	switch {
	case !used.key.Equal(r.current) || used.ended != r.ended:
		return signer{key: r.current, ended: r.ended}, true
	case r.next != nil:
		return signer{key: r.next, ended: r.ended}, true
	default:
		return used, false
	}
}

// prefer makes key the key of the first try. It drops no key: an answer can come
// from a proxy, or from a server that lost its write.
func (r *keyRing) prefer(key ed25519.PrivateKey) {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.preferNext = r.next != nil && key.Equal(r.next)
}

// keyState is a copy of the state of a keyRing.
type keyState struct {
	current, next ed25519.PrivateKey
	repeat        bool
}

func (r *keyRing) state() keyState {
	r.mu.Lock()
	defer r.mu.Unlock()

	return keyState{current: r.current, next: r.next, repeat: r.repeat}
}

func (r *keyRing) setNext(key ed25519.PrivateKey) {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.next = key
}

func (r *keyRing) setRepeat(repeat bool) {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.repeat = repeat && r.next != nil
}

// promoted ends the rotation: key is the only key.
func (r *keyRing) promoted(key ed25519.PrivateKey) {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.current, r.next, r.repeat, r.preferNext = key, nil, false, false
	r.ended++
}

// wholeKey reports whether key is an Ed25519 private key whose public half
// belongs to its seed. A key with another public half must never sign: two such
// signatures can give the private key away.
func wholeKey(key ed25519.PrivateKey) bool {
	return len(key) == ed25519.PrivateKeySize && ed25519.NewKeyFromSeed(key.Seed()).Equal(key)
}

// storeError is the log attribute of an error of the key store. It has the type
// and the system error, and never the text: a store that breaks its contract
// could put a key there.
func storeError(err error) slog.Attr {
	inner := err
	for next := errors.Unwrap(inner); next != nil; next = errors.Unwrap(inner) {
		inner = next
	}

	text := fmt.Sprintf("an error of the type %T", inner)

	if errno, ok := errors.AsType[syscall.Errno](err); ok {
		text += ": " + errno.Error()
	}

	if errors.Is(err, errStoreLate) {
		text = errStoreLate.Error()
	}

	return slog.String("error", text)
}

// errStoreLate reports a call of the key store that did not end in time.
var errStoreLate = errors.New("the key store did not answer in time")

// callStore runs one call of the key store and waits storeTimeout at most.
// Only the goroutine of the heartbeats calls it. While a late call still runs,
// each other call fails: its write could come after the write of the new call
// and replace the key that the server has.
func (l *Loop) callStore(ctx context.Context, call func(ctx context.Context) error) error {
	select {
	case l.storeFree <- struct{}{}:
	default:
		return errStoreLate
	}

	// Defense in depth: the store must obey the context. The loop does not rely
	// on it, because a write to a disk that hangs can ignore it.
	ctx, cancel := context.WithTimeout(ctx, storeTimeout)
	defer cancel()

	done := make(chan error, 1)

	go func() {
		err := call(ctx)

		<-l.storeFree

		done <- err
	}()

	// Not the end of ctx: when the loop stops, a write can still go on, and the
	// next start of the loop must not read the keys before it.
	late := time.NewTimer(storeTimeout)
	defer late.Stop()

	select {
	case err := <-done:
		return err
	case <-late.C:
		return errStoreLate
	}
}

// Send sends a POST to path, signed with the key that the runner has now, with
// a JSON body (nil sends none). A program that uses the loop sends its own calls
// of the runner protocol with it, for example the handoff: a rotation can
// change the key at each time. It returns an answer of each status; an error
// means that there is no valid answer.
func (l *Loop) Send(ctx context.Context, path string, body any) (session.Response, error) {
	return l.post(ctx, path, body)
}

// checkKeys ends or starts a rotation after a heartbeat with the valid answer
// hr. signedBy is the key that signed that heartbeat, so the server holds it. No
// other answer ends a rotation. Only the goroutine of the heartbeats calls it.
func (l *Loop) checkKeys(ctx context.Context, hr protocol.HeartbeatResponse, signedBy ed25519.PrivateKey) {
	s := l.keys.state()

	switch {
	case s.next != nil && signedBy.Equal(s.next):
		l.promote(ctx, s.next)
	case !hr.RotateKey:
	case l.cfg.Keys == nil:
		l.log.WarnContext(ctx, "the server asks for a new key, and the runner has no key store: "+
			"the key expires and the runner must join again", slog.Duration("max_age", runner.MaxKeyAge))
	case s.next != nil:
		l.rotate(ctx, s.current, s.next)
	default:
		next, err := l.newKey(ctx)
		if err != nil {
			l.log.ErrorContext(ctx, "the runner cannot make its new key: it keeps the old key and tries again",
				storeError(err))

			return
		}

		l.rotate(ctx, s.current, next)
	}
}

// promote stores key as the current key and ends the rotation. After a failure
// the loop keeps both keys and tries again after the next heartbeat.
func (l *Loop) promote(ctx context.Context, key ed25519.PrivateKey) {
	stored := slices.Clone(key)

	err := l.callStore(ctx, func(ctx context.Context) error { return l.cfg.Keys.Promote(ctx, stored) })
	if err != nil {
		l.log.ErrorContext(ctx, "the runner cannot store its new key as the current key: it tries again",
			slog.String("key", keyID(key)), storeError(err))

		return
	}

	l.keys.promoted(key)
	l.log.InfoContext(ctx, "the runner replaced its key", slog.String("key", keyID(key)))
}

// repeatRotation sends an open rotation again when its result is not known. The
// server takes a repeat from the old key for runner.RotateGrace, so a lost
// answer gives no refused request.
func (l *Loop) repeatRotation(ctx context.Context) {
	if s := l.keys.state(); s.repeat {
		l.rotate(ctx, s.current, s.next)
	}
}

// rotate sends the rotation from current to next, which the store holds. A
// failure never ends the loop: the current key still works, or the next one
// does, and post tries both.
func (l *Loop) rotate(ctx context.Context, current, next ed25519.PrivateKey) {
	err := l.sendRotation(ctx, current, next)

	switch {
	case err == nil:
		// The old key stays until a heartbeat with the new one succeeds.
		l.keys.setRepeat(false)
		l.keys.prefer(next)
		l.log.InfoContext(ctx, "the server accepted the rotation of the key", slog.String("key", keyID(next)))
	case ctx.Err() != nil:
	case errors.Is(err, ErrUnavailable):
		l.keys.setRepeat(true)
		l.log.WarnContext(ctx, "the rotation of the key has no answer: the runner sends it again",
			slog.String("key", keyID(next)), errorAttr("error", err))
	default:
		l.keys.setRepeat(false)
		l.log.WarnContext(ctx, "the server refused the rotation of the key",
			slog.String("key", keyID(next)), errorAttr("error", err))
	}
}

// newKey makes the next key and stores it. The ring gets it only after the
// store has it.
func (l *Loop) newKey(ctx context.Context) (ed25519.PrivateKey, error) {
	_, next, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("generate the key: %w", err)
	}

	stored := slices.Clone(next)

	err = l.callStore(ctx, func(ctx context.Context) error { return l.cfg.Keys.SaveNext(ctx, stored) })
	if err != nil {
		return nil, fmt.Errorf("store the key: %w", err)
	}

	l.keys.setNext(next)

	return next, nil
}

// sendRotation asks the server to replace current with next. Only the current
// key signs the request: the server takes a repeated rotation from the old key.
func (l *Loop) sendRotation(ctx context.Context, current, next ed25519.PrivateKey) error {
	public := publicOf(next)
	challenge := runner.RotateChallenge(l.cfg.RunnerID, runner.Key{Public: public, CreatedAt: time.Time{}})

	raw, err := encodeBody(protocol.PathRotate, protocol.RotateRequest{
		PublicKey: public, NextProof: ed25519.Sign(next, challenge),
	})
	if err != nil {
		return err
	}

	sendCtx, cancel := context.WithTimeout(ctx, rotateTimeout)
	defer cancel()

	resp, err := l.postWith(sendCtx, current, protocol.PathRotate, raw)
	if err != nil && sendCtx.Err() != nil && ctx.Err() == nil {
		// The server can have the new key, so the result is not known.
		return fmt.Errorf("%w: %w", ErrUnavailable, err)
	}

	if err != nil {
		return err
	}

	if resp.Status == statusNoContent {
		return nil
	}

	err = answerError(resp)
	if err != nil {
		return err
	}

	return fmt.Errorf("%w: the status %d is not valid for a rotation", ErrInvalid, resp.Status)
}

func publicOf(key ed25519.PrivateKey) ed25519.PublicKey {
	return ed25519.PublicKey(slices.Clone(key[ed25519.PrivateKeySize-ed25519.PublicKeySize:]))
}

// keyID is the ID of the public key, as the audit log of the server shows it.
func keyID(key ed25519.PrivateKey) string {
	k := runner.Key{Public: publicOf(key), CreatedAt: time.Time{}}

	return k.ID()
}
