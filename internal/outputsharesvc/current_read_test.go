package outputsharesvc_test

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"testing"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/outputshare"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/trigger"
)

type readAuthorityStore struct {
	access.Store
	access.PrincipalNamespaces
	principal.RecordStore

	service    principal.Principal
	grant      access.Grant
	role       access.Role
	trace      string
	afterGrant func()
	readErr    error
}

func (s *readAuthorityStore) GetPrincipal(_ context.Context, id string) (principal.Principal, error) {
	s.trace += " " + id
	return s.service, s.readErr
}

func (s *readAuthorityStore) SubjectsOf(_ context.Context, subject string) ([]access.Subject, error) {
	s.trace += " subjects"
	if subject != s.service.Subject {
		return nil, nil
	}
	return []access.Subject{s.grant.Subject}, nil
}

// EnabledSubjectsOf serves the checks that read the callers again.
func (s *readAuthorityStore) EnabledSubjectsOf(ctx context.Context, subject string) ([]access.Subject, error) {
	return s.SubjectsOf(ctx, subject)
}

func (s *readAuthorityStore) GrantsOn(
	_ context.Context,
	subjects []access.Subject,
	objects []identity.Object,
) ([]access.Grant, error) {
	s.trace += " grant"
	if !slices.Contains(subjects, s.grant.Subject) || !slices.Contains(objects, s.grant.Object) {
		return nil, nil
	}
	return []access.Grant{s.grant}, nil
}

func (s *readAuthorityStore) GetRoles(_ context.Context, ids []string) ([]access.Role, error) {
	s.trace += " role"
	if !slices.Contains(ids, s.role.ID) {
		return nil, nil
	}
	if s.afterGrant != nil {
		s.afterGrant()
	}
	return []access.Role{s.role}, nil
}

func (s *readAuthorityStore) warm(t *testing.T, f *followsRead, revoke identity.Action) context.Context {
	t.Helper()
	s.service = f.service
	s.role.ID = "role-outputs"
	s.role.Actions = []identity.Action{identity.ActionUnitReadOutputs, identity.ActionUnitReadSecrets}
	s.grant.ID, s.grant.Role, s.grant.Object = "grant-outputs", s.role.ID, f.request.Producer.Unit
	s.grant.Subject = access.Subject{Kind: access.SubjectPrincipal, ID: s.service.ID}
	auth, err := access.NewAuthorizer(access.AuthorizerConfig{
		Store: s, Callers: s, Collections: nil, Units: nil, Principals: s, Now: f.clock.Now,
	})
	if err != nil {
		t.Fatal(err)
	}
	check, err := trigger.NewOutputReadCheck(f.binding, f, auth)
	if err != nil {
		t.Fatal(err)
	}
	*f.reads = *f.reads.WithTriggers(check, s)
	ctx := access.WithRequestCache(t.Context())
	var actor identity.Principal
	actor.Subject, actor.DisplayName = s.service.Subject, s.service.DisplayName
	actor.Kind, actor.Credential = identity.KindService, identity.CredentialServer
	actions := s.role.Actions
	for _, a := range actions {
		if err = auth.Authorize(ctx, actor, a, s.grant.Object); err != nil {
			t.Fatal(err)
		}
	}
	// Keep the cached slice intact and prove that the old role still allows both actions.
	s.role.Actions = slices.DeleteFunc(slices.Clone(actions), func(a identity.Action) bool { return a == revoke })
	s.trace = ""
	for _, a := range actions {
		if err = auth.Authorize(ctx, actor, a, s.grant.Object); err != nil {
			t.Fatal(err)
		}
	}
	if s.trace != " grant prn-ci grant prn-ci" {
		t.Fatalf("warm reads %q", s.trace)
	}
	s.trace = ""
	return ctx
}

type currentReadCase struct {
	name   string
	revoke identity.Action
	change func(*readAuthorityStore)
	cause  error
	class  string
	trace  string
}

// Each grant reads the principal to confine it to its namespace. The
// standalone reads before and after the grants must use the same ID.
const (
	outputReadGrant  = " prn-ci subjects grant prn-ci role"
	bothReadGrants   = outputReadGrant + " subjects grant prn-ci role"
	serviceRechecked = bothReadGrants + " prn-ci"
)

func TestFollowsCurrentRead(t *testing.T) {
	t.Parallel()
	for _, tc := range []currentReadCase{
		{"current", "", nil, nil, classStart, serviceRechecked},
		{"display", "", func(s *readAuthorityStore) { s.service.DisplayName = "New label" }, nil, classStart, serviceRechecked},
		{"withdrawn", "", nil, trigger.ErrReadGrant, classGrant, " prn-ci subjects grant"},
		{"outputs", identity.ActionUnitReadOutputs, nil, trigger.ErrReadGrant, classGrant, outputReadGrant},
		{"secrets", identity.ActionUnitReadSecrets, nil, trigger.ErrReadGrant, classGrant, bothReadGrants},
		{"subject", "", func(s *readAuthorityStore) { s.service.Subject = "CI-plan" }, trigger.ErrRunAs, classRunAs, serviceRechecked},
		{"id", "", func(s *readAuthorityStore) { s.service.ID = "prn-other" }, trigger.ErrRunAs, classRunAs, serviceRechecked},
		{"namespace", "", func(s *readAuthorityStore) { s.service.Namespace = "other" }, trigger.ErrRunAs, classRunAs, serviceRechecked},
		{"disabled", "", func(s *readAuthorityStore) { s.service.DisabledAt = s.service.UpdatedAt }, trigger.ErrRunAs, classRunAs, serviceRechecked},
		{"kind", "", func(s *readAuthorityStore) { s.service.Kind = principal.KindPerson }, trigger.ErrRunAs, classRunAs, serviceRechecked},
		{"malformed", "", func(s *readAuthorityStore) { s.service.DisplayName = "canary\nlabel" }, trigger.ErrRunAs, classRunAs, serviceRechecked},
		{"gone", "", func(s *readAuthorityStore) { s.readErr = principal.ErrNotFound }, trigger.ErrRunAs, classRunAs, serviceRechecked},
		{"store", "", func(s *readAuthorityStore) { s.readErr = errStoreDown }, errStoreDown, classStore, serviceRechecked},
	} {
		for _, layer := range []string{"authority", "checker"} {
			t.Run(tc.name+"/"+layer, func(t *testing.T) {
				t.Parallel()
				tc.run(t, layer)
			})
		}
	}
}

func (tc currentReadCase) run(t *testing.T, layer string) {
	t.Helper()
	f := newFollowsRead(t)
	f.request.Secrets = true
	s := new(readAuthorityStore)
	ctx := s.warm(t, f, tc.revoke)
	if tc.name == "withdrawn" {
		s.grant.Object = identity.Object{}
	}
	if tc.change != nil {
		// Change the row during the last role lookup, after grant confinement.
		s.afterGrant = func() {
			if s.trace == bothReadGrants {
				tc.change(s)
			}
		}
	}
	if layer == "authority" {
		err := f.reads.CheckFollowsAuthority(ctx, &f.jobs.current, &f.request)
		if !errors.Is(err, tc.cause) || errors.Is(err, identity.ErrDenied) != (tc.cause != nil) ||
			len(f.audit.entries) != 0 {
			t.Fatalf("authority %v, audits %d", err, len(f.audit.entries))
		}
	} else {
		tc.checkRefusal(ctx, t, f)
	}
	rules := 0
	if tc.cause == nil {
		rules = 1
	}
	if s.trace != tc.trace || f.rules.calls != rules || f.states.calls != 0 {
		t.Fatalf("reads %q, rules %d, states %d", s.trace, f.rules.calls, f.states.calls)
	}
}

func (tc currentReadCase) checkRefusal(ctx context.Context, t *testing.T, f *followsRead) {
	t.Helper()
	dec, err := f.checker.CheckRead(f.claimContext(ctx, t), &f.request)
	wantHiddenGrant(t, err)
	if err.Error() != "read of the outputs of opentofu:acme/prod by a job of pulumi:acme/project/test denied by the grant check" {
		t.Fatalf("unexpected refusal: %v", err)
	}
	var empty outputshare.Decision
	denied, ok := errors.AsType[*outputshare.DeniedError](err)
	if !reflect.DeepEqual(dec, empty) || !ok || denied.Producer != f.request.Producer.Unit ||
		denied.Consumer != f.jobs.current.Spec.Unit ||
		denied.Err == nil ||
		denied.Err.Error() != identity.ErrDenied.Error()+": "+tc.class ||
		len(f.audit.entries) != 1 {
		t.Fatalf("decision %+v, denial %v, audits %d", dec, err, len(f.audit.entries))
	}
	tc.checkAudit(t, f)
}

func (tc currentReadCase) checkAudit(t *testing.T, f *followsRead) {
	t.Helper()
	f.wantGrantAudit(t, tc.class)
	e := f.audit.entries[0]
	if e.Action != string(identity.ActionUnitReadOutputs) || e.Object != f.request.Producer.Unit.String() ||
		e.TokenID != f.request.Caller.TokenID || e.PrincipalKind != string(identity.KindService) || !e.At.Equal(f.clock.Now()) {
		t.Fatal("wrong audit scope")
	}
}

type starterLookups struct {
	trigger.Store
	principal.RecordStore

	triggers int
	services int
}

func (s *starterLookups) Get(ctx context.Context, ns namespace.Name, id trigger.ID) (trigger.Trigger, error) {
	s.triggers++
	return s.Store.Get(ctx, ns, id)
}

func (s *starterLookups) GetPrincipal(ctx context.Context, id string) (principal.Principal, error) {
	s.services++
	return s.RecordStore.GetPrincipal(ctx, id)
}

func TestFollowsStarterBeforeTrigger(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                              string
		class                             string
		triggers, services, grants, rules int
	}{
		{"current", classStart, 1, 2, 1, 1},
		{"malformed ID", classRunAs, 0, 0, 0, 0},
		{"no records", classRunAs, 0, 0, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newFollowsRead(t)
			reads := new(starterLookups)
			reads.Store, reads.RecordStore = f.binding, f
			var records principal.RecordStore = reads
			switch tc.name {
			case "malformed ID":
				f.jobs.current.StartedByID = "prn/canary"
			case "no records":
				records = nil
			default:
				// Keep the current starter and record store as a control.
			}
			check, err := trigger.NewOutputReadCheck(reads, f, f)
			if err != nil {
				t.Fatal(err)
			}
			*f.reads = *f.reads.WithTriggers(check, records)
			var refusal currentReadCase
			refusal.class = tc.class
			refusal.checkRefusal(t.Context(), t, f)
			if reads.triggers != tc.triggers || reads.services != tc.services || len(f.actions) != tc.grants ||
				f.rules.calls != tc.rules || f.states.calls != 0 {
				t.Fatalf(
					"triggers %d services %d grants %d rules %d states %d",
					reads.triggers,
					reads.services,
					len(f.actions),
					f.rules.calls,
					f.states.calls,
				)
			}
		})
	}
}

// TestFollowsStarterSubject changes the subject of the job and of its caller
// alike, so that only the checks of the starter can refuse the read. No case
// may reach a grant, because grants use the subject.
func TestFollowsStarterSubject(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		subject            string
		triggers, services int
	}{
		"empty":    {"", 0, 0},
		"reserved": {identity.NamespaceServicePrefix + "acme", 0, 0},
		"other":    {"other", 1, 1},
	} {
		f := newFollowsRead(t)
		reads := new(starterLookups)
		reads.Store, reads.RecordStore = f.binding, f
		check, err := trigger.NewOutputReadCheck(reads, f, f)
		if err != nil {
			t.Fatal(err)
		}
		*f.reads = *f.reads.WithTriggers(check, reads)
		f.jobs.current.StartedBy, f.request.Caller.Subject = tc.subject, tc.subject
		err = f.reads.CheckFollowsAuthority(t.Context(), &f.jobs.current, &f.request)
		if !errors.Is(err, trigger.ErrRunAs) || !errors.Is(err, identity.ErrDenied) ||
			reads.triggers != tc.triggers || reads.services != tc.services || len(f.actions) != 0 || f.rules.calls != 0 {
			t.Errorf("%s: %v, triggers %d services %d grants %d rules %d",
				name, err, reads.triggers, reads.services, len(f.actions), f.rules.calls)
		}
	}
}
