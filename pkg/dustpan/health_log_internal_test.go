package dustpan

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"opendustpan.org/opendustpan/internal/fakecred"
	"opendustpan.org/opendustpan/internal/metrics"
	"opendustpan.org/opendustpan/internal/store/storeerr"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// errPingCause is a plain failure of a check.
var errPingCause = errors.New("disk is full")

// textError is an error with any text.
type textError string

// Error implements error.
func (e textError) Error() string { return string(e) }

// switchPinger answers Ping with the error that the test sets.
type switchPinger struct{ err error }

// Ping implements pinger.
func (p *switchPinger) Ping(context.Context) error { return p.err }

// loggedReadiness returns a probe over store, and its log.
func loggedReadiness(t *testing.T, store pinger, timeout time.Duration) (http.Handler, *lockedBuffer) {
	t.Helper()

	logs := new(lockedBuffer)
	failures := metrics.NewRegistry().NewCounter(readinessFailuresName, "Failed readiness probes.", nil, 0)

	return newReadinessHandler(store, stubPinger{err: nil, block: false}, timeout, failures,
		slog.New(slog.NewTextHandler(logs, nil))), logs
}

// probeOnce sends one probe with ctx and returns the answer.
func probeOnce(ctx context.Context, probe http.Handler) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	probe.ServeHTTP(rec, httptest.NewRequestWithContext(ctx, http.MethodGet, "/health/ready", http.NoBody))

	return rec
}

// logStep is one state of a check, and the text that its line must have.
type logStep struct {
	err  error
	want string
}

// TestReadinessLogsAChangeOnce proves that the log has one line when a check
// starts to fail, one when the reason changes and one when it passes again,
// however many probes ask.
func TestReadinessLogsAChangeOnce(t *testing.T) {
	t.Parallel()

	steps := []logStep{
		{err: nil, want: ""},
		{
			err:  fmt.Errorf("ping: %w", storeerr.New(storeerr.ConnectionFailed, errPingCause)),
			want: `level=WARN msg="readiness check failed" check=store reason="connection failed"`,
		},
		{err: fmt.Errorf("ping: %w", namespace.ErrUnavailable), want: `reason="database unavailable"`},
		{err: &renamedFailureError{name: checkReadOnly}, want: `reason="database refuses writes"`},
		{err: errPingCause, want: `reason="check failed" error="disk is full"`},
		{err: nil, want: `level=INFO msg="readiness check passed" check=store`},
	}

	synctest.Test(t, func(t *testing.T) {
		store := &switchPinger{err: nil}
		probe, logs := loggedReadiness(t, store, time.Second)
		lines := 0

		for i, step := range steps {
			store.err = step.err

			for range 3 {
				probeOnce(t.Context(), probe)
			}

			if step.want != "" {
				lines++
			}

			text := logs.String()
			if got := strings.Count(text, "\n"); got != lines || !strings.Contains(text, step.want) {
				t.Fatalf("step %d: %d lines, want %d with %q; log:\n%s", i, got, lines, step.want, text)
			}

			<-time.NewTimer(pingLogInterval).C
		}
	})
}

// TestReadinessLogLimitsTheRate proves that a check that fails and passes in
// turn writes one line in each interval, and that the last state gets its line.
func TestReadinessLogLimitsTheRate(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		store := &switchPinger{err: nil}
		probe, logs := loggedReadiness(t, store, time.Second)

		for range 100 {
			store.err = errPingCause
			probeOnce(t.Context(), probe)

			store.err = nil
			probeOnce(t.Context(), probe)
		}

		if got := strings.Count(logs.String(), "\n"); got != 1 {
			t.Fatalf("%d lines in one interval, want 1; log:\n%s", got, logs.String())
		}

		<-time.NewTimer(pingLogInterval).C
		probeOnce(t.Context(), probe)

		if text := logs.String(); strings.Count(text, "\n") != 2 || !strings.Contains(text, "readiness check passed") {
			t.Fatalf("log = %q, want a second line for the state that stays", text)
		}
	})
}

// blockedLog is a log that hangs in its first write until release closes.
type blockedLog struct {
	entered chan struct{}
	release chan struct{}
}

// Write implements io.Writer.
func (l *blockedLog) Write(p []byte) (int, error) {
	close(l.entered)
	<-l.release

	return len(p), nil
}

// TestReadinessAnswersWhileTheLogHangs proves that a probe does not wait for a
// line that another probe writes.
func TestReadinessAnswersWhileTheLogHangs(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		logs := &blockedLog{entered: make(chan struct{}), release: make(chan struct{})}
		failures := metrics.NewRegistry().NewCounter(readinessFailuresName, "Failed readiness probes.", nil, 0)
		probe := newReadinessHandler(stubPinger{err: errPingCause, block: false}, stubPinger{err: nil, block: false},
			time.Minute, failures, slog.New(slog.NewTextHandler(logs, nil)))

		go probeOnce(t.Context(), probe)

		<-logs.entered

		var answered atomic.Bool

		go func() {
			probeOnce(t.Context(), probe)
			answered.Store(true)
		}()

		// A second probe that waits for the mutex of the line never lets Wait return,
		// so the test then ends at the time limit of the package. For a wait on a
		// channel, Wait returns, and the check below fails.
		synctest.Wait()

		if !answered.Load() {
			t.Error("the second probe waits for the log")
		}

		close(logs.release)
	})
}

// unknownMinimum is a check of the minimum that cannot read the store.
type unknownMinimum struct{}

// CheckBinaryMinimum implements minimumChecker.
func (unknownMinimum) CheckBinaryMinimum(context.Context) error { return errPingCause }

// TestReadinessLogSkipsAnUnknownMinimum proves that a check that could not
// read the minimum passes the probe, and that the log does not call it passed.
func TestReadinessLogSkipsAnUnknownMinimum(t *testing.T) {
	t.Parallel()

	probe, logs := loggedReadiness(t, stubPinger{err: nil, block: false}, time.Minute)

	rd, ok := probe.(*readiness)
	if !ok {
		t.Fatal("newReadinessHandler does not return a readiness")
	}

	key := pingKey{component: "", check: checkMinimum}
	rd.notes.note(key).reason = pingReasonOther
	rd.checks = minimumChecks(unknownMinimum{})

	if rec := probeOnce(t.Context(), probe); rec.Code != http.StatusOK || logs.String() != "" {
		t.Errorf("answer = %d, log = %q, want 200 and no line", rec.Code, logs.String())
	}
}

// TestReadinessLogsTheTimeLimit proves that a check that passes its limit has
// that as its reason, also when the store does not return the context error.
func TestReadinessLogsTheTimeLimit(t *testing.T) {
	t.Parallel()

	probe, logs := loggedReadiness(t, stubPinger{err: nil, block: true}, 10*time.Millisecond)
	probeOnce(t.Context(), probe)

	if text := logs.String(); !strings.Contains(text, `reason="no answer in time"`) {
		t.Errorf("log = %q, want the reason of the time limit", text)
	}
}

// TestReadinessLogsNothingForAGoneCaller proves that a caller that goes away
// writes no line: anyone can send a probe and end it.
func TestReadinessLogsNothingForAGoneCaller(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	probe, logs := loggedReadiness(t, stubPinger{err: nil, block: true}, time.Minute)
	probeOnce(ctx, probe)

	if text := logs.String(); text != "" {
		t.Errorf("log = %q, want no line", text)
	}
}

// TestReadinessLogKeepsComponentsApart proves that a check that fails in one
// component and passes in the other writes one line.
func TestReadinessLogKeepsComponentsApart(t *testing.T) {
	t.Parallel()

	probe, logs := loggedReadiness(t, stubPinger{err: nil, block: false}, time.Minute)

	rd, ok := probe.(*readiness)
	if !ok {
		t.Fatal("newReadinessHandler does not return a readiness")
	}

	rd.parts = []componentChecks{
		{
			name: ComponentAPI, tests: nil, chain: nil,
			pings: []readinessCheck{{name: checkStore, ping: stubPinger{err: errPingCause, block: false}}},
		},
		{
			name: ComponentWorker, tests: nil, chain: nil,
			pings: []readinessCheck{{name: checkStore, ping: stubPinger{err: nil, block: false}}},
		},
	}

	for range 3 {
		probeOnce(t.Context(), probe)
	}

	if text := logs.String(); strings.Count(text, "\n") != 1 || !strings.Contains(text, "check=store component=api") {
		t.Errorf("log = %q, want one line for the component api", text)
	}
}

// TestReadinessLogHidesCredentials sends hostile error texts straight to the
// log, as if no store kept its credential out of the error.
func TestReadinessLogHidesCredentials(t *testing.T) {
	t.Parallel()

	const canary = "canary-value"

	dsn := fakecred.URL("postgres", "admin", canary, "db.example", "/dustpan")

	cases := map[string]struct {
		err  error
		want string
	}{
		"connection string": {textError("connect to " + dsn), hiddenPingError},
		"keyword string":    {textError("connect: host=db PASSWORD=" + canary), hiddenPingError},
		"short keyword":     {textError("connect: passwd=" + canary), hiddenPingError},
		"user of a string":  {textError("connect: host=db user=" + canary), hiddenPingError},
		"secret":            {textError("sign with secret " + canary), hiddenPingError},
		"token":             {textError("Token " + canary + " refused"), hiddenPingError},
		"address of a request": {
			fmt.Errorf("send: %w", &url.Error{Op: "Head", URL: dsn + "?sig=" + canary, Err: errPingCause}),
			"disk is full",
		},
		"class of the store": {
			storeerr.New(storeerr.Capacity, textError("connect to "+dsn)),
			"database has no free session",
		},
		"second line": {textError("a\r\nlevel=ERROR msg=forged"), "alevel=ERROR msg=forged"},
		"cut in a character": {
			textError(strings.Repeat("x", maxPingErrorBytes-1) + "é"),
			`error="` + strings.Repeat("x", maxPingErrorBytes-1) + ` (cut)"`,
		},
		"long text": {textError(strings.Repeat("x", maxPingErrorBytes) + canary), "x (cut)"},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			probe, logs := loggedReadiness(t, stubPinger{err: tc.err, block: false}, time.Minute)
			body := probeOnce(t.Context(), probe).Body.String()

			text := logs.String()
			if strings.Contains(text, canary) || strings.Count(text, "\n") != 1 || !strings.Contains(text, tc.want) {
				t.Errorf("log = %q, want one line with %q and no canary", text, tc.want)
			}

			if want := `{"status":"unavailable","failed":["store"]}`; strings.TrimSpace(body) != want {
				t.Errorf("body = %s, want %s", body, want)
			}
		})
	}
}
