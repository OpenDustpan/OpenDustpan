// Package refusaltest holds the table of the refusals of a job start. The test
// of each route that starts a job runs it, so that one refusal gives the same
// audit entry whatever the route.
package refusaltest

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/api/refusal"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/profile"
	"opendustpan.org/opendustpan/pkg/runner"
)

// secret is a text in each error of the table. No entry may hold it.
const secret = "hunter2"

// errServer is a failure of the server.
var errServer = errors.New("the database is down")

// startCase is one error of the job service. reason is the reason of its one
// denied entry, or empty when the route writes none.
type startCase struct {
	name   string
	err    error
	reason string
	action identity.Action
	object identity.Object
}

// startCases returns the table for a start on unit.
func startCases(unit identity.Object) []startCase {
	const plan = identity.ActionUnitRunPlan

	ns := identity.NamespaceObject(unit.Namespace())
	use := job.ActionNamespaceUseGitHostConnection
	gates := &job.GateError{Gates: []job.EnforcedGate{{Scope: "s", ID: "no-plans", Point: "p"}}}

	return append(append(append([]startCase{
		{"a denied action", &job.DeniedError{Action: use, Object: ns, Err: nil}, refusal.ReasonPolicy, use, ns},
		{
			"a denied action on another namespace",
			&job.DeniedError{Action: use, Object: identity.NamespaceObject("elsewhere"), Err: nil},
			refusal.ReasonPolicy, plan, unit,
		},
		{
			"an access limit", fmt.Errorf("%w: %w", identity.ErrDenied, &gate.RefusalError{
				Err: gate.ErrLimited, Record: "gdr-1", Messages: []string{secret}, Job: nil,
			}), refusal.ReasonPolicy + " with gate.limited, decision record gdr-1", plan, unit,
		},
		{"a denial with no action", identity.ErrDenied, refusal.ReasonPolicy, plan, unit},
		{
			"a denial that wraps a gate", fmt.Errorf("%w: %w", gates, identity.ErrDenied),
			refusal.ReasonPolicy, plan, unit,
		},
		{
			"a denial that wraps a missing part", fmt.Errorf("%w: %w", job.ErrNoSource, identity.ErrDenied),
			refusal.ReasonPolicy, plan, unit,
		},
		{
			"withheld secrets",
			job.ErrSecretsWithheld,
			"the code is not a protected branch of the repository of the unit, and a profile covers the unit",
			plan,
			unit,
		},
		{"a secret variable", profile.ErrSecretVariable, "a job cannot open a profile of the unit", plan, unit},
		{"an unfinished expression", profile.ErrUnfinished, "", "", unit},
		{
			"an unfinished expression in an import",
			fmt.Errorf("%w: %w", profile.ErrReference, profile.ErrUnfinished), "", "", unit,
		},
	}, startCasesMore(unit)...), startCasesEnd(unit)...), sourceStartCases(unit)...)
}

// startCasesMore covers the refusals of the job gates and the runner of a start.
func startCasesMore(unit identity.Object) []startCase {
	const plan = identity.ActionUnitRunPlan

	gates := &job.GateError{Gates: []job.EnforcedGate{{Scope: "s", ID: "no-plans", Point: "p"}}}

	return []startCase{
		{"attachment authority", profile.ErrAttachmentAuthority, "a job cannot open a profile of the unit", plan, unit},
		{"a policy", job.ErrPolicyDenied, "policy denied the job", plan, unit},
		{"an agent mode", job.ErrAgentDenied, "an agent cannot do this", plan, unit},
		{"a freeze", job.ErrFrozen, "a change freeze is active", plan, unit},
		{"a limit", job.ErrLimit, "too many open jobs", plan, unit},
		{
			"an enforced profile gate",
			&job.GateError{
				Gates: []job.EnforcedGate{{Scope: "unit/acme/opentofu/net", ID: "no-opens", Point: "profile.open"}},
			},
			"an enforced gate covers the unit: no-opens",
			plan,
			unit,
		},
		{
			"an unreadable gate",
			fmt.Errorf("%w: unreadable", job.ErrGateEnforced),
			"an enforced gate covers the unit",
			plan,
			unit,
		},
		{"an enforced gate", gates, "an enforced gate covers the unit: no-plans", plan, unit},
		{"a gate that names no ID", job.ErrGateEnforced, "an enforced gate covers the unit", plan, unit},
		{"no runner pool", runner.ErrPoolRequired, "runner.pool-required", plan, unit},
		{"an unsupported job", job.ErrUnsupported, "the server cannot start this job", plan, unit},
		{
			"no code for the runner", job.ErrNoSource,
			"the server cannot give the code of the job to a runner", plan, unit,
		},
		{
			"no check of the resource claim", job.ErrNoResourceClaim,
			"the server cannot check the claim on the resources of the job", plan, unit,
		},
		{
			"two missing parts", fmt.Errorf("%w; %w", job.ErrNoSource, job.ErrNoResourceClaim),
			"the server cannot give the code of the job to a runner; " +
				"the server cannot check the claim on the resources of the job", plan, unit,
		},
		{"no freeze store", job.ErrNoFreezeStore, "the server cannot read the freezes", plan, unit},
	}
}

// startCasesEnd covers the refusals of the service for a start that reaches it.
func startCasesEnd(unit identity.Object) []startCase {
	const plan = identity.ActionUnitRunPlan

	ns := identity.NamespaceObject(unit.Namespace())
	use := job.ActionNamespaceUseGitHostConnection

	return []startCase{
		{
			"approval defaults that no job enforces", gate.ErrUnavailable,
			"the approval defaults need more than a job enforces", plan, unit,
		},
		{
			"a limit of an apply", &job.StartRefusalError{
				Action: identity.ActionUnitRunApply, Object: unit, Err: job.ErrLimit,
			}, "too many open jobs", identity.ActionUnitRunApply, unit,
		},
		{"a refusal that the service recorded", &job.DenialRecordedError{Err: job.ErrFrozen}, "", "", unit},
		{
			"a denial that the service recorded",
			&job.DenialRecordedError{Err: &job.DeniedError{Action: use, Object: ns, Err: nil}}, "", "", unit,
		},
		{"a request that is not valid", job.ErrInvalid, "", "", unit},
		{"a failure of the server", errServer, "", "", unit},
	}
}

// sourceStartCases covers refusals while resolving the code of the job.
func sourceStartCases(unit identity.Object) []startCase {
	const plan = identity.ActionUnitRunPlan

	return []startCase{
		{
			"a source filter that cannot be read", job.ErrSourceFilterUnavailable,
			"the server cannot read the source filter", plan, unit,
		},
		{
			"a ref that does not exist", &job.RefNotFoundError{Repository: secret, Ref: secret},
			"the connection does not find the ref, the commit or the repository", plan, unit,
		},
		{
			"a Git host that does not answer", &job.SourceUnavailableError{After: time.Minute},
			"the Git host did not give the commit", plan, unit,
		},
		{
			"a source that is not available", job.ErrSourceUnavailable,
			"the Git host did not give the commit", plan, unit,
		},
		{
			"too many starts with no job", &job.SourceLimitError{After: time.Minute},
			"too many starts asked the Git host and made no job", plan, unit,
		},
	}
}

// RunStart starts a job on unit one time for each error of the table. start
// makes the job service return err, sends the request and returns the denied
// audit entries that the route wrote.
func RunStart(t *testing.T, unit identity.Object, start func(t *testing.T, err error) []audit.Entry) {
	t.Helper()

	cases := startCases(unit)
	for i := range cases {
		tc := &cases[i]

		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got := start(t, fmt.Errorf("start: %w: %s", tc.err, secret))

			if tc.reason == "" {
				if len(got) != 0 {
					t.Fatalf("entries = %+v, want none", got)
				}

				return
			}

			if len(got) != 1 {
				t.Fatalf("entries = %+v, want one", got)
			}

			checkStartEntry(t, &got[0], tc)
		})
	}
}

func checkStartEntry(t *testing.T, e *audit.Entry, tc *startCase) {
	t.Helper()

	if e.Action != string(tc.action) || e.Object != tc.object.String() || e.Namespace != tc.object.Namespace() ||
		e.ObjectID != tc.object.UnitID() || e.Outcome != audit.OutcomeDenied {
		t.Errorf("entry = %+v, want a denied %s on %s", e, tc.action, tc.object)
	}

	if !strings.HasPrefix(e.Reason, tc.reason+" on POST ") || strings.Contains(e.Reason, secret) {
		t.Errorf("reason = %q, want %q and no text of the error", e.Reason, tc.reason)
	}
}
