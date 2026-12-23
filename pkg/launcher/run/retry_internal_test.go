package run

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"opendustpan.org/opendustpan/pkg/launcher"
	"opendustpan.org/opendustpan/pkg/launcher/session"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// endings are the three causes that stop the start of a step. Each changes the
// state of a launcher as the renewal or the signal handler does.
func endings() map[string]func(r *phaseRun, stop chan struct{}) {
	return map[string]func(r *phaseRun, stop chan struct{}){
		"the claim is lost":              func(r *phaseRun, _ chan struct{}) { r.markLost() },
		"the job was canceled":           func(r *phaseRun, _ chan struct{}) { r.set(func() { r.canceled = true }) },
		"the launcher got a stop signal": func(_ *phaseRun, stop chan struct{}) { close(stop) },
	}
}

// retrying is a retry of a call that always gets a 503 with a long
// Retry-After, in a bubble with a clock of its own.
type retrying struct {
	r     *phaseRun
	stop  chan struct{}
	done  chan struct{}
	calls int
	err   error
}

func newRetrying(t *testing.T) *retrying {
	t.Helper()

	r := idcRun(nil, stepIdentity{user: nil, self: launcher.Owner{UID: 0, GID: 0}, exe: childExe})
	x := &retrying{r: r, stop: make(chan struct{}), done: make(chan struct{}), calls: 0, err: nil}
	r.cfg.Stop = x.stop

	return x
}

func (x *retrying) start(ctx context.Context, retry func(context.Context, func() error) error) {
	go func() {
		defer close(x.done)

		x.err = retry(ctx, func() error {
			x.calls++

			body := protocol.Error{Code: protocol.ErrorUnavailable, Message: "", Supported: ""}

			return &session.Error{Status: 503, Body: body, RetryAfter: 30 * time.Second}
		})
	}()

	synctest.Wait()
}

// ended reports whether the retry ended with no move of the clock.
func (x *retrying) ended() bool {
	synctest.Wait()

	select {
	case <-x.done:
		return true
	default:
		return false
	}
}

// wantStopped checks that the retry ended after one call, with why and the
// error of that call.
func (x *retrying) wantStopped(t *testing.T, why string) {
	t.Helper()

	if !x.ended() {
		t.Error("the retry still waits")
		<-x.done
	}

	if x.calls != 1 {
		t.Errorf("the launcher made %d calls, want 1", x.calls)
	}

	if text := fmt.Sprint(x.err); !errors.Is(x.err, session.ErrUnavailable) || !strings.HasPrefix(text, why+": ") {
		t.Errorf("retry = %q, want the reason %q and the error of the call", text, why)
	}
}

// TestRetryStopsItsWait ends the job while a retry before a process waits, and
// before that wait begins.
func TestRetryStopsItsWait(t *testing.T) {
	t.Parallel()

	for why, end := range endings() {
		t.Run(why+" during the wait", func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				x := newRetrying(t)
				x.start(t.Context(), x.r.retry)

				if x.ended() {
					t.Fatal("the retry ended before the job")
				}

				end(x.r, x.stop)
				x.wantStopped(t, why)
			})
		})

		t.Run(why+" before the wait", func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				x := newRetrying(t)
				// An injected sleep that ignores its context shows that no wait
				// begins.
				x.r.cfg.Sleep = func(context.Context, time.Duration) bool { return true }
				end(x.r, x.stop)
				x.start(t.Context(), x.r.retry)
				x.wantStopped(t, why)
			})
		})
	}
}

// TestAReportStopsItsWaitForALostClaimOnly ends the job while a report waits.
// The server still needs the end of a step that a cancel or a stop ended.
func TestAReportStopsItsWaitForALostClaimOnly(t *testing.T) {
	t.Parallel()

	for why, end := range endings() {
		t.Run(why, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				x := newRetrying(t)
				x.start(t.Context(), x.r.retryReport)
				end(x.r, x.stop)

				if why == claimLostReason {
					x.wantStopped(t, why)

					return
				}

				if x.ended() {
					t.Error("the report stopped its retries")
				}

				<-x.done

				if x.calls != 1+retries {
					t.Errorf("the launcher sent the report %d times, want %d", x.calls, 1+retries)
				}
			})
		})
	}
}
