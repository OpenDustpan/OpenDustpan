package dustpan

import (
	"context"
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/inventory"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
)

const (
	forbidCancel = `forbid (principal, action == OpenDustpan::Action::"job:cancel", resource);`
	forbidOther  = `forbid (principal, action == OpenDustpan::Action::"unit:write", resource);`
)

// putAccessLimit stores the access limit no-cancel with the text at scope.
func putAccessLimit(t *testing.T, env *artifactEnv, scope gate.Scope, text string) {
	t.Helper()

	limit := gate.AccessLimit{Scope: scope, ID: "no-cancel", Version: 0, Policy: text}
	entry := nsChange(env.ns.CreatedAt, env.ns.Name, "access-limit")

	if _, err := env.store.AccessLimits().Put(t.Context(), limit, 0, env.ns.Fence(), entry); err != nil {
		t.Fatalf("put the access limit: %v", err)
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

	err = env.store.DeleteWorkspace(t.Context(), workspace.Ref{Namespace: env.ns.Name, Name: name}, env.ns.Fence(),
		inventory.Deletion{Entry: entry, PurgeAfter: entry.At.Add(inventory.DeletedRetention)})
	if err != nil {
		t.Fatalf("delete the workspace: %v", err)
	}
}

// TestDeletedUnitLimits proves, over a real store and the real gate service, that
// the access limits of a deleted unit hold: the ones of the unit, and the ones of
// the namespace. For a purged unit each limit of the namespace refuses.
func TestDeletedUnitLimits(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		// onUnit and onNamespace are the texts of the limits, or empty.
		onUnit, onNamespace string
		purged              bool
		refused             bool
	}{
		{"no limit", "", "", false, false},
		{"a limit on the unit", forbidCancel, "", false, true},
		{"a limit on the namespace", "", forbidCancel, false, true},
		{"a limit on another action", "", forbidOther, false, false},
		{"purged with no limit", "", "", true, false},
		{"purged with a limit on the namespace", "", forbidCancel, true, true},
		{"purged with a limit that the server cannot check", "", forbidOther, true, true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			env := artifactWiring(t)
			unit := seedUnit(t, env.store, env.ns, "opentofu", "network")

			live, err := (jobUnits{facts: newInventoryFacts(env.cfg)}).Unit(t.Context(), unit)
			if err != nil {
				t.Fatalf("read the unit: %v", err)
			}

			if tc.onUnit != "" {
				scope, scopeErr := gate.UnitScope(env.ns.Name, live.Tool(), live.UnitName())
				if scopeErr != nil {
					t.Fatalf("unit scope: %v", scopeErr)
				}

				putAccessLimit(t, &env, scope, tc.onUnit)
			}

			if tc.onNamespace != "" {
				putAccessLimit(t, &env, gate.NamespaceScope(env.ns.Name), tc.onNamespace)
			}

			deleteNetwork(t, &env)

			unitID := live.UnitID()
			if tc.purged {
				unitID = "ws-purged"
			}

			// A principal with no kind needs no record, so only a limit can refuse it.
			p := adaPrincipal()
			p.Kind = ""

			err = deletedLimitsOf(&env).CheckDeletedUnit(
				t.Context(), p, job.ActionJobCancel, env.ns.Name, unitID,
			)
			if refused := errors.Is(err, identity.ErrDenied); refused != tc.refused || (err != nil) != tc.refused {
				t.Fatalf("CheckDeletedUnit = %v, want refused %v", err, tc.refused)
			}

			if limited := errors.Is(err, gate.ErrLimited); limited != (tc.refused && !tc.purged) {
				t.Fatalf("CheckDeletedUnit = %v, want the refusal of the limit itself", err)
			}

			if unknown := errors.Is(err, job.ErrLimitsUnknown); unknown != (tc.refused && tc.purged) {
				t.Fatalf("CheckDeletedUnit = %v, want ErrLimitsUnknown for a purged unit only", err)
			}
		})
	}
}

// deletedLimitsOf returns the check that newJobService makes over env.
func deletedLimitsOf(env *artifactEnv) deletedUnitLimits {
	return deletedUnitLimits{
		deleted: deletedUnitsOf(env.cfg), check: env.svc.gates.CheckAccess, snapshots: env.store,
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

var errDeletedRead = errors.New("the store does not answer")

// TestDeletedUnitLimitsFailClosed sends the answers of failed ports to the check.
func TestDeletedUnitLimitsFailClosed(t *testing.T) {
	t.Parallel()

	allow := func(context.Context, gate.AccessCall) error { return nil }

	for _, tc := range []struct {
		name   string
		limits deletedUnitLimits
		want   error
	}{
		{
			"no reader of deleted units", deletedUnitLimits{deleted: nil, check: allow, snapshots: oneLimit{err: nil}},
			identity.ErrDenied,
		},
		{
			"the list fails",
			deletedUnitLimits{deleted: foreignDeleted{err: errDeletedRead}, check: allow, snapshots: oneLimit{err: nil}},
			errDeletedRead,
		},
		{
			"the entry is of another namespace",
			deletedUnitLimits{deleted: foreignDeleted{err: nil}, check: allow, snapshots: oneLimit{err: nil}},
			identity.ErrDenied,
		},
		{
			"the limits cannot be read",
			deletedUnitLimits{deleted: foreignDeleted{err: nil}, check: allow, snapshots: oneLimit{err: errDeletedRead}},
			errDeletedRead,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			err := tc.limits.CheckDeletedUnit(t.Context(), adaPrincipal(), job.ActionJobCancel, "acme", "ws-1")
			if !errors.Is(err, tc.want) {
				t.Fatalf("CheckDeletedUnit = %v, want %v", err, tc.want)
			}
		})
	}
}
