package identity_test

import (
	"context"
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/identity"
)

// errCancelsDown is a cancel read that fails for a cause other than a missing job.
var errCancelsDown = errors.New("the job store is down")

// fakeJobCancels is an identity.JobCancels with one answer. It counts its reads.
type fakeJobCancels struct {
	canceling bool
	err       error
	reads     int
}

// Canceling implements identity.JobCancels.
func (f *fakeJobCancels) Canceling(context.Context, string) (bool, error) {
	f.reads++

	return f.canceling, f.err
}

// cancelRulePrincipal returns the principal of a job token of the job jobID.
func cancelRulePrincipal(jobID string) identity.Principal {
	var p identity.Principal

	p.Subject = "alice"
	p.Credential = identity.CredentialJobToken
	p.JobID = jobID

	return p
}

// TestCancelingJobRuleAuthorize sends each request straight to the rule, with a next
// authorizer that allows everything. So only the rule can refuse.
func TestCancelingJobRuleAuthorize(t *testing.T) {
	t.Parallel()

	unit := jobUnitObject(t, "acme", "web/prod", "unt-1")

	person := cancelRulePrincipal("")
	person.Credential = ""

	tests := []struct {
		name   string
		p      identity.Principal
		jobs   identity.JobCancels
		mark   bool
		action identity.Action
		want   error
	}{
		{
			"the last write of a canceling job", cancelRulePrincipal("job-1"),
			&fakeJobCancels{canceling: true, err: nil, reads: 0}, true, identity.ActionUnitWrite, nil,
		},
		{
			"a write of a canceling job on another route", cancelRulePrincipal("job-1"),
			&fakeJobCancels{canceling: true, err: nil, reads: 0}, false, identity.ActionUnitWrite,
			identity.ErrJobCanceling,
		},
		{
			"a read of a canceling job on a marked route", cancelRulePrincipal("job-1"),
			&fakeJobCancels{canceling: true, err: nil, reads: 0}, true, identity.ActionUnitRead,
			identity.ErrJobCanceling,
		},
		{
			"a forced write of a canceling job on a marked route", cancelRulePrincipal("job-1"),
			&fakeJobCancels{canceling: true, err: nil, reads: 0}, true, identity.ActionUnitWriteForced,
			identity.ErrJobCanceling,
		},
		{
			"the secrets of a canceling job", cancelRulePrincipal("job-1"),
			&fakeJobCancels{canceling: true, err: nil, reads: 0}, false, identity.ActionUnitReadSecrets,
			identity.ErrJobCanceling,
		},
		{
			"a job that runs", cancelRulePrincipal("job-1"),
			&fakeJobCancels{canceling: false, err: nil, reads: 0}, false, identity.ActionUnitRead, nil,
		},
		{
			"a job store that cannot answer", cancelRulePrincipal("job-1"),
			&fakeJobCancels{canceling: false, err: errCancelsDown, reads: 0}, true, identity.ActionUnitWrite,
			errCancelsDown,
		},
		{"no port", cancelRulePrincipal("job-1"), nil, true, identity.ActionUnitWrite, errNoPort},
		{
			"a person during a cancel", person,
			&fakeJobCancels{canceling: true, err: nil, reads: 0}, false, identity.ActionUnitRead, nil,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			next := new(allowingAuthorizer)
			rule := identity.CancelingJobRule{Next: next, Jobs: tc.jobs}

			ctx := t.Context()
			if tc.mark {
				ctx = identity.WithLastWrite(ctx)
			}

			err := rule.Authorize(ctx, tc.p, tc.action, unit)

			if reached := len(next.seen); (tc.want == nil && reached != 1) || (tc.want != nil && reached != 0) {
				t.Fatalf("%d checks of the next authorizer, with the error %v", reached, err)
			}

			checkCancelAnswer(t, err, tc.want, tc.action)
		})
	}
}

// checkCancelAnswer checks the answer of the rule. A refusal of a canceling job is a
// denial that names the action. A rule with no port fails, and does not deny.
func checkCancelAnswer(t *testing.T, err, want error, action identity.Action) {
	t.Helper()

	if errors.Is(want, errNoPort) {
		if err == nil || errors.Is(err, identity.ErrDenied) {
			t.Fatalf("Authorize = %v, want a failure that is not a denial", err)
		}

		return
	}

	if !errors.Is(err, want) {
		t.Fatalf("Authorize = %v, want %v", err, want)
	}

	if !errors.Is(want, identity.ErrJobCanceling) {
		return
	}

	denied, ok := errors.AsType[*identity.DeniedError](err)
	if !errors.Is(err, identity.ErrDenied) || !ok || denied.Action != action {
		t.Fatalf("Authorize = %v, want a denial that names the action", err)
	}
}

// errNoPort marks the case of a rule with no port.
var errNoPort = errors.New("no port")

// TestCancelingJobRuleAnUnknownJobGoesToTheNextRule proves that the rule gives a job
// that does not exist no right: the next rule decides, and it refuses such a token.
func TestCancelingJobRuleAnUnknownJobGoesToTheNextRule(t *testing.T) {
	t.Parallel()

	next := new(allowingAuthorizer)
	next.err = identity.ErrDenied

	rule := identity.CancelingJobRule{
		Next: next, Jobs: &fakeJobCancels{canceling: false, err: identity.ErrJobNotFound, reads: 0},
	}

	err := rule.Authorize(
		t.Context(),
		cancelRulePrincipal("job-1"),
		identity.ActionUnitRead,
		jobUnitObject(t, "acme", "web/prod", "unt-1"),
	)
	if !errors.Is(err, identity.ErrDenied) || len(next.seen) != 1 {
		t.Fatalf("Authorize = %v with %d checks of the next authorizer, want its denial", err, len(next.seen))
	}
}

// TestCancelingJobRuleListObjects proves that a canceling job lists nothing, also on
// a marked route, and that a failed read lists nothing.
func TestCancelingJobRuleListObjects(t *testing.T) {
	t.Parallel()

	wide := identity.Scope{
		Namespaces: nil, Collections: nil,
		Units: []identity.Object{jobUnitObject(t, "acme", "web/prod", "unt-1")}, Principals: nil,
	}

	tests := []struct {
		name    string
		jobs    *fakeJobCancels
		wantAll bool
		wantErr error
	}{
		{"a canceling job", &fakeJobCancels{canceling: true, err: nil, reads: 0}, false, nil},
		{"a job that runs", &fakeJobCancels{canceling: false, err: nil, reads: 0}, true, nil},
		{
			"a job store that cannot answer", &fakeJobCancels{canceling: false, err: errCancelsDown, reads: 0}, false,
			errCancelsDown,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			next := new(allowingAuthorizer)
			next.scope = wide

			scope, err := identity.CancelingJobRule{Next: next, Jobs: tc.jobs}.ListObjects(
				identity.WithLastWrite(t.Context()), cancelRulePrincipal("job-1"), identity.ActionUnitRead,
			)
			if !errors.Is(err, tc.wantErr) || (len(scope.Units) != 0) != tc.wantAll {
				t.Fatalf("ListObjects = %+v, %v, want all = %v and %v", scope, err, tc.wantAll, tc.wantErr)
			}
		})
	}
}
