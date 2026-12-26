// Package defaultlogtest starts a hostile HTTP peer, to check that a binary
// writes no bytes of the peer to its standard error.
package defaultlogtest

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"sync"
	"testing"
)

// Answer returns the status and the body of the answer to one request.
type Answer func(method, path string) (int, string)

// EchoServer starts a server on loopback and returns its URL. After each answer
// it sends the bytes of the request again, past the Content-Length. net/http
// writes such bytes to its default logger.
func EchoServer(t *testing.T, answer Answer) string {
	t.Helper()

	var lc net.ListenConfig

	ln, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}

	var wg sync.WaitGroup

	wg.Go(func() {
		for {
			conn, acceptErr := ln.Accept()
			if acceptErr != nil {
				return
			}

			wg.Go(func() { echo(t, conn, answer) })
		}
	})

	t.Cleanup(func() {
		if closeErr := ln.Close(); closeErr != nil {
			t.Errorf("close the listener: %v", closeErr)
		}

		wg.Wait()
	})

	return "http://" + ln.Addr().String()
}

// echo serves one request of conn.
func echo(t *testing.T, conn net.Conn, answer Answer) {
	t.Helper()

	defer func() {
		if err := conn.Close(); err != nil {
			t.Logf("close the connection: %v", err)
		}
	}()

	req, err := http.ReadRequest(bufio.NewReader(conn))
	if err != nil {
		return
	}

	raw, err := httputil.DumpRequest(req, true)
	if err != nil {
		t.Errorf("read the request: %v", err)

		return
	}

	status, body := answer(req.Method, req.URL.Path)

	_, err = fmt.Fprintf(conn, "HTTP/1.1 %d %s\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n%s%s",
		status, http.StatusText(status), len(body), body, raw)
	if err != nil {
		return
	}

	// The connection stays open until the client closes it, so that a reset does
	// not remove the bytes.
	if _, err = io.Copy(io.Discard, conn); err != nil {
		t.Logf("wait for the client: %v", err)
	}
}

// maxRuns is the limit of Repeat.
const maxRuns = 20

// Repeat calls run until it reports true, and reports whether it did. net/http
// writes the line of EchoServer only when it reads the connection before the
// process ends or uses the connection again, so one run can end with no line.
func Repeat(run func() bool) bool {
	for range maxRuns {
		if run() {
			return true
		}
	}

	return false
}
