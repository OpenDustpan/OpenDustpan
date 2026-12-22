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
	"time"

	"opendustpan.org/opendustpan/pkg/launcher/session"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// KeyStore keeps the keys of a runner where they survive a restart. It holds
// at most two: the current key, and the next key of a rotation that is not
// complete. After a restart, the program gives both to the loop as Config.Key
// and Config.NextKey.
//
// The loop calls one method at a time. Neither method may put a key in its
// error, because the loop writes the error to the log.
type KeyStore interface {
	// SaveNext stores next beside the current key. When it returns nil, next
	// must survive a crash: the server can replace the key of the runner at
	// once after that. The loop sends no rotation after an error.
	SaveNext(ctx context.Context, next ed25519.PrivateKey) error
	// Promote makes key, which SaveNext stored, the current key and removes
	// the old one. The loop calls it only after the server accepted a request
	// with key. After an error, the loop calls it again.
	Promote(ctx context.Context, key ed25519.PrivateKey) error
}

// keyRing holds the keys of the loop. The server changes the key of a runner in
// one write, and its answer can get lost, so for a time only the server knows
// which of two keys is right. The ring keeps both until a request with the next
// key succeeds.
type keyRing struct {
	mu      sync.Mutex
	current ed25519.PrivateKey
	// next is the key of a rotation with no known result, or nil.
	next ed25519.PrivateKey
	// repeat is true when the loop must send the rotation to next again, because
	// it does not know whether the server has it.
	repeat bool
	// unsaved is true from the time that next became current until the store
	// promoted it.
	unsaved bool
}

func newKeyRing(current, next ed25519.PrivateKey) *keyRing {
	r := &keyRing{
		mu: sync.Mutex{}, current: slices.Clone(current), next: nil, repeat: false, unsaved: false,
	}

	// A store that crashed in Promote can give the same key two times.
	if len(next) != 0 && !next.Equal(current) {
		r.next, r.repeat = slices.Clone(next), true
	}

	return r
}

// key returns the current key.
func (r *keyRing) key() ed25519.PrivateKey {
	r.mu.Lock()
	defer r.mu.Unlock()

	return r.current
}

// after returns the key to try after the server refused the proof of used: the
// current key when it changed since, else the next key of an open rotation. It
// returns nil when there is none.
func (r *keyRing) after(used ed25519.PrivateKey) ed25519.PrivateKey {
	r.mu.Lock()
	defer r.mu.Unlock()

	if !used.Equal(r.current) {
		return r.current
	}

	return r.next
}

// accepted records that the server accepted key. It reports whether the next
// key became the current one.
func (r *keyRing) accepted(key ed25519.PrivateKey) bool {
	r.mu.Lock()
	defer r.mu.Unlock()

	if r.next == nil || !key.Equal(r.next) {
		return false
	}

	r.current, r.next, r.repeat, r.unsaved = r.next, nil, false, true

	return true
}

// keyState is a copy of the state of a keyRing.
type keyState struct {
	current, next   ed25519.PrivateKey
	repeat, unsaved bool
}

func (r *keyRing) state() keyState {
	r.mu.Lock()
	defer r.mu.Unlock()

	return keyState{current: r.current, next: r.next, repeat: r.repeat, unsaved: r.unsaved}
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

func (r *keyRing) promoted() {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.unsaved = false
}

// Send sends a POST to path, signed with the key that the runner has now, with
// a JSON body (nil sends none). A program that uses the loop sends its own calls
// of the runner protocol with it, for example the handoff: a rotation can
// change the key at each time. It returns an answer of each status; an error
// means that there is no valid answer.
func (l *Loop) Send(ctx context.Context, path string, body any) (session.Response, error) {
	return l.post(ctx, path, body)
}

// checkKeys saves an accepted key, or starts the rotation that the heartbeat
// answer hr asks for. It runs after that heartbeat, so the server accepted the
// current key. Only the goroutine of the heartbeats calls it, so only one
// goroutine makes and stores keys.
//
// It decides with one copy of the state. A poll can end a rotation at each
// time: with a second look, the loop could take the rotation as closed, and
// store a third key before it promoted the second one.
func (l *Loop) checkKeys(ctx context.Context, hr protocol.HeartbeatResponse) {
	s := l.keys.state()

	switch {
	case s.unsaved:
		l.promote(ctx, s.current)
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
				errorAttr("error", err))

			return
		}

		l.rotate(ctx, s.current, next)
	}
}

// promote stores the accepted key as the current key. After a failure the loop
// goes on with the key in memory and calls it again after the next heartbeat. A
// restart before that has both keys, so it does not lose the runner.
func (l *Loop) promote(ctx context.Context, key ed25519.PrivateKey) {
	if err := l.cfg.Keys.Promote(ctx, slices.Clone(key)); err != nil {
		l.log.ErrorContext(ctx, "the runner cannot store its new key as the current key: it tries again",
			slog.String("key", keyID(key)), errorAttr("error", err))

		return
	}

	l.keys.promoted()
	l.log.InfoContext(ctx, "the runner stored its new key as the current key", slog.String("key", keyID(key)))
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
		l.useNext(ctx, next)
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

	if err = l.cfg.Keys.SaveNext(ctx, slices.Clone(next)); err != nil {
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

	resp, err := l.postWith(ctx, current, protocol.PathRotate, raw)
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

// useNext makes key the current key after the server accepted it.
func (l *Loop) useNext(ctx context.Context, key ed25519.PrivateKey) {
	if l.keys.accepted(key) {
		l.log.InfoContext(ctx, "the server accepted the new key of the runner", slog.String("key", keyID(key)))
	}
}

func publicOf(key ed25519.PrivateKey) ed25519.PublicKey {
	return ed25519.PublicKey(slices.Clone(key[ed25519.PrivateKeySize-ed25519.PublicKeySize:]))
}

// keyID is the ID of the public key, as the audit log of the server shows it.
func keyID(key ed25519.PrivateKey) string {
	k := runner.Key{Public: publicOf(key), CreatedAt: time.Time{}}

	return k.ID()
}
