package main

import (
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"testing"

	"opendustpan.org/opendustpan/pkg/launcher"
)

// errBoom is a serve error that is not a closed listener.
var errBoom = errors.New("boom")

// serveErrorCase is one result of the serve of the job proxy, with the exit code
// that it gets when the mode closed the listener (stop) and when the serve ended
// with no stop (end).
type serveErrorCase struct {
	name string
	err  error
	stop launcher.ExitCode
	end  launcher.ExitCode
}

func serveErrorCases() []serveErrorCase {
	return []serveErrorCase{
		{name: "no error", err: nil, stop: launcher.ExitOK, end: launcher.ExitOK},
		{name: "plain error", err: errBoom, stop: launcher.ExitInternal, end: launcher.ExitInternal},
		{
			name: "wrapped plain error", err: fmt.Errorf("serve the job proxy: %w", errBoom),
			stop: launcher.ExitInternal, end: launcher.ExitInternal,
		},
		// A closed-listener error is the stop only when the mode asked for the
		// stop. Without the stop, the listener closed under the proxy: a failure.
		{
			name: "closed listener", err: fmt.Errorf("serve: %w", net.ErrClosed),
			stop: launcher.ExitOK, end: launcher.ExitInternal,
		},
	}
}

func quietLogger() *slog.Logger {
	return slog.New(slog.DiscardHandler)
}

func openListener(t *testing.T) net.Listener {
	t.Helper()

	lc := &net.ListenConfig{
		Control:         nil,
		KeepAlive:       0,
		KeepAliveConfig: net.KeepAliveConfig{Enable: false, Idle: 0, Interval: 0, Count: 0},
	}

	ln, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}

	t.Cleanup(func() {
		if err := ln.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
			t.Errorf("close the listener: %v", err)
		}
	})

	return ln
}

// TestStopProxyExitCode checks the exit code of a stop for each result of the
// serve: only a real serve error gives ExitInternal.
func TestStopProxyExitCode(t *testing.T) {
	t.Parallel()

	for _, tc := range serveErrorCases() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			served := make(chan error, 1)
			served <- tc.err

			if got := stopProxy(served, openListener(t), quietLogger()); got != tc.stop {
				t.Errorf("stopProxy = %d, want %d", got, tc.stop)
			}
		})
	}
}

// TestWaitProxyServeEnded checks the exit code when the serve ends with no
// stop: a closed listener is then a failure too.
func TestWaitProxyServeEnded(t *testing.T) {
	t.Parallel()

	for _, tc := range serveErrorCases() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			served := make(chan error, 1)
			served <- tc.err

			got := waitProxy(served, make(chan struct{}), make(chan os.Signal), openListener(t), quietLogger())
			if got != tc.end {
				t.Errorf("waitProxy = %d, want %d", got, tc.end)
			}
		})
	}
}

// TestWaitProxyStopClosesTheListener checks the stop path of waitProxy with a
// serve that ends only when its listener closes, as the real serve does.
func TestWaitProxyStopClosesTheListener(t *testing.T) {
	t.Parallel()

	for _, tc := range serveErrorCases() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			ln := openListener(t)
			served := make(chan error, 1)

			go func() {
				_, acceptErr := ln.Accept()

				result := tc.err
				if errors.Is(tc.err, net.ErrClosed) {
					result = fmt.Errorf("serve: %w", acceptErr)
				}

				served <- result
			}()

			stop := make(chan struct{})
			close(stop)

			if got := waitProxy(served, stop, make(chan os.Signal), ln, quietLogger()); got != tc.stop {
				t.Errorf("waitProxy after a stop = %d, want %d", got, tc.stop)
			}
		})
	}
}
