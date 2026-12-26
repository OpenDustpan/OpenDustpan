package run_test

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/launcher"
	"opendustpan.org/opendustpan/pkg/launcher/run"
	"opendustpan.org/opendustpan/pkg/launcher/session"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// TestRetryHonorsRetryAfter checks the waits of the retries of a report that
// got a 429 or a 503. A Retry-After inside the cap sets each wait. A longer
// one gives runner.MinLease. A negative one is not honored, so the backoff
// stays. The waits are recorded by the injected sleep; the test never waits
// on the clock.
func TestRetryHonorsRetryAfter(t *testing.T) {
	t.Parallel()

	unavailable := func(after time.Duration) *session.Response {
		r := refusal(503, protocol.ErrorUnavailable)
		r.RetryAfter = after

		return r
	}

	// The config of the tests waits 1ms before the first retry, and the
	// backoff doubles, over the four retries.
	backoff := []time.Duration{time.Millisecond, 2 * time.Millisecond, 4 * time.Millisecond, 8 * time.Millisecond}

	cases := []struct {
		name      string
		answer    *session.Response
		wantWaits []time.Duration
	}{
		{
			"429 with no protocol body within the cap",
			&session.Response{Status: 429, Body: []byte("slow down"), RetryAfter: 10 * time.Second},
			[]time.Duration{10 * time.Second, 10 * time.Second, 10 * time.Second, 10 * time.Second},
		},
		{
			"503 above the cap",
			unavailable(time.Minute),
			[]time.Duration{runner.MinLease, runner.MinLease, runner.MinLease, runner.MinLease},
		},
		{
			"503 far above the cap",
			unavailable(24 * time.Hour),
			[]time.Duration{runner.MinLease, runner.MinLease, runner.MinLease, runner.MinLease},
		},
		{
			"503 with a negative Retry-After",
			unavailable(-time.Second),
			backoff,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newFake(step("ok", "true"))
			f.finishAnswer = tc.answer

			cfg := config(t, f)

			var waits []time.Duration

			cfg.Sleep = func(_ context.Context, d time.Duration) bool {
				waits = append(waits, d)

				return true
			}

			wantExit(t, cfg, launcher.ExitUnreported)

			if len(waits) != len(tc.wantWaits) {
				t.Fatalf("waits = %v, want %v", waits, tc.wantWaits)
			}

			for i, d := range waits {
				if d != tc.wantWaits[i] {
					t.Errorf("wait %d = %s, want %s", i, d, tc.wantWaits[i])
				}
			}
		})
	}
}

// TestReportRetriesKeepTheClaim checks that the renewal loop still renews
// while a retry of the report waits. Each wait blocks until a renewal ran
// after the wait began, so a launcher that stops the renewal before the report
// never ends a wait: the test then runs into the test timeout.
func TestReportRetriesKeepTheClaim(t *testing.T) {
	t.Parallel()

	ticks := make(chan struct{}, 1)

	f := newFake(step("ok", "true"))
	f.finishAnswer = refusal(503, protocol.ErrorUnavailable)
	f.renew = func(int) *session.Response {
		// A tick that nobody reads is dropped: only a renewal that comes
		// after the wait began can end the wait.
		select {
		case ticks <- struct{}{}:
		default:
		}

		return nil
	}

	cfg := config(t, f)
	cfg.Sleep = func(ctx context.Context, _ time.Duration) bool {
		// Drop the ticks of the run steps, so that only a renewal during
		// this wait ends it.
		select {
		case <-ticks:
		default:
		}

		select {
		case <-ticks:
			return true
		case <-ctx.Done():
			return false
		}
	}

	wantExit(t, cfg, launcher.ExitUnreported)
}

// TestACancelEndsTheRetriesOfAStepStart cancels the job while the first retry
// of a call before the process waits. The wait ends only with its context, so
// a launcher that does not stop the wait runs into the test timeout.
func TestACancelEndsTheRetriesOfAStepStart(t *testing.T) {
	t.Parallel()

	for name, arrange := range map[string]func(f *fakeServer, refuse func() *session.Response){
		"the begin of the step": func(f *fakeServer, refuse func() *session.Response) {
			f.begin = func(string) *session.Response { return refuse() }
		},
		"the credentials of the step": func(f *fakeServer, refuse func() *session.Response) {
			f.credentials = func(string) *session.Response { return refuse() }
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			var calls atomic.Int32

			f := newFake(toolStep("true"))
			arrange(f, func() *session.Response {
				calls.Add(1)

				return refusal(503, protocol.ErrorUnavailable)
			})

			f.renew = func(int) *session.Response {
				if calls.Load() == 0 {
					return nil
				}

				return answer(200, &protocol.RenewResponse{
					ExpiresAt: time.Time{}, Lease: protocol.FromStd(time.Minute), Canceled: true, SessionOpen: false,
				})
			}

			cfg := config(t, f)
			cfg.Sleep = func(ctx context.Context, _ time.Duration) bool {
				<-ctx.Done()

				return false
			}

			wantExit(t, cfg, launcher.ExitOK)

			if n := calls.Load(); n != 1 {
				t.Errorf("the launcher made the call %d times, want 1", n)
			}

			if f.finish == nil || f.finish.Succeeded || !strings.Contains(f.finish.Message, "the job was canceled") {
				t.Errorf("finish = %+v, want a failed phase that names the cancel", f.finish)
			}
		})
	}
}

// TestAStopKeepsTheRetriesOfTheReports stops the launcher before its step. The
// server answers 503 to one kind of report, and the launcher
// still sends that report again.
func TestAStopKeepsTheRetriesOfTheReports(t *testing.T) {
	t.Parallel()

	stop := make(chan struct{})
	close(stop)

	for name, arrange := range map[string]func(f *fakeServer, r *session.Response){
		"the log of the step": func(f *fakeServer, r *session.Response) {
			f.logAnswer = func(string, int) *session.Response { return r }
		},
		"the end of the step":  func(f *fakeServer, r *session.Response) { f.endAnswer = r },
		"the end of the phase": func(f *fakeServer, r *session.Response) { f.finishAnswer = r },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newFake(step("ok", "true"))
			arrange(f, refusal(503, protocol.ErrorUnavailable))

			cfg := config(t, f)
			cfg.Stop = stop

			waits := 0
			cfg.Sleep = func(context.Context, time.Duration) bool {
				waits++

				return true
			}

			run.Run(t.Context(), cfg.Config)

			if waits != 4 {
				t.Errorf("the launcher waited %d times before a new try of the report, want 4", waits)
			}
		})
	}
}
