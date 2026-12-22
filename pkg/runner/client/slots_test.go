package client_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"opendustpan.org/opendustpan/pkg/launcher/session"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/runner/client"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// slotServer is a server with a queue of operations. A poll with an empty queue
// waits, as the real server does.
type slotServer struct {
	mu    sync.Mutex
	queue []string
	// pollEnd, when it is not nil, answers a poll with an empty queue at once.
	pollEnd *answer
	// before, when it is not nil, can answer a request in place of the server. A
	// false result leaves the request to the server.
	before func(ctx context.Context, path string) (*client.Answer, bool)
	// beat is the answer to each heartbeat.
	beat answer
	// beats are the heartbeats that the server got, and renewed counts the
	// renewals of each operation.
	beats   []protocol.Heartbeat
	renewed map[string]int
	// lease is the lease of each renewal.
	lease time.Duration
	// polls is the number of open polls, and maxPolls the highest one.
	polls, maxPolls int
}

// Do implements client.Transport.
func (s *slotServer) Do(ctx context.Context, req *session.Request) (*client.Answer, error) {
	s.mu.Lock()
	before := s.before
	s.mu.Unlock()

	if before != nil {
		if a, done := before(ctx, req.Path); done && a == nil {
			return nil, errNoAnswer
		} else if done {
			return a, nil
		}
	}

	switch req.Path {
	case protocol.PathPoll:
		return s.poll(ctx)
	case protocol.PathHeartbeat:
		var beat protocol.Heartbeat
		if err := json.Unmarshal(req.Body, &beat); err != nil {
			return nil, fmt.Errorf("decode the heartbeat: %w", err)
		}

		s.mu.Lock()
		defer s.mu.Unlock()

		s.beats = append(s.beats, beat)

		return s.beat.send()
	default:
		s.mu.Lock()
		defer s.mu.Unlock()

		s.renewed[strings.Split(req.Path, "/")[4]]++

		return ok(
			protocol.RenewResponse{
				ExpiresAt:   testNow().Add(time.Hour),
				Lease:       protocol.FromStd(s.lease),
				Canceled:    false,
				SessionOpen: false,
			},
		).send()
	}
}

// add puts operations at the end of the queue.
func (s *slotServer) add(ops ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.queue = append(s.queue, ops...)
}

// set changes the server under its lock.
func (s *slotServer) set(change func()) {
	s.mu.Lock()
	defer s.mu.Unlock()

	change()
}

// lastBeat returns the last heartbeat.
func (s *slotServer) lastBeat(t *testing.T) protocol.Heartbeat {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()

	if len(s.beats) == 0 {
		t.Fatal("the server got no heartbeat")
	}

	return s.beats[len(s.beats)-1]
}

// poll answers with the first operation of the queue, and waits for one for the
// longest wait of a poll.
func (s *slotServer) poll(ctx context.Context) (*client.Answer, error) {
	s.set(func() { s.polls++; s.maxPolls = max(s.maxPolls, s.polls) })
	defer s.set(func() { s.polls-- })

	for range int(protocol.MaxPollWait / time.Second) {
		if a := s.next(); a != nil {
			return a.send()
		}

		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("poll: %w", ctx.Err())
		case <-time.NewTimer(time.Second).C:
		}
	}

	return noWork().send()
}

// next returns the answer to a poll, or nil when the poll waits.
func (s *slotServer) next() *answer {
	s.mu.Lock()
	defer s.mu.Unlock()

	if len(s.queue) == 0 {
		return s.pollEnd
	}

	a := ok(slotWork(s.queue[0]))
	s.queue = s.queue[1:]

	return &a
}

// send returns a as the answer of a transport.
func (a answer) send() (*client.Answer, error) {
	raw := a.raw

	if raw == nil {
		body, err := json.Marshal(a.body)
		if err != nil {
			return nil, fmt.Errorf("encode the answer: %w", err)
		}

		raw = body
	}

	return &client.Answer{
		Status: a.status, RetryAfter: a.retryAfter, Body: io.NopCloser(bytes.NewReader(raw)),
	}, nil
}

// slotRun is a loop that runs against a slotServer.
type slotRun struct {
	srv  *slotServer
	loop *client.Loop
	logs logCapture
	// cancel ends the context of the loop, and done gets the result of Run.
	cancel context.CancelFunc
	done   chan error

	mu sync.Mutex
	// running are the operations whose handler runs, and ended has the cause of the end of each handler context.
	running []string
	ended   map[string][]error
	// finish ends the handler of an operation with its error. A handler that is
	// in deaf goes on after the end of its context.
	finish map[string]chan error
	deaf   map[string]bool
}

// startSlots starts a loop with the concurrency n and the operations ops. Call
// it in a synctest bubble.
func startSlots(t *testing.T, n int, ops ...string) *slotRun {
	t.Helper()

	r := &slotRun{
		srv: &slotServer{
			mu: sync.Mutex{}, queue: ops, pollEnd: nil, before: nil,
			beat:  ok(protocol.HeartbeatResponse{Cancel: nil, Lost: nil, RotateKey: false, Draining: false}),
			beats: nil, renewed: map[string]int{}, lease: runner.MinLease, polls: 0, maxPolls: 0,
		},
		loop: nil, logs: newLogCapture(), cancel: nil, done: make(chan error, 1), mu: sync.Mutex{}, running: nil,
		ended: map[string][]error{}, finish: map[string]chan error{}, deaf: map[string]bool{},
	}

	for _, op := range []string{"op-a", "op-b", "op-c", "op-d"} {
		r.finish[op] = make(chan error, 1)
	}

	cfg := testConfig(t, nil, newFakeTicks())
	cfg.Transport, cfg.Ticker, cfg.Wait, cfg.Lease = r.srv, nil, 0, runner.MinLease
	cfg.Concurrency, cfg.Logger = n, slog.New(r.logs)

	loop, err := client.New(cfg)
	if err != nil {
		t.Fatalf("make the loop: %v", err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)

	r.loop, r.cancel = loop, cancel

	go func() { r.done <- loop.Run(ctx, r.handle) }()

	synctest.Wait()

	return r
}

// handle is the handler of the loop.
func (r *slotRun) handle(ctx context.Context, w protocol.Work) error {
	r.mu.Lock()
	r.running = append(r.running, w.Operation)
	finish, deaf := r.finish[w.Operation], r.deaf[w.Operation]
	r.mu.Unlock()

	var err error

	select {
	case err = <-finish:
	case <-ctx.Done():
		if deaf {
			err = <-finish
		}
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	i := slices.Index(r.running, w.Operation)
	r.running = slices.Delete(r.running, i, i+1)
	r.ended[w.Operation] = append(r.ended[w.Operation], context.Cause(ctx))

	return err
}

// want checks the operations whose handler runs, after d.
func (r *slotRun) want(t *testing.T, d time.Duration, ops ...string) {
	t.Helper()
	<-time.NewTimer(d).C
	synctest.Wait()

	r.mu.Lock()
	defer r.mu.Unlock()

	if got := slices.Sorted(slices.Values(r.running)); !slices.Equal(got, ops) {
		t.Fatalf("handlers that run = %v, want %v", got, ops)
	}
}

// wantEnd checks the result of Run. It fails when Run still runs.
func (r *slotRun) wantEnd(t *testing.T, want error) {
	t.Helper()
	synctest.Wait()

	select {
	case err := <-r.done:
		if !errors.Is(err, want) {
			t.Fatalf("Run = %v, want %v", err, want)
		}
	default:
		t.Fatal("Run still runs")
	}
}

// wantRuns checks that Run still runs.
func (r *slotRun) wantRuns(t *testing.T) {
	t.Helper()
	synctest.Wait()

	select {
	case err := <-r.done:
		t.Fatalf("Run ended with %v", err)
	default:
	}
}

// slotWork is the work of op.
func slotWork(op string) protocol.Work {
	w := work(runner.MinLease)
	w.Operation, w.ExpiresAt = op, testNow().Add(time.Hour)

	return w
}

// beatAnswer is the answer to a heartbeat.
func beatAnswer(lost, canceled []string, draining bool) answer {
	return ok(protocol.HeartbeatResponse{Cancel: canceled, Lost: lost, RotateKey: false, Draining: draining})
}

// TestLoopRunsUpToItsConcurrency proves that the loop runs as many claims as it
// has slots and no more, with one open poll, and that the heartbeats and the
// renewals of each claim go on.
func TestLoopRunsUpToItsConcurrency(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		r := startSlots(t, 2, "op-a", "op-b", "op-c")
		r.want(t, 0, "op-a", "op-b")
		r.want(t, runner.HeartbeatEvery+time.Second, "op-a", "op-b")

		beat := r.srv.lastBeat(t)
		if !slices.Equal(beat.Claims, []string{"op-a", "op-b"}) || beat.Free != 0 {
			t.Errorf("heartbeat with full slots = %+v, want both claims and no free slot", beat)
		}

		r.finish["op-a"] <- nil

		r.want(t, 0, "op-b", "op-c")

		r.finish["op-c"] <- nil

		r.want(t, runner.HeartbeatEvery, "op-b")

		beat = r.srv.lastBeat(t)
		if !slices.Equal(beat.Claims, []string{"op-b"}) || beat.Free != 1 {
			t.Errorf("heartbeat with one free slot = %+v, want op-b and 1", beat)
		}

		r.srv.set(func() {
			if r.srv.renewed["op-a"] == 0 || r.srv.renewed["op-b"] <= r.srv.renewed["op-a"] {
				t.Errorf("renewals = %v, want some of op-a, and more of op-b, which runs longer", r.srv.renewed)
			}

			if r.srv.maxPolls != 1 {
				t.Errorf("open polls at one time = %d, want 1", r.srv.maxPolls)
			}
		})

		r.cancel()
		r.wantEnd(t, nil)
	})
}

// TestLoopZeroConcurrencyRunsOneClaim proves the default.
func TestLoopZeroConcurrencyRunsOneClaim(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		r := startSlots(t, 0, "op-a", "op-b")
		r.want(t, time.Minute, "op-a")

		r.finish["op-a"] <- nil

		r.want(t, 0, "op-b")
		r.cancel()
		r.wantEnd(t, nil)
	})
}

// TestNewRefusesAConcurrency proves the bounds of the concurrency.
func TestNewRefusesAConcurrency(t *testing.T) {
	t.Parallel()

	for _, n := range []int{-1, runner.MaxConcurrency + 1} {
		cfg := testConfig(t, newFakeServer(nil), newFakeTicks())
		cfg.Concurrency = n

		_, err := client.New(cfg)
		if !errors.Is(err, client.ErrInvalid) {
			t.Errorf("New with the concurrency %d = %v, want ErrInvalid", n, err)
		}
	}
}

// TestLoopEndsOneClaimOnly proves that a lost claim, a canceled claim and work
// that fails end one claim, and that the other claim and the loop go on.
func TestLoopEndsOneClaimOnly(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		end  func(r *slotRun)
		want error
	}{
		"lost": {
			end:  func(r *slotRun) { r.srv.beat = beatAnswer([]string{"op-a"}, nil, false) },
			want: client.ErrClaimLost,
		},
		"canceled": {
			end:  func(r *slotRun) { r.srv.beat = beatAnswer(nil, []string{"op-a"}, false) },
			want: client.ErrCanceled,
		},
		"failed":  {end: func(r *slotRun) { r.finish["op-a"] <- errNoAnswer }, want: nil},
		"refused": {end: func(r *slotRun) { r.finish["op-a"] <- client.ErrClaimRefused }, want: nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				r := startSlots(t, 2, "op-a", "op-b")
				r.want(t, 0, "op-a", "op-b")
				r.srv.set(func() { tc.end(r) })
				r.want(t, runner.HeartbeatEvery+time.Second, "op-b")

				if got := r.ended["op-a"]; len(got) != 1 || !errors.Is(got[0], tc.want) {
					t.Errorf("end of op-a = %v, want %v", got, tc.want)
				}

				r.srv.add("op-c")
				r.want(t, time.Second, "op-b", "op-c")
				r.cancel()
				r.wantEnd(t, nil)
			})
		})
	}
}

// TestLoopStopsEachClaimOfARefusedHeartbeat proves that a heartbeat that the
// server refuses as claim-lost stops each claim that it named: the answer does
// not say which one is lost.
func TestLoopStopsEachClaimOfARefusedHeartbeat(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		r := startSlots(t, 2, "op-a", "op-b")
		r.want(t, 0, "op-a", "op-b")
		r.srv.set(func() { r.srv.beat = refusal(http.StatusConflict, protocol.ErrorClaimLost, 0) })
		r.want(t, runner.HeartbeatEvery+time.Second)
		r.wantRuns(t)
		r.cancel()
		r.wantEnd(t, nil)
	})
}

// TestLoopNeverRunsOneOperationTwice proves that a new claim of an operation
// that still runs stops the work of the claim before, and waits for its end, also
// with a third claim.
func TestLoopNeverRunsOneOperationTwice(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		r := startSlots(t, 3)
		r.deaf["op-a"] = true
		r.srv.add("op-a")
		r.want(t, time.Second, "op-a")

		r.srv.add("op-a", "op-a")
		r.want(t, 2*time.Second, "op-a")

		beat := func() protocol.Heartbeat {
			<-time.NewTimer(runner.HeartbeatEvery).C
			synctest.Wait()

			return r.srv.lastBeat(t)
		}
		if got := beat(); !slices.Equal(got.Claims, []string{"op-a"}) || got.Free != 0 {
			t.Errorf("heartbeat = %+v, want op-a once and no free slot: three claims hold one each", got)
		}

		// The first handler ends. The second claim ended before its work started,
		// so the handler of the third one runs, with a live context.
		r.finish["op-a"] <- nil

		r.want(t, 0, "op-a")

		if got := r.ended["op-a"]; len(got) != 1 || !errors.Is(got[0], client.ErrClaimLost) {
			t.Errorf("ends of op-a = %v, want one with ErrClaimLost", got)
		}

		if got := beat(); !slices.Equal(got.Claims, []string{"op-a"}) || got.Free != 2 {
			t.Errorf("heartbeat = %+v, want op-a and two free slots", got)
		}

		r.finish["op-a"] <- nil

		r.want(t, 0)

		if got := r.ended["op-a"]; len(got) != 2 || got[1] != nil {
			t.Errorf("ends of op-a = %v, want the last one with no cause", got)
		}

		r.cancel()
		r.wantEnd(t, nil)
	})
}

// TestLoopDrains proves that a drain, by the server or by the program, takes no
// more work, lets the running claims end with their renewals, and then ends Run.
func TestLoopDrains(t *testing.T) {
	t.Parallel()

	for name, drain := range map[string]func(r *slotRun){
		"by the server":  func(r *slotRun) { r.srv.beat = beatAnswer(nil, nil, true) },
		"by the program": func(r *slotRun) { r.loop.Drain() },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				r := startSlots(t, 3, "op-a", "op-b")
				r.want(t, 0, "op-a", "op-b")
				r.srv.set(func() { drain(r) })
				<-time.NewTimer(protocol.MaxPollWait + runner.HeartbeatEvery).C
				r.srv.add("op-c")
				r.want(t, time.Minute, "op-a", "op-b")

				before := 0

				r.srv.set(func() { before = r.srv.renewed["op-a"] })
				r.want(t, runner.MinLease, "op-a", "op-b")
				r.srv.set(func() {
					if r.srv.renewed["op-a"] <= before {
						t.Error("the renewals stopped with the drain")
					}
				})

				r.finish["op-a"] <- nil

				r.wantRuns(t)

				r.finish["op-b"] <- nil

				r.wantEnd(t, nil)
			})
		})
	}
}

// TestLoopStopAfterADrain proves the second step of a stop: the end of the
// context stops the work that a drain left.
func TestLoopStopAfterADrain(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		r := startSlots(t, 2, "op-a")
		r.want(t, 0, "op-a")
		r.loop.Drain()
		r.want(t, time.Minute, "op-a")
		r.wantRuns(t)
		r.cancel()
		r.want(t, 0)
		r.wantEnd(t, nil)
	})
}

// TestLoopRunsTheClaimOfAnOpenPollAfterADrain proves that a claim that the
// server gave to the open poll is not dropped.
func TestLoopRunsTheClaimOfAnOpenPollAfterADrain(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		r := startSlots(t, 2)
		r.loop.Drain()
		r.srv.add("op-a", "op-b")
		r.want(t, time.Second, "op-a")

		r.finish["op-a"] <- nil

		r.wantEnd(t, nil)
	})
}

// TestLoopEndsAfterARefusedPoll proves that a poll that ends the loop does not
// stop the claims that run, and that a runner that the server does not accept
// stops all of them at once.
func TestLoopEndsAfterARefusedPoll(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		end   answer
		want  error
		stops bool
	}{
		"unknown code": {end: refusal(http.StatusBadRequest, "new-code", 0), want: client.ErrRefused, stops: false},
		"bad work":     {end: ok("text"), want: client.ErrInvalid, stops: false},
		"retired": {
			end: refusal(http.StatusForbidden, protocol.ErrorRetired, 0), want: client.ErrRetired, stops: true,
		},
		"key expired": {
			end: refusal(http.StatusUnauthorized, protocol.ErrorKeyExpired, 0), want: client.ErrRefused, stops: true,
		},
		"bad proof": {
			end: refusal(http.StatusUnauthorized, protocol.ErrorBadProof, 0), want: client.ErrBadProof, stops: true,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				r := startSlots(t, 2, "op-a")
				r.want(t, 0, "op-a")
				r.srv.set(func() { r.srv.pollEnd = &tc.end })

				if tc.stops {
					r.want(t, time.Second)
					r.wantEnd(t, tc.want)

					return
				}

				r.want(t, time.Minute, "op-a")
				r.wantRuns(t)

				r.finish["op-a"] <- nil

				r.wantEnd(t, tc.want)

				if got := r.ended["op-a"]; len(got) != 1 || got[0] != nil {
					t.Errorf("end of op-a = %v, want no cause", got)
				}
			})
		})
	}
}

// TestLoopEndsARunnerThatIsRetiredInADrain proves that the wait for the running
// claims reports the end of the loop.
func TestLoopEndsARunnerThatIsRetiredInADrain(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		r := startSlots(t, 2, "op-a")
		r.loop.Drain()
		r.want(t, time.Minute, "op-a")
		r.srv.set(func() { r.srv.beat = refusal(http.StatusForbidden, protocol.ErrorRetired, 0) })
		r.want(t, runner.HeartbeatEvery)
		r.wantEnd(t, client.ErrRetired)
	})
}

// TestLoopRefusesTheRenewalOfOneClaim proves that an answer to a renewal that the
// loop cannot read stops the work of its claim, and not the other claim.
func TestLoopRefusesTheRenewalOfOneClaim(t *testing.T) {
	t.Parallel()

	for name, bad := range map[string]struct {
		body   string
		status int
	}{
		"not JSON":    {body: "<html>", status: http.StatusOK},
		"no body":     {body: "", status: http.StatusNoContent},
		"large body":  {body: strings.Repeat("x", protocol.MaxBody+1), status: http.StatusOK},
		"no expiry":   {body: "{}", status: http.StatusOK},
		"not a claim": {body: `{"code":"not-found"}`, status: http.StatusNotFound},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				r := startSlots(t, 2, "op-a", "op-b")
				r.srv.set(func() {
					r.srv.before = func(_ context.Context, path string) (*client.Answer, bool) {
						return &client.Answer{
							Status: bad.status, RetryAfter: 0, Body: io.NopCloser(strings.NewReader(bad.body)),
						}, strings.Contains(path, "op-a")
					}
				})
				r.want(t, runner.MinLease, "op-b")
				r.wantRuns(t)
				r.cancel()
				r.wantEnd(t, nil)
			})
		})
	}
}

// TestLoopDrainsWithAStuckPoll proves that a poll with no answer does not hold a
// drain.
//
// Removal test: remove the timeout of poll.
func TestLoopDrainsWithAStuckPoll(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		r := startSlots(t, 2, "op-a")
		r.srv.set(func() {
			r.srv.before = func(ctx context.Context, path string) (*client.Answer, bool) {
				if path != protocol.PathPoll {
					return nil, false
				}

				<-ctx.Done()

				return nil, true
			}
		})
		// The poll that was open before the change ends first.
		r.want(t, protocol.MaxPollWait+time.Second, "op-a")
		r.loop.Drain()
		r.want(t, protocol.MaxPollWait+time.Minute, "op-a")
		r.wantRuns(t)

		r.finish["op-a"] <- nil

		r.wantEnd(t, nil)
	})
}

// TestLateHeartbeatLeavesANewClaim proves that the answer to a heartbeat that
// names a claim as lost does not stop a newer claim of the same operation.
//
// Removal test: use the claims that run now in applyHeartbeat.
func TestLateHeartbeatLeavesANewClaim(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		r := startSlots(t, 2, "op-a")
		answerNow := make(chan struct{})

		r.srv.set(func() {
			r.srv.beat = beatAnswer([]string{"op-a"}, nil, false)
			r.srv.before = func(_ context.Context, path string) (*client.Answer, bool) {
				if path == protocol.PathHeartbeat {
					<-answerNow
				}

				return nil, false
			}
		})
		r.want(t, runner.HeartbeatEvery+time.Second, "op-a")
		r.srv.add("op-a")
		r.want(t, 2*time.Second, "op-a")

		if got := r.ended["op-a"]; len(got) != 1 {
			t.Fatalf("ends of op-a = %v, want the end of the first claim", got)
		}

		close(answerNow)
		r.want(t, time.Second, "op-a")
		r.cancel()
		r.wantEnd(t, nil)
	})
}

// TestLoopStopsTheWorkWhenTheLeaseEnds proves that the work of a claim ends with
// its lease when no renewal succeeds: another runner can get the operation then.
// The other claim goes on.
//
// Removal test: remove the timer of renewals.
func TestLoopStopsTheWorkWhenTheLeaseEnds(t *testing.T) {
	t.Parallel()

	for name, answer := range map[string]func(ctx context.Context) *client.Answer{
		"no answer": func(ctx context.Context) *client.Answer {
			<-ctx.Done()

			return nil
		},
		"no connection": func(context.Context) *client.Answer { return nil },
		"server fault": func(context.Context) *client.Answer {
			return &client.Answer{Status: http.StatusBadGateway, RetryAfter: 0, Body: nil}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				r := startSlots(t, 2, "op-a", "op-b")
				r.srv.set(func() {
					r.srv.before = func(ctx context.Context, path string) (*client.Answer, bool) {
						if !strings.Contains(path, "op-a") {
							return nil, false
						}

						return answer(ctx), true
					}
				})
				r.want(t, runner.MinLease-1, "op-a", "op-b")
				r.want(t, 1, "op-b")

				if got := r.ended["op-a"]; len(got) != 1 || !errors.Is(got[0], client.ErrClaimLost) {
					t.Errorf("end of op-a = %v, want ErrClaimLost", got)
				}

				r.want(t, time.Hour, "op-b")
				r.cancel()
				r.wantEnd(t, nil)
			})
		})
	}
}

// TestLoopLeaseStartsAgainWithARenewal proves that the lease counts from the
// last renewal that succeeded, from the time of its request.
//
// Removal test: do not reset the timer, or reset it to the full lease.
func TestLoopLeaseStartsAgainWithARenewal(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		const slow = 2 * time.Second

		r := startSlots(t, 1, "op-a")
		renewals := 0

		r.srv.set(func() {
			r.srv.before = func(_ context.Context, path string) (*client.Answer, bool) {
				if !strings.Contains(path, "op-a") {
					return nil, false
				}

				renewals++

				if renewals > 1 {
					return nil, true
				}

				<-time.NewTimer(slow).C

				return nil, false
			}
		})
		r.want(t, runner.RenewEvery(runner.MinLease)+runner.MinLease-1, "op-a")
		r.want(t, 1)
		r.cancel()
		r.wantEnd(t, nil)
	})
}

// TestLoopLeavesTheWorkOfAnOpenSession proves that the lease timer ends when the
// launcher renews its own claim.
//
// Removal test: do not stop the timer at the end of renewals.
func TestLoopLeavesTheWorkOfAnOpenSession(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		r := startSlots(t, 1, "op-a")

		r.srv.set(func() {
			r.srv.before = func(_ context.Context, path string) (*client.Answer, bool) {
				if !strings.Contains(path, "op-a") {
					return nil, false
				}

				a, err := ok(protocol.RenewResponse{
					ExpiresAt:   testNow().Add(time.Minute),
					Lease:       protocol.FromStd(runner.DefaultLease),
					Canceled:    false,
					SessionOpen: true,
				}).send()

				return a, err == nil
			}
		})
		r.want(t, time.Hour, "op-a")
		r.cancel()
		r.wantEnd(t, nil)
	})
}

// TestLoopHeartbeatWithNoAnswer proves that a heartbeat with no answer does not
// stop the next ones: they carry the cancel of a claim.
//
// Removal test: send the heartbeat with no time limit.
func TestLoopHeartbeatWithNoAnswer(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		r := startSlots(t, 1, "op-a")
		first := true

		r.srv.set(func() {
			r.srv.beat = beatAnswer(nil, []string{"op-a"}, false)
			r.srv.before = func(ctx context.Context, path string) (*client.Answer, bool) {
				if path != protocol.PathHeartbeat || !first {
					return nil, false
				}

				first = false

				<-ctx.Done()

				return nil, true
			}
		})
		r.want(t, runner.HeartbeatEvery+time.Second, "op-a")
		r.want(t, 2*runner.HeartbeatEvery)
		r.cancel()
		r.wantEnd(t, nil)
	})
}

// TestLoopRenewsAfterARenewalWithNoAnswer proves that one renewal with no answer
// does not cost the claim: the loop sends the next one before the lease ends.
//
// Removal test: send the renewal with no time limit.
func TestLoopRenewsAfterARenewalWithNoAnswer(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		r := startSlots(t, 1, "op-a")
		first := true

		r.srv.set(func() {
			r.srv.before = func(ctx context.Context, path string) (*client.Answer, bool) {
				if !strings.Contains(path, "op-a") || !first {
					return nil, false
				}

				first = false

				<-ctx.Done()

				return nil, true
			}
		})
		r.want(t, time.Hour, "op-a")
		r.cancel()
		r.wantEnd(t, nil)
	})
}

// TestLoopTakesAnAnswerAfterTheWaitOfAPoll proves that the loop still reads an
// answer that comes a few seconds after the wait of the poll. Without this time,
// a claim that the server gives at the last moment has no runner until its lease
// ends.
//
// Removal test: limit the poll to its wait.
func TestLoopTakesAnAnswerAfterTheWaitOfAPoll(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		r := startSlots(t, 1)
		first := true

		r.srv.set(func() {
			r.srv.before = func(ctx context.Context, path string) (*client.Answer, bool) {
				if path != protocol.PathPoll || !first {
					return nil, false
				}

				first = false

				select {
				case <-time.NewTimer(protocol.MaxPollWait + 5*time.Second).C:
				case <-ctx.Done():
					return nil, true
				}

				a, err := ok(slotWork("op-a")).send()

				return a, err == nil
			}
		})
		// The open poll ends first, and the next one is the slow one.
		r.want(t, protocol.MaxPollWait+time.Second)
		r.want(t, protocol.MaxPollWait+5*time.Second, "op-a")
		r.cancel()
		r.wantEnd(t, nil)
	})
}

// TestLoopFollowsTheLeaseOfARenewal proves that the loop takes the lease of a
// renewal for the next renewals and for the end of the work: an administrator
// can change the lease of a pool while a claim runs. The server then keeps the
// claim for the new lease only.
//
// Removal test: keep the lease of the poll for the timer, or for the ticker.
func TestLoopFollowsTheLeaseOfARenewal(t *testing.T) {
	t.Parallel()

	for name, leases := range map[string][2]time.Duration{
		"shorter": {runner.MaxLease, runner.MinLease},
		"longer":  {runner.MinLease, runner.MaxLease},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				before, after := leases[0], leases[1]
				r := startSlots(t, 1)
				r.srv.set(func() {
					r.srv.lease = after
					r.srv.before = pollOnce(before)
				})

				// The open poll has the old answer. The next one gives the claim.
				r.want(t, protocol.MaxPollWait, "op-a")
				r.want(t, runner.RenewEvery(before), "op-a")

				if got := r.srv.renewals("op-a"); got != 1 {
					t.Fatalf("renewals after a third of the lease = %d, want 1", got)
				}

				r.want(t, runner.RenewEvery(after), "op-a")

				if got := r.srv.renewals("op-a"); got != 2 {
					t.Fatalf("renewals after a third of the new lease = %d, want 2", got)
				}

				r.srv.set(func() {
					r.srv.before = func(_ context.Context, path string) (*client.Answer, bool) {
						return nil, strings.Contains(path, "op-a")
					}
				})
				r.want(t, after-1, "op-a")
				r.want(t, 1)
				r.cancel()
				r.wantEnd(t, nil)
			})
		})
	}
}

// pollOnce answers the first poll with op-a and the lease.
func pollOnce(lease time.Duration) func(context.Context, string) (*client.Answer, bool) {
	var once atomic.Bool

	return func(_ context.Context, path string) (*client.Answer, bool) {
		if path != protocol.PathPoll || once.Swap(true) {
			return nil, false
		}

		w := slotWork("op-a")
		w.Lease = protocol.FromStd(lease)

		a, err := ok(w).send()

		return a, err == nil
	}
}

// renewals returns the number of the renewals of op.
func (s *slotServer) renewals(op string) int {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.renewed[op]
}

// TestLoopRefusesTheLeaseOfARenewal proves that a renewal with no lease, or with
// a lease that no pool can have, stops the work of this claim only.
//
// Removal test: remove the check of the lease from renewed.
func TestLoopRefusesTheLeaseOfARenewal(t *testing.T) {
	t.Parallel()

	for _, lease := range []time.Duration{0, -time.Second, runner.MinLease - 1, runner.MaxLease + time.Millisecond} {
		t.Run(lease.String(), func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				r := startSlots(t, 1, "op-a")
				r.srv.set(func() { r.srv.lease = lease })
				r.want(t, runner.RenewEvery(runner.MinLease))

				if got := r.ended["op-a"]; len(got) != 1 || !errors.Is(got[0], client.ErrInvalid) {
					t.Errorf("end of op-a = %v, want ErrInvalid", got)
				}

				r.wantRuns(t)
				r.cancel()
				r.wantEnd(t, nil)
			})
		})
	}
}

// TestLoopLetsClaimsEndAfterAnUnknownHeartbeatAnswer proves that a heartbeat
// answer that the loop does not know stops no work: a proxy can send it. The
// loop takes no more work, the heartbeats go on, and Run returns the error after
// the claims end.
//
// Removal test: end the context of the loop in heartbeatFailed, or remove the
// call of endAfterWork.
func TestLoopLetsClaimsEndAfterAnUnknownHeartbeatAnswer(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		beat answer
		want error
	}{
		"a page of a proxy":   {rawAnswer(http.StatusForbidden, []byte("<html></html>")), client.ErrRefused},
		"no content":          {rawAnswer(http.StatusNoContent, []byte{}), client.ErrInvalid},
		"a body too large":    {rawAnswer(http.StatusOK, make([]byte, protocol.MaxBody+1)), client.ErrInvalid},
		"a code of the tests": {refusal(http.StatusConflict, "code-of-the-tests", 0), client.ErrRefused},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				r := startSlots(t, 3, "op-a", "op-b")
				r.srv.set(func() { r.srv.beat = tc.beat })
				r.want(t, runner.HeartbeatEvery, "op-a", "op-b")

				// The open poll ends, and the loop sends no poll after it.
				r.srv.set(func() { r.srv.beat = beatAnswer(nil, []string{"op-a"}, false) })
				r.want(t, protocol.MaxPollWait, "op-b")
				r.srv.add("op-c")
				r.want(t, time.Hour, "op-b")
				r.wantRuns(t)

				r.finish["op-b"] <- nil
				r.wantEnd(t, tc.want)
			})
		})
	}
}

// TestLoopStopsClaimsWhenAHeartbeatRefusesTheRunner proves that an answer about
// the runner itself still stops each claim at once.
//
// Removal test: remove the check of refusesRunner from heartbeatFailed.
func TestLoopStopsClaimsWhenAHeartbeatRefusesTheRunner(t *testing.T) {
	t.Parallel()

	for _, code := range []string{protocol.ErrorRetired, protocol.ErrorBadProof, protocol.ErrorKeyExpired} {
		t.Run(code, func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				r := startSlots(t, 2, "op-a", "op-b")
				r.srv.set(func() { r.srv.beat = refusal(http.StatusForbidden, code, 0) })
				r.want(t, runner.HeartbeatEvery)

				if err := <-r.done; err == nil || !strings.Contains(err.Error(), code) {
					t.Fatalf("Run = %v, want the code %s", err, code)
				}
			})
		})
	}
}
