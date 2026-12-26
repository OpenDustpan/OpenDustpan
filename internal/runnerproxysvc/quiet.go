package runnerproxysvc

import (
	"container/list"
	"sync"
)

// quietConns holds the connections with no request, the oldest first: a connection
// that sent no whole request head yet, one whose request has its answer, and one that
// waits for its next request.
type quietConns struct {
	// added gets a value after an add, for an Accept that waits.
	added chan struct{}

	mu    sync.Mutex
	order *list.List
	at    map[*sessionConn]*list.Element
}

func newQuietConns() *quietConns {
	return &quietConns{
		added: make(chan struct{}, 1), mu: sync.Mutex{}, order: list.New(), at: map[*sessionConn]*list.Element{},
	}
}

// add puts c at the end. It does nothing for a connection that is there or that closed.
func (q *quietConns) add(c *sessionConn) {
	q.mu.Lock()
	defer q.mu.Unlock()

	if c.gone || q.at[c] != nil {
		return
	}

	q.at[c] = q.order.PushBack(c)

	select {
	case q.added <- struct{}{}:
	default:
	}
}

// remove takes c out, also when it is not there.
func (q *quietConns) remove(c *sessionConn) {
	q.mu.Lock()
	defer q.mu.Unlock()

	q.drop(c)
}

// end takes c out for good, because it closed.
func (q *quietConns) end(c *sessionConn) {
	q.mu.Lock()
	defer q.mu.Unlock()

	c.gone = true
	q.drop(c)
}

// drop takes c out. The caller holds q.mu.
func (q *quietConns) drop(c *sessionConn) {
	if e := q.at[c]; e != nil {
		q.order.Remove(e)
		delete(q.at, c)
	}
}

// oldest takes out the connection that is there for the longest time, and returns it.
// It returns nil when each connection has a request.
func (q *quietConns) oldest() *sessionConn {
	q.mu.Lock()
	defer q.mu.Unlock()

	e := q.order.Front()
	if e == nil {
		return nil
	}

	c, ok := q.order.Remove(e).(*sessionConn)
	if !ok {
		return nil
	}

	delete(q.at, c)

	return c
}
