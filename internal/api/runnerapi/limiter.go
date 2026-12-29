package runnerapi

import (
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"

	"opendustpan.org/opendustpan/internal/api/refusal"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

const (
	pollLimit    = 10
	sessionLimit = 50
	idleLimit    = 5 * time.Minute
)

type window struct {
	second int64
	count  int
	last   time.Time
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
	w := l.windows[key]
	if w == nil {
		w = new(window)
		l.windows[key] = w
		time.AfterFunc(idleLimit, func() { l.expire(key, w) })
	}
	w.last = time.Now()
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

var errRequestRate = fmt.Errorf("request rate: %w", runner.ErrLimit)

// The proof identifies the runner. Keep session IDs and request bodies
// out of the audit log and bound repeated entries with the denial limiter.
func (h *Handler) refuseRate(r *http.Request, runnerID string, action identity.Action) error {
	h.recordRunnerDenial(r, runnerID, action, protocol.ErrorRateLimited)
	return errRequestRate
}

// recordRunnerDenial writes one denied entry of the verified runner runnerID.
// reason is a fixed code.
func (h *Handler) recordRunnerDenial(r *http.Request, runnerID string, action identity.Action, reason string) {
	p := identity.Principal{
		Subject: runnerID, DisplayName: "", Admin: false, TokenID: "", TokenExpiresAt: time.Time{},
		TemporaryAdministrator: false, TemporaryExpiresAt: time.Time{}, Kind: "", Credential: "", JobID: "",
	}
	h.refusals.Record(r.Context(), r, p, refusal.Denial{
		Action:       action,
		Object:       identity.ServerObject(),
		Reason:       reason,
		ReasonWithin: nil,
		Window:       0,
	})
}
