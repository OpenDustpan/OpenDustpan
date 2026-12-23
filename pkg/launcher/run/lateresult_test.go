package run_test

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/launcher"
	"opendustpan.org/opendustpan/pkg/launcher/session"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// lostNet is the network of a launcher that loses its claim. It counts each call
// after the cut, and answers a finish with the next of answers. A nil answer is
// a call that nobody answers, and the last answer repeats.
type lostNet struct {
	*fakeServer

	mu      sync.Mutex
	now     time.Duration
	down    bool
	answers []*session.Response
	normal  int
	late    []protocol.Finish
	other   []string
	// slow counts the late results with no limit of 30 seconds.
	slow int
}

// Do implements session.Transport.
func (n *lostNet) Do(ctx context.Context, req *session.Request) (*session.Response, error) {
	n.mu.Lock()
	defer n.mu.Unlock()

	if !n.down {
		return n.fakeServer.Do(ctx, req)
	}

	if req.Path != protocol.PathSessionFinish {
		// A renewal that began before the loss can still arrive after it.
		if len(n.late) > 0 {
			n.other = append(n.other, req.Path)
		}

		return nil, errNoServer
	}

	var f protocol.Finish
	if !decode(req.Body, &f) {
		return refusal(400, protocol.ErrorInvalid), nil
	}

	// The normal finish goes on past its short retries, until the lease ends.
	if !f.LeaseLost {
		n.normal++
		if n.normal > cutAfter {
			n.now = cutLease
		}

		return nil, errNoServer
	}

	if end, ok := ctx.Deadline(); !ok || time.Until(end) > 30*time.Second {
		n.slow++
	}

	n.late = append(n.late, f)
	next := n.answers[0]

	if len(n.answers) > 1 {
		n.answers = n.answers[1:]
	}

	if next == nil {
		return nil, errNoServer
	}

	return next, nil
}

// cutLease is a time after the end of the lease of the fake server.
const cutLease = 56 * time.Second

// cutAfter is a number of normal finishes above the short retries of a call.
const cutAfter = 6

// cut ends the network.
func (n *lostNet) cut() {
	n.mu.Lock()
	defer n.mu.Unlock()

	n.down = true
}

// expire moves the clock past the lease.
func (n *lostNet) expire() {
	n.mu.Lock()
	defer n.mu.Unlock()

	n.now = cutLease
}

// clock is the clock of the launcher.
func (n *lostNet) clock() (time.Duration, error) {
	n.mu.Lock()
	defer n.mu.Unlock()

	return n.now, nil
}

// lostConfig returns a run of steps on a new lostNet with answers. The network
// ends at the first line of the log of the step cutAt, or at the finish of the
// phase when cutAt is empty.
func lostConfig(
	t *testing.T, cutAt string, answers []*session.Response, steps ...protocol.Step,
) (runConfig, *lostNet) {
	t.Helper()

	f := newFake(steps...)
	n := &lostNet{
		fakeServer: f,
		mu:         sync.Mutex{},
		now:        0,
		down:       false,
		answers:    answers,
		normal:     0,
		late:       nil,
		other:      nil,
		slow:       0,
	}

	cfg := config(t, f)
	cfg.Clock = n.clock
	cfg.Client.Transport = &cutAtLog{lostNet: n, step: cutAt}

	return cfg, n
}

// cutAtLog cuts the network after the first output of step, or before the first
// finish when step is empty.
type cutAtLog struct {
	*lostNet

	step string
}

// Do implements session.Transport.
func (c *cutAtLog) Do(ctx context.Context, req *session.Request) (*session.Response, error) {
	if c.step == "" && req.Path == protocol.PathSessionFinish {
		c.cut()
	}

	resp, err := c.lostNet.Do(ctx, req)

	if c.step != "" && strings.Contains(req.Path, "/steps/"+c.step+"/logs/") &&
		strings.Contains(string(req.Body), "child=") {
		c.cut()
		c.expire()
	}

	return resp, err
}

// changing returns s as a step that changes resources.
func changing(s protocol.Step) protocol.Step {
	s.ChangesResources = true

	return s
}

// TestLateResult checks what the launcher reports after it lost the claim.
func TestLateResult(t *testing.T) {
	t.Parallel()

	taken := []*session.Response{noBody()}

	allowed := changing(selfStep(t, "apply", "spawn-wait"))
	allowed.AllowFailure = true

	for _, tc := range []struct {
		name      string
		cutAt     string
		steps     []protocol.Step
		succeeded bool
		message   string
	}{
		{
			"the step was killed", "apply",
			[]protocol.Step{changing(selfStep(t, "apply", "spawn-wait"))},
			false, "step apply: the claim is lost",
		},
		{
			"a killed step that may fail", "apply",
			[]protocol.Step{allowed},
			false, "step apply: the claim is lost",
		},
		{
			"a later step was killed", "after",
			[]protocol.Step{changing(step("apply", "true")), selfStep(t, "after", "spawn-wait")},
			false, "step after: the claim is lost",
		},
		{
			"each step succeeded", "",
			[]protocol.Step{changing(step("apply", "true"))},
			true, "",
		},
		{
			"the step failed before the loss", "",
			[]protocol.Step{changing(step("apply", "false"))},
			false, "step apply ended with the exit code 1",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			cfg, n := lostConfig(t, tc.cutAt, taken, tc.steps...)
			wantExit(t, cfg, launcher.ExitClaimLost)

			want := protocol.Finish{Succeeded: tc.succeeded, Message: tc.message, LeaseLost: true}
			if len(n.late) != 1 || n.late[0] != want {
				t.Errorf("late results = %+v, want one %+v", n.late, want)
			}

			if n.slow != 0 {
				t.Error("a late result can wait for more than 30 seconds")
			}

			if len(n.other) != 0 {
				t.Errorf("calls after the loss = %q, want only the result", n.other)
			}
		})
	}
}

// TestLateResultTries checks when the launcher sends the result again.
func TestLateResultTries(t *testing.T) {
	t.Parallel()

	lost, taken := refusal(409, protocol.ErrorClaimLost), noBody()

	for _, tc := range []struct {
		name    string
		answers []*session.Response
		want    int
	}{
		{"taken at once", []*session.Response{taken}, 1},
		{"no answer, then taken", []*session.Response{nil, nil, taken}, 3},
		{"busy, then taken", []*session.Response{refusal(503, protocol.ErrorUnavailable), taken}, 2},
		{"failed proxy, then taken", []*session.Response{refusal(502, ""), taken}, 2},
		{"failed server, then taken", []*session.Response{refusal(500, "internal"), taken}, 2},
		{"claim lost", []*session.Response{lost, taken}, 1},
		{"refused", []*session.Response{refusal(400, protocol.ErrorInvalid), taken}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			cfg, n := lostConfig(t, "", tc.answers, changing(step("apply", "true")))
			wantExit(t, cfg, launcher.ExitClaimLost)

			if len(n.late) != tc.want {
				t.Errorf("late results = %d, want %d", len(n.late), tc.want)
			}
		})
	}
}

// TestLateResultEnds checks that the tries end 15 minutes after the loss, and
// that a wait is never longer than 30 seconds.
func TestLateResultEnds(t *testing.T) {
	t.Parallel()

	cfg, n := lostConfig(t, "", []*session.Response{nil}, changing(step("apply", "true")))
	cfg.Sleep = func(_ context.Context, d time.Duration) bool {
		n.mu.Lock()
		defer n.mu.Unlock()

		if d > 30*time.Second {
			t.Errorf("wait = %v, want at most 30s", d)
		}

		n.now += d

		return true
	}

	wantExit(t, cfg, launcher.ExitClaimLost)

	if tried := n.now - cutLease; tried > 15*time.Minute || tried < 14*time.Minute {
		t.Errorf("the tries took %v, want just below 15m", tried)
	}
}

// TestLateResultAtAStop checks that a stop signal ends the waits and that the
// launcher tries one last time.
func TestLateResultAtAStop(t *testing.T) {
	t.Parallel()

	cfg, n := lostConfig(t, "", []*session.Response{nil}, changing(step("apply", "true")))
	stop := make(chan struct{})
	end := sync.OnceFunc(func() { close(stop) })
	cfg.Stop = stop
	cfg.Sleep = func(ctx context.Context, _ time.Duration) bool {
		n.mu.Lock()
		late := len(n.late)
		n.mu.Unlock()

		if late == 0 {
			return true
		}

		end()
		<-ctx.Done()

		return false
	}

	wantExit(t, cfg, launcher.ExitClaimLost)

	if len(n.late) != 2 {
		t.Errorf("late results = %d, want one before the stop and one after it", len(n.late))
	}
}

// TestNoLateResultWithoutAChange checks that a phase that changes nothing reports
// nothing after the loss.
func TestNoLateResultWithoutAChange(t *testing.T) {
	t.Parallel()

	for _, steps := range [][]protocol.Step{
		{selfStep(t, "plan", "spawn-wait")},
		{selfStep(t, "plan", "spawn-wait"), changing(step("apply", "true"))},
	} {
		cfg, n := lostConfig(t, "plan", []*session.Response{noBody()}, steps...)
		wantExit(t, cfg, launcher.ExitClaimLost)

		if len(n.late) != 0 || len(n.other) != 0 {
			t.Errorf("late results = %+v, calls = %q, want none", n.late, n.other)
		}
	}
}

// TestTheFinishGoesOnWhileTheClaimIsLive checks that a server that is away for
// more than the short retries still gets the normal finish of a change, and that
// a phase that changes nothing does not wait for it.
func TestTheFinishGoesOnWhileTheClaimIsLive(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name  string
		step  protocol.Step
		want  launcher.ExitCode
		calls int
	}{
		{"a change", changing(step("apply", "true")), launcher.ExitOK, 9},
		{"no change", step("plan", "true"), launcher.ExitUnreported, 5},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newFake(tc.step)
			cfg := config(t, f)
			away := &awayAtFinish{fakeServer: f, left: 8, calls: 0}
			cfg.Client.Transport = away

			wantExit(t, cfg, tc.want)

			if away.calls != tc.calls {
				t.Errorf("finishes = %d, want %d", away.calls, tc.calls)
			}

			if f.finish != nil && f.finish.LeaseLost {
				t.Error("the finish of a live claim says that the lease is lost")
			}
		})
	}
}

// awayAtFinish does not answer the first left finishes.
type awayAtFinish struct {
	*fakeServer

	left  int
	calls int
}

// Do implements session.Transport.
func (a *awayAtFinish) Do(ctx context.Context, req *session.Request) (*session.Response, error) {
	if req.Path == protocol.PathSessionFinish {
		a.calls++
		if a.calls <= a.left {
			return nil, errNoServer
		}
	}

	return a.fakeServer.Do(ctx, req)
}

// TestTheClaimEndsBetweenTwoFinishes checks that the launcher sends no result
// without the lost lease after the claim ended during the wait for the next try:
// in the short tries after no answer, and in the long tries after an error of
// the server.
func TestTheClaimEndsBetweenTwoFinishes(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		status int
		code   string
		before int
	}{
		{503, protocol.ErrorUnavailable, 1},
		// The long tries start with no wait after this answer.
		{500, "internal", 2},
	} {
		t.Run(tc.code, func(t *testing.T) {
			t.Parallel()

			f := newFake(changing(step("apply", "true")))
			gone := &goneAtFinish{
				fakeServer: f,
				refuse:     refusal(tc.status, tc.code),
				mu:         sync.Mutex{},
				sent:       nil,
				ended:      false,
			}
			cfg := config(t, f)
			cfg.RenewEvery = 20 * time.Millisecond
			cfg.Client.Transport = gone
			cfg.Sleep = func(ctx context.Context, _ time.Duration) bool {
				gone.mu.Lock()
				gone.ended = true
				gone.mu.Unlock()
				<-ctx.Done()

				return false
			}

			wantExit(t, cfg, launcher.ExitClaimLost)

			if len(gone.sent) != tc.before+1 {
				t.Fatalf("finishes = %+v, want %d before and one after the end of the claim", gone.sent, tc.before)
			}

			for i, sent := range gone.sent {
				if sent.LeaseLost != (i == tc.before) {
					t.Errorf("finishes = %+v, want the lost lease only in the last one", gone.sent)
				}
			}
		})
	}
}

// goneAtFinish answers each finish with refuse, until one says that the lease
// was lost. It refuses each renewal after ended is true.
type goneAtFinish struct {
	*fakeServer

	refuse *session.Response
	mu     sync.Mutex
	sent   []protocol.Finish
	ended  bool
}

// Do implements session.Transport.
func (g *goneAtFinish) Do(ctx context.Context, req *session.Request) (*session.Response, error) {
	g.mu.Lock()
	defer g.mu.Unlock()

	switch {
	case req.Path == protocol.PathSessionRenew && g.ended:
		return refusal(409, protocol.ErrorClaimLost), nil
	case req.Path != protocol.PathSessionFinish:
		return g.fakeServer.Do(ctx, req)
	}

	var f protocol.Finish
	if err := json.Unmarshal(req.Body, &f); err != nil {
		return nil, fmt.Errorf("decode the finish: %w", err)
	}

	g.sent = append(g.sent, f)
	if f.LeaseLost {
		return g.fakeServer.Do(ctx, req)
	}

	return g.refuse, nil
}

// TestNoLateResultAfterATakenFinish checks that a claim that ends while the answer
// to the finish is on its way sends no second result: the server has the first.
func TestNoLateResultAfterATakenFinish(t *testing.T) {
	t.Parallel()

	f := newFake(changing(step("apply", "true")))
	cfg := config(t, f)
	slow := &slowAnswer{fakeServer: f, mu: sync.Mutex{}, finishes: 0}
	cfg.RenewEvery = 20 * time.Millisecond
	cfg.Client.Transport = slow

	wantExit(t, cfg, launcher.ExitOK)

	if slow.finishes != 1 || f.finish == nil || f.finish.LeaseLost {
		t.Errorf("finishes = %d, last %+v, want one with no lost lease", slow.finishes, f.finish)
	}
}

// slowAnswer takes the finish, and answers it only after a renewal told the
// launcher that the claim ended.
type slowAnswer struct {
	*fakeServer

	mu       sync.Mutex
	finishes int
}

// Do implements session.Transport.
func (s *slowAnswer) Do(ctx context.Context, req *session.Request) (*session.Response, error) {
	s.mu.Lock()
	if req.Path == protocol.PathSessionFinish {
		s.finishes++
	}

	finishes := s.finishes
	s.mu.Unlock()

	if req.Path == protocol.PathSessionRenew && finishes > 0 {
		return refusal(409, protocol.ErrorClaimLost), nil
	}

	resp, err := s.fakeServer.Do(ctx, req)

	if req.Path == protocol.PathSessionFinish && finishes == 1 {
		// As the real transport, the fake loses the answer when the context ends.
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("read the answer: %w", ctx.Err())
		case <-time.After(300 * time.Millisecond):
		}
	}

	return resp, err
}

// TestLateResultOfALostBegin checks that a step counts as begun when the answer
// to its begin got lost: the server can have the record.
func TestLateResultOfALostBegin(t *testing.T) {
	t.Parallel()

	cfg, n := lostConfig(t, "none", []*session.Response{noBody()}, changing(step("apply", "true")))
	cfg.Client.Transport = &cutAtBegin{lostNet: n}

	wantExit(t, cfg, launcher.ExitClaimLost)

	want := protocol.Finish{
		Succeeded: false, Message: "step apply did not run: the claim is lost", LeaseLost: true,
	}
	if len(n.late) != 1 || n.late[0] != want {
		t.Errorf("late results = %+v, want one %+v", n.late, want)
	}
}

// cutAtBegin cuts the network before the answer to the begin of a step.
type cutAtBegin struct {
	*lostNet
}

// Do implements session.Transport.
func (c *cutAtBegin) Do(ctx context.Context, req *session.Request) (*session.Response, error) {
	resp, err := c.lostNet.Do(ctx, req)

	if strings.HasSuffix(req.Path, "/begin") {
		c.cut()
		c.expire()

		return nil, errNoServer
	}

	return resp, err
}

// TestLateResultWaitsForTheRenewal checks that the result goes out only after the
// last renewal ended, also when that call does not stop at once.
func TestLateResultWaitsForTheRenewal(t *testing.T) {
	t.Parallel()

	cfg, n := lostConfig(t, "none", []*session.Response{noBody()}, changing(selfStep(t, "apply", "spawn-wait")))
	held := &heldRenewal{lostNet: n, begun: make(chan struct{}), renewals: 0, running: false, early: false}
	cfg.RenewEvery = 20 * time.Millisecond
	cfg.Client.Transport = held

	wantExit(t, cfg, launcher.ExitClaimLost)

	if len(n.late) != 1 || held.early {
		t.Errorf("late results = %d, during a renewal = %t, want one after it", len(n.late), held.early)
	}
}

// heldRenewal loses the claim during the second renewal, which ends some time
// after its context.
type heldRenewal struct {
	*lostNet

	begun    chan struct{}
	renewals int
	running  bool
	early    bool
}

// Do implements session.Transport.
func (h *heldRenewal) Do(ctx context.Context, req *session.Request) (*session.Response, error) {
	switch {
	case req.Path == protocol.PathSessionRenew && h.second():
		<-h.begun
		h.cut()
		h.expire()
		<-ctx.Done()
		<-time.After(200 * time.Millisecond)

		h.mu.Lock()
		h.running = false
		h.mu.Unlock()

		return nil, errNoServer
	case req.Path == protocol.PathSessionFinish:
		h.mu.Lock()
		h.early = h.early || h.running
		h.mu.Unlock()
	case strings.HasSuffix(req.Path, "/begin"):
		defer close(h.begun)
	default:
	}

	return h.lostNet.Do(ctx, req)
}

// second counts a renewal, and reports whether it is the second one.
func (h *heldRenewal) second() bool {
	h.mu.Lock()
	defer h.mu.Unlock()

	h.renewals++
	h.running = h.renewals > 1

	return h.running
}
