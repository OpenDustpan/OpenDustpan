package sessionauth_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/sessionauth"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/session"
)

var errStepRule = errors.New("no answer")

// noSessions is a session service that no test reaches.
type noSessions struct{}

// Now returns the fixed time of the cases.
func (noSessions) Now() time.Time { return stepNow() }

func (noSessions) Authenticate(context.Context, session.Secret, audit.Entry) (session.Match, error) {
	return session.Match{}, session.ErrUnauthenticated
}

func (noSessions) AuthenticateAgain(context.Context, session.Secret) (session.Match, error) {
	return session.Match{}, session.ErrUnauthenticated
}

func (noSessions) AuthenticateSignOut(context.Context, session.Secret, audit.Entry) (session.Match, error) {
	return session.Match{}, session.ErrUnauthenticated
}

// stepRuleCase is one answer of the rule and what CheckSignIn makes of it.
type stepRuleCase struct {
	rule     sessionauth.StepRule
	want     error
	provider string
	path     string
	old      bool
	factor   bool
}

// check gives CheckSignIn the rule of tc, with a sign-in that is new or old.
func (tc *stepRuleCase) check(t *testing.T) {
	t.Helper()

	c, err := sessionauth.New(noSessions{}, nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	c.SetStepRule(tc.rule)

	at := stepNow()
	if tc.old {
		at = at.Add(-time.Hour)
	}

	err = c.CheckSignIn(t.Context(), sessionauth.SignIn{
		At: at, Provider: tc.provider,
		Fresh: sessionauth.FreshFact{MFAAt: time.Time{}, At: time.Time{}, Kind: session.FreshNone},
		Owner: session.Owner{
			ActiveAt: time.Time{}, DisabledAt: time.Time{}, ID: "", Subject: "", DisplayName: "",
			Kind: "", BreakGlass: false,
		},
	}, time.Minute)

	step, factor := errors.AsType[*sessionauth.FactorStepError](err)
	if !tc.factor {
		if factor || !errors.Is(err, tc.want) {
			t.Fatalf("CheckSignIn = %v, want %v", err, tc.want)
		}

		return
	}

	if !factor || step.Path != tc.path || step.Error() == "" {
		t.Fatalf("CheckSignIn = %v (%+v), want a factor step error with the path %q", err, step, tc.path)
	}
}

// TestCheckSignInFollowsTheRule gives CheckSignIn each answer of the rule. Only
// StepPassed, and ErrMFAOff with a new sign-in, give the step.
func TestCheckSignInFollowsTheRule(t *testing.T) {
	t.Parallel()

	const (
		local    = "local"
		provider = "/api/server/sign-in/corp%2Fa?fresh=1"
	)

	rulePath := func(v sessionauth.StepVerdict, path string, err error) sessionauth.StepRule {
		return func(context.Context, sessionauth.SignIn, time.Duration) (sessionauth.StepAnswer, error) {
			return sessionauth.StepAnswer{Path: path, Verdict: v}, err
		}
	}
	rule := func(v sessionauth.StepVerdict, err error) sessionauth.StepRule { return rulePath(v, "", err) }

	for name, tc := range map[string]stepRuleCase{
		"no rule, new sign-in": {
			provider: local, rule: nil,
			want: nil, path: "", old: false, factor: false,
		},
		"no rule, old sign-in": {
			provider: local, rule: nil,
			want: sessionauth.ErrSignInStale, path: "", old: true, factor: false,
		},
		"MFA off, new sign-in": {
			provider: local, rule: rule(sessionauth.StepRefused, sessionauth.ErrMFAOff),
			want: nil, path: "", old: false, factor: false,
		},
		"MFA off, old sign-in": {
			provider: local, rule: rule(sessionauth.StepPassed, sessionauth.ErrMFAOff),
			want: sessionauth.ErrSignInStale, path: "", old: true, factor: false,
		},
		"passed, old sign-in": {
			provider: local, rule: rule(sessionauth.StepPassed, nil),
			want: nil, path: "", old: true, factor: false,
		},
		"stale, password": {
			provider: local, rule: rulePath(sessionauth.StepStale, sessionauth.LocalSignInPath, nil),
			want: nil, path: sessionauth.LocalSignInPath, old: false, factor: true,
		},
		"stale, SSO": {
			provider: "corp/a", rule: rulePath(sessionauth.StepStale, provider, nil),
			want: nil, path: provider, old: false, factor: true,
		},
		"refused": {
			provider: local, rule: rule(sessionauth.StepRefused, nil),
			want: nil, path: "", old: false, factor: true,
		},
		"no factor": {
			provider: local, rule: rule(sessionauth.StepNoFactor, nil),
			want: nil, path: "", old: false, factor: true,
		},
		"unknown verdict": {
			provider: local, rule: rule(sessionauth.StepVerdict(99), nil),
			want: nil, path: "", old: false, factor: true,
		},
		"a rule with no answer": {
			provider: local, rule: rule(sessionauth.StepPassed, errStepRule),
			want: errStepRule, path: "", old: false, factor: false,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			tc.check(t)
		})
	}
}

// TestNewSignInPath checks that a refused step names a sign-in that can give
// the step to the person.
func TestNewSignInPath(t *testing.T) {
	t.Parallel()

	const (
		start     = "/api/server/sign-in/corp%2Fa?fresh=1"
		directory = "/api/dustpan/v1/sign-in/providers/corp%2Fa/password"
	)

	for name, tc := range map[string]struct {
		want   string
		method sessionauth.StepMethod
		factor bool
		mfaOn  bool
	}{
		"SSO": {
			method: sessionauth.StepMethodSSO, factor: true, mfaOn: true, want: start,
		},
		"local, no factor": {
			method: sessionauth.StepMethodLocal, factor: false, mfaOn: false, want: sessionauth.LocalSignInPath,
		},
		"local, factor, MFA on": {
			method: sessionauth.StepMethodLocal, factor: true, mfaOn: true, want: sessionauth.LocalSignInPath,
		},
		"local, factor, MFA off": {
			method: sessionauth.StepMethodLocal, factor: true, mfaOn: false, want: sessionauth.FactorSignInPath,
		},
		"directory, no factor": {
			method: sessionauth.StepMethodDirectory, factor: false, mfaOn: false, want: directory,
		},
		"directory, factor, MFA on": {
			method: sessionauth.StepMethodDirectory, factor: true, mfaOn: true, want: directory,
		},
		"directory, factor, MFA off": {
			method: sessionauth.StepMethodDirectory, factor: true, mfaOn: false, want: sessionauth.FactorSignInPath,
		},
		"plain OAuth, factor, MFA on": {
			method: sessionauth.StepMethodOwnFactor, factor: true, mfaOn: true, want: sessionauth.FactorSignInPath,
		},
		"plain OAuth, factor, MFA off": {
			method: sessionauth.StepMethodOwnFactor, factor: true, mfaOn: false, want: sessionauth.FactorSignInPath,
		},
		"unknown method": {
			method: sessionauth.StepMethodUnknown, factor: true, mfaOn: true, want: "",
		},
	} {
		facts := personFacts(tc.method)
		facts.HasFactor, facts.MFAOn = tc.factor, tc.mfaOn

		if got := sessionauth.NewSignInPath(facts, "corp/a"); got != tc.want {
			t.Errorf("%s: NewSignInPath = %q, want %q", name, got, tc.want)
		}
	}
}
