package runnerapi

import (
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"

	"opendustpan.org/opendustpan/internal/api/refusal"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

const (
	pollLimit    = 10
	sessionLimit = 50
	// handoffLimit is the number of handoff tokens of one kind that a claim can
	// get in one second. Each token after the first writes an audit entry, so
	// this limit bounds the entries too. A runner needs one token, and one more
	// when it lost the answer.
	handoffLimit = 2
	idleLimit    = 5 * time.Minute
)

type window struct {
	second int64
	count  int
	last   time.Time
	// accepted holds the last handoff times, oldest first. Other limits leave it nil.
	accepted []time.Time
}

type limiter struct {
	mu      sync.Mutex
	limit   int
	windows map[string]*window
}

func newLimiter(limit int) *limiter {
	return &limiter{mu: sync.Mutex{}, limit: limit, windows: make(map[string]*window)}
}

func (l *limiter) allow(key string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	w := l.touchLocked(key)
	if w.second != now.Unix() {
		w.second = now.Unix()
		w.count = 0
	}
	if w.count >= l.limit {
		return false
	}
	w.count++
	return true
}

// touchLocked returns the window and refreshes its idle time under l.mu.
func (l *limiter) touchLocked(key string) *window {
	w := l.windows[key]
	if w == nil {
		w = new(window)
		l.windows[key] = w
		time.AfterFunc(idleLimit, func() { l.expire(key, w) })
	}
	w.last = time.Now()
	return w
}

// allowRolling admits a handoff when the oldest of the last limit requests
// has aged out. Rejected requests do not move the window.
func (l *limiter) allowRolling(key string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()

	w := l.touchLocked(key)
	// Concurrent requests can reach the lock out of clock order.
	if n := len(w.accepted); n > 0 && now.Before(w.accepted[n-1]) {
		now = w.accepted[n-1]
	}

	if len(w.accepted) < l.limit {
		w.accepted = append(w.accepted, now)

		return true
	}

	if now.Sub(w.accepted[0]) < time.Second {
		return false
	}

	copy(w.accepted, w.accepted[1:])
	w.accepted[l.limit-1] = now

	return true
}

// Use elapsed time for eviction so that a clock correction cannot retain keys.
func (l *limiter) expire(key string, w *window) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if left := idleLimit - time.Since(w.last); left > 0 {
		time.AfterFunc(left, func() { l.expire(key, w) })
		return
	}
	delete(l.windows, key)
}

// The SQL adapters can roll back a new nonce on refusal. A store with
// only UseNonce must check the limit before it writes the nonce.
// At capacity, that store cannot distinguish a replay from a fresh proof.
func (h *Handler) pollNonce(r *http.Request, p runner.Proof) error {
	ctx := r.Context()
	allow := func() bool { return h.pollRate.allow(p.Subject, h.now()) }
	if store, ok := h.handoffs.(runner.ConditionalNonceStore); ok {
		err := store.UseNonceIf(ctx, p, runner.NonceExpiry(p), allow)
		if !errors.Is(err, runner.ErrLimit) {
			return err
		}
	} else if allow() {
		return h.handoffs.UseNonce(ctx, p.Subject, p.Nonce, runner.NonceExpiry(p))
	}
	return h.refuseRate(r, p.Subject, "runner.poll.refused")
}

// allowHandoff refuses a handoff request above the limit of its claim, before the
// server writes a token or an entry. The caller checked that the claim is live and
// of the runner, so a request cannot make a key for a claim that does not exist.
func (h *Handler) allowHandoff(r *http.Request, runnerID string, c durable.Claim, kind runner.SessionKind) error {
	key := fmt.Sprintf("%s/%d/%s", c.Operation, c.Token, kind)
	if h.handoffRate.allowRolling(key, h.now()) {
		return nil
	}

	return h.refuseRate(r, runnerID, "runner.handoff.refused")
}

var errRequestRate = fmt.Errorf("request rate: %w", runner.ErrLimit)

// The proof identifies the runner. Keep session IDs and request bodies
// out of the audit log and bound repeated entries with the denial limiter.
func (h *Handler) refuseRate(r *http.Request, runnerID string, action identity.Action) error {
	p := identity.Principal{
		Subject: runnerID, DisplayName: "", Admin: false, TokenID: "", TokenExpiresAt: time.Time{},
		TemporaryAdministrator: false, TemporaryExpiresAt: time.Time{}, Kind: "", Credential: "", JobID: "",
	}
	h.refusals.Record(r.Context(), r, p, refusal.Denial{
		Action:       action,
		Object:       identity.ServerObject(),
		Reason:       protocol.ErrorRateLimited,
		ReasonWithin: nil,
		Window:       0,
	})
	return errRequestRate
}
