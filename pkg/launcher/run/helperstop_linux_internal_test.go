//go:build linux

package run

import (
	"errors"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"opendustpan.org/opendustpan/pkg/launcher/stepchild"
)

var (
	// errTestRefusal is the refusal that the tests of closeAll pass.
	errTestRefusal = errors.New("refused")
	// errTestClose is the error of a close that a test makes fail.
	errTestClose = errors.New("the close failed")
)

// descriptorCopy makes a second descriptor of the socket of l, as a child
// process holds one between its fork and its exec. The copy is closed at the
// end of the test.
func descriptorCopy(t *testing.T, l *net.UnixListener) {
	t.Helper()

	f, err := l.File()
	if err != nil {
		t.Fatalf("copy the descriptor: %v", err)
	}

	t.Cleanup(func() {
		if err := f.Close(); err != nil {
			t.Logf("close the copy: %v", err)
		}
	})
}

// checkDialRefused fails the test when a connection to path succeeds.
func checkDialRefused(t *testing.T, path string) {
	t.Helper()

	c, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: path, Net: "unix"})
	if err == nil {
		closeTestConn(t, c)
		t.Fatalf("dial %s succeeded, want an error", path)
	}
}

// TestShutdownListenerRefusesEachCopy shuts down a listener that stays open,
// and that has a second descriptor: the socket refuses a connection at once.
func TestShutdownListenerRefusesEachCopy(t *testing.T) {
	t.Parallel()

	l, path := listenSocket(t)
	descriptorCopy(t, l)

	if err := shutdownListener(l); err != nil {
		t.Fatalf("shutdownListener: %v", err)
	}

	checkDialRefused(t, path)
	closeListener(t, l)
}

// TestStopListenerRefusesEachCopy stops a listener that has a second
// descriptor. A close alone leaves the socket open for connections.
func TestStopListenerRefusesEachCopy(t *testing.T) {
	t.Parallel()

	l, path := listenSocket(t)
	descriptorCopy(t, l)

	if err := stopListener(l); err != nil {
		t.Fatalf("stopListener: %v", err)
	}

	checkDialRefused(t, path)
}

// TestStartHelperRefusalStopsEachCopy refuses a configuration of a listener
// that has a second descriptor: no connection is served after the refusal.
func TestStartHelperRefusalStopsEachCopy(t *testing.T) {
	t.Parallel()

	rows := []struct {
		name   string
		change func(cfg *helperConfig)
	}{
		{"an empty token", func(cfg *helperConfig) { cfg.token = "" }},
		{"no server URL", func(cfg *helperConfig) { cfg.server = nil }},
		{"no peer check", func(cfg *helperConfig) { cfg.peer = nil }},
	}

	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			l, path := listenSocket(t)
			descriptorCopy(t, l)

			cfg := testConfig(t, testTimeout)
			tc.change(&cfg)

			if s, err := startHelperWith(l, cfg); s != nil || !errors.Is(err, errHelperConfig) {
				t.Fatalf("startHelperWith = %v, %v; want no server and errHelperConfig", s, err)
			}

			checkDialRefused(t, path)
		})
	}
}

// TestHelperCloseStopsEachCopy closes a helper server whose listener has a
// second descriptor: no connection is served after Close.
func TestHelperCloseStopsEachCopy(t *testing.T) {
	t.Parallel()

	l, path := listenSocket(t)
	descriptorCopy(t, l)

	s, err := startHelperWith(l, testConfig(t, testTimeout))
	if err != nil {
		t.Fatalf("start the helper: %v", err)
	}

	if _, err := s.Close(); err != nil {
		t.Fatalf("close the helper: %v", err)
	}

	checkDialRefused(t, path)
}

// TestBindInProcessRefusalStopsEachCopy makes the check of the node fail after
// the bind: the listen call binds another path, so the node helper.sock does
// not exist. The refused listener has a second descriptor, and no connection
// is served after the refusal.
func TestBindInProcessRefusalStopsEachCopy(t *testing.T) {
	t.Parallel()

	sDir := makeStepDir(t, pathDir(t), "s-0")
	other := filepath.Join(sDir, "other.sock")

	listen := func(string) (*net.UnixListener, error) {
		l, err := listenUnix(other)
		if err == nil {
			descriptorCopy(t, l)
		}

		return l, err
	}

	l, err := inProcessIdentity(t).bindHelperWith(sDir, listen)
	if l != nil {
		closeListener(t, l)
	}

	if l != nil || !errors.Is(err, ErrHelperSocket) {
		t.Fatalf("bindHelperWith = %v, %v; want ErrHelperSocket and no listener", l, err)
	}

	checkDialRefused(t, other)
}

// TestStartStepHelperChecksBeforeBind refuses a configuration with no token
// or no server host before the bind: no socket node is made.
func TestStartStepHelperChecksBeforeBind(t *testing.T) {
	t.Parallel()

	rows := []struct {
		name   string
		token  string
		server func(t *testing.T) *url.URL
	}{
		{"an empty token", "", testURL},
		{"no server URL", testToken, func(*testing.T) *url.URL { return nil }},
		{"a server URL with an empty host", testToken, func(*testing.T) *url.URL { return &url.URL{Scheme: "https"} }},
	}

	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			sDir := makeStepDir(t, pathDir(t), "s-0")

			s, err := inProcessIdentity(t).startStepHelper(sDir, tc.server(t), tc.token, noGit())
			if s != nil || !errors.Is(err, errHelperConfig) {
				t.Fatalf("startStepHelper = %v, %v; want no helper and errHelperConfig", s, err)
			}

			checkNoEntry(t, filepath.Join(sDir, stepchild.HelperSocket))

			if _, err := os.Lstat(sDir); err != nil {
				t.Fatalf("the step directory: %v", err)
			}
		})
	}
}

// TestCloseAllStopsEachCopy refuses a received listener through closeAll while
// the test holds a second descriptor: no connection is served after the
// refusal.
func TestCloseAllStopsEachCopy(t *testing.T) {
	t.Parallel()

	l, path := listenSocket(t)
	t.Cleanup(func() { closeListener(t, l) })

	f, err := l.File()
	if err != nil {
		t.Fatalf("copy the descriptor: %v", err)
	}

	// closeAll consumes the descriptor of f: os.File must not close it again.
	fd, err := syscall.Dup(int(f.Fd()))
	closeFile(t, f)

	if err != nil {
		t.Fatalf("dup: %v", err)
	}

	refusal := errTestRefusal
	if got := realSock().closeAll([]int{fd}, refusal); !errors.Is(got, refusal) {
		t.Fatalf("closeAll = %v, want the refusal", got)
	}

	checkDialRefused(t, path)
}

// TestCloseAllIgnoresNoConnection closes descriptors that accept no
// connection: a file, a unix socket that does not listen, and an unconnected
// UDP socket. The shutdown errors ENOTSOCK and ENOTCONN are not added to the
// refusal.
func TestCloseAllIgnoresNoConnection(t *testing.T) {
	t.Parallel()

	file, err := syscall.Open(os.DevNull, syscall.O_RDONLY|syscall.O_CLOEXEC, 0)
	if err != nil {
		t.Fatalf("open %s: %v", os.DevNull, err)
	}

	sock, err := syscall.Socket(syscall.AF_UNIX, syscall.SOCK_STREAM|syscall.SOCK_CLOEXEC, 0)
	if err != nil {
		t.Fatalf("socket: %v", err)
	}

	// A shutdown of an unconnected UDP socket fails with ENOTCONN.
	udp, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_DGRAM|syscall.SOCK_CLOEXEC, 0)
	if err != nil {
		t.Fatalf("udp socket: %v", err)
	}

	refusal := errTestRefusal
	if got := realSock().closeAll([]int{file, sock, udp}, refusal); got.Error() != refusal.Error() {
		t.Fatalf("closeAll = %v, want the refusal alone", got)
	}
}

// TestReceiveRefusalStopsEachCopy sends a listener with a report of another
// node, while the test holds its own descriptor of the listener: the refusal
// stops the socket, and no connection is served.
func TestReceiveRefusalStopsEachCopy(t *testing.T) {
	t.Parallel()

	dir := pathDir(t)
	b := bindThrough(t, dir)

	other := filepath.Join(dir, "other")
	if err := os.WriteFile(other, nil, 0o600); err != nil {
		t.Fatalf("write %s: %v", other, err)
	}

	l, err := receiveListener(deliver(t, []send{msg(payloadOf(t, other), syscall.UnixRights(b.fd))}), dir, euid(t))
	if l != nil {
		closeListener(t, l)
	}

	if l != nil || !errors.Is(err, ErrHelperSocket) {
		t.Fatalf("receiveListener = %v, %v; want ErrHelperSocket and no listener", l, err)
	}

	checkDialRefused(t, filepath.Join(dir, stepchild.HelperSocket))
}

// TestAdoptCloseFailureStopsEachCopy makes the close of the received
// descriptor fail after the listener is made, while the test holds its own
// descriptor of the socket: adopt returns no listener, and no connection is
// served.
func TestAdoptCloseFailureStopsEachCopy(t *testing.T) {
	t.Parallel()

	l, path := listenSocket(t)
	t.Cleanup(func() { closeListener(t, l) })

	f, err := l.File()
	if err != nil {
		t.Fatalf("copy the descriptor: %v", err)
	}

	fd, err := syscall.Dup(int(f.Fd()))
	closeFile(t, f)

	if err != nil {
		t.Fatalf("dup: %v", err)
	}

	failed := errTestClose
	failClose := func(f *os.File) error {
		// The descriptor closes, as a close that fails can close it too.
		if cerr := f.Close(); cerr != nil {
			t.Logf("close: %v", cerr)
		}

		return failed
	}

	got, err := adopt(fd, failClose)
	if got != nil {
		closeListener(t, got)
	}

	if got != nil || !errors.Is(err, ErrHelperSocket) || !errors.Is(err, failed) {
		t.Fatalf("adopt = %v, %v; want no listener and the close error", got, err)
	}

	checkDialRefused(t, path)
}
