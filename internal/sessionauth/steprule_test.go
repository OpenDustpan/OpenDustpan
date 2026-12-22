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

	rule := func(v sessionauth.StepVerdict, err error) sessionauth.StepRule {
		return func(context.Context, sessionauth.SignIn, time.Duration) (sessionauth.StepVerdict, error) {
			return v, err
		}
	}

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
		"stale, password":       {provider: local, rule: rule(sessionauth.StepStale, nil), factor: true, path: sessionauth.LocalSignInPath},
		"stale, SSO":            {provider: "corp/a", rule: rule(sessionauth.StepStale, nil), factor: true, path: provider},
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
