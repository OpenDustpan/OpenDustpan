package changeholdsvc_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/internal/changeholdsvc"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/inventory"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/stack"
	"opendustpan.org/opendustpan/pkg/workspace"
)

type deletedFixture struct {
	identity.AdminOnly

	ns      namespace.Namespace
	entry   inventory.DeletedEntry
	deny    identity.Action
	actions []identity.Action
	targets []identity.Object
	grants  []*changeholdsvc.DeletedAuthorization
	log     logStore
	commit  func(context.Context, *changeholdsvc.DeletedAuthorization) error
}

func newDeletedFixture(in *changehold.Release) *deletedFixture {
	var f deletedFixture
	f.ns.Name, f.ns.ID, f.ns.FailoverVersion = in.Fence.Namespace, "ns-original", in.Fence.FailoverVersion
	f.entry.Namespace, f.entry.Name, f.entry.Tool, f.entry.UnitID = f.ns.Name, in.Unit.UnitName(), in.Unit.Tool(), in.Unit.UnitID()
	f.entry.DeletedAt = time.UnixMilli(123).UTC()

	return &f
}

func (f *deletedFixture) GetNamespace(context.Context, namespace.Name) (namespace.Namespace, error) {
	return f.ns, nil
}

func (f *deletedFixture) GetDeletedUnit(
	context.Context,
	namespace.Name,
	string,
	string,
) (inventory.DeletedEntry, error) {
	return f.entry, nil
}

func (f *deletedFixture) Authorize(
	_ context.Context,
	_ identity.Principal,
	a identity.Action,
	o identity.Object,
) error {
	f.actions = append(f.actions, a)
	f.targets = append(f.targets, o)
	if f.deny == a {
		return identity.ErrDenied
	}

	return nil
}

func (f *deletedFixture) CommitDeletedHolds(ctx context.Context, g *changeholdsvc.DeletedAuthorization) error {
	f.grants = append(f.grants, g)
	if f.commit == nil {
		return changeholdsvc.ErrMissingDependency
	}

	return f.commit(ctx, g)
}

func (f *deletedFixture) service() *changeholdsvc.DeletedService {
	return changeholdsvc.NewDeletedReleaseService(changeholdsvc.ReleaseGuard{Authorizer: f, Audit: &f.log}, f)
}

func TestDeletedReleaseAuthorization(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		deny identity.Action
		want error
	}{
		"hidden namespace":     {identity.ActionNamespaceRead, inventory.ErrUnitNotFound},
		"hidden unit":          {identity.ActionUnitRead, inventory.ErrUnitNotFound},
		"missing forced write": {identity.ActionUnitWriteForced, identity.ErrDenied},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			in := releaseInput(t)
			f := newDeletedFixture(&in)
			f.deny = tc.deny
			if err := f.service().Release(t.Context(), &in); !errors.Is(err, tc.want) {
				t.Fatalf("denied: %v", err)
			}
			if len(f.grants) != 0 || len(f.log.entries) != 1 || f.log.entries[0].Outcome != audit.OutcomeDenied ||
				f.log.entries[0].Subject != in.Principal.Subject || f.log.entries[0].ObjectID != in.Unit.UnitID() {
				t.Fatal("missing single attributed denial or issued a grant")
			}
		})
	}
}

func TestDeletedReleaseRejectsStaleAndNonPerson(t *testing.T) {
	t.Parallel()
	for name, alter := range map[string]func(*deletedFixture, *changehold.Release){
		"wrong ID":        func(f *deletedFixture, _ *changehold.Release) { f.entry.UnitID = "ws-other" },
		"wrong name":      func(f *deletedFixture, _ *changehold.Release) { f.entry.Name = "other" },
		"wrong namespace": func(f *deletedFixture, _ *changehold.Release) { f.entry.Namespace = "other" },
		"wrong tool":      func(f *deletedFixture, _ *changehold.Release) { f.entry.Tool = stack.InventoryTool },
		"no deletion":     func(f *deletedFixture, _ *changehold.Release) { f.entry.DeletedAt = time.Time{} },
		"fence":           func(f *deletedFixture, _ *changehold.Release) { f.ns.FailoverVersion++ },
		"agent":           func(_ *deletedFixture, in *changehold.Release) { in.By.Channel = audit.ChannelAgent },
		"service":         func(_ *deletedFixture, in *changehold.Release) { in.Principal.Kind = identity.KindService },
		"bad job":         func(_ *deletedFixture, in *changehold.Release) { in.Request.Jobs[0] = "bad/id" },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			in := releaseInput(t)
			f := newDeletedFixture(&in)
			alter(f, &in)
			if err := f.service().Release(t.Context(), &in); err == nil || len(f.grants) != 0 {
				t.Fatalf("issued a grant: %v", err)
			}
		})
	}
}

func TestDeletedReleaseBindsSingleUse(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	in := releaseInput(t)
	f := newDeletedFixture(&in)
	var zero changeholdsvc.DeletedAuthorization
	checkSpent(ctx, t, &zero)
	checkSpent(ctx, t, nil)
	f.commit = func(ctx context.Context, g *changeholdsvc.DeletedAuthorization) error {
		copyOfGrant := *g
		in.Request.Jobs[0] = "job-forged"
		checkSnapshot(ctx, t, g, &in, f)
		checkSpent(ctx, t, &copyOfGrant)

		return nil
	}
	svc := f.service()
	if err := svc.Release(ctx, &in); err != nil {
		t.Fatal(err)
	}
	actions := []identity.Action{identity.ActionNamespaceRead, identity.ActionUnitRead, identity.ActionUnitWriteForced}
	targets := []identity.Object{identity.NamespaceObject(f.ns.Name), in.Unit, in.Unit}
	if !slices.Equal(f.actions, actions) || !slices.Equal(f.targets, targets) {
		t.Fatal("wrong authorization order or scope")
	}
	f.commit = func(context.Context, *changeholdsvc.DeletedAuthorization) error { return context.DeadlineExceeded }
	if err := svc.Release(ctx, &in); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("uncertain commit: %v", err)
	}
	if len(f.grants) != 2 || f.grants[0] == f.grants[1] || len(f.log.entries) != 0 {
		t.Fatal("reused grant or audited uncertainty")
	}
	checkSpent(ctx, t, f.grants[1])
}

func checkSnapshot(
	ctx context.Context,
	t *testing.T,
	g *changeholdsvc.DeletedAuthorization,
	in *changehold.Release,
	f *deletedFixture,
) {
	t.Helper()
	snapshot, err := g.Take(ctx)
	if err != nil {
		t.Fatal(err)
	}
	got := snapshot.Release
	if got.Unit != in.Unit || got.Fence != in.Fence || snapshot.Owner != f.ns.ID ||
		!snapshot.Deleted.Equal(f.entry.DeletedAt) ||
		got.Request.Jobs[0] != "job-b" ||
		got.By.Subject != "" ||
		got.Principal != in.Principal {
		t.Fatal("wrong snapshot")
	}
}

func checkSpent(ctx context.Context, t *testing.T, g *changeholdsvc.DeletedAuthorization) {
	t.Helper()
	if _, err := g.Take(ctx); !errors.Is(err, identity.ErrDenied) {
		t.Fatalf("replayed grant: %v", err)
	}
}

func TestDeletedReleaseRefusesJobContext(t *testing.T) {
	t.Parallel()
	for _, ctx := range []context.Context{workspace.WithJob(t.Context(), "job-a"), stack.WithJob(t.Context(), "job-a")} {
		in := releaseInput(t)
		f := newDeletedFixture(&in)
		err := f.service().Release(ctx, &in)
		if !errors.Is(err, identity.ErrDenied) || len(f.grants) != 0 ||
			len(f.log.entries) != 1 {
			t.Fatalf("job context: %v", err)
		}
	}
}
