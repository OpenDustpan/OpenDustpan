package proxy_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/iotest"
	"testing/synctest"
	"time"

	"opendustpan.org/opendustpan/pkg/launcher/proxy"
)

// loopbackPipe is a pipe listener that says that it is a loopback listener, as an
// endpoint needs.
type loopbackPipe struct{ *pipeListener }

func (loopbackPipe) Addr() net.Addr {
	return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: pipePort, Zone: ""}
}

// dialEndpoint serves the endpoint of the test host and opens a connection to it.
func dialEndpoint(t *testing.T, e *env) net.Conn {
	t.Helper()

	l := loopbackPipe{newPipeListener()}
	done := make(chan error, 1)

	go func() { done <- e.p.ServeEndpoint(l, testHost, pipePort) }()

	c, err := l.dial(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		if err := errors.Join(c.Close(), e.p.Close(), <-done); err != nil {
			t.Errorf("close: %v", err)
		}
	})

	return c
}

// dialInspect opens a TLS connection to the test host through the job proxy.
func dialInspect(t *testing.T, e *env) net.Conn {
	t.Helper()

	return dialUnbound(t, e, e.caPool())
}

// stallingHost starts its answer and then stops. It sends the end of the request
// to ended: context.Canceled is an end by the job proxy.
func stallingHost(t *testing.T, ended chan<- error) http.HandlerFunc {
	t.Helper()

	return func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 10*slowIdle)
		defer cancel()

		write(w, strings.Repeat("x", slowPart))

		if err := http.NewResponseController(w).Flush(); err != nil {
			t.Errorf("flush: %v", err)
		}

		<-ctx.Done()
		ended <- ctx.Err()
	}
}

// TestStalledRequestEnds checks that a host that answers the pings and stops the
// request does not keep it open, when no limit of a connection ends it: the
// client of an endpoint, and a client that sent a byte after its request, so that
// no read waits on its connection.
//
// Guard under test: the timer in watch.
func TestStalledRequestEnds(t *testing.T) {
	t.Parallel()

	get := fmt.Sprintf("GET /v1/items HTTP/1.1\r\nHost: %s:%d\r\n\r\n", testHost, pipePort)

	for name, tt := range map[string]struct {
		rules func(int) string
		dial  func(t *testing.T, e *env) net.Conn
	}{
		"endpoint": {endpointRules, dialEndpoint},
		"inspect":  {defaultRules, dialInspect},
	} {
		synctest.Test(t, func(t *testing.T) {
			ended := make(chan error, 1)
			e := newPipeEnv(t, withRules(tt.rules), withLimits(slowLimits()), withHandler(stallingHost(t, ended)))

			c := tt.dial(t, e)
			send(t, c, get)
			// The server waits for the next byte while it serves the request. This
			// byte ends that wait, and with it the limit of the connection.
			synctest.Wait()
			send(t, c, "x")

			// The client reads the answer: only the host is slow.
			go func() {
				if _, err := io.Copy(io.Discard, c); err != nil {
					t.Logf("read the answer: %v", err)
				}
			}()

			if err := <-ended; !errors.Is(err, context.Canceled) {
				t.Errorf("%s: the stalled request = %v, want an end by the job proxy", name, err)
			}

			synctest.Wait()

			if recs := e.sink.requestRecords(); len(recs) != 1 || recs[0].Reason != proxy.ReasonTimeout {
				t.Errorf("%s: the records = %+v, want the reason timeout", name, recs)
			}
		})
	}
}

// statusLater reads one answer from c in the background. It gives the status, or 0
// when no answer comes.
func statusLater(c net.Conn) <-chan int {
	answer := make(chan int, 1)

	go func() {
		resp, err := http.ReadResponse(newReader(c), nil)
		if err != nil {
			answer <- 0

			return
		}

		if err = resp.Body.Close(); err != nil {
			answer <- 0

			return
		}

		answer <- resp.StatusCode
	}()

	return answer
}

// TestStalledUploadEnds checks that a host that answers the pings and does not
// read the body gives the client a 504.
//
// Guards under test: the timer in watch, and stalled in exchange.
func TestStalledUploadEnds(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		const body = 8 << 20

		over := make(chan struct{})
		e := newPipeEnv(t, withLimits(slowLimits()), withHandler(func(http.ResponseWriter, *http.Request) { <-over }))
		c := dialUnbound(t, e, e.caPool())
		sent := make(chan bool, 1)

		go func() {
			sent <- trySend(c, fmt.Sprintf("POST /v1/items HTTP/1.1\r\nHost: %s:%s\r\nContent-Length: %d\r\n\r\n%s",
				testHost, portOf(e), body, strings.Repeat("x", body)))
		}()

		answer := statusLater(c)

		pause(t, slowIdle+slowPause)
		synctest.Wait()

		select {
		case got := <-answer:
			if got != http.StatusGatewayTimeout {
				t.Errorf("the stalled upload = %d, want 504", got)
			}
		default:
			t.Error("the upload waits for a host that takes no bytes")

			if err := e.p.Close(); err != nil {
				t.Errorf("close: %v", err)
			}
		}

		close(over)

		if <-sent {
			t.Error("the host took the whole body")
		}

		pause(t, time.Second)
	})
}

// TestSmallBodyReads checks that a read returns a small part of a body, so that
// the next read shows that the host took it.
//
// Guard under test: maxBodyRead.
func TestSmallBodyReads(t *testing.T) {
	t.Parallel()

	r, stop := proxy.ProgressReaderForTest(io.NopCloser(strings.NewReader(strings.Repeat("x", 1<<20))), slowIdle)
	defer stop()

	n, err := r.Read(make([]byte, 1<<20))
	if n != proxy.MaxBodyReadForTest || err != nil {
		t.Errorf("one read = %d, %v; want %d bytes", n, err, proxy.MaxBodyReadForTest)
	}
}

// TestSlowClientAndSlowHost checks that the bytes that a slow client takes count
// as progress: the host then has the whole idle time for its next bytes.
//
// Guard under test: moved in emit.
func TestSlowClientAndSlowHost(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		e := newPipeEnv(t, withLimits(slowLimits()), withHandler(func(w http.ResponseWriter, _ *http.Request) {
			write(w, strings.Repeat("x", slowPart))

			if err := http.NewResponseController(w).Flush(); err != nil {
				t.Errorf("flush: %v", err)
			}

			pause(t, 2*slowPause)
			write(w, strings.Repeat("y", slowPart))
		}))

		c := dialUnbound(t, e, e.caPool())
		send(t, c, "GET /v1/items HTTP/1.1\r\nHost: "+testHost+":"+portOf(e)+"\r\nConnection: close\r\n\r\n")

		resp, err := http.ReadResponse(newReader(c), nil)
		if err != nil {
			t.Fatal(err)
		}

		pause(t, slowPause)

		got, err := io.ReadAll(resp.Body)
		if err = errors.Join(err, resp.Body.Close()); err != nil || len(got) != 2*slowPart {
			t.Errorf("the client got %d bytes, %v; want %d", len(got), err, 2*slowPart)
		}
	})
}

// TestClientThatDoesNotRead checks that the client of an endpoint that does not
// read an answer cannot hold the request.
//
// Guards under test: the write deadline in emitter.write, and idleListener.
func TestClientThatDoesNotRead(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		over := make(chan struct{})
		e := newPipeEnv(t, withRules(endpointRules), withLimits(slowLimits()),
			withHandler(func(w http.ResponseWriter, _ *http.Request) {
				defer close(over)

				for range 512 {
					if _, err := w.Write([]byte(strings.Repeat("x", 64<<10))); err != nil {
						return
					}
				}

				t.Error("the host sent the whole answer")
			}))

		send(t, dialEndpoint(t, e), "GET /v1/items HTTP/1.1\r\nHost: "+testHost+":"+portOf(e)+"\r\n\r\n")
		pause(t, slowIdle+slowPause)
		synctest.Wait()

		if recs := e.sink.requestRecords(); len(recs) != 1 || recs[0].Reason != proxy.ReasonTimeout {
			t.Errorf("records = %+v, want one with the reason timeout", recs)
		}

		<-over
	})
}

// TestCutAnswerIsNotComplete checks that a client does not get a complete answer
// when the job proxy ends a stalled request. A host over HTTP/1.1 sends the end of
// its answer when it sees that the request ended. The order of the two ends is
// random, so the test repeats.
//
// Guard under test: the cause of the watch at the end of an answer in relay.
func TestCutAnswerIsNotComplete(t *testing.T) {
	t.Parallel()

	for range 40 {
		synctest.Test(t, checkCutAnswer)
	}
}

// checkCutAnswer reads the answer of a host over HTTP/1.1 that stalls.
func checkCutAnswer(t *testing.T) {
	ended := make(chan error, 1)
	e := newPipeEnv(t, withLimits(slowLimits()), withHandler(stallingHost(t, ended)),
		func(o *options) { o.http1 = true })
	c := dialInspect(t, e)

	send(t, c, "GET /v1/items HTTP/1.1\r\nHost: "+testHost+":"+portOf(e)+"\r\n\r\n")

	resp, err := http.ReadResponse(newReader(c), nil)
	if err != nil {
		t.Fatal(err)
	}

	if _, err = io.Copy(io.Discard, resp.Body); err == nil {
		t.Error("the cut answer looks complete")
	}

	if err = resp.Body.Close(); err != nil {
		t.Logf("close the body: %v", err)
	}

	if err = <-ended; !errors.Is(err, context.Canceled) {
		t.Errorf("the request at the host = %v, want an end by the job proxy", err)
	}

	synctest.Wait()

	if recs := e.sink.requestRecords(); len(recs) != 1 || recs[0].Reason != proxy.ReasonTimeout {
		t.Errorf("records = %+v, want one with the reason timeout", recs)
	}
}

// TestStreamThatIsNotRead checks that an answer that an HTTP/2 client does not read
// ends, also when other requests use the connection of the client.
//
// Guard under test: the write deadline in emitter.write.
func TestStreamThatIsNotRead(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		e := newPipeEnv(t, withLimits(slowLimits()), withHandler(largeAnswer))

		client := e.client(t, http2)
		client.Timeout = 0

		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, e.base()+"/v1/large", http.NoBody)
		if err != nil {
			t.Fatal(err)
		}

		large, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}

		for range slowParts {
			pause(t, time.Minute)

			if rep := getVia(t, client, e.base()+"/v1/small", ""); rep.status != http.StatusOK {
				t.Errorf("another request = %d, want 200", rep.status)
			}
		}

		if !slices.ContainsFunc(
			e.sink.requestRecords(),
			func(r proxy.Record) bool { return r.Path == "/v1/large" && r.Reason == proxy.ReasonTimeout },
		) {
			t.Errorf("records = %+v, want the unread answer with the reason timeout", e.sink.requestRecords())
		}

		if err = large.Body.Close(); err != nil {
			t.Logf("close the body: %v", err)
		}
	})
}

// largeAnswer answers the path /v1/large with 16 MiB, which is more than an HTTP/2
// client takes with no read, and each other path with nothing.
func largeAnswer(w http.ResponseWriter, r *http.Request) {
	const (
		writes = 512
		size   = 32 << 10
	)

	if r.URL.Path != "/v1/large" {
		return
	}

	for range writes {
		if _, err := w.Write(make([]byte, size)); err != nil {
			return
		}
	}
}

// TestTunnelClientStopsReading checks that a tunnel ends when the client takes no
// more bytes.
//
// Guard under test: idleListener.
func TestTunnelClientStopsReading(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		e := newPipeEnv(t, withRules(tunnelRules), withLimits(slowLimits()), withHandler(largeAnswer))
		c := dialUnbound(t, e, e.up.pool)

		send(t, c, "GET /v1/large HTTP/1.1\r\nHost: "+testHost+"\r\n\r\n")
		pause(t, slowIdle+slowPause)
		synctest.Wait()

		if len(e.sink.all()) == 0 {
			t.Error("the tunnel waits for a client that takes no bytes")
		}
	})
}

// TestLateHeadersAreProgress checks that a host that sends its headers late has the
// whole idle time for the first byte of its body.
//
// Guard under test: the emit of the headers in relay.
func TestLateHeadersAreProgress(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		limits := slowLimits()
		limits.ResponseHeaderTimeout = slowIdle

		e := newPipeEnv(t, withLimits(limits), withHandler(func(w http.ResponseWriter, _ *http.Request) {
			pause(t, slowPause)

			if err := http.NewResponseController(w).Flush(); err != nil {
				t.Errorf("flush: %v", err)
			}

			pause(t, slowPause)
			write(w, strings.Repeat("x", slowPart))
		}))

		c := dialUnbound(t, e, e.caPool())
		send(t, c, "GET /v1/items HTTP/1.1\r\nHost: "+testHost+":"+portOf(e)+"\r\nConnection: close\r\n\r\n")

		resp, err := http.ReadResponse(newReader(c), nil)
		if err != nil {
			t.Fatal(err)
		}

		got, err := io.ReadAll(resp.Body)
		if err = errors.Join(err, resp.Body.Close()); err != nil || len(got) != slowPart {
			t.Errorf("the client got %d bytes, %v; want %d", len(got), err, slowPart)
		}
	})
}

// TestIdleConnReadWaitsForAWrite checks that a read does not end while a write runs.
// The write began a pause after the read, and the peer takes its bytes after the time
// at which the read alone would end.
//
// Guards under test: wrote before and after the write in idleConn.
func TestIdleConnReadWaitsForAWrite(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		r := newIdleRead(t)

		pause(t, slowPause)

		sent := make(chan error, 1)

		go func() {
			_, err := r.conn.Write([]byte("x"))
			sent <- err
		}()

		pause(t, slowPause)
		synctest.Wait()

		if len(r.ended) != 0 {
			t.Errorf("the read ended with %v during a write", <-r.ended)
		}

		if _, err := io.ReadFull(r.peer, make([]byte, 1)); err != nil {
			t.Errorf("the peer: %v", err)
		}

		if err := <-sent; err != nil {
			t.Errorf("the write = %v", err)
		}

		// The peer took the byte at the end of the write, so the time starts there.
		pause(t, slowPause)
		synctest.Wait()

		if len(r.ended) != 0 {
			t.Errorf("the read ended with %v after a write", <-r.ended)
		}

		r.shut(t)
	})
}

// TestUploadDoesNotHideAnUnreadAnswer checks the reason of an answer that the client
// does not read while it still sends the body of its request, a part in each pause.
//
// Guard under test: emitReason.
func TestUploadDoesNotHideAnUnreadAnswer(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		e := newPipeEnv(t, withLimits(slowLimits()), withHandler(readAndAnswer(t)))

		client := e.client(t, http2)
		client.Timeout = 0

		body, upload := io.Pipe()

		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, e.base()+"/v1/large", body)
		if err != nil {
			t.Fatal(err)
		}

		var sender sync.WaitGroup
		defer sender.Wait()

		sender.Go(func() { sendSlowly(t, upload) })

		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}

		pause(t, slowIdle+slowPause)
		synctest.Wait()

		if recs := e.sink.requestRecords(); len(recs) != 1 || recs[0].Reason != proxy.ReasonTimeout {
			t.Errorf("records = %+v, want one with the reason timeout", recs)
		}

		if err = errors.Join(resp.Body.Close(), body.Close()); err != nil {
			t.Logf("close: %v", err)
		}
	})
}

// readAndAnswer returns a host that reads the body and sends a large answer at the
// same time.
func readAndAnswer(t *testing.T) http.HandlerFunc {
	t.Helper()

	return func(w http.ResponseWriter, r *http.Request) {
		var body sync.WaitGroup
		defer body.Wait()

		body.Go(func() {
			if _, err := io.Copy(io.Discard, r.Body); err != nil {
				t.Logf("read the body: %v", err)
			}
		})

		largeAnswer(w, r)
	}
}

// sendSlowly writes one byte each minute, until the reader is gone.
func sendSlowly(t *testing.T, w io.Writer) {
	t.Helper()

	for range slowParts {
		if _, err := w.Write([]byte("x")); err != nil {
			return
		}

		pause(t, time.Minute)
	}
}

// TestOldProtocolIsRefused checks that the job proxy refuses a request below HTTP/1.1
// for each kind of listener, before the host sees it.
//
// Guard under test: the protocol check in exchange.
func TestOldProtocolIsRefused(t *testing.T) {
	t.Parallel()

	dialPlain := func(t *testing.T, e *env) net.Conn {
		t.Helper()

		c, err := e.pipe.dial(t.Context())
		if err != nil {
			t.Fatal(err)
		}

		return c
	}

	for name, tt := range map[string]struct {
		rules  func(int) string
		dial   func(t *testing.T, e *env) net.Conn
		target string
	}{
		"endpoint": {endpointRules, dialEndpoint, ""},
		"inspect":  {defaultRules, dialInspect, ""},
		"plain":    {defaultRules, dialPlain, "http://" + testHost},
	} {
		synctest.Test(t, func(t *testing.T) {
			e := newPipeEnv(
				t,
				withRules(tt.rules),
				withLimits(slowLimits()),
				withHandler(
					func(http.ResponseWriter, *http.Request) { t.Errorf("%s: the host got the request", name) },
				),
			)

			c := tt.dial(t, e)
			send(t, c, "GET "+tt.target+"/v1/items HTTP/1.0\r\nHost: "+testHost+":"+portOf(e)+"\r\n\r\n")

			if got := <-statusLater(c); got != http.StatusHTTPVersionNotSupported {
				t.Errorf("%s: HTTP/1.0 = %d, want 505", name, got)
			}

			synctest.Wait()

			if recs := e.sink.requestRecords(); len(recs) != 1 || recs[0].Reason != proxy.ReasonBadRequest {
				t.Errorf("%s: records = %+v, want one with the reason bad-request", name, recs)
			}
		})
	}
}

// TestAnswerThatTheClientEnds checks the end of an answer after its body gave an error.
// Only the cancellation by the client, after all bytes came, is a complete answer.
//
// Guard under test: the three conditions of answerReader.Read.
func TestAnswerThatTheClientEnds(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name string
		body string
		size int64
		err  error
		want error
	}{
		{"all bytes", "body", 4, context.Canceled, nil},
		{"no bytes of an empty answer", "", 0, context.Canceled, nil},
		{"a short answer", "body", 5, context.Canceled, context.Canceled},
		{"no size", "body", -1, context.Canceled, context.Canceled},
		{"all bytes and a failure of the host", "body", 4, io.ErrUnexpectedEOF, io.ErrUnexpectedEOF},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			body := io.MultiReader(strings.NewReader(tt.body), iotest.ErrReader(tt.err))

			r, stop := proxy.AnswerReaderForTest(io.NopCloser(body), tt.size, time.Minute)
			defer stop()

			got, err := io.ReadAll(r)
			if string(got) != tt.body || !errors.Is(err, tt.want) {
				t.Errorf("the answer = %q, %v; want %q, %v", got, err, tt.body, tt.want)
			}
		})
	}
}

// TestAnswerThatTheWatchEnds checks that an answer with all bytes does not look
// complete when the watch ended the request.
//
// Guard under test: the check of the watch in answerReader.Read.
func TestAnswerThatTheWatchEnds(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		body := io.MultiReader(strings.NewReader("body"), iotest.ErrReader(context.Canceled))

		r, stop := proxy.AnswerReaderForTest(io.NopCloser(body), 4, slowIdle)
		defer stop()

		if _, err := io.ReadFull(r, make([]byte, 4)); err != nil {
			t.Fatal(err)
		}

		pause(t, 2*slowIdle)

		if _, err := r.Read(make([]byte, 1)); !errors.Is(err, context.Canceled) {
			t.Errorf("the end of the answer = %v, want the error of its body", err)
		}
	})
}
