package changeorder_test

import (
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/changeorder"
	"opendustpan.org/opendustpan/pkg/identity"
)

// TestCheckAgent checks each method with a person, an agent kind, an agent
// reference and an unknown kind, and an unknown method.
func TestCheckAgent(t *testing.T) {
	t.Parallel()

	agentKind := changeorder.Actor{PrincipalID: "prn-dusty", Subject: "dusty", Kind: identity.KindAgent, Agent: ""}
	agentRef := alice()
	agentRef.Agent = "dusty"
	unknownKind := alice()
	unknownKind.Kind = "robot"
	service := changeorder.Actor{
		PrincipalID: "prn-instance", Subject: "instance", Kind: identity.KindService, Agent: "",
	}

	actors := map[string]changeorder.Actor{
		"person":          alice(),
		"service":         service,
		"agent kind":      agentKind,
		"agent reference": agentRef,
		"unknown kind":    unknownKind,
	}

	denied := map[changeorder.Method]bool{
		changeorder.MethodCreate: true, changeorder.MethodClose: true, changeorder.MethodExpire: true,
		changeorder.MethodGet: false, changeorder.MethodList: false,
	}

	for m, agentDenied := range denied {
		for name, a := range actors {
			t.Run(string(m)+"/"+name, func(t *testing.T) {
				t.Parallel()
				var want error
				if agentDenied && name != "person" && name != "service" {
					want = changeorder.ErrAgentDenied
				}

				checkAgentRow(t, m, a, want)
			})
		}
	}

	for _, m := range []changeorder.Method{"delete", "", "Create", "approve"} {
		for name, a := range actors {
			t.Run("unknown "+string(m)+"/"+name, func(t *testing.T) {
				t.Parallel()

				wantErr(t, changeorder.CheckAgent(m, a), changeorder.ErrAgentDenied, "not known")
			})
		}
	}
}

func checkAgentRow(t *testing.T, m changeorder.Method, a changeorder.Actor, want error) {
	t.Helper()

	err := changeorder.CheckAgent(m, a)
	if want != nil {
		wantErr(t, err, want, string(m))

		return
	}

	if err != nil {
		t.Fatalf("CheckAgent = %v, want nil", err)
	}
}

func TestCloseValid(t *testing.T) {
	t.Parallel()

	o := newOrder(t)
	at := t0().Add(time.Hour)

	got, err := o.Close(changeorder.Closure{By: alice(), Reason: "Not needed.", At: at})
	if err != nil {
		t.Fatalf("Close: %v", err)
	}

	c, closed := got.Closure()
	if got.State() != changeorder.StateClosed || got.Version() != 2 || !closed || c.Reason != "Not needed." ||
		!got.UpdatedAt().Equal(at) {
		t.Fatalf("closed order = %+v", got)
	}

	if o.State() != changeorder.StatePlanning || o.Version() != 1 {
		t.Fatal("Close changed the receiver")
	}

	if _, ok := got.ExpiresAt(); ok {
		t.Fatal("closed order has an expiry time")
	}
}

func orderIn(t *testing.T, s changeorder.State) changeorder.Order {
	t.Helper()

	r := validRecord(t)
	r.Creator = alice()
	r.State = s

	if s == changeorder.StateClosed {
		r.Closure = &changeorder.Closure{By: alice(), Reason: "x", At: t0()}
	}

	o, err := changeorder.Restore(r)
	if err != nil {
		t.Fatalf("Restore(%s): %v", s, err)
	}

	return o
}

// TestCloseHostile sends hostile closes. Each one gives its sentinel and
// leaves the order as it was.
func TestCloseHostile(t *testing.T) {
	t.Parallel()

	agentRef := alice()
	agentRef.Agent = "dusty"
	agentKind := alice()
	agentKind.Kind = identity.KindAgent
	at := t0().Add(time.Hour)

	cases := []struct {
		name  string
		state changeorder.State
		c     changeorder.Closure
		want  error
	}{
		{
			"no reason",
			changeorder.StatePlanning,
			changeorder.Closure{By: alice(), Reason: "", At: at},
			changeorder.ErrReasonRequired,
		},
		{
			"blank reason",
			changeorder.StatePlanning,
			changeorder.Closure{By: alice(), Reason: " \n ", At: at},
			changeorder.ErrReasonRequired,
		},
		{
			"reason with a right-to-left mark",
			changeorder.StatePlanning,
			changeorder.Closure{By: alice(), Reason: "a\u202e", At: at},
			changeorder.ErrInvalid,
		},
		{
			"no time",
			changeorder.StatePlanning,
			changeorder.Closure{By: alice(), Reason: "x", At: time.Time{}},
			changeorder.ErrInvalid,
		},
		{
			"time before the last write",
			changeorder.StatePlanning,
			changeorder.Closure{By: alice(), Reason: "x", At: t0().Add(-time.Hour)},
			changeorder.ErrInvalid,
		},
		{
			"agent reference",
			changeorder.StatePlanning,
			changeorder.Closure{By: agentRef, Reason: "x", At: at},
			changeorder.ErrAgentDenied,
		},
		{
			"agent kind",
			changeorder.StatePlanning,
			changeorder.Closure{By: agentKind, Reason: "x", At: at},
			changeorder.ErrAgentDenied,
		},
		{
			"person who is not an author",
			changeorder.StatePlanning,
			changeorder.Closure{By: person("prn-bob", "bob"), Reason: "x", At: at},
			changeorder.ErrNotAuthor,
		},
		{
			"same subject, other principal ID",
			changeorder.StatePlanning,
			changeorder.Closure{By: person("prn-mallory", "alice"), Reason: "x", At: at},
			changeorder.ErrNotAuthor,
		},
		{
			"terminal order",
			changeorder.StateExpired,
			changeorder.Closure{By: alice(), Reason: "x", At: at},
			changeorder.ErrFinished,
		},
		{
			"closed order",
			changeorder.StateClosed,
			changeorder.Closure{By: alice(), Reason: "x", At: at},
			changeorder.ErrFinished,
		},
		{
			"order in applying",
			changeorder.StateApplying,
			changeorder.Closure{By: alice(), Reason: "x", At: at},
			changeorder.ErrApplying,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			o := orderIn(t, tc.state)

			got, err := o.Close(tc.c)
			wantErr(t, err, tc.want, "")

			if got.State() != tc.state || got.Version() != o.Version() {
				t.Fatalf("Close changed the order to %q version %d", got.State(), got.Version())
			}
		})
	}
}

// TestCloseAgentRuleAlone shows that the agent rule of Close stops an agent
// alone: an agent actor whose other fields are those of the creator.
func TestCloseAgentRuleAlone(t *testing.T) {
	t.Parallel()

	a := changeorder.Actor{PrincipalID: "prn-alice", Subject: "alice", Kind: identity.KindPerson, Agent: "dusty"}

	err := changeorder.CheckAgent(changeorder.MethodClose, a)
	if !errorsIs(err, changeorder.ErrAgentDenied) {
		t.Fatalf("CheckAgent = %v", err)
	}
}

func TestExpire(t *testing.T) {
	t.Parallel()

	o := newOrder(t)
	now := t0().Add(changeorder.DefaultIdleTimeout)

	got, err := o.Expire(now)
	if err != nil {
		t.Fatalf("Expire after 30 days: %v", err)
	}

	if got.State() != changeorder.StateExpired || got.Version() != 2 || !got.UpdatedAt().Equal(now) {
		t.Fatalf("expired order = %+v", got)
	}
}

// TestExpireHostile sends expiries that must not happen.
func TestExpireHostile(t *testing.T) {
	t.Parallel()

	thirty := t0().Add(changeorder.DefaultIdleTimeout)

	cases := []struct {
		name  string
		state changeorder.State
		now   time.Time
		want  error
	}{
		{"write 29 days ago", changeorder.StatePlanning, t0().Add(29 * 24 * time.Hour), changeorder.ErrTransition},
		{
			"write 1 ms less than 30 days ago",
			changeorder.StatePlanning,
			thirty.Add(-time.Millisecond),
			changeorder.ErrTransition,
		},
		{"now before the last write", changeorder.StatePlanning, t0().Add(-time.Hour), changeorder.ErrTransition},
		{"order in applying", changeorder.StateApplying, thirty.Add(time.Hour), changeorder.ErrTransition},
		{"terminal order", changeorder.StateApplied, thirty.Add(time.Hour), changeorder.ErrFinished},
		{"closed order", changeorder.StateClosed, thirty.Add(time.Hour), changeorder.ErrFinished},
		{"expired order", changeorder.StateExpired, thirty.Add(time.Hour), changeorder.ErrFinished},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			o := orderIn(t, tc.state)

			got, err := o.Expire(tc.now)
			wantErr(t, err, tc.want, "")

			if got.State() != tc.state || got.Version() != o.Version() {
				t.Fatalf("Expire changed the order to %q", got.State())
			}
		})
	}
}
