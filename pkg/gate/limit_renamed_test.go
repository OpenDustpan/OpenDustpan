package gate_test

import (
	"context"
	"errors"
	"testing"

	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
)

// renamedUnits is a source for which the unit with the ID ws-old has the name
// live now, and a new unit with the ID ws-new has the old name web.
type renamedUnits struct{ live, web identity.Object }

func (u renamedUnits) Unit(_ context.Context, unit identity.Object) (gate.UnitInfo, error) {
	current := u.web.WithUnitID("ws-new")
	if unit.UnitID() == "ws-old" {
		current = u.live.WithUnitID("ws-old")
	}

	return gate.UnitInfo{Current: current, Collection: "", Labels: []string{}}, nil
}

// noUnitScopes reads no unit scope: the store of the test has no units.
type noUnitScopes struct{ gate.Store }

func (s noUnitScopes) Snapshot(ctx context.Context, scopes []gate.Scope) (gate.Config, error) {
	kept := make([]gate.Scope, 0, len(scopes))

	for _, scope := range scopes {
		if scope.Level() != gate.LevelUnit {
			kept = append(kept, scope)
		}
	}

	return s.Store.Snapshot(ctx, kept)
}

// TestLimitNamesTheCurrentUnit calls with the reference of a unit from before a
// rename. The limit, a probe and the record of the refusal use the current name
// and the stable ID, also for a principal that the policies cannot name.
//
// Removal test: use the object of the call for the resource of askLimits, of the
// record or of refusePrincipal.
func TestLimitNamesTheCurrentUnit(t *testing.T) {
	t.Parallel()

	web, live := objectOf(t, "opentofu:acme/web"), objectOf(t, "opentofu:acme/live")
	forbid := func(name string) string {
		return `forbid (principal, action, resource == OpenDustpan::Object::"opentofu:acme/` + name + `");`
	}

	for name, tc := range map[string]struct {
		limit, subject string
		object, record identity.Object
	}{
		"a limit on the new name":    {forbid("live"), "alice", web.WithUnitID("ws-old"), live.WithUnitID("ws-old")},
		"a limit on the old name":    {forbid("web"), "alice", web.WithUnitID("ws-old"), identity.Object{}},
		"a new unit, the old name":   {forbid("web"), "alice", web, web.WithUnitID("ws-new")},
		"a principal with no name":   {forbid("db"), "nameless", web.WithUnitID("ws-old"), live.WithUnitID("ws-old")},
		"no name and a unit renamed": {forbid("web"), "nameless", web, web.WithUnitID("ws-new")},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			e := newWrappedSWEnv(t, renamedUnits{live: live, web: web}, nil, func(st *sqlite.Store) gate.Store {
				return noUnitScopes{st}
			})
			e.putScopeLimit(t, gate.NamespaceScope("acme"), tc.limit)

			call := limitCall(t, tc.subject, tc.object)
			probed, checked := e.svc.ProbeAccess(t.Context(), call), e.svc.CheckAccess(t.Context(), call)

			if !tc.record.IsUnit() {
				if probed != nil || checked != nil {
					t.Fatalf("probe = %v, check = %v, want nil", probed, checked)
				}

				return
			}

			if probed == nil {
				t.Fatal("the probe allows a call that the limit refuses")
			}

			e.wantRecordOf(t, checked, tc.record)
		})
	}
}

// wantRecordOf fails the test when got is not a refusal whose record in acme names
// unit with its stable ID.
func (e swEnv) wantRecordOf(t *testing.T, got error, unit identity.Object) {
	t.Helper()

	refusal, ok := errors.AsType[*gate.RefusalError](got)
	if !ok {
		t.Fatalf("CheckAccess() = %v, want a refusal", got)
	}

	rec, err := e.store.Records().Get(t.Context(), "acme", refusal.Record)
	if err != nil {
		t.Fatalf("read the record: %v", err)
	}

	if u := rec.Units[0]; u.Unit.String() != unit.String() || u.UnitID != unit.UnitID() {
		t.Errorf("record names %s, ID %q, want %s, ID %q", u.Unit, u.UnitID, unit, unit.UnitID())
	}
}
