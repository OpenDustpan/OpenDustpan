package turngate

import "sync"

// Cap bounds the calls in progress, for one source and for all of them. A call
// over a bound is refused at once: nothing waits here. It is safe for concurrent
// use.
type Cap struct {
	// held holds each source with a call in progress and no other.
	held      map[string]int
	mu        sync.Mutex
	perSource int
	all       int
	total     int
}

// NewCap returns a Cap for perSource calls of one source and all calls together.
func NewCap(perSource, all int) *Cap {
	return &Cap{held: map[string]int{}, mu: sync.Mutex{}, perSource: perSource, all: all, total: 0}
}

// Take adds a call of the source key and returns the function that ends it,
// which can run more than one time. It returns false when a bound is reached.
func (c *Cap) Take(key string) (func(), bool) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.total >= c.all || c.held[key] >= c.perSource {
		return nil, false
	}

	c.total++
	c.held[key]++

	var once sync.Once

	return func() { once.Do(func() { c.end(key) }) }, true
}

// end takes one call of the source key out.
func (c *Cap) end(key string) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.total--
	c.held[key]--

	if c.held[key] <= 0 {
		delete(c.held, key)
	}
}
