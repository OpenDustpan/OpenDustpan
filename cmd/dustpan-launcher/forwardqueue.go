package main

import (
	"container/list"
	"net"
	"sync"
	"time"
)

// carried is one connection of a step with its side to the job proxy.
type carried struct {
	step net.Conn
	// up is set before the connection comes into the queue.
	up net.Conn
	// free gives the slot back. Only the first call has an effect.
	free func()
	// gone is true when the connection must not come into the queue again. The mutex of
	// the queue guards it.
	gone bool
}

// newCarried returns the connection step, whose slot free gives back.
func newCarried(step net.Conn, free func()) *carried {
	return &carried{step: step, up: nil, free: sync.OnceFunc(free), gone: false}
}

// connList is a list of connections, the oldest entry first.
type connList struct {
	order *list.List
	at    map[*carried]*list.Element
}

func newConnList() connList {
	return connList{order: list.New(), at: map[*carried]*list.Element{}}
}

// add puts c at the end. It does nothing for a connection that is there.
func (l connList) add(c *carried) {
	if l.at[c] == nil {
		l.at[c] = l.order.PushBack(c)
	}
}

// drop takes c out, also when it is not there.
func (l connList) drop(c *carried) {
	if e := l.at[c]; e != nil {
		l.order.Remove(e)
		delete(l.at, c)
	}
}

// oldest returns the first connection, or nil when there is none.
func (l connList) oldest() *carried {
	if e := l.order.Front(); e != nil {
		if c, ok := e.Value.(*carried); ok {
			return c
		}
	}

	return nil
}

// stalledConns holds the connections that the forwarder can close for a new one.
//
// The job proxy carries fewer connections than the forwarder, so at the limit there are
// connections that it ended. The forwarder sees that end only after the step took the whole
// answer. Until then such a connection looks like a download, so there are two lists.
type stalledConns struct {
	// added gets a value after an add, for a slot that waits.
	added chan struct{}
	// stall is the time that a slot waits before it closes a connection that writes.
	stall time.Duration
	// now is the clock of the wait.
	now func() time.Time

	mu sync.Mutex
	// ended holds the connections that the job proxy ended and whose whole answer the
	// step, or the kernel for it, has.
	ended connList
	// writing holds the connections with a write to their step that goes on.
	writing connList
	// crowded is the time at which a slot first found no ended connection, and seen is
	// the last such time.
	crowded, seen time.Time
}

func newStalledConns(stall time.Duration) *stalledConns {
	return &stalledConns{
		added: make(chan struct{}, 1), stall: stall, now: time.Now, mu: sync.Mutex{},
		ended: newConnList(), writing: newConnList(), crowded: time.Time{}, seen: time.Time{},
	}
}

// add notes that the job proxy ended c and that no write to its step comes any more.
func (s *stalledConns) add(c *carried) { s.put(s.ended, c) }

// began notes that a write to the step of c began.
func (s *stalledConns) began(c *carried) { s.put(s.writing, c) }

// put puts c at the end of l. It does nothing for a connection that is there or is gone.
func (s *stalledConns) put(l connList, c *carried) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if c.gone {
		return
	}

	l.add(c)

	select {
	case s.added <- struct{}{}:
	default:
	}
}

// wrote notes that the write to the step of c ended.
func (s *stalledConns) wrote(c *carried) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.writing.drop(c)
}

// moved puts c at the end again when it ended: its step sent bytes, so a connection
// that only the host ended, and that still carries an upload, is the last one to close.
func (s *stalledConns) moved(c *carried) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if e := s.ended.at[c]; e != nil {
		s.ended.order.MoveToBack(e)
	}
}

// end takes c out for good.
func (s *stalledConns) end(c *carried) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.forget(c)
}

// forget takes c out of both lists for good. The caller holds s.mu.
func (s *stalledConns) forget(c *carried) {
	c.gone = true
	s.ended.drop(c)
	s.writing.drop(c)
}

// oldestEnded takes the ended connection that is silent for the longest time out for good,
// and returns it. It returns nil when there is none.
func (s *stalledConns) oldestEnded() *carried {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.take(s.ended)
}

// oldestWrite takes the connection whose write goes on for the longest time out for good,
// and returns it. It returns nil when there is none.
func (s *stalledConns) oldestWrite() *carried {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.take(s.writing)
}

// take takes the oldest connection of l out for good. The caller holds s.mu.
func (s *stalledConns) take(l connList) *carried {
	c := l.oldest()
	if c != nil {
		s.forget(c)
	}

	return c
}

// patience notes that a slot found no ended connection, and returns how long it still waits
// before it closes one that writes. All the new connections share one wait: a step that
// opens many of them must not make a call of the launcher behind them wait once for each.
// The wait starts again only after forwardCalm without such a slot.
func (s *stalledConns) patience() time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()

	now := s.now()
	if now.Sub(s.seen) > forwardCalm {
		s.crowded = now
	}

	s.seen = now

	return s.stall - now.Sub(s.crowded)
}

// queuedConn is the connection of a step that keeps its place in the queue.
type queuedConn struct {
	net.Conn

	c *carried
	q *stalledConns
}

// Read implements net.Conn.
func (s queuedConn) Read(p []byte) (int, error) {
	n, err := s.Conn.Read(p)
	if n > 0 {
		s.q.moved(s.c)
	}

	return keepIO(n, err)
}

// Write implements net.Conn. The connection is in the queue while the write goes on.
func (s queuedConn) Write(p []byte) (int, error) {
	s.q.began(s.c)
	defer s.q.wrote(s.c)

	return keepIO(s.Conn.Write(p))
}

// CloseWrite ends the write side of the step. The connection comes into the queue before
// that and stays there. A step that sees the end can open a new connection at once, and
// that one must close this connection, not one that still sends.
func (s queuedConn) CloseWrite() error {
	s.q.add(s.c)

	return closeWrite(s.Conn)
}
