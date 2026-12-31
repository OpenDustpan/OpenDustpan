package outputsharesvc_test

import (
	"context"
	"errors"
	"log/slog"
	"reflect"
	"slices"
	"testing"

	"opendustpan.org/opendustpan/internal/outputsharesvc"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/outputshare"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/trigger"
)

// Only membership changes. The group keeps its grant throughout the read.
type manualMembers struct {
	access.Store
	access.PrincipalNamespaces

	removed  string
	disabled string
	failure  error
}

func (*manualMembers) GetPrincipal(context.Context, string) (principal.Principal, error) {
	return principal.Principal{}, principal.ErrNotFound
}

func (m *manualMembers) SubjectsOf(_ context.Context, subject string) ([]access.Subject, error) {
	own := access.Subject{Kind: access.SubjectPrincipal, ID: subject}
	if subject == m.removed {
		return []access.Subject{own}, m.failure
	}
	return []access.Subject{own, {Kind: access.SubjectGroup, ID: "grp-readers"}}, nil
}

func (m *manualMembers) EnabledSubjectsOf(ctx context.Context, subject string) ([]access.Subject, error) {
	if subject == m.disabled {
		return nil, m.failure
	}
	return m.SubjectsOf(ctx, subject)
}

func (*manualMembers) GrantsOn(
	_ context.Context, subjects []access.Subject, chain []identity.Object,
) ([]access.Grant, error) {
	var grant access.Grant
	grant.Subject = access.Subject{Kind: access.SubjectGroup, ID: "grp-readers"}
	grant.Object = identity.NamespaceObject("acme")
	grant.Role = access.RolePlanner
	if !slices.Contains(subjects, grant.Subject) || !slices.Contains(chain, grant.Object) {
		return nil, nil
	}
	return []access.Grant{grant}, nil
}

func TestManualOutputRequestCache(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, before, during string
		failure              error
		class                string
	}{
		{"unchanged", "", "", nil, ""},
		{"saver before load", "current", "", nil, classGrant},
		{"caller before load", "alice", "", nil, classGrant},
		{"saver during load", "", "current", nil, classGrant},
		{"caller during load", "", "alice", nil, classGrant},
		{"membership unavailable", "", "alice", errStoreDown, classStore},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := access.WithRequestCache(t.Context())
			f, members := manualFixture(ctx, t, tc.before)
			source := new(pinnedSource)
			source.state.ID = latestID
			source.outputs = []outputshare.Output{
				{Name: "canary", Secret: false, HoldsSecret: false, Value: []byte("731")},
			}
			source.after = func() { members.removed, members.failure = tc.during, tc.failure }
			reader, err := outputsharesvc.NewReader(outputsharesvc.ReaderConfig{
				States: f.states, Checker: f.checker, Sources: map[string]outputshare.Outputs{"opentofu": source},
			})
			if err != nil {
				t.Fatal(err)
			}
			got, err := reader.Read(ctx, f.request.Caller, f.request.Producer.Unit)
			if tc.class == "" {
				checkManualSuccess(t, f, source, got, err)
				return
			}
			wantLoads := 1
			if tc.before != "" {
				wantLoads = 0
			}
			checkManualDenial(t, f, got, err, tc.class)
			if source.reads != wantLoads {
				t.Fatalf("checkpoint loads = %d, want %d", source.reads, wantLoads)
			}
		})
	}
}

func checkManualSuccess(
	t *testing.T, f *jobReadFixture, source *pinnedSource, got outputsharesvc.Result, err error,
) {
	t.Helper()
	checkPinnedCounts(t, f, source)
	if err != nil || got.StateID != latestID || !reflect.DeepEqual(got.Outputs, source.outputs) ||
		f.audit.entries[0].Outcome != audit.OutcomeSuccess {
		t.Fatalf("allowed read = %+v, %v", got, err)
	}
}

func checkManualDenial(t *testing.T, f *jobReadFixture, got outputsharesvc.Result, err error, class string) {
	t.Helper()
	denied, ok := errors.AsType[*outputshare.DeniedError](err)
	if !ok || !denied.IsHidden() || denied.Check != outputshare.CheckGrant ||
		denied.Producer != f.request.Producer.Unit || denied.Consumer != f.jobs.current.Spec.Unit ||
		!errors.Is(err, outputshare.ErrUnknownProducer) ||
		got.Outputs != nil || got.StateID != "" || got.UpdateRunning {
		t.Fatalf("want concealed grant refusal and empty result, got %+v, %v", got, err)
	}
	if len(f.audit.entries) != 1 {
		t.Fatalf("audit entries = %d, want 1", len(f.audit.entries))
	}
	var want audit.Entry
	want.At = f.clock.Now().UTC()
	want.Namespace, want.Subject, want.JobID = "acme", "alice", "job-1"
	want.PrincipalKind = string(f.request.Caller.Kind)
	want.Channel = audit.NormalizeChannel("")
	want.Kind, want.Outcome = audit.KindToolOperation, audit.OutcomeDenied
	want.Action = string(identity.ActionUnitReadOutputs)
	want.ObjectID, want.Object = "ws-1", f.request.Producer.Unit.String()
	want.Reason = "read of outputs denied by the check " + outputshare.CheckGrant + " for stk-2: " + class
	if !reflect.DeepEqual(f.audit.entries[0], want) {
		t.Fatalf("denial audit = %+v, want %+v", f.audit.entries[0], want)
	}
}

func manualFixture(ctx context.Context, t *testing.T, before string) (*jobReadFixture, *manualMembers) {
	t.Helper()
	f, s := newTriggerRead(t)
	f.jobs.current.StartedByID = f.request.Caller.Subject
	members := new(manualMembers)
	authz, err := access.NewAuthorizer(access.AuthorizerConfig{
		Store: members, Callers: members, Principals: members, Collections: nil, Units: nil, Now: f.clock.Now,
	})
	if err != nil {
		t.Fatal(err)
	}
	check, err := trigger.NewOutputReadCheck(s, s, authz)
	if err != nil {
		t.Fatal(err)
	}
	f.checker, err = outputsharesvc.NewChecker(outputsharesvc.CheckerConfig{
		Authorizer: authz, States: f.states, Namespaces: f.ns, Audit: f.audit,
		Logger: slog.New(slog.DiscardHandler), Now: f.clock.Now, JobReads: f.reads.WithTriggers(check, nil),
	})
	if err != nil {
		t.Fatal(err)
	}
	if before != "" {
		warmManualGrants(ctx, t, authz, f.request.Producer.Unit, s.record.Principal, f.request.Caller)
		members.removed = before
	}
	return f, members
}

// Warm the same request as an earlier access check would.
func warmManualGrants(
	ctx context.Context, t *testing.T, authz *access.Authorizer, unit identity.Object, people ...identity.Principal,
) {
	t.Helper()
	for i := range people {
		if err := authz.Authorize(ctx, people[i], identity.ActionUnitReadOutputs, unit); err != nil {
			t.Fatal(err)
		}
	}
}
