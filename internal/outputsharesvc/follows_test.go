package outputsharesvc_test

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/jobclaim"
	"opendustpan.org/opendustpan/internal/outputsharesvc"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/outputshare"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/trigger"
	"opendustpan.org/opendustpan/pkg/trigger/triggertest"
)

type followsRead struct {
	*jobReadFixture
	principal.RecordStore
	identity.Authorizer

	lookups   int
	binding   *triggerReads
	service   principal.Principal
	lookupErr error
	grantErr  error
	deny      identity.Action
	actions   []identity.Action
}

func (f *followsRead) GetPrincipal(_ context.Context, id string) (principal.Principal, error) {
	f.lookups++
	if id != f.jobs.current.StartedByID {
		return principal.Principal{}, errStoreDown
	}
	return f.service, f.lookupErr
}

func (*followsRead) Saver(context.Context, string) (trigger.SaverRecord, error) {
	panic("automatic read consulted saver")
}

func (f *followsRead) Authorize(_ context.Context, p identity.Principal, a identity.Action, u identity.Object) error {
	f.actions = append(f.actions, a)
	if p.Subject != f.service.Subject || p.Kind != identity.KindService || p.Credential != identity.CredentialServer ||
		p.Admin || p.TemporaryAdministrator || u != producerAcme().Unit || a == f.deny {
		return identity.ErrDenied
	}
	return f.grantErr
}

func newFollowsRead(t *testing.T) *followsRead {
	t.Helper()
	f := new(followsRead)
	f.jobReadFixture, f.binding = newTriggerRead(t)
	p, err := triggertest.NewDoubles().GetPrincipal(t.Context(), "prn-ci")
	if err != nil {
		t.Fatal(err)
	}
	f.service = p
	f.binding.current.RunAsID = p.ID
	j := &f.jobs.current
	j.Source, j.StartedByID, j.StartedBy = job.SourceTrigger, p.ID, p.Subject
	j.Spec.Operation = job.OperationPlan
	j.Phases = make([]job.Phase, 1)
	j.Phases[0].Kind, j.Phases[0].Operation = job.PhasePlan, "op-1"
	f.request.Caller.Subject, f.request.Caller.Kind = p.Subject, identity.KindService
	check, err := trigger.NewOutputReadCheck(f.binding, f, f)
	if err != nil {
		t.Fatal(err)
	}
	*f.reads = *f.reads.WithTriggers(check, f)
	return f
}

func (f *followsRead) corruptRule(t *testing.T, change func(*outputshare.Rule)) {
	t.Helper()
	var consumer outputshare.Placement
	consumer.Unit = f.jobs.current.Spec.Unit
	found, err := f.rules.Find(t.Context(), f.request.Producer, consumer)
	if err != nil {
		t.Fatal(err)
	}
	rule := found[0]
	change(&rule)
	f.rules.override = &rule
}

// otherToolUnit returns a unit of another tool than the producer of the fixture.
func otherToolUnit(t *testing.T) identity.Object {
	t.Helper()
	o, err := identity.UnitObject("pulumi", "acme", "web/prod")
	if err != nil {
		t.Fatal(err)
	}
	return o
}

func TestFollowsAuthority(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		change func(*followsRead)
	}{
		{"authorizer down", func(f *followsRead) { f.grantErr = errStoreDown }},
		{"starter missing", func(f *followsRead) { f.jobs.current.StartedByID = "" }},
		{"binding namespace", func(f *followsRead) { f.binding.current.Source.Namespace = "other" }},
		{"rule producer", func(f *followsRead) {
			f.corruptRule(t, func(r *outputshare.Rule) { r.Producer = r.Producer.WithUnitID("ws-2") })
		}},
		{"rule tool", func(f *followsRead) {
			f.corruptRule(t, func(r *outputshare.Rule) { r.Producer = otherToolUnit(t).WithUnitID("ws-1") })
		}},
		{"rule consumer", func(f *followsRead) { f.corruptRule(t, func(r *outputshare.Rule) { r.Consumer.ID = "stk-3" }) }},
		{"rule namespace", func(f *followsRead) { f.corruptRule(t, func(r *outputshare.Rule) { r.Consumer.Namespace = "other" }) }},
		{"disabled", func(f *followsRead) { f.binding.current.Enabled = false }},
		{"rebound", func(f *followsRead) { f.binding.current.RunAsID = "prn-other" }},
		{"legacy", func(f *followsRead) { f.binding.current.RunAsID = "" }},
		{"trigger ID", func(f *followsRead) { f.binding.current.ID = "trg-2" }},
		{"consumer", func(f *followsRead) { f.binding.current.Unit.ID = "stk-3" }},
		{"source", func(f *followsRead) { f.binding.current.Source.ID = "ws-2" }},
		{"source tool", func(f *followsRead) { f.binding.current.Source.Tool = "pulumi" }},
		{"trigger store", func(f *followsRead) { f.binding.getErr = errStoreDown }},
		{"record store", func(f *followsRead) { f.lookupErr = errStoreDown }},
		{"record namespace", func(f *followsRead) { f.service.Namespace = "other" }},
		{"record ID", func(f *followsRead) { f.service.ID = "prn-other" }},
		{"subject", func(f *followsRead) { f.jobs.current.StartedBy, f.request.Caller.Subject = "other", "other" }},
		{"suspended", func(f *followsRead) { f.service.DisabledAt = f.clock.Now() }},
		{"person", func(f *followsRead) { f.service.Kind = principal.KindPerson }},
		{"caller kind", func(f *followsRead) { f.request.Caller.Kind = identity.KindPerson }},
		{"operation", func(f *followsRead) { f.jobs.current.Phases[0].Operation = "" }},
		{"phase", func(f *followsRead) { f.jobs.current.Current = -1 }},
		{"phase past the end", func(f *followsRead) { f.jobs.current.Current = 1 }},
		{"apply phase", func(f *followsRead) { f.jobs.current.Phases[0].Kind = job.PhaseApply }},
		{"apply job", func(f *followsRead) { f.jobs.current.Spec.Operation = job.OperationApply }},
		{"agent", func(f *followsRead) { f.jobs.current.Agent = "agent-1" }},
		{"agent mode", func(f *followsRead) { f.jobs.current.AgentMode = "ask" }},
		{"no reference", func(f *followsRead) { f.jobs.current.Trigger = nil }},
		{"manual source", func(f *followsRead) { f.jobs.current.Source = job.SourceAPI }},
		{"schedule trigger", func(f *followsRead) { f.binding.current.Kind = trigger.KindSchedule }},
		{"rule store", func(f *followsRead) { f.rules.err = errStoreDown }},
		{"reference", func(f *followsRead) { f.jobs.current.Trigger.ID = "\n" }},
		{"outputs", func(f *followsRead) { f.deny = identity.ActionUnitReadOutputs }},
		{"secrets", func(f *followsRead) { f.deny = identity.ActionUnitReadSecrets }},
		{"producer missing", func(f *followsRead) { delete(f.units.units, "ws-1") }},
		{"consumer missing", func(f *followsRead) { delete(f.units.units, "stk-2") }},
		{"sharing withdrawn", func(f *followsRead) { f.rules.missing = true }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newFollowsRead(t)
			f.request.Secrets = true
			verify := func() error { return f.reads.CheckFollowsAuthority(t.Context(), &f.jobs.current, &f.request) }
			if err := verify(); err != nil ||
				!slices.Equal(
					f.actions,
					[]identity.Action{identity.ActionUnitReadOutputs, identity.ActionUnitReadSecrets},
				) ||
				f.rules.calls != 1 {
				t.Fatalf("before change: %v, grants %v, rules %d", err, f.actions, f.rules.calls)
			}
			tc.change(f)
			if err := verify(); !errors.Is(err, identity.ErrDenied) {
				t.Fatalf("after change: %v", err)
			}
		})
	}
}

// TestFollowsAuthorityWithSeveralRules proves that one good rule is enough, in each
// position, and that bad rules together are not.
func TestFollowsAuthorityWithSeveralRules(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		rules string
		want  error
	}{
		{"good first", "gtp", nil},
		{"good last", "tpg", nil},
		{"only bad", "tp", identity.ErrDenied},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newFollowsRead(t)
			var consumer outputshare.Placement
			consumer.Unit = f.jobs.current.Spec.Unit
			found, err := f.rules.Find(t.Context(), f.request.Producer, consumer)
			if err != nil {
				t.Fatal(err)
			}
			for _, kind := range tc.rules {
				rule := found[0]
				rule.ID = outputshare.ID("rule-" + string(kind))
				switch kind {
				case 't':
					rule.Producer = otherToolUnit(t).WithUnitID("ws-1")
				case 'p':
					rule.Producer = rule.Producer.WithUnitID("ws-2")
				default:
					// The rule stays good.
				}
				f.rules.all = append(f.rules.all, rule)
			}
			err = f.reads.CheckFollowsAuthority(t.Context(), &f.jobs.current, &f.request)
			if !errors.Is(err, tc.want) {
				t.Fatalf("CheckFollowsAuthority = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestFollowsRestoredRead(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		deny  identity.Action
		rules int
		class string
	}{
		{"matching rows", "", 1, classStart},
		{"revoked", identity.ActionUnitReadOutputs, 0, classGrant},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newFollowsRead(t)
			f.deny = tc.deny
			source := new(recordingSource)
			reader, err := outputsharesvc.NewReader(
				outputsharesvc.ReaderConfig{
					States:  f.states,
					Checker: f.checker,
					Sources: map[string]outputshare.Outputs{"opentofu": source},
				},
			)
			if err != nil {
				t.Fatal(err)
			}
			got, err := reader.Read(f.claimContext(t.Context(), t), f.request.Caller, f.request.Producer.Unit)
			wantHiddenGrant(t, err)
			if got.StateID != "" ||
				got.Outputs != nil ||
				got.UpdateRunning {
				t.Fatalf("read: %+v, %v", got, err)
			}
			if f.lookups == 0 || source.reads != 0 || f.states.calls != 0 || f.rules.calls != tc.rules ||
				!slices.Equal(f.actions, []identity.Action{identity.ActionUnitReadOutputs}) ||
				len(f.audit.entries) != 1 {
				t.Fatalf(
					"outputs %d states %d rules %d actions %v entries %d",
					source.reads,
					f.states.calls,
					f.rules.calls,
					f.actions,
					len(f.audit.entries),
				)
			}
			f.wantGrantAudit(t, tc.class)
		})
	}
}

// TestFollowsRefusalClass checks that the audit entry tells an operator why the
// check of an automatic read failed, and that it names no principal.
func TestFollowsRefusalClass(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		change func(*followsRead)
		class  string
	}{
		{"current rows", func(*followsRead) {}, classStart},
		{"job shape", func(f *followsRead) { f.jobs.current.Current = -1 }, classStart},
		{"no sharing rule", func(f *followsRead) { f.rules.missing = true }, classStart},
		{"trigger gone", func(f *followsRead) { f.binding.getErr = trigger.ErrNotFound }, classTriggerGone},
		{"trigger disabled", func(f *followsRead) { f.binding.current.Enabled = false }, classRunAs},
		{"service suspended", func(f *followsRead) { f.service.DisabledAt = f.clock.Now() }, classRunAs},
		{"service gone", func(f *followsRead) { f.lookupErr = principal.ErrNotFound }, classRunAs},
		{"grant", func(f *followsRead) { f.deny = identity.ActionUnitReadOutputs }, classGrant},
		{"trigger store", func(f *followsRead) { f.binding.getErr = errStoreDown }, classStore},
		{"record store", func(f *followsRead) { f.lookupErr = errStoreDown }, classStore},
		{"authorizer", func(f *followsRead) { f.grantErr = errStoreDown }, classStore},
		{"rule store", func(f *followsRead) { f.rules.err = errStoreDown }, classStore},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newFollowsRead(t)
			tc.change(f)
			_, err := f.checker.CheckRead(f.claimContext(t.Context(), t), &f.request)
			wantHiddenGrant(t, err)
			if len(f.audit.entries) != 1 {
				t.Fatalf("entries %d, want 1", len(f.audit.entries))
			}
			f.wantGrantAudit(t, tc.class)
		})
	}
}

func TestFollowsSecretRefusal(t *testing.T) {
	t.Parallel()
	f := newFollowsRead(t)
	f.request.Secrets = true
	f.deny = identity.ActionUnitReadSecrets
	dec, err := f.checker.CheckRead(f.claimContext(t.Context(), t), &f.request)
	wantHiddenGrant(t, err)
	var empty outputshare.Decision
	if !reflect.DeepEqual(dec, empty) {
		t.Fatalf("decision %+v error %v", dec, err)
	}
	if f.states.calls != 0 || f.rules.calls != 0 ||
		!slices.Equal(f.actions, []identity.Action{identity.ActionUnitReadOutputs, identity.ActionUnitReadSecrets}) ||
		len(f.audit.entries) != 1 {
		t.Fatalf(
			"states %d rules %d actions %v entries %d",
			f.states.calls,
			f.rules.calls,
			f.actions,
			len(f.audit.entries),
		)
	}
	f.wantGrantAudit(t, classGrant)
}

func wantHiddenGrant(t *testing.T, err error) {
	t.Helper()
	wantDenial(t, err, outputshare.CheckGrant, outputshare.ErrUnknownProducer)
	denial, ok := errors.AsType[*outputshare.DeniedError](err)
	if !ok || !denial.IsHidden() {
		t.Fatalf("expected hidden grant denial, got %v", err)
	}
}

func (f *followsRead) wantGrantAudit(t *testing.T, class string) {
	t.Helper()
	e := f.audit.entries[0]
	if e.Namespace != "acme" || e.JobID != "job-1" || e.ObjectID != "ws-1" || e.Outcome != audit.OutcomeDenied ||
		e.Version != "" ||
		e.Subject != f.service.Subject ||
		e.Reason != "read of outputs denied by the check "+outputshare.CheckGrant+" for stk-2: "+class {
		t.Fatalf("entry: %+v", e)
	}
}

func TestFollowsStaleCaller(t *testing.T) {
	t.Parallel()
	for _, change := range []func(*followsRead){
		func(f *followsRead) { f.request.Caller.TokenExpiresAt = f.clock.Now() },
		func(f *followsRead) { f.request.Caller.Subject = "other" },
		func(f *followsRead) { f.jobs.current.ID = "job-2" },
		func(f *followsRead) { f.jobs.current.State = job.StateCanceled },
	} {
		f := newFollowsRead(t)
		change(f)
		var empty outputshare.Decision
		dec, err := f.checker.CheckRead(f.claimContext(t.Context(), t), &f.request)
		wantDenial(t, err, outputshare.CheckCaller, outputshare.ErrUnknownProducer)
		if !reflect.DeepEqual(dec, empty) || len(f.actions) != 0 || f.rules.calls != 0 || f.states.calls != 0 {
			t.Fatalf("decision %+v grants %v rules %d states %d", dec, f.actions, f.rules.calls, f.states.calls)
		}
		wantJobRefusal(
			t,
			f.jobReadFixture,
			jobRefusalWant{scope: "acme", path: "acme", unitID: "ws-1", check: outputshare.CheckCaller},
		)
	}
}

func (f *jobReadFixture) claimContext(ctx context.Context, t *testing.T) context.Context {
	t.Helper()
	ctx, release := jobclaim.Capture(jobclaim.WithRequest(ctx), []identity.Action{identity.ActionUnitReadOutputs})
	t.Cleanup(release)
	jobclaim.Bind(ctx, f.verifyClaim)
	return ctx
}

func (f *jobReadFixture) verifyClaim(_ context.Context, caller identity.Principal, consumer *job.Job) error {
	if caller != f.request.Caller || !reflect.DeepEqual(consumer, &f.jobs.current) {
		return jobclaim.ErrChanged
	}
	return nil
}

var errClaimDriver = errors.New("claim-driver-canary")

type claimRefusalCase struct {
	name  string
	err   error
	class string
}

func TestFollowsClaimRefusal(t *testing.T) {
	t.Parallel()
	for _, tc := range []claimRefusalCase{
		{"missing", nil, classStart},
		{"unbound", nil, classStart},
		{"closed", nil, classStart},
		{"closed during check", nil, classStart},
		{"changed", jobclaim.ErrChanged, classStart},
		{"unavailable", jobclaim.ErrUnavailable, classStore},
		{"driver", errClaimDriver, classStore},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tc.run(t)
		})
	}
}

func (tc claimRefusalCase) run(t *testing.T) {
	t.Helper()
	f := newFollowsRead(t)
	ctx := jobclaim.WithRequest(t.Context())
	if tc.name == "missing" {
		f.wantClaimRefusal(ctx, t, tc.class)
		return
	}
	ctx, release := jobclaim.Capture(ctx, []identity.Action{identity.ActionUnitReadOutputs})
	defer release()
	if tc.name == "unbound" {
		f.wantClaimRefusal(ctx, t, tc.class)
		return
	}
	jobclaim.Bind(ctx, func(checkCtx context.Context, caller identity.Principal, consumer *job.Job) error {
		if f.verifyClaim(checkCtx, caller, consumer) != nil {
			t.Fatal("wrong caller or consumer")
		}
		if tc.name == "closed during check" {
			release()
		}
		return tc.err
	})
	if tc.name == "closed" {
		release()
	}
	f.wantClaimRefusal(ctx, t, tc.class)
}

func (f *followsRead) wantClaimRefusal(ctx context.Context, t *testing.T, class string) {
	t.Helper()
	source := new(recordingSource)
	reader, err := outputsharesvc.NewReader(outputsharesvc.ReaderConfig{
		States: f.states, Checker: f.checker, Sources: map[string]outputshare.Outputs{"opentofu": source},
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := reader.Read(ctx, f.request.Caller, f.request.Producer.Unit)
	wantHiddenGrant(t, err)
	var empty outputsharesvc.Result
	if !reflect.DeepEqual(got, empty) || f.binding.gets != 0 || f.lookups != 0 || len(f.actions) != 0 ||
		f.rules.calls != 0 || f.states.calls != 0 || source.reads != 0 {
		t.Fatal("claim refusal returned data or consulted a protected dependency")
	}
	f.wantClaimError(t, err, class)
	if len(f.audit.entries) != 1 {
		t.Fatalf("audit entries %d, want 1", len(f.audit.entries))
	}
	f.wantGrantAudit(t, class)
	f.wantClaimAudit(t)
	logs := f.logs.String()
	if strings.Contains(logs, "check of the claim of a job could not complete") != (class == classStore) ||
		strings.Contains(logs, errClaimDriver.Error()) {
		t.Fatalf("the log must name an outage only, without driver text: %q", logs)
	}
}

func (f *followsRead) wantClaimError(t *testing.T, err error, class string) {
	t.Helper()
	denial, ok := errors.AsType[*outputshare.DeniedError](err)
	if !ok || errors.Is(err, errClaimDriver) ||
		denial.Consumer != f.jobs.current.Spec.Unit || denial.Producer != f.request.Producer.Unit ||
		denial.Err == nil || denial.Err.Error() != identity.ErrDenied.Error()+": "+class ||
		err.Error() != "check the job read of outputs: read of the outputs of opentofu:acme/prod "+
			"by a job of pulumi:acme/project/test denied by the grant check" {
		t.Fatal("unexpected claim refusal")
	}
}

func (f *followsRead) wantClaimAudit(t *testing.T) {
	t.Helper()
	e := f.audit.entries[0]
	if strings.Contains(fmt.Sprintf("%+v", e), errClaimDriver.Error()) {
		t.Fatal("claim driver error escaped")
	}
	if e.Changes != nil || e.Object != f.request.Producer.Unit.String() ||
		e.Action != string(identity.ActionUnitReadOutputs) || e.PrincipalKind != string(f.request.Caller.Kind) ||
		e.TokenID != f.request.Caller.TokenID || !e.At.Equal(f.clock.Now()) {
		t.Fatal("unexpected claim audit fields")
	}
}
