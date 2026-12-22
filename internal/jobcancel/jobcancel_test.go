package jobcancel_test

import (
	"context"
	"errors"
	"testing"

	"opendustpan.org/opendustpan/internal/jobcancel"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// errCancelsDown is a cancel read that fails for a cause other than a missing job.
var errCancelsDown = errors.New("the job store is down")

// fakeReader is an jobcancel.Reader with one answer. It counts its reads.
type fakeReader struct {
	canceling bool
	err       error
	reads     int
}

// Canceling implements jobcancel.Reader.
func (f *fakeReader) Canceling(context.Context, string) (bool, error) {
	f.reads++

	return f.canceling, f.err
}

// ApplyStepRuns implements jobcancel.Reader. No step runs.
func (f *fakeReader) ApplyStepRuns(context.Context, string) (bool, error) { return false, nil }

// stepCancels is an jobcancel.Reader with one answer about the cancel and one about
// the step.
type stepCancels struct {
	canceling, runs bool
	err             error
}

// Canceling implements jobcancel.Reader.
func (s stepCancels) Canceling(context.Context, string) (bool, error) { return s.canceling, nil }

// ApplyStepRuns implements jobcancel.Reader.
func (s stepCancels) ApplyStepRuns(context.Context, string) (bool, error) { return s.runs, s.err }

// cancelRulePrincipal returns the principal of a job token of the job jobID.
func cancelRulePrincipal(jobID string) identity.Principal {
	var p identity.Principal

	p.Subject = "alice"
	p.Credential = identity.CredentialJobToken
	p.JobID = jobID

	return p
}

// TestRuleAuthorize sends each request straight to the rule, with a next
// authorizer that allows everything. So only the rule can refuse.
func TestRuleAuthorize(t *testing.T) {
	t.Parallel()

	unit := jobUnitObject(t, "acme", "web/prod", "unt-1")

	person := cancelRulePrincipal("")
	person.Credential = ""

	tests := []struct {
		name   string
		p      identity.Principal
		jobs   jobcancel.Reader
		mark   bool
		action identity.Action
		want   error
	}{
		{
			"the last write of a canceling job", cancelRulePrincipal("job-1"),
			&fakeReader{canceling: true, err: nil, reads: 0}, true, identity.ActionUnitWrite, nil,
		},
		{
			"a write of a canceling job on another route", cancelRulePrincipal("job-1"),
			&fakeReader{canceling: true, err: nil, reads: 0}, false, identity.ActionUnitWrite,
			identity.ErrJobCanceling,
		},
		{
			"a read of a canceling job on a marked route", cancelRulePrincipal("job-1"),
			&fakeReader{canceling: true, err: nil, reads: 0}, true, identity.ActionUnitRead,
			identity.ErrJobCanceling,
		},
		{
			"a forced write of a canceling job on a marked route", cancelRulePrincipal("job-1"),
			&fakeReader{canceling: true, err: nil, reads: 0}, true, identity.ActionUnitWriteForced,
			identity.ErrJobCanceling,
		},
		{
			"the secrets of a canceling job", cancelRulePrincipal("job-1"),
			&fakeReader{canceling: true, err: nil, reads: 0}, false, identity.ActionUnitReadSecrets,
			identity.ErrJobCanceling,
		},
		{
			"a job that runs", cancelRulePrincipal("job-1"),
			&fakeReader{canceling: false, err: nil, reads: 0}, false, identity.ActionUnitRead, nil,
		},
		{
			"a job store that cannot answer", cancelRulePrincipal("job-1"),
			&fakeReader{canceling: false, err: errCancelsDown, reads: 0}, true, identity.ActionUnitWrite,
			errCancelsDown,
		},
		{"no port", cancelRulePrincipal("job-1"), nil, true, identity.ActionUnitWrite, errNoPort},
		{
			"a person during a cancel", person,
			&fakeReader{canceling: true, err: nil, reads: 0}, false, identity.ActionUnitRead, nil,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			next := new(allowingAuthorizer)
			rule := jobcancel.Rule{Next: next, Jobs: tc.jobs}

			ctx := t.Context()
			if tc.mark {
				ctx = jobcancel.WithLastWrite(ctx)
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

// TestRuleAnUnknownJobGoesToTheNextRule proves that the rule gives a job
// that does not exist no right: the next rule decides, and it refuses such a token.
func TestRuleAnUnknownJobGoesToTheNextRule(t *testing.T) {
	t.Parallel()

	next := new(allowingAuthorizer)
	next.err = identity.ErrDenied

	rule := jobcancel.Rule{
		Next: next, Jobs: &fakeReader{canceling: false, err: identity.ErrJobNotFound, reads: 0},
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

// TestRuleListObjects proves that a canceling job lists nothing, also on
// a marked route, and that a failed read lists nothing.
func TestRuleListObjects(t *testing.T) {
	t.Parallel()

	wide := identity.Scope{
		Namespaces: nil, Collections: nil,
		Units: []identity.Object{jobUnitObject(t, "acme", "web/prod", "unt-1")}, Principals: nil,
	}

	tests := []struct {
		name    string
		jobs    *fakeReader
		wantAll bool
		wantErr error
	}{
		{"a canceling job", &fakeReader{canceling: true, err: nil, reads: 0}, false, nil},
		{"a job that runs", &fakeReader{canceling: false, err: nil, reads: 0}, true, nil},
		{
			"a job store that cannot answer", &fakeReader{canceling: false, err: errCancelsDown, reads: 0}, false,
			errCancelsDown,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			next := new(allowingAuthorizer)
			next.scope = wide

			scope, err := jobcancel.Rule{Next: next, Jobs: tc.jobs}.ListObjects(
				jobcancel.WithLastWrite(t.Context()), cancelRulePrincipal("job-1"), identity.ActionUnitRead,
			)
			if !errors.Is(err, tc.wantErr) || (len(scope.Units) != 0) != tc.wantAll {
				t.Fatalf("ListObjects = %+v, %v, want all = %v and %v", scope, err, tc.wantAll, tc.wantErr)
			}
		})
	}
}

// TestRuleEncryptsForARunningApplyStep sends actions straight to the rule, with
// a next authorizer that allows everything. A running apply step gives only the encryption.
func TestRuleEncryptsForARunningApplyStep(t *testing.T) {
	t.Parallel()

	runs := stepCancels{canceling: true, runs: true, err: nil}
	idle := stepCancels{canceling: true, runs: false, err: nil}

	for _, tc := range []struct {
		name   string
		jobs   stepCancels
		action identity.Action
		want   error
	}{
		{"encrypt while the step runs", runs, identity.ActionUnitEncrypt, nil},
		{"encrypt with no step", idle, identity.ActionUnitEncrypt, identity.ErrJobCanceling},
		{"decrypt while the step runs", runs, identity.ActionUnitDecrypt, identity.ErrJobCanceling},
		{"secrets while the step runs", runs, identity.ActionUnitReadSecrets, identity.ErrJobCanceling},
		{"read while the step runs", runs, identity.ActionUnitRead, identity.ErrJobCanceling},
		{"write while the step runs", runs, identity.ActionUnitWrite, identity.ErrJobCanceling},
		{
			"a job that is gone",
			stepCancels{canceling: true, runs: true, err: identity.ErrJobNotFound},
			identity.ActionUnitEncrypt, identity.ErrJobCanceling,
		},
		{
			"a store that cannot answer",
			stepCancels{canceling: true, runs: true, err: errCancelsDown},
			identity.ActionUnitEncrypt, errCancelsDown,
		},
		{
			"a job that nobody canceled",
			stepCancels{canceling: false, runs: false, err: nil},
			identity.ActionUnitEncrypt, nil,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			next := new(allowingAuthorizer)
			rule := jobcancel.Rule{Next: next, Jobs: tc.jobs}

			err := rule.Authorize(
				t.Context(), cancelRulePrincipal("job-1"), tc.action, jobUnitObject(t, "acme", "web/prod", "unt-1"),
			)

			if reached := len(next.seen) == 1; reached != (tc.want == nil) {
				t.Fatalf("the next authorizer ran = %v, with the error %v", reached, err)
			}

			checkCancelAnswer(t, err, tc.want, tc.action)
		})
	}
}

// allowingAuthorizer is a hostile Authorizer of an embedder that allows every
// check. It keeps the principal of each check, so a case sees the marks that
// the rule cleared before it asked.
type allowingAuthorizer struct {
	seen  []identity.Principal
	scope identity.Scope
	err   error
}

// Authorize implements identity.Authorizer. It allows every check.
func (a *allowingAuthorizer) Authorize(
	_ context.Context, p identity.Principal, _ identity.Action, _ identity.Object,
) error {
	a.seen = append(a.seen, p)

	return a.err
}

// ListObjects implements identity.Authorizer. It answers the scope of the case.
func (a *allowingAuthorizer) ListObjects(
	_ context.Context, p identity.Principal, _ identity.Action,
) (identity.Scope, error) {
	a.seen = append(a.seen, p)

	if a.err != nil {
		return identity.Scope{Namespaces: nil, Collections: nil, Units: nil, Principals: nil}, a.err
	}

	return a.scope, nil
}

// AuthorizeStartupRead implements jobcancel.JobAuthorizer.
func (a *allowingAuthorizer) AuthorizeStartupRead(
	_ context.Context, p identity.Principal, _ namespace.Name,
) (string, error) {
	a.seen = append(a.seen, p)

	return testGrant, a.err
}

// JobOrganization implements jobcancel.JobAuthorizer.
func (a *allowingAuthorizer) JobOrganization(
	_ context.Context, p identity.Principal,
) (namespace.Name, string, error) {
	a.seen = append(a.seen, p)

	return "acme", testGrant, a.err
}

// DiscoveryGrantID names the grant of the case.
func (a *allowingAuthorizer) DiscoveryGrantID(
	_ context.Context, p identity.Principal, _ namespace.Name,
) (string, error) {
	a.seen = append(a.seen, p)

	return testGrant, a.err
}

// testGrant is the grant that allowingAuthorizer names.
const testGrant = "grt-1"

// startupReads are the decisions that an adapter asks the outermost authorizer for by
// their own methods. Each one returns the ID of the grant.
func startupReads() map[string]func(context.Context, jobcancel.Rule, identity.Principal) (string, error) {
	return map[string]func(context.Context, jobcancel.Rule, identity.Principal) (string, error){
		"the entitlements": func(ctx context.Context, r jobcancel.Rule, p identity.Principal) (string, error) {
			return r.AuthorizeStartupRead(ctx, p, "acme")
		},
		"the organization": func(ctx context.Context, r jobcancel.Rule, p identity.Principal) (string, error) {
			ns, id, err := r.JobOrganization(ctx, p)
			if (err == nil) != (ns == "acme") {
				return id, errors.Join(err, errWrongNamespace)
			}

			return id, err
		},
	}
}

// errWrongNamespace marks an answer with the namespace of a refusal, or the reverse.
var errWrongNamespace = errors.New("the namespace does not match the answer")

// TestRuleStartupReads proves that a job that runs gets the answer of the next rule, and
// that a canceling job gets a denial, also on a marked route. A rule that cannot read the
// job fails.
func TestRuleStartupReads(t *testing.T) {
	t.Parallel()

	for name, read := range startupReads() {
		for _, tc := range []struct {
			name string
			jobs jobcancel.Reader
			want error
		}{
			{"a job that runs", &fakeReader{canceling: false, err: nil, reads: 0}, nil},
			{"a canceling job", &fakeReader{canceling: true, err: nil, reads: 0}, identity.ErrJobCanceling},
			{
				"a job store that cannot answer", &fakeReader{canceling: false, err: errCancelsDown, reads: 0},
				errCancelsDown,
			},
			{"no port", nil, errNoPort},
		} {
			t.Run(name+"/"+tc.name, func(t *testing.T) {
				t.Parallel()

				next := new(allowingAuthorizer)
				ctx := jobcancel.WithLastWrite(t.Context())

				id, err := read(ctx, jobcancel.Rule{Next: next, Jobs: tc.jobs}, cancelRulePrincipal("job-1"))
				if allowed := tc.want == nil; allowed != (id == testGrant) || allowed != (len(next.seen) == 1) {
					t.Fatalf("grant %q with %d checks of the next authorizer and the error %v", id, len(next.seen), err)
				}

				checkStartupAnswer(t, err, tc.want)
			})
		}
	}
}

// checkStartupAnswer checks the error of a start-up read. A rule with no port fails, and
// does not deny.
func checkStartupAnswer(t *testing.T, err, want error) {
	t.Helper()

	if errors.Is(want, errNoPort) {
		if err == nil || errors.Is(err, identity.ErrDenied) {
			t.Fatalf("answer = %v, want a failure that is not a denial", err)
		}

		return
	}

	if !errors.Is(err, want) {
		t.Fatalf("answer = %v, want %v", err, want)
	}
}

// TestRuleDiscoveryGrant proves that the rule passes the question for the grant of a
// person on, and that it names no grant for a canceling job.
func TestRuleDiscoveryGrant(t *testing.T) {
	t.Parallel()

	person := cancelRulePrincipal("")
	person.Credential = ""

	for _, tc := range []struct {
		name string
		p    identity.Principal
		jobs jobcancel.Reader
		want string
		err  error
	}{
		{"a person during a cancel", person, &fakeReader{canceling: true, err: nil, reads: 0}, testGrant, nil},
		{"a canceling job", cancelRulePrincipal("job-1"), &fakeReader{canceling: true, err: nil, reads: 0}, "", nil},
		{
			"a job store that cannot answer", cancelRulePrincipal("job-1"),
			&fakeReader{canceling: false, err: errCancelsDown, reads: 0}, "", errCancelsDown,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			rule := jobcancel.Rule{Next: new(allowingAuthorizer), Jobs: tc.jobs}

			id, err := identity.DiscoveryGrantOf(t.Context(), rule, tc.p, "acme")
			if id != tc.want || !errors.Is(err, tc.err) {
				t.Fatalf("DiscoveryGrantOf = %q, %v, want %q, %v", id, err, tc.want, tc.err)
			}
		})
	}
}

// jobUnitObject returns the reference of a unit with the stable ID id.
func jobUnitObject(t *testing.T, ns namespace.Name, name, id string) identity.Object {
	t.Helper()

	obj, err := identity.UnitObject("pulumi", ns, name)
	if err != nil {
		t.Fatalf("unit %s/%s of pulumi: %v", ns, name, err)
	}

	return obj.WithUnitID(id)
}
