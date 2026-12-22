package server_test

import (
	"context"
	"errors"
	"testing"
	"time"

	apiserver "opendustpan.org/opendustpan/internal/api/server"
	"opendustpan.org/opendustpan/internal/sessionauth"
	"opendustpan.org/opendustpan/pkg/mfa"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/session"
)

var errNoAnswer = errors.New("no answer")

// stepPolicy is an MFA policy with a fixed answer.
type stepPolicy struct {
	err error
	on  bool
}

func (p stepPolicy) Policy(context.Context) (mfa.Policy, error) {
	policy := mfa.DefaultPolicy()
	policy.Enabled = p.on

	return policy, p.err
}

// stepRuleCase is one state of the server and the answer of the rule.
type stepRuleCase struct {
	want    error
	gateErr error
	policy  stepPolicy
	kind    session.FreshKind
	owner   principal.Kind
	verdict sessionauth.StepVerdict
	age     time.Duration
	noGate  bool
	fails   bool
}

// check reads the answer of the rule for a sign-in of the age of tc.
func (tc *stepRuleCase) check(t *testing.T) {
	t.Helper()

	e := newSecondFactorEnv(t, tc.gateErr)
	apiserver.SetMFAForTest(e.handler.Handler, tc.policy)

	if tc.noGate {
		apiserver.RemoveSecondFactorForTest(e.handler.Handler)
	}

	at := e.sessions.Now().Add(-tc.age)

	answer, err := e.handler.StepRule(t.Context(), sessionauth.SignIn{
		At: at, Provider: session.LocalProviderID,
		Owner: session.Owner{
			ActiveAt: time.Time{}, DisabledAt: time.Time{}, ID: "prn-1", Subject: "", DisplayName: "",
			Kind: tc.owner, BreakGlass: false,
		},
		Fresh: sessionauth.FreshFact{MFAAt: at, At: at, Kind: tc.kind},
	}, time.Hour)

	if tc.fails {
		if err == nil || (tc.want != nil && !errors.Is(err, tc.want)) || answer.Verdict == sessionauth.StepPassed {
			t.Fatalf("StepRule = %d, %v; want no step and the error %v", answer.Verdict, err, tc.want)
		}

		return
	}

	if err != nil || answer.Verdict != tc.verdict {
		t.Fatalf("StepRule = %d, %v; want %d", answer.Verdict, err, tc.verdict)
	}

	if answer.Verdict == sessionauth.StepStale && answer.Path != sessionauth.LocalSignInPath {
		t.Errorf("path = %q, want the password sign-in", answer.Path)
	}
}

// TestStepRule gives the rule of the other APIs a new fact of each kind. A
// read that cannot answer gives an error and never a step.
func TestStepRule(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]stepRuleCase{
		"MFA off": {
			policy: stepPolicy{on: false, err: nil}, kind: session.FreshMFA, owner: principal.KindPerson, age: 0,
			verdict: sessionauth.StepRefused, want: sessionauth.ErrMFAOff, gateErr: nil, noGate: false, fails: true,
		},
		"no policy answer": {
			policy: stepPolicy{on: true, err: errNoAnswer}, kind: session.FreshMFA, owner: principal.KindPerson, age: 0,
			verdict: sessionauth.StepRefused, want: errNoAnswer, gateErr: nil, noGate: false, fails: true,
		},
		"second factor": {
			policy: stepPolicy{on: true, err: nil}, kind: session.FreshMFA, owner: principal.KindPerson, age: 0,
			verdict: sessionauth.StepPassed, want: nil, gateErr: nil, noGate: false, fails: false,
		},
		"an old second factor": {
			policy: stepPolicy{on: true, err: nil}, kind: session.FreshMFA, owner: principal.KindPerson, age: time.Hour + time.Second,
			verdict: sessionauth.StepStale, want: nil, gateErr: nil, noGate: false, fails: false,
		},
		"password with a factor": {
			policy: stepPolicy{on: true, err: nil}, kind: session.FreshPassword, owner: principal.KindPerson, age: 0,
			verdict: sessionauth.StepStale, want: nil, gateErr: nil, noGate: false, fails: false,
		},
		"no fact": {
			policy: stepPolicy{on: true, err: nil}, kind: session.FreshNone, owner: principal.KindPerson, age: 0,
			verdict: sessionauth.StepStale, want: nil, gateErr: nil, noGate: false, fails: false,
		},
		"an agent": {
			policy: stepPolicy{on: true, err: nil}, kind: session.FreshMFA, owner: principal.KindAgent, age: 0,
			verdict: sessionauth.StepRefused, want: nil, gateErr: nil, noGate: false, fails: false,
		},
		"no factor answer": {
			policy: stepPolicy{on: true, err: nil}, kind: session.FreshPassword, owner: principal.KindPerson, age: 0,
			verdict: sessionauth.StepRefused, want: errNoAnswer, gateErr: errNoAnswer, noGate: false, fails: true,
		},
		"no gate": {
			policy: stepPolicy{on: true, err: nil}, kind: session.FreshPassword, owner: principal.KindPerson, age: 0,
			verdict: sessionauth.StepRefused, want: nil, gateErr: nil, noGate: true, fails: true,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			tc.check(t)
		})
	}
}
