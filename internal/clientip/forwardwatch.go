package clientip

import (
	"net/netip"
	"sync"
	"time"
)

// forwardLogInterval is the shortest time between two log lines about a
// forwarding header from a peer that is not a trusted proxy.
const forwardLogInterval = time.Hour

// ForwardWatch keeps the last request that had a forwarding header from a peer
// that is not a trusted proxy. It holds the time and the peer address, never a
// header value. It keeps one request only, so no client can fill it. Its zero
// value is ready, and it is safe for concurrent use.
type ForwardWatch struct {
	at       time.Time
	loggedAt time.Time
	peer     netip.Addr
	mu       sync.Mutex
}

// Note keeps the peer and the time at of such a request. It returns true when
// the server writes a log line for it: at most one in an hour, for all peers
// together.
func (w *ForwardWatch) Note(peer netip.Addr, at time.Time) bool {
	w.mu.Lock()
	defer w.mu.Unlock()

	w.peer, w.at = peer, at

	if !w.loggedAt.IsZero() && at.Sub(w.loggedAt) < forwardLogInterval {
		return false
	}

	w.loggedAt = at

	return true
}

// Last returns the peer and the time of the last such request since the start
// of the process, and false when there was none.
func (w *ForwardWatch) Last() (netip.Addr, time.Time, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()

	return w.peer, w.at, !w.at.IsZero()
}
