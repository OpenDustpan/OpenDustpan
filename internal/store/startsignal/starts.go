// Package startsignal connects local poll subscriptions to committed store writes.
package startsignal

import (
	"sync"

	"opendustpan.org/opendustpan/pkg/durable"
)

// Hub broadcasts committed starts to local waiters. All adapters of one
// database handle share it. The zero value is ready to use.
type Hub struct {
	mu      sync.Mutex
	waiting map[durable.Kind]map[chan struct{}]struct{}
}

// Subscribe returns a signal and a function that removes the subscription.
// Check for work after subscribing. Concurrent starts can share one signal.
func (s *Hub) Subscribe(kinds []durable.Kind) (<-chan struct{}, func()) {
	ch := make(chan struct{}, 1)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.waiting == nil {
		s.waiting = make(map[durable.Kind]map[chan struct{}]struct{})
	}
	for _, k := range kinds {
		if s.waiting[k] == nil {
			s.waiting[k] = make(map[chan struct{}]struct{})
		}
		s.waiting[k][ch] = struct{}{}
	}
	return ch, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		for _, k := range kinds {
			delete(s.waiting[k], ch)
			if len(s.waiting[k]) == 0 {
				delete(s.waiting, k)
			}
		}
	}
}

// Publish signals the waiters for the kinds created in one committed transaction.
func (s *Hub) Publish(kinds ...durable.Kind) {
	if len(kinds) == 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, kind := range kinds {
		for ch := range s.waiting[kind] {
			select {
			case ch <- struct{}{}:
			default:
			}
		}
	}
}
