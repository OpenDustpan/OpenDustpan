// Package defaultlogtest starts a hostile HTTP peer and a built binary, to
// check that the binary writes no bytes of the peer to its standard error.
package defaultlogtest

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"os"
	"os/exec"
	"path/filepath"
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

// Build builds the main package of the working directory of the test and
// returns the path of the binary.
func Build(t *testing.T) string {
	t.Helper()

	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Fatalf("find the go tool: %v", err)
	}

	bin := filepath.Join(t.TempDir(), "binary")

	out, err := command(goBin, os.Environ(), "build", "-o", bin, ".").CombinedOutput()
	if err != nil {
		t.Fatalf("build the binary: %v\n%s", err, out)
	}

	return bin
}

// command returns the process of the program at the absolute path prog, with no
// shell and no lookup.
func command(prog string, env []string, args ...string) *exec.Cmd {
	return &exec.Cmd{
		Path: prog, Args: append([]string{prog}, args...), Env: env, Dir: "", Stdin: nil, Stdout: nil,
		Stderr: nil, ExtraFiles: nil, SysProcAttr: nil, Process: nil, ProcessState: nil, Err: nil, Cancel: nil,
		WaitDelay: 0,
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

// Run runs bin with args and only the variables env, and returns its standard
// error. A failure of the command itself is a result, and not a fault.
func Run(t *testing.T, bin string, env []string, args ...string) string {
	t.Helper()

	var stderr bytes.Buffer

	cmd := command(bin, append([]string{"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir()}, env...), args...)
	cmd.Stderr = &stderr

	err := cmd.Run()
	if _, ok := errors.AsType[*exec.ExitError](err); err != nil && !ok {
		t.Fatalf("run the binary: %v", err)
	}

	return stderr.String()
}
