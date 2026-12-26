package proxy

import (
	"context"
	"errors"
	"io"
	"net"
	"time"
)

// maxBodyRead is the most bytes that one read of a request body returns. The
// transport reads the next part only after it sent the one before, so each read
// shows that the host still takes the body.
const maxBodyRead = 16 << 10

// errStalled is the cause of the end of a request whose body stopped.
var errStalled = errors.New("the request moved no byte in the idle time")

// progress ends a request that moves no byte of its body or of its response for
// the idle time. The limits of the connections are not enough for that: a host
// can answer pings, or serve other requests on a shared connection, and never
// go on with this request.
type progress struct {
	timer *time.Timer
	idle  time.Duration
	// writeLimit is the time that a client has to take one chunk. It is longer
	// than idle, so the watch ends a request before its write fails.
	writeLimit time.Duration
	end        context.CancelCauseFunc
	// cause returns the cause of the end of the request, or nil.
	cause func() error
}

// watchShare is the part of the idle time after which the watch of a request ends
// it: 15 of 16. The watch comes before the limits of the connections, so the record
// of a stalled request always has the reason timeout.
const watchShare = 16

// watch returns the progress of a request with the context parent, and the
// context that ends with it.
func watch(parent context.Context, idle time.Duration) (context.Context, *progress) {
	writeLimit := idle
	idle -= idle / watchShare
	ctx, end := context.WithCancelCause(parent)

	return ctx, &progress{
		timer: time.AfterFunc(idle, func() { end(errStalled) }), idle: idle, writeLimit: writeLimit, end: end,
		cause: func() error { return context.Cause(ctx) },
	}
}

// moved starts the idle time again.
func (p *progress) moved() { p.timer.Reset(p.idle) }

// stop ends the watch.
func (p *progress) stop() {
	p.timer.Stop()
	p.end(nil)
}

// stalled reports whether the watch ended the request.
func (p *progress) stalled() bool { return errors.Is(p.cause(), errStalled) }

// clientLeft reports whether the end of the request of the client ended the request
// to the host.
func (p *progress) clientLeft() bool { return errors.Is(p.cause(), context.Canceled) }

// reason returns the reason for the record of an answer that did not end.
func (p *progress) reason() Reason {
	if p.stalled() {
		return ReasonTimeout
	}

	return ReasonUpstreamFailed
}

// emitReason returns the reason for the record of an answer whose chunk the client
// did not take. began is the time at which the write of the chunk began. The bytes
// of an upload can keep the watch of the request quiet while its answer waits.
func (p *progress) emitReason(began time.Time) Reason {
	if time.Since(began) >= p.idle {
		return ReasonTimeout
	}

	return p.reason()
}

// reader returns r, whose bytes count as progress. A host can send the end of an
// answer that it cut because the watch ended the request. Such an answer must not
// look complete, so its end is errStalled and not io.EOF.
func (p *progress) reader(r io.ReadCloser) io.ReadCloser { return &progressReader{ReadCloser: r, p: p} }

type progressReader struct {
	io.ReadCloser

	p *progress
}

func (r *progressReader) Read(b []byte) (int, error) {
	n, err := r.ReadCloser.Read(b[:min(len(b), maxBodyRead)])
	if n > 0 {
		r.p.moved()
	}

	if errors.Is(err, io.EOF) && r.p.stalled() {
		return n, errStalled
	}

	return same(n, err)
}

// answer returns r, the reader of the body of an answer with no scan for a credential.
// size is the Content-Length of the answer, or -1 when the host gave none.
//
// A client that has all bytes can close before the end of the answer comes from the
// host. Its close cancels the request. That cancellation is the end of the answer, and
// not a failure of the host. Every other error stays.
func (p *progress) answer(r io.ReadCloser, size int64) io.ReadCloser {
	return &answerReader{ReadCloser: r, p: p, left: size}
}

type answerReader struct {
	io.ReadCloser

	p *progress
	// left is the number of bytes that did not come yet. It is below 0 when the
	// size is not known.
	left int64
}

func (r *answerReader) Read(b []byte) (int, error) {
	n, err := r.ReadCloser.Read(b)
	r.left -= int64(n)

	if r.left == 0 && errors.Is(err, context.Canceled) && !r.p.stalled() {
		return n, io.EOF
	}

	return same(n, err)
}

// idleListener gives each connection of a client the idle limit.
type idleListener struct {
	net.Listener

	idle time.Duration
}

// Accept implements net.Listener.
func (l idleListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, sameErr(err)
	}

	return newIdleConn(c, l.idle), nil
}
