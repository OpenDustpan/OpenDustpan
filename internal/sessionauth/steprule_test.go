package sessionauth_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/sessionauth"
	"opendustpan.org/opendustpan/pkg/session"
)

var errStepRule = errors.New("no answer")

// noSessions is a session service that no test reaches.
type noSessions struct{}

func (noSessions) Authenticate(context.Context, session.Secret) (session.Match, error) {
	return session.Match{}, session.ErrUnauthenticated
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

	for name, tc := range map[string]struct {
		rule     sessionauth.StepRule
		want     error
		provider string
		path     string
		old      bool
		factor   bool
	}{
		"no rule, new sign-in":  {provider: local},
		"no rule, old sign-in":  {provider: local, old: true, want: sessionauth.ErrSignInStale},
		"MFA off, new sign-in":  {provider: local, rule: rule(sessionauth.StepRefused, sessionauth.ErrMFAOff)},
		"MFA off, old sign-in":  {provider: local, old: true, rule: rule(sessionauth.StepPassed, sessionauth.ErrMFAOff), want: sessionauth.ErrSignInStale},
		"passed, old sign-in":   {provider: local, old: true, rule: rule(sessionauth.StepPassed, nil)},
		"stale, password":       {provider: local, rule: rulePath(sessionauth.StepStale, sessionauth.LocalSignInPath, nil), factor: true, path: sessionauth.LocalSignInPath},
		"stale, SSO":            {provider: "corp/a", rule: rulePath(sessionauth.StepStale, provider, nil), factor: true, path: provider},
		"refused":               {provider: local, rule: rule(sessionauth.StepRefused, nil), factor: true},
		"no factor":             {provider: local, rule: rule(sessionauth.StepNoFactor, nil), factor: true},
		"unknown verdict":       {provider: local, rule: rule(sessionauth.StepVerdict(99), nil), factor: true},
		"a rule with no answer": {provider: local, rule: rule(sessionauth.StepPassed, errStepRule), want: errStepRule},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			c, err := sessionauth.New(noSessions{}, nil)
			if err != nil {
				t.Fatalf("New: %v", err)
			}

			c.SetStepRule(tc.rule)

			at := time.Now()
			if tc.old {
				at = at.Add(-time.Hour)
			}

			err = c.CheckSignIn(t.Context(), sessionauth.SignIn{
				At: at, Provider: tc.provider, Fresh: sessionauth.FreshFact{}, Owner: session.Owner{},
			}, time.Minute)

			step, factor := errors.AsType[*sessionauth.FactorStepError](err)
			if factor != tc.factor || (factor && (step.Path != tc.path || step.Error() == "")) {
				t.Fatalf(
					"CheckSignIn = %v (%+v), want a factor step error %t with the path %q",
					err,
					step,
					tc.factor,
					tc.path,
				)
			}

			if !tc.factor && !errors.Is(err, tc.want) {
				t.Fatalf("CheckSignIn = %v, want %v", err, tc.want)
			}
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
		"SSO":                          {method: sessionauth.StepMethodSSO, factor: true, mfaOn: true, want: start},
		"local, no factor":             {method: sessionauth.StepMethodLocal, want: sessionauth.LocalSignInPath},
		"local, factor, MFA on":        {method: sessionauth.StepMethodLocal, factor: true, mfaOn: true, want: sessionauth.LocalSignInPath},
		"local, factor, MFA off":       {method: sessionauth.StepMethodLocal, factor: true, want: sessionauth.PasskeySignInPath},
		"directory, no factor":         {method: sessionauth.StepMethodDirectory, want: directory},
		"directory, factor, MFA on":    {method: sessionauth.StepMethodDirectory, factor: true, mfaOn: true, want: directory},
		"directory, factor, MFA off":   {method: sessionauth.StepMethodDirectory, factor: true, want: sessionauth.PasskeySignInPath},
		"plain OAuth, factor, MFA on":  {method: sessionauth.StepMethodOwnFactor, factor: true, mfaOn: true, want: sessionauth.PasskeySignInPath},
		"plain OAuth, factor, MFA off": {method: sessionauth.StepMethodOwnFactor, factor: true, want: sessionauth.PasskeySignInPath},
		"unknown method":               {method: sessionauth.StepMethodUnknown, factor: true, mfaOn: true, want: ""},
	} {
		facts := personFacts(tc.method)
		facts.HasFactor, facts.MFAOn = tc.factor, tc.mfaOn

		if got := sessionauth.NewSignInPath(facts, "corp/a"); got != tc.want {
			t.Errorf("%s: NewSignInPath = %q, want %q", name, got, tc.want)
		}
	}
}
