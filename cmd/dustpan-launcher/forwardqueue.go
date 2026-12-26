package main

import (
	"container/list"
	"net"
	"sync"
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

// stalledConns holds the connections that do not move, the oldest first. A connection is
// there while a write to its step waits, and from the end of its side to the job proxy.
// The forwarder cannot see that end while the write waits, so it needs both.
type stalledConns struct {
	// added gets a value after an add, for a slot that waits.
	added chan struct{}

	mu    sync.Mutex
	order *list.List
	at    map[*carried]*list.Element
}

func newStalledConns() *stalledConns {
	return &stalledConns{
		added: make(chan struct{}, 1), mu: sync.Mutex{}, order: list.New(), at: map[*carried]*list.Element{},
	}
}

// add puts c at the end. It does nothing for a connection that is there or that is gone.
func (s *stalledConns) add(c *carried) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if c.gone || s.at[c] != nil {
		return
	}

	s.at[c] = s.order.PushBack(c)

	select {
	case s.added <- struct{}{}:
	default:
	}
}

// moved puts c at the end again when it is there: its step sent bytes, so a connection
// that only the host ended, and that still carries an upload, is the last one to close.
func (s *stalledConns) moved(c *carried) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if e := s.at[c]; e != nil {
		s.order.MoveToBack(e)
	}
}

// remove takes c out, also when it is not there.
func (s *stalledConns) remove(c *carried) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.drop(c)
}

// end takes c out for good.
func (s *stalledConns) end(c *carried) {
	s.mu.Lock()
	defer s.mu.Unlock()

	c.gone = true
	s.drop(c)
}

// drop takes c out. The caller holds s.mu.
func (s *stalledConns) drop(c *carried) {
	if e := s.at[c]; e != nil {
		s.order.Remove(e)
		delete(s.at, c)
	}
}

// oldest takes the connection that does not move for the longest time out for good, and
// returns it. It returns nil when there is none.
func (s *stalledConns) oldest() *carried {
	s.mu.Lock()
	defer s.mu.Unlock()

	e := s.order.Front()
	if e == nil {
		return nil
	}

	c, ok := e.Value.(*carried)
	if !ok {
		return nil
	}

	c.gone = true
	s.drop(c)

	return c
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

// Write implements net.Conn. The connection is in the queue while the write waits.
func (s queuedConn) Write(p []byte) (int, error) {
	s.q.add(s.c)
	defer s.q.remove(s.c)

	return keepIO(s.Conn.Write(p))
}

// CloseWrite ends the write side of the step. The connection comes into the queue before
// that and stays there. A step that sees the end can open a new connection at once, and
// that one must close this connection, not one that still sends.
func (s queuedConn) CloseWrite() error {
	s.q.add(s.c)

	return closeWrite(s.Conn)
}
