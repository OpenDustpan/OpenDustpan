//go:build linux

package run

import (
	"errors"
	"net"
	"os"
	"path/filepath"
	"testing"

	"opendustpan.org/opendustpan/pkg/launcher/stepchild"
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
		name  string
		token string
		noURL bool
	}{
		{"an empty token", "", false},
		{"no server URL", testToken, true},
	}

	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			sDir := makeStepDir(t, pathDir(t), "s-0")

			server := testURL(t)
			if tc.noURL {
				server = nil
			}

			s, err := inProcessIdentity(t).startStepHelper(sDir, server, tc.token)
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
