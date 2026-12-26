//go:build linux

package run

import (
	"crypto/rand"
	"errors"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/launcher"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

const (
	testHost  = "tofu.example.test"
	testToken = "tok-test-0123456789"
	// testTimeout is the read deadline of the tests that do not wait for it.
	testTimeout = 2 * time.Second

	gitObject   = `{"kind":"git","host":"` + testHost + `"}`
	gitLine     = gitObject + "\n"
	tofuLine    = `{"kind":"opentofu","host":"` + testHost + `"}` + "\n"
	tokenAnswer = `{"token":"` + testToken + `"}` + "\n"
	emptyAnswer = "{}\n"
)

// errNoCredentials is the error of a fake peer check that gets no credentials.
var errNoCredentials = errors.New("no peer credentials in the test")

// testURL returns the URL of the server of the tests.
func testURL(t *testing.T) *url.URL {
	t.Helper()

	u, err := url.Parse("https://" + testHost)
	if err != nil {
		t.Fatalf("parse the server URL: %v", err)
	}

	return u
}

// testUID returns the user ID of the test process.
func testUID(t *testing.T) uint32 {
	t.Helper()

	uid, err := effectiveUID()
	if err != nil {
		t.Fatalf("read the user of the test: %v", err)
	}

	return uid
}

// pause waits for d, or until the test ends.
func pause(t *testing.T, d time.Duration) {
	t.Helper()

	timer := time.NewTimer(d)
	defer timer.Stop()

	select {
	case <-timer.C:
	case <-t.Context().Done():
		t.Fatal("the test ended during a pause")
	}
}

// closeTestConn closes c and logs a failure other than a close that happened.
func closeTestConn(t *testing.T, c io.Closer) {
	t.Helper()

	if err := c.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
		t.Logf("close: %v", err)
	}
}

// testConfig returns a configuration whose peer is the user of the test, and
// whose read deadline is timeout.
func testConfig(t *testing.T, timeout time.Duration) helperConfig {
	t.Helper()

	return helperConfig{
		uid:      testUID(t),
		server:   testURL(t),
		token:    testToken,
		timeout:  timeout,
		deadline: fixedDeadline(farFuture()),
		peer:     peerUID,
		git:      noGit(),
		now:      gitClock,
	}
}

// farFuture returns a deadline that no test reaches.
func farFuture() time.Time { return time.Date(3000, time.January, 1, 0, 0, 0, 0, time.UTC) }

// longPast returns a deadline that has passed already.
func longPast() time.Time { return time.Date(2000, time.January, 1, 0, 0, 0, 0, time.UTC) }

// fixedDeadline returns a deadline function that ignores the wait and returns
// end.
func fixedDeadline(end time.Time) func(time.Duration) time.Time {
	return func(time.Duration) time.Time { return end }
}

// waitLog records the waits that the server asks a deadline for.
type waitLog struct {
	mu    sync.Mutex
	waits []time.Duration
}

// deadline returns a deadline function that records each wait and returns end.
func (l *waitLog) deadline(end time.Time) func(time.Duration) time.Time {
	return func(wait time.Duration) time.Time {
		l.mu.Lock()
		defer l.mu.Unlock()

		l.waits = append(l.waits, wait)

		return end
	}
}

// recorded returns a copy of the waits.
func (l *waitLog) recorded() []time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()

	return slices.Clone(l.waits)
}

// paddedLine returns a request line of total bytes, with its newline. The
// spaces between the fields keep the JSON valid.
func paddedLine(total int) string {
	const head = `{"kind":"git","host":"` + testHost + `"`
	const tail = "}\n"

	return head + strings.Repeat(" ", total-len(head)-len(tail)) + tail
}

// pathDir returns a new temporary directory. Its path is short, so that a
// socket path in it fits in sun_path. The name is random, because the path of
// t.TempDir holds the test name and can be too long.
func pathDir(t *testing.T) string {
	t.Helper()

	dir := filepath.Join(os.TempDir(), "hs"+rand.Text()[:12])
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatalf("make a temporary directory: %v", err)
	}

	t.Cleanup(func() {
		if err := os.RemoveAll(dir); err != nil {
			t.Logf("remove %s: %v", dir, err)
		}
	})

	return dir
}

// listenSocket listens on a new socket node, and returns the listener and the
// path of the node. The node stays after the listener closes.
func listenSocket(t *testing.T) (*net.UnixListener, string) {
	t.Helper()

	path := filepath.Join(pathDir(t), "h.sock")

	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatalf("listen on %s: %v", path, err)
	}

	l.SetUnlinkOnClose(false)

	return l, path
}

// startTestHelper starts a helper server with cfg on a new socket. The server
// is closed at the end of the test.
func startTestHelper(t *testing.T, cfg helperConfig) (*helperServer, string) {
	t.Helper()

	l, path := listenSocket(t)

	s, err := startHelperWith(l, cfg)
	if err != nil {
		t.Fatalf("start the helper: %v", err)
	}

	t.Cleanup(func() {
		if _, err := s.Close(); err != nil {
			t.Logf("close the helper: %v", err)
		}
	})

	return s, path
}

// dialHelper connects to the socket at path. The connection is closed at the
// end of the test.
func dialHelper(t *testing.T, path string) *net.UnixConn {
	t.Helper()

	c, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatalf("dial %s: %v", path, err)
	}

	t.Cleanup(func() {
		closeTestConn(t, c)
	})

	return c
}

// connPair holds the two ends of a connected Unix stream socket.
type connPair struct {
	client *net.UnixConn
	server *net.UnixConn
}

// unixPair returns the two ends of a connected Unix stream socket, with no
// listener.
func unixPair(t *testing.T) connPair {
	t.Helper()

	fds, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM|syscall.SOCK_CLOEXEC, 0)
	if err != nil {
		t.Fatalf("socketpair: %v", err)
	}

	fa := os.NewFile(uintptr(fds[0]), "pair-client")
	fb := os.NewFile(uintptr(fds[1]), "pair-server")

	ca, errA := net.FileConn(fa)
	cb, errB := net.FileConn(fb)

	closeFile(t, fa)
	closeFile(t, fb)

	if errA != nil || errB != nil {
		t.Fatalf("file conn: %v, %v", errA, errB)
	}

	client, okA := ca.(*net.UnixConn)
	server, okB := cb.(*net.UnixConn)
	if !okA || !okB {
		t.Fatal("the pair is not a unix connection")
	}

	t.Cleanup(func() {
		closeTestConn(t, client)
		closeTestConn(t, server)
	})

	return connPair{client: client, server: server}
}

// sendAll writes b. A write that fails after the server closed the connection
// is not a failure of the test: the test checks what the server sent.
func sendAll(c net.Conn, b []byte) {
	if _, err := c.Write(b); err != nil {
		return
	}
}

// readReply reads c until the server closes it, and returns what the server
// sent. A reset by the server is accepted; a read that times out is a failure.
// The read deadline is the deadline of the test binary, so that a server that
// does not close the connection fails the test with a read error.
func readReply(t *testing.T, c net.Conn) []byte {
	t.Helper()

	if deadline, ok := t.Deadline(); ok {
		if err := c.SetReadDeadline(deadline); err != nil {
			t.Fatalf("set the read deadline: %v", err)
		}
	}

	b, err := io.ReadAll(c)
	if err != nil && !errors.Is(err, syscall.ECONNRESET) {
		t.Fatalf("read the reply: %v", err)
	}

	return b
}

// denialsAfterClose closes s and returns its denials.
func denialsAfterClose(t *testing.T, s *helperServer) []protocol.HelperDenial {
	t.Helper()

	d, err := s.Close()
	if err != nil {
		t.Fatalf("close the helper: %v", err)
	}

	return d
}

// checkDenials fails the test unless got equals want.
func checkDenials(t *testing.T, got, want []protocol.HelperDenial) {
	t.Helper()

	if !slices.Equal(got, want) {
		t.Fatalf("denials = %v, want %v", got, want)
	}
}

func TestHelperServerRefusesHostileRequests(t *testing.T) {
	t.Parallel()

	rows := []struct {
		name string
		line string
	}{
		{"1 KiB + 1 bytes", paddedLine(launcher.MaxHelperRequest + 1)},
		{"an unknown field", `{"kind":"git","host":"` + testHost + `","extra":"x"}` + "\n"},
		{"kind ssh", `{"kind":"ssh","host":"` + testHost + `"}` + "\n"},
		{"kind empty", `{"kind":"","host":"` + testHost + `"}` + "\n"},
		{"a host with a space", `{"kind":"git","host":"a b"}` + "\n"},
		{"a host with @", `{"kind":"git","host":"user@` + testHost + `"}` + "\n"},
		{"two JSON values on one line", gitObject + gitObject + "\n"},
		{"invalid UTF-8", `{"kind":"git","host":"` + testHost + "\xff" + `"}` + "\n"},
	}

	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			s, path := startTestHelper(t, testConfig(t, testTimeout))
			c := dialHelper(t, path)

			sendAll(c, []byte(tc.line))

			if got := readReply(t, c); len(got) != 0 {
				t.Fatalf("the server sent %q, want no bytes", got)
			}

			checkDenials(t, denialsAfterClose(t, s), []protocol.HelperDenial{
				{Reason: protocol.HelperDeniedRequest, Count: 1},
			})
		})
	}

	t.Run("a line split in three writes is answered", func(t *testing.T) {
		t.Parallel()

		s, path := startTestHelper(t, testConfig(t, testTimeout))
		c := dialHelper(t, path)

		parts := []string{`{"kind":"opentofu",`, `"host":"` + testHost + `"`, "}\n"}
		for i, part := range parts {
			if i > 0 {
				pause(t, 50*time.Millisecond)
			}

			if _, err := c.Write([]byte(part)); err != nil {
				t.Fatalf("write part %d: %v", i, err)
			}
		}

		if got := readReply(t, c); string(got) != tokenAnswer {
			t.Fatalf("the answer = %q, want %q", got, tokenAnswer)
		}

		checkDenials(t, denialsAfterClose(t, s), nil)
	})
}

func TestHelperServerLimits(t *testing.T) {
	t.Parallel()

	t.Run("a request of 1 KiB is answered", func(t *testing.T) {
		t.Parallel()

		s, path := startTestHelper(t, testConfig(t, testTimeout))
		c := dialHelper(t, path)

		sendAll(c, []byte(paddedLine(launcher.MaxHelperRequest)))

		if got := readReply(t, c); string(got) != emptyAnswer {
			t.Fatalf("the answer = %q, want %q", got, emptyAnswer)
		}

		checkDenials(t, denialsAfterClose(t, s), nil)
	})

	t.Run("a request of 1 KiB + 1 bytes is refused", func(t *testing.T) {
		t.Parallel()

		s, path := startTestHelper(t, testConfig(t, testTimeout))
		c := dialHelper(t, path)

		sendAll(c, []byte(paddedLine(launcher.MaxHelperRequest+1)))

		if got := readReply(t, c); len(got) != 0 {
			t.Fatalf("the server sent %q, want no bytes", got)
		}

		checkDenials(t, denialsAfterClose(t, s), []protocol.HelperDenial{
			{Reason: protocol.HelperDeniedRequest, Count: 1},
		})
	})

	t.Run("a newline before the deadline is answered", func(t *testing.T) {
		t.Parallel()

		s, path := startTestHelper(t, testConfig(t, testTimeout))
		c := dialHelper(t, path)

		sendAll(c, []byte(gitLine))

		if got := readReply(t, c); string(got) != emptyAnswer {
			t.Fatalf("the answer = %q, want %q", got, emptyAnswer)
		}

		checkDenials(t, denialsAfterClose(t, s), nil)
	})

	t.Run("the read and the write wait for the configured timeout", checkWaitsAreTheTimeout)
	t.Run("no newline by the deadline is a deadline denial", checkDeadlineDenial)

	t.Run("16 connections are served and the 17th is refused", func(t *testing.T) {
		t.Parallel()

		checkConnectionLimit(t)
	})

	t.Run("Close stops the listener", func(t *testing.T) {
		t.Parallel()

		s, path := startTestHelper(t, testConfig(t, testTimeout))

		if _, err := s.Close(); err != nil {
			t.Fatalf("close the helper: %v", err)
		}

		if c, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: path, Net: "unix"}); err == nil {
			closeTestConn(t, c)
			t.Fatal("dial after Close succeeded, want an error")
		}
	})
}

// checkConnectionLimit holds launcher.MaxHelperConns connections open. The
// connection after them is closed with no bytes and counted as a limit denial,
// and the held connections are still served.
func checkConnectionLimit(t *testing.T) {
	t.Helper()

	s, path := startTestHelper(t, testConfig(t, testTimeout))

	held := make([]*net.UnixConn, 0, launcher.MaxHelperConns)
	for range launcher.MaxHelperConns {
		held = append(held, dialHelper(t, path))
	}

	over := dialHelper(t, path)

	if got := readReply(t, over); len(got) != 0 {
		t.Fatalf("connection 17 got %q, want no bytes", got)
	}

	checkDenials(t, s.denials(), []protocol.HelperDenial{
		{Reason: protocol.HelperDeniedLimit, Count: 1},
	})

	sendAll(held[0], []byte(gitLine))

	if got := readReply(t, held[0]); string(got) != emptyAnswer {
		t.Fatalf("connection 1 got %q, want %q", got, emptyAnswer)
	}
}

func TestHelperSocketRefusesAnotherPeer(t *testing.T) {
	t.Parallel()

	stepUID := testUID(t)

	rows := []struct {
		name        string
		peer        uint32
		line        string
		want        string
		wantDenials []protocol.HelperDenial
	}{
		{
			name:        "another user ID gets no bytes",
			peer:        stepUID + 1,
			line:        tofuLine,
			want:        "",
			wantDenials: []protocol.HelperDenial{{Reason: protocol.HelperDeniedPeer, Count: 1}},
		},
		{
			name:        "the step user gets the token for the server host",
			peer:        stepUID,
			line:        tofuLine,
			want:        tokenAnswer,
			wantDenials: nil,
		},
		{
			name:        "the step user gets an empty answer for another host",
			peer:        stepUID,
			line:        `{"kind":"opentofu","host":"other.example.test"}` + "\n",
			want:        emptyAnswer,
			wantDenials: nil,
		},
	}

	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()

			cfg := testConfig(t, testTimeout)
			cfg.peer = func(*net.UnixConn) (uint32, error) { return row.peer, nil }

			s, _ := startTestHelper(t, cfg)
			pair := unixPair(t)
			client, server := pair.client, pair.server

			sendAll(client, []byte(row.line))
			s.serve(server)

			if got := readReply(t, client); string(got) != row.want {
				t.Fatalf("the answer = %q, want %q", got, row.want)
			}

			checkDenials(t, denialsAfterClose(t, s), row.wantDenials)
		})
	}
}

func TestHelperServerFailsClosed(t *testing.T) {
	t.Parallel()

	t.Run("a peerUID error is a peercred denial with no answer", func(t *testing.T) {
		t.Parallel()

		cfg := testConfig(t, testTimeout)
		cfg.peer = func(*net.UnixConn) (uint32, error) { return 0, errNoCredentials }

		s, _ := startTestHelper(t, cfg)
		pair := unixPair(t)
		client, server := pair.client, pair.server

		sendAll(client, []byte(tofuLine))
		s.serve(server)

		if got := readReply(t, client); len(got) != 0 {
			t.Fatalf("the server sent %q, want no bytes", got)
		}

		checkDenials(t, denialsAfterClose(t, s), []protocol.HelperDenial{
			{Reason: protocol.HelperDeniedPeerCred, Count: 1},
		})
	})

	t.Run("a failed write of the answer is a request denial", func(t *testing.T) {
		t.Parallel()

		cfg := testConfig(t, testTimeout)
		uid := testUID(t)
		cfg.peer = func(*net.UnixConn) (uint32, error) { return uid, nil }

		s, _ := startTestHelper(t, cfg)
		pair := unixPair(t)
		client, server := pair.client, pair.server

		// The request waits in the socket; the peer is gone before the answer.
		// A process that another test starts holds a copy of the socket until its
		// exec, so the close alone does not end the connection. The shutdown does.
		sendAll(client, []byte(tofuLine))

		if err := client.CloseRead(); err != nil {
			t.Fatalf("shut down the read side of the client: %v", err)
		}

		closeTestConn(t, client)

		s.serve(server)

		checkDenials(t, denialsAfterClose(t, s), []protocol.HelperDenial{
			{Reason: protocol.HelperDeniedRequest, Count: 1},
		})
	})

	t.Run("startHelper refuses an empty token and keeps no listener", func(t *testing.T) {
		t.Parallel()

		l, _ := listenSocket(t)
		id := stepIdentity{
			user: nil,
			self: launcher.Owner{UID: testUID(t), GID: 0},
			exe:  childExe,
		}

		s, err := startHelper(l, id, testURL(t), "", noGit())
		if err == nil || s != nil {
			t.Fatalf("startHelper with an empty token = %v, %v; want an error and no server", s, err)
		}

		if _, err := l.Accept(); err == nil {
			t.Fatal("the listener still accepts, want it closed")
		}
	})

	t.Run("one denial of each reason is listed in the enum order", func(t *testing.T) {
		t.Parallel()

		s, _ := startTestHelper(t, testConfig(t, testTimeout))

		reasons := []protocol.HelperDeniedReason{
			protocol.HelperDeniedPeer,
			protocol.HelperDeniedPeerCred,
			protocol.HelperDeniedRequest,
			protocol.HelperDeniedLimit,
			protocol.HelperDeniedDeadline,
		}
		want := make([]protocol.HelperDenial, 0, len(reasons))

		for _, r := range reasons {
			s.deny(r)
			want = append(want, protocol.HelperDenial{Reason: r, Count: 1})
		}

		checkDenials(t, denialsAfterClose(t, s), want)
	})

	t.Run("a count at the maximum stays there", func(t *testing.T) {
		t.Parallel()

		s, _ := startTestHelper(t, testConfig(t, testTimeout))

		s.mu.Lock()
		s.counts[protocol.HelperDeniedRequest] = protocol.MaxHelperDenialCount
		s.mu.Unlock()

		s.deny(protocol.HelperDeniedRequest)

		checkDenials(t, s.denials(), []protocol.HelperDenial{
			{Reason: protocol.HelperDeniedRequest, Count: protocol.MaxHelperDenialCount},
		})
	})
}

// TestStartHelperRefusesAnUnusableConfig checks each refusal of
// checkHelperConfig alone. Each row breaks one field of a valid configuration,
// and the start fails closed: an error with the text of that field, no server
// and a closed listener.
func TestStartHelperRefusesAnUnusableConfig(t *testing.T) {
	t.Parallel()

	rows := []struct {
		name   string
		change func(cfg *helperConfig)
		want   string
	}{
		{"an empty token", func(cfg *helperConfig) { cfg.token = "" }, "the token is empty"},
		{"no server URL", func(cfg *helperConfig) { cfg.server = nil }, "the server URL has no host"},
		{
			"a server URL with no host",
			func(cfg *helperConfig) { cfg.server = &url.URL{Path: "/x"} },
			"the server URL has no host",
		},
		{"no peer check", func(cfg *helperConfig) { cfg.peer = nil }, "no peer check"},
		{"no deadline function", func(cfg *helperConfig) { cfg.deadline = nil }, "no deadline function"},
		{"a timeout of 0", func(cfg *helperConfig) { cfg.timeout = 0 }, "the timeout is not positive"},
		{"a negative timeout", func(cfg *helperConfig) { cfg.timeout = -time.Second }, "the timeout is not positive"},
	}

	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			l, _ := listenSocket(t)
			cfg := testConfig(t, testTimeout)
			tc.change(&cfg)

			s, err := startHelperWith(l, cfg)
			if s != nil || !errors.Is(err, errHelperConfig) || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("startHelperWith = %v, %v; want no server and an error with %q", s, err, tc.want)
			}

			if _, err := l.Accept(); err == nil {
				t.Fatal("the listener still accepts, want it closed")
			}
		})
	}

	t.Run("no listener", func(t *testing.T) {
		t.Parallel()

		s, err := startHelperWith(nil, testConfig(t, testTimeout))
		if s != nil || !errors.Is(err, errHelperConfig) || !strings.Contains(err.Error(), "no listener") {
			t.Fatalf("startHelperWith = %v, %v; want no server and an error with %q", s, err, "no listener")
		}
	})
}

// TestParseRequestRefusesInvalidUTF8 sends invalid UTF-8 to parseRequest alone.
// The JSON decoder replaces such a byte and gives no error, and the later host
// check refuses the replaced host too, so the test reads the error text: only
// the UTF-8 check gives it.
func TestParseRequestRefusesInvalidUTF8(t *testing.T) {
	t.Parallel()

	rows := []struct {
		name string
		line string
	}{
		{"in the host", `{"kind":"git","host":"` + testHost + "\xff" + `"}` + "\n"},
		{"in the kind", `{"kind":"git` + "\xff" + `","host":"` + testHost + `"}` + "\n"},
		{"a lone continuation byte", `{"kind":"git","host":"` + testHost + `"}` + "\x80\n"},
	}

	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			_, err := parseRequest([]byte(tc.line))
			if !errors.Is(err, launcher.ErrHelperRequest) || !strings.Contains(err.Error(), "the line is not UTF-8") {
				t.Fatalf("parseRequest = %v, want ErrHelperRequest with %q", err, "the line is not UTF-8")
			}
		})
	}
}

// checkWaitsAreTheTimeout checks that the read and the write each ask for a
// deadline as long as the configured timeout.
func checkWaitsAreTheTimeout(t *testing.T) {
	t.Parallel()

	const timeout = 7 * time.Second

	var log waitLog

	cfg := testConfig(t, timeout)
	cfg.deadline = log.deadline(farFuture())

	s, path := startTestHelper(t, cfg)
	c := dialHelper(t, path)

	sendAll(c, []byte(gitLine))

	if got := readReply(t, c); string(got) != emptyAnswer {
		t.Fatalf("the answer = %q, want %q", got, emptyAnswer)
	}

	checkDenials(t, denialsAfterClose(t, s), nil)

	// One wait for the read and one for the write, each as long as the
	// timeout: a server with no deadline, or a longer one, fails here.
	if got := log.recorded(); !slices.Equal(got, []time.Duration{timeout, timeout}) {
		t.Fatalf("the waits = %v, want [%v %v]", got, timeout, timeout)
	}
}

// checkDeadlineDenial checks that a request line that stays open past the
// deadline gets a deadline denial.
func checkDeadlineDenial(t *testing.T) {
	t.Parallel()

	cfg := testConfig(t, testTimeout)
	cfg.deadline = fixedDeadline(longPast())

	s, path := startTestHelper(t, cfg)
	c := dialHelper(t, path)

	sendAll(c, []byte(`{"kind":"git"`))

	if got := readReply(t, c); len(got) != 0 {
		t.Fatalf("the server sent %q, want no bytes", got)
	}

	checkDenials(t, denialsAfterClose(t, s), []protocol.HelperDenial{
		{Reason: protocol.HelperDeniedDeadline, Count: 1},
	})
}
