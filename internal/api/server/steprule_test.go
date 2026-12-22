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

// TestStepRule gives the rule of the other APIs a new fact of each kind. A
// read that cannot answer gives an error and never a step.
func TestStepRule(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		policy  stepPolicy
		want    error
		gateErr error
		kind    session.FreshKind
		owner   principal.Kind
		verdict sessionauth.StepVerdict
		age     time.Duration
		noGate  bool
		fails   bool
	}{
		"MFA off": {policy: stepPolicy{on: false, err: nil}, kind: session.FreshMFA, want: sessionauth.ErrMFAOff, fails: true},
		"no policy answer": {
			policy: stepPolicy{on: true, err: errNoAnswer}, kind: session.FreshMFA, want: errNoAnswer, fails: true,
		},
		"second factor": {
			policy: stepPolicy{on: true, err: nil}, kind: session.FreshMFA, verdict: sessionauth.StepPassed,
		},
		"an old second factor": {
			policy: stepPolicy{on: true, err: nil}, kind: session.FreshMFA, age: time.Hour + time.Second,
			verdict: sessionauth.StepStale,
		},
		"password with a factor": {
			policy: stepPolicy{on: true, err: nil}, kind: session.FreshPassword, verdict: sessionauth.StepStale,
		},
		"no fact": {policy: stepPolicy{on: true, err: nil}, kind: session.FreshNone, verdict: sessionauth.StepStale},
		"an agent": {
			policy: stepPolicy{on: true, err: nil}, kind: session.FreshMFA, owner: principal.KindAgent,
			verdict: sessionauth.StepRefused,
		},
		"no factor answer": {
			policy: stepPolicy{on: true, err: nil}, kind: session.FreshPassword, gateErr: errNoAnswer, want: errNoAnswer,
			fails: true,
		},
		"no gate": {policy: stepPolicy{on: true, err: nil}, kind: session.FreshPassword, noGate: true, fails: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			e := newSecondFactorEnv(t, tc.gateErr)
			apiserver.SetMFAForTest(e.handler.Handler, tc.policy, !tc.noGate)

			owner := session.Owner{ID: "prn-1", Kind: principal.KindPerson}
			if tc.owner != "" {
				owner.Kind = tc.owner
			}

			at := e.sessions.Now().Add(-tc.age)

			answer, err := e.handler.StepRule(t.Context(), sessionauth.SignIn{
				At: at, Provider: session.LocalProviderID, Owner: owner,
				Fresh: sessionauth.FreshFact{MFAAt: at, At: at, Kind: tc.kind},
			}, time.Hour)

			if (err != nil) != tc.fails || (tc.want != nil && !errors.Is(err, tc.want)) {
				t.Fatalf("StepRule: err = %v, want %v (fails %t)", err, tc.want, tc.fails)
			}

			verdict := answer.Verdict
			if verdict == sessionauth.StepStale && answer.Path != sessionauth.LocalSignInPath {
				t.Errorf("path = %q, want the password sign-in", answer.Path)
			}

			if tc.fails && verdict == sessionauth.StepPassed || !tc.fails && verdict != tc.verdict {
				t.Fatalf("StepRule = %d, want %d", verdict, tc.verdict)
			}
		})
	}
}
