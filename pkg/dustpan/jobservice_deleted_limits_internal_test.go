package dustpan

import (
	"context"
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/collection"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/inventory"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
	"opendustpan.org/opendustpan/pkg/workspace/workspacetest"
)

const (
	forbidCancel = `forbid (principal, action == OpenDustpan::Action::"job:cancel", resource);`
	forbidOther  = `forbid (principal, action == OpenDustpan::Action::"unit:write", resource);`
)

// putAccessLimit stores the access limit no-cancel with the text at scope.
func putAccessLimit(t *testing.T, env *artifactEnv, scope gate.Scope, text string) {
	t.Helper()

	limit := gate.AccessLimit{Scope: scope, ID: "no-cancel", Version: 0, Policy: text}

	ns, fence := env.ns.Name, env.ns.Fence()
	if scope.Level() == gate.LevelInstallation {
		ns, fence = audit.ServerScope, namespace.Fence{Namespace: "", FailoverVersion: 0}
	}

	entry := nsChange(env.ns.CreatedAt, ns, "access-limit")

	if _, err := env.store.AccessLimits().Put(t.Context(), limit, 0, fence, entry); err != nil {
		t.Fatalf("put the access limit: %v", err)
	}
}

// networkInPayments makes the collection payments with the workspace "network" in it.
func networkInPayments(t *testing.T, env *artifactEnv) {
	t.Helper()

	entry := nsChange(env.ns.CreatedAt, env.ns.Name, "collection")
	coll := collection.Collection{
		CreatedAt: env.ns.CreatedAt, ID: "col-payments", Ref: collection.Ref{Namespace: env.ns.Name, Name: "payments"},
	}

	if err := env.store.CreateCollection(t.Context(), coll, env.ns.Fence(), entry); err != nil {
		t.Fatalf("create the collection: %v", err)
	}

	move := collection.Move{
		Unit: collection.UnitRef{Namespace: env.ns.Name, Tool: "opentofu", Name: "network"}, From: "", To: coll.Ref,
		ToID: coll.ID, EndsLock: false,
	}
	if err := env.store.SetUnitCollection(t.Context(), move, env.ns.Fence(), entry); err != nil {
		t.Fatalf("set the collection: %v", err)
	}
}

// deleteNetwork deletes the workspace "network" of env.
func deleteNetwork(t *testing.T, env *artifactEnv) {
	t.Helper()

	name, err := workspace.ParseName("network")
	if err != nil {
		t.Fatalf("parse the name: %v", err)
	}

	entry := nsChange(env.ns.CreatedAt, env.ns.Name, "delete")

	err = workspacetest.ForceDelete(
		t.Context(),
		env.store,
		workspace.Ref{Namespace: env.ns.Name, Name: name},
		env.ns.Fence(),
		inventory.Deletion{Entry: entry, PurgeAfter: entry.At.Add(inventory.DeletedRetention)},
	)
	if err != nil {
		t.Fatalf("delete the workspace: %v", err)
	}
}

// limitScope returns the scope of a limit of the tests.
func limitScope(t *testing.T, env *artifactEnv, level gate.Level) gate.Scope {
	t.Helper()

	unit, err := gate.UnitScope(env.ns.Name, "opentofu", "network")
	if err != nil {
		t.Fatalf("unit scope: %v", err)
	}

	return map[gate.Level]gate.Scope{
		gate.LevelInstallation: gate.InstallationScope(),
		gate.LevelNamespace:    gate.NamespaceScope(env.ns.Name),
		gate.LevelCollection:   gate.CollectionScope(env.ns.Name, "payments"),
		gate.LevelUnit:         unit,
	}[level]
}

// limitedNetwork returns an environment with the workspace "network" in the
// collection payments, and with a limit of the text at level. It returns the ID of
// the workspace too.
func limitedNetwork(t *testing.T, level gate.Level, text string) (artifactEnv, string) {
	t.Helper()

	env := artifactWiring(t)
	unit := seedUnit(t, env.store, env.ns, "opentofu", "network")

	live, err := (jobUnits{facts: newInventoryFacts(env.cfg)}).Unit(t.Context(), unit)
	if err != nil {
		t.Fatalf("read the unit: %v", err)
	}

	networkInPayments(t, &env)

	if text != "" {
		putAccessLimit(t, &env, limitScope(t, &env, level), text)
	}

	return env, live.UnitID()
}

// checkCancel asks for job:cancel on the unit unitID that is not live. The principal
// has no kind, so it needs no record and only a limit can refuse it.
func checkCancel(t *testing.T, env *artifactEnv, unitID string) error {
	t.Helper()

	p := adaPrincipal()
	p.Kind = ""

	limits := newDeletedUnitLimits(env.cfg, env.svc.gates, env.store)

	return limits.checkDeletedUnit(t.Context(), p, job.ActionJobCancel, env.ns.Name, unitID)
}

// TestDeletedUnitLimits proves, over a real store and the real gate service, that
// the access limits of a deleted unit hold at each level.
func TestDeletedUnitLimits(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name  string
		level gate.Level
		text  string
		want  error
	}{
		{"no limit", gate.LevelUnit, "", nil},
		{"unit", gate.LevelUnit, forbidCancel, gate.ErrLimited},
		{"collection", gate.LevelCollection, forbidCancel, gate.ErrLimited},
		{"namespace", gate.LevelNamespace, forbidCancel, gate.ErrLimited},
		{"installation", gate.LevelInstallation, forbidCancel, gate.ErrLimited},
		{"another action", gate.LevelNamespace, forbidOther, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			env, unitID := limitedNetwork(t, tc.level, tc.text)
			deleteNetwork(t, &env)

			err := checkCancel(t, &env, unitID)
			if !errors.Is(err, tc.want) || errors.Is(err, identity.ErrDenied) != (tc.want != nil) ||
				errors.Is(err, job.ErrLimitsUnknown) {
				t.Fatalf("checkDeletedUnit = %v, want %v", err, tc.want)
			}
		})
	}
}

// TestPurgedUnitLimits proves that each limit that could hold for a purged unit
// refuses.
func TestPurgedUnitLimits(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name  string
		level gate.Level
		text  string
		want  error
	}{
		{"no limit", gate.LevelUnit, "", nil},
		{"collection", gate.LevelCollection, forbidCancel, job.ErrLimitsUnknown},
		{"namespace", gate.LevelNamespace, forbidCancel, job.ErrLimitsUnknown},
		{"installation", gate.LevelInstallation, forbidCancel, job.ErrLimitsUnknown},
		{"another action", gate.LevelNamespace, forbidOther, job.ErrLimitsUnknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			env, _ := limitedNetwork(t, tc.level, tc.text)

			err := checkCancel(t, &env, "ws-purged")
			if !errors.Is(err, tc.want) || errors.Is(err, identity.ErrDenied) != (tc.want != nil) {
				t.Fatalf("checkDeletedUnit = %v, want %v", err, tc.want)
			}
		})
	}
}

// TestRestoredUnitLimits proves that a unit that a restore made live again is a
// conflict and never a purged unit: its own limits hold again.
func TestRestoredUnitLimits(t *testing.T) {
	t.Parallel()

	for _, level := range []gate.Level{gate.LevelUnit, gate.LevelCollection} {
		// The unit is live, as after a restore that committed just now.
		env, unitID := limitedNetwork(t, level, forbidCancel)

		if err := checkCancel(t, &env, unitID); !errors.Is(err, job.ErrConflict) {
			t.Errorf("limit at %s: checkDeletedUnit = %v, want job.ErrConflict", level, err)
		}
	}
}

// foreignDeleted answers with a deleted unit of the namespace other.
type foreignDeleted struct{ err error }

func (f foreignDeleted) ListDeletedUnits(context.Context, namespace.Name) ([]inventory.DeletedEntry, error) {
	var e inventory.DeletedEntry

	e.Namespace, e.Tool, e.UnitID, e.Name = "other", "opentofu", "ws-1", "network"

	return []inventory.DeletedEntry{e}, f.err
}

// oneLimit answers with one access limit for the scopes of a purged unit.
type oneLimit struct{ err error }

func (o oneLimit) Snapshot(_ context.Context, scopes []gate.Scope) (gate.Config, error) {
	var cfg gate.Config

	cfg.AccessLimits = []gate.AccessLimit{{Scope: scopes[0], ID: "no-cancel", Version: 1, Policy: forbidOther}}

	return cfg, o.err
}

// noLimit answers with no access limit.
type noLimit struct{}

func (noLimit) Snapshot(context.Context, []gate.Scope) (gate.Config, error) {
	var cfg gate.Config

	return cfg, nil
}

// emptyCollections lists no collection.
type emptyCollections struct{ err error }

func (n emptyCollections) ListCollections(context.Context, namespace.Name) ([]collection.Collection, error) {
	return nil, n.err
}

var errDeletedRead = errors.New("the store does not answer")

// TestDeletedUnitLimitsFailClosed sends the answers of failed ports to the check.
func TestDeletedUnitLimitsFailClosed(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		mod  func(l *deletedUnitLimits)
		want error
	}{
		"no reader of deleted units": {func(l *deletedUnitLimits) { l.deleted = nil }, identity.ErrDenied},
		"the list fails": {
			func(l *deletedUnitLimits) { l.deleted = foreignDeleted{err: errDeletedRead} }, errDeletedRead,
		},
		"the entry is of another namespace": {func(l *deletedUnitLimits) { l.snapshots = oneLimit{err: nil} }, job.ErrLimitsUnknown},
		"the unit cannot be read again": {
			func(l *deletedUnitLimits) { l.units.facts.reader = fakeInventory{entries: nil, err: errDeletedRead} },
			errDeletedRead,
		},
		"no reader of collections": {func(l *deletedUnitLimits) { l.collections = nil }, job.ErrLimitsUnknown},
		"the collections cannot be read": {
			func(l *deletedUnitLimits) { l.collections = emptyCollections{err: errDeletedRead} }, errDeletedRead,
		},
		"the limits cannot be read": {
			func(l *deletedUnitLimits) { l.snapshots = oneLimit{err: errDeletedRead} }, errDeletedRead,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			gone := fakeInventory{entries: nil, err: inventory.ErrUnitNotFound}
			l := deletedUnitLimits{
				deleted:     foreignDeleted{err: nil},
				units:       jobUnits{facts: inventoryFacts{reader: gone, ids: nil, deleted: nil}},
				collections: emptyCollections{err: nil},
				check:       func(context.Context, gate.AccessCall) error { return nil },
				known:       knowsAll,
				snapshots:   noLimit{},
			}
			tc.mod(&l)

			err := l.checkDeletedUnit(t.Context(), adaPrincipal(), job.ActionJobCancel, "acme", "ws-1")
			if !errors.Is(err, tc.want) {
				t.Fatalf("checkDeletedUnit = %v, want %v", err, tc.want)
			}
		})
	}
}

// TestJobServiceCancelsADamagedJobOfADeletedUnit proves that the service that the
// server builds has the check of the limits: with no limit it cancels the job, and
// with a limit it refuses.
func TestJobServiceCancelsADamagedJobOfADeletedUnit(t *testing.T) {
	t.Parallel()

	for _, text := range []string{"", forbidCancel} {
		env := artifactWiring(t)
		seedArtifactRouteJob(t, env)

		if text != "" {
			putAccessLimit(t, &env, gate.NamespaceScope(env.ns.Name), text)
		}

		damageAndPurge(t, env)

		starter, err := newJobService(env.svc, env.cfg)
		if err != nil || starter == nil {
			t.Fatalf("newJobService = %v, %v", starter, err)
		}

		canceler, ok := starter.(interface {
			Cancel(ctx context.Context, a job.Actor, id job.ID, reason string) (job.Job, error)
		})
		if !ok {
			t.Fatal("the job service has no Cancel")
		}

		var a job.Actor

		a.Principal = adaPrincipal()
		a.Principal.Kind, a.Principal.Admin = "", true

		got, err := canceler.Cancel(t.Context(), a, artifactRouteJob, "the row is damaged")
		if text == "" && (err != nil || got.State != job.StateCanceled) {
			t.Errorf("no limit: Cancel = %s, %v, want canceled", got.State, err)
		}

		if text != "" && !errors.Is(err, job.ErrLimitsUnknown) {
			t.Errorf("limit: Cancel = %v, want job.ErrLimitsUnknown", err)
		}
	}
}

// damageAndPurge damages the body of the job of the route test and removes its unit.
func damageAndPurge(t *testing.T, env artifactEnv) {
	t.Helper()

	raw := openArtifactRouteDB(t, env)

	defer func() {
		if closeErr := raw.Close(); closeErr != nil {
			t.Errorf("close the database: %v", closeErr)
		}
	}()

	for _, query := range []string{`UPDATE jobs SET body = '{'`, `DELETE FROM inventory WHERE unit_id = 'unt-route'`} {
		if _, err := raw.ExecContext(t.Context(), query); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
	}
}
