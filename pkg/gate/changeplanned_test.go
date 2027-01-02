package gate_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/collection"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/gate/cedargo"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// errProducer is the error of a producer that fails.
var errProducer = errors.New("secret detail of the producer")

// plannedNow is the clock of the service in these tests.
func plannedNow() time.Time { return time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC) }

// fakeProducer is a producer of the group whose facts fill writes.
type fakeProducer struct {
	group gate.Group
	fill  func(c gate.Change, unit int, f *gate.Facts) error
}

func (p fakeProducer) Group() gate.Group { return p.group }

func (p fakeProducer) Produce(_ context.Context, c gate.Change, unit int, f *gate.Facts) error {
	return p.fill(c, unit, f)
}

// changeProducer gives the keys as input keys to each unit.
func changeProducer(keys ...string) fakeProducer {
	return fakeProducer{group: gate.GroupChange, fill: func(_ gate.Change, _ int, f *gate.Facts) error {
		f.Change.Available, f.Change.InputKeys = true, keys

		return nil
	}}
}

// pathProducer says that each path set of the unit is touched.
func pathProducer() fakeProducer {
	return fakeProducer{group: gate.GroupPaths, fill: func(c gate.Change, _ int, f *gate.Facts) error {
		f.Paths = gate.PathFacts{Available: true, Changed: nil, Touches: map[gate.ID]bool{}, Only: map[gate.ID]bool{}}
		for i := range c.PathSets {
			f.Paths.Touches[c.PathSets[i].ID] = true
			f.Paths.Only[c.PathSets[i].ID] = false
		}

		return nil
	}}
}

// planProducer gives a plan that destroys destroy resources.
func planProducer(destroy int64) fakeProducer {
	return fakeProducer{group: gate.GroupPlan, fill: func(_ gate.Change, _ int, f *gate.Facts) error {
		f.Plan = gate.PlanFacts{Available: true, Add: 0, Change: 0, Replace: 0, Destroy: destroy, ResourceTypes: nil}

		return nil
	}}
}

// unknownKeysProducer gives keys and says that they are not known.
func unknownKeysProducer() fakeProducer {
	return fakeProducer{group: gate.GroupChange, fill: func(_ gate.Change, _ int, f *gate.Facts) error {
		f.Change.InputKeys = []string{"stale"}

		return nil
	}}
}

// failingProducer writes a partial value and fails.
func failingProducer(group gate.Group) fakeProducer {
	return fakeProducer{group: group, fill: func(_ gate.Change, _ int, f *gate.Facts) error {
		f.Plan.Available, f.Plan.Destroy = true, 99
		f.Change.Available, f.Change.InputKeys = true, []string{"partial"}
		f.Paths.Available, f.Paths.Changed = true, []string{"partial.tf"}

		return errProducer
	}}
}

// plannedEnv is a service over a real store with the producers of a test.
type plannedEnv struct{ swEnv }

func newPlannedEnv(t *testing.T, engineErr error, producers ...gate.Producer) plannedEnv {
	t.Helper()

	return newPlannedEnvWith(t, plannedUnits(t), engineErr, nil, producers...)
}

// plannedUnits says that the unit web has a label and is in the collection
// team. The store does not know that, as in a unit that joined a collection after
// the gates were saved.
func plannedUnits(t *testing.T) swUnits {
	t.Helper()

	web := swUnit(t, "web").String()

	return swUnits{
		collections: map[string]collection.Name{web: "team"}, labels: map[string][]string{web: {"env=prod"}},
	}
}

// newPlannedEnvWith is newPlannedEnv with the units and the error of each
// check of a gate.
func newPlannedEnvWith(
	t *testing.T, units gate.UnitSource, engineErr, checkErr error, producers ...gate.Producer,
) plannedEnv {
	t.Helper()

	return plannedEnv{newBreakGlassSWEnv(t, swSetup{
		log:        slog.New(slog.DiscardHandler),
		units:      units,
		engineErr:  engineErr,
		checkErr:   checkErr,
		wrap:       nil,
		kinds:      fixedKind("production"),
		producers:  producers,
		breakGlass: nil,
		now:        plannedNow,
	})}
}

// change is a planned apply job of alice for the units.
func (e plannedEnv) change(t *testing.T, units ...string) gate.Change {
	t.Helper()

	objs := make([]identity.Object, 0, len(units))
	for _, u := range units {
		objs = append(objs, swUnit(t, u))
	}

	return gate.Change{
		Point: gate.PointChangePlanned, Namespace: "acme", Ref: gate.ChangeRef{Kind: gate.ChangeJob, ID: "job-1"},
		Subject: gate.Subject{
			ID:                "alice",
			PrincipalID:       "",
			GroupIDs:          nil,
			Kind:              gate.PrincipalPerson,
			Credential:        gate.CredentialAccessToken,
			AuthAt:            plannedNow(),
			BreakGlassAccount: false,
			Housekeeping:      false,
			Job:               nil,
		},
		Source: gate.SourceFacts{
			Kind: gate.SourceForge, Ref: "refs/heads/main", Protected: true, Commit: "abc123", UpstreamUnit: "",
		},
		Author: "alice", Operation: gate.OperationApply, Units: objs, Holders: nil, PlanLock: false, BreakGlass: "",
		Caller: nil,
		Fence:  e.fence, State: nil, PathSets: nil,
	}
}

// atCollection puts an object on the collection of the unit under test.
const atCollection = "collection"

func plannedScope(t *testing.T, at string) gate.Scope {
	t.Helper()

	if at == atCollection {
		return gate.CollectionScope("acme", "team")
	}

	return scopeAt(t, at)
}

func (e plannedEnv) putPlannedGate(t *testing.T, g swGate) {
	t.Helper()

	obj := gate.Gate{
		Scope: plannedScope(t, g.at), ID: gate.ID(g.id), Version: 0, DecisionPoint: gate.PointChangePlanned,
		Condition: g.condition, Unless: "", Outcome: g.outcome, Message: g.message, Mode: g.mode, OnError: g.onError,
		Final: false, State: "", Reads: nil,
		CheckedWith: gate.CheckedWith{
			Engine: cedargo.New().
				Version(),
			Schema: gate.SchemaVersion{Subject: string(gate.PointChangePlanned), Major: 1, Minor: 1},
		},
	}

	if _, err := e.store.Gates().Put(t.Context(), obj, 0, e.fence, swEntry()); err != nil {
		t.Fatalf("put gate %s: %v", g.id, err)
	}
}

func (e plannedEnv) putPathSet(t *testing.T, at, id string) {
	t.Helper()

	set := gate.PathSet{Scope: plannedScope(t, at), ID: gate.ID(id), Version: 0, Globs: []string{"modules/**"}}
	if _, err := e.store.PathSets().Put(t.Context(), set, 0, e.fence, swEntry()); err != nil {
		t.Fatalf("put path set %s: %v", id, err)
	}
}

func (e plannedEnv) putRule(t *testing.T, at string, count int, users ...string) {
	t.Helper()

	rule := gate.ApprovalRule{
		Scope:   plannedScope(t, at),
		ID:      "two-eyes",
		Version: 0,
		Approvers: gate.Approvers{
			Groups:     nil,
			GroupIDs:   nil,
			Users:      users,
			UnitOwners: false,
			UserIDs:    nil,
			MachineIDs: nil, HumansOnly: false,
		},
		Count:            count,
		AuthorMayApprove: false,
		FreshAuth:        gate.NoFreshAuth(),
		Timeout:          0,
	}
	if _, err := e.store.ApprovalRules().Put(t.Context(), rule, 0, e.fence, swEntry()); err != nil {
		t.Fatalf("put rule: %v", err)
	}
}

func (e plannedEnv) plannedRecords(t *testing.T) []gate.Record {
	t.Helper()

	rs, err := e.store.Records().Query(t.Context(), "acme", gate.RecordQuery{
		Point: gate.PointChangePlanned, From: time.Unix(0, 0), To: plannedNow().Add(time.Hour),
		Limit: gate.MaxSimulateRecords,
	})
	if err != nil {
		t.Fatalf("query records: %v", err)
	}

	return rs
}

// onlyRecord returns the one record of change.planned.
func (e plannedEnv) onlyRecord(t *testing.T) gate.Record {
	t.Helper()

	rs := e.plannedRecords(t)
	if len(rs) != 1 {
		t.Fatalf("got %d records of change.planned, want 1", len(rs))
	}

	return rs[0]
}

const destroys = "context.plan.available && context.plan.destroy > 0"

func TestChangePlannedOutcomes(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		gates   []swGate
		want    gate.Result
		wantErr error
	}{
		"no gate allows": {gates: nil, want: gate.ResultAllow, wantErr: nil},
		"a gate that does not match allows": {
			gates: []swGate{
				newSWGate(atUnit, "g", "context.plan.available && context.plan.destroy > 5", gate.OutcomeDeny, ""),
			},
			want:    gate.ResultAllow,
			wantErr: nil,
		},
		"deny": {
			gates: []swGate{newSWGate(atNamespace, "g", destroys, gate.OutcomeDeny, "Destroys {{ plan.destroy }}.")},
			want:  gate.ResultDeny, wantErr: gate.ErrDenied,
		},
		"warn": {
			gates: []swGate{newSWGate(atUnit, "g", destroys, gate.OutcomeWarn, "Look at the plan.")},
			want:  gate.ResultWarn, wantErr: nil,
		},
		"approval waits": {
			gates: []swGate{newSWGate(atUnit, "g", destroys, gate.ApprovalOutcome("two-eyes"), "")},
			want:  gate.ResultAwaitingApproval, wantErr: nil,
		},
		"a deny wins over an approval": {
			gates: []swGate{
				newSWGate(atUnit, "a", destroys, gate.ApprovalOutcome("two-eyes"), ""),
				newSWGate(atUnit, "d", destroys, gate.OutcomeDeny, ""),
			},
			want: gate.ResultDeny, wantErr: gate.ErrDenied,
		},
		"a deny in evaluate mode only records": {
			gates: []swGate{newSWGate(atUnit, "g", destroys, gate.OutcomeDeny, "").inEvaluate()},
			want:  gate.ResultAllow, wantErr: nil,
		},
		"a gate of another unit does not hold": {
			gates: []swGate{newSWGate(atOtherUnit, "g", destroys, gate.OutcomeDeny, "")},
			want:  gate.ResultAllow, wantErr: nil,
		},
		"a gate that is not valid refuses": {
			gates: []swGate{newSWGate(atUnit, "g", "context.nothing > 0", gate.OutcomeDeny, "")},
			want:  gate.ResultError, wantErr: gate.ErrRuleFailed,
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			e := newPlannedEnv(t, nil, changeProducer("region"), planProducer(2))
			e.putRule(t, atNamespace, 1, "bob")

			for _, g := range tc.gates {
				e.putPlannedGate(t, g)
			}

			d, err := e.svc.Evaluate(t.Context(), e.change(t, "web"))
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("Evaluate() = %v, want %v", err, tc.wantErr)
			}

			checkPlannedOutcome(t, d, err, e.onlyRecord(t), tc.want)
		})
	}
}

// checkPlannedOutcome checks that the record and the answer of one evaluation both
// say want.
func checkPlannedOutcome(t *testing.T, d gate.Decision, err error, rec gate.Record, want gate.Result) {
	t.Helper()

	if rec.Result != want {
		t.Fatalf("record result = %s, want %s", rec.Result, want)
	}

	if err != nil {
		var refusal *gate.RefusalError
		if !errors.As(err, &refusal) || refusal.Record != rec.ID || len(refusal.Messages) == 0 {
			t.Fatalf("Evaluate() = %#v, want a refusal that names record %s", err, rec.ID)
		}

		return
	}

	if d.Record != rec.ID || d.Result != want || d.AutoApply {
		t.Fatalf("decision = %+v, want record %s, result %s and no auto-apply", d, rec.ID, want)
	}

	if waits := want == gate.ResultAwaitingApproval; waits != (len(d.Requirements) == 1) {
		t.Fatalf("requirements = %+v for result %s", d.Requirements, want)
	}
}

func TestChangePlannedRecordHoldsTheFacts(t *testing.T) {
	t.Parallel()

	e := newPlannedEnv(t, nil, changeProducer("region"), planProducer(2), pathProducer())
	e.putPathSet(t, atNamespace, "network")
	e.putPlannedGate(t, newSWGate(atNamespace, "state", "true", gate.OutcomeWarn, ""))
	e.putGate(t, newSWGate(atNamespace, "write", "true", gate.OutcomeDeny, ""))

	if _, err := e.svc.Evaluate(t.Context(), e.change(t, "web")); err != nil {
		t.Fatal(err)
	}

	rec := e.onlyRecord(t)
	if rec.Change != (gate.ChangeRef{Kind: gate.ChangeJob, ID: "job-1"}) || rec.Subject != "alice" ||
		rec.Schema.String() != "change.planned/1.1" {
		t.Fatalf("record = %+v, want job-1 of alice with the schema change.planned/1.1", rec)
	}

	want := []gate.PathSetVersion{{Scope: gate.NamespaceScope("acme"), ID: "network", Version: 1}}
	if !slices.Equal(rec.PathSets, want) {
		t.Fatalf("path sets = %+v, want %+v", rec.PathSets, want)
	}

	if len(rec.Units) != 1 || len(rec.Units[0].Gates) != 1 || rec.Units[0].Gates[0].Policy.ID != "state" {
		t.Fatalf("units = %+v, want one unit with the gate of change.planned only", rec.Units)
	}

	checkRecordedFacts(t, &rec.Units[0].Facts)
}

// checkRecordedFacts compares f, in its JSON form, with the facts of the change
// and of the producers of TestChangePlannedRecordHoldsTheFacts. The groups
// with no producer are not available.
func checkRecordedFacts(t *testing.T, f *gate.Facts) {
	t.Helper()

	want := map[gate.Group]string{
		gate.GroupPrincipal: `{"kind":"person","credential":"access-token"}`,
		gate.GroupSource: `{"kind":"forge","ref":"refs/heads/main","protected":true,"commit":"abc123",` +
			`"upstreamUnit":""}`,
		gate.GroupUnit:           `{"tool":"opentofu","collection":"team","labels":["env=prod"]}`,
		gate.GroupOperation:      `{"kind":"apply"}`,
		gate.GroupChange:         `{"available":true,"inputKeys":["region"],"secretKeys":[],"truncatedKeys":[]}`,
		gate.GroupPlan:           `{"available":true,"add":0,"change":0,"replace":0,"destroy":2,"resourceTypes":[]}`,
		gate.GroupPaths:          `{"available":true,"changed":[],"touches":{"network":true},"only":{"network":false}}`,
		gate.GroupCost:           `{"available":false,"deltaMonthly":0,"totalMonthly":0,"currency":""}`,
		gate.GroupQuota:          `{"available":false,"maxPercentUsed":0,"exceeded":[]}`,
		gate.GroupDependents:     `{"available":false,"count":0,"units":[]}`,
		gate.GroupExternalChecks: `{"passed":[],"failed":[],"pending":[],"timedOut":[]}`,
	}

	raw, err := json.Marshal(f)
	if err != nil {
		t.Fatal(err)
	}

	var got map[gate.Group]json.RawMessage
	if err = json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}

	for g, w := range want {
		if string(got[g]) != w {
			t.Errorf("facts %s = %s, want %s", g, got[g], w)
		}
	}
}

func TestChangePlannedPathSets(t *testing.T) {
	t.Parallel()

	e := newPlannedEnv(t, nil, changeProducer(), pathProducer())
	e.putPathSet(t, atNamespace, "network")
	e.putPathSet(t, atOtherUnit, "database")
	e.putPlannedGate(t, newSWGate(
		atNamespace, "net", `context.paths.available && context.paths.touches["network"]`, gate.OutcomeWarn, "net",
	))
	e.putPlannedGate(t, newSWGate(
		atOtherUnit, "db", `context.paths.available && context.paths.touches["database"]`, gate.OutcomeWarn, "db",
	))

	// The two units hold different path sets, so each has a schema of its own.
	d, err := e.svc.Evaluate(t.Context(), e.change(t, "web", "other"))
	if err != nil {
		t.Fatal(err)
	}

	if !slices.Equal(d.Warnings, []string{"net", "net", "db"}) &&
		!slices.Equal(d.Warnings, []string{"net", "db", "net"}) {
		t.Fatalf("warnings = %q, want net for both units and db for one", d.Warnings)
	}

	rec := e.onlyRecord(t)
	if _, ok := rec.Units[0].Facts.Paths.Touches["database"]; ok || len(rec.PathSets) != 2 {
		t.Fatalf("record = %+v, want the path set of the other unit only on that unit", rec)
	}
}

func TestChangePlannedGateReadsNoNarrowerPathSet(t *testing.T) {
	t.Parallel()

	e := newPlannedEnv(t, nil, changeProducer(), pathProducer())
	e.putPathSet(t, atUnit, "database")
	e.putPlannedGate(t, newSWGate(
		atNamespace, "g", `context.paths.available && context.paths.touches["database"]`, gate.OutcomeWarn, "",
	))

	if _, err := e.svc.Evaluate(t.Context(), e.change(t, "web")); !errors.Is(err, gate.ErrRuleFailed) {
		t.Fatalf("Evaluate() = %v, want ErrRuleFailed for a gate that names a path set of a narrower scope", err)
	}
}

func TestChangePlannedProducerFails(t *testing.T) {
	t.Parallel()

	// An extra entry, and a missing one, mean another list of path sets.
	badPaths := func(ids ...gate.ID) gate.Producer {
		return fakeProducer{group: gate.GroupPaths, fill: func(_ gate.Change, _ int, f *gate.Facts) error {
			f.Paths = gate.PathFacts{
				Available: true,
				Changed:   nil,
				Touches:   map[gate.ID]bool{},
				Only:      map[gate.ID]bool{},
			}
			for _, id := range ids {
				f.Paths.Touches[id], f.Paths.Only[id] = true, true
			}

			return nil
		}}
	}

	cases := map[string]struct {
		producer gate.Producer
		group    string
	}{
		"plan":               {producer: failingProducer(gate.GroupPlan), group: "plan"},
		"paths":              {producer: failingProducer(gate.GroupPaths), group: "paths"},
		"paths of other set": {producer: badPaths("other"), group: "paths"},
		"paths of no set":    {producer: badPaths(), group: "paths"},
		"paths of extra set": {producer: badPaths("network", "other"), group: "paths"},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			e := newPlannedEnv(t, nil, changeProducer(), tc.producer)
			e.putPathSet(t, atNamespace, "network")

			d, err := e.svc.Evaluate(t.Context(), e.change(t, "web"))
			if err != nil {
				t.Fatal(err)
			}

			checkProducerWarning(t, d, tc.group)

			f := e.onlyRecord(t).Units[0].Facts
			if f.Plan.Available || f.Plan.Destroy != 0 || len(f.Change.InputKeys) != 0 ||
				f.Paths.Available || len(f.Paths.Changed) != 0 {
				t.Fatalf("facts = %+v, want no partial value", f)
			}

			none := map[gate.ID]bool{"network": false}
			if f.Paths.Available || !maps.Equal(f.Paths.Touches, none) || !maps.Equal(f.Paths.Only, none) {
				t.Fatalf("paths = %+v, want one false entry for each path set", f.Paths)
			}
		})
	}
}

// TestChangePlannedNamesTheStorageThatDidNotAnswer proves that the record of a denied
// change says that the storage did not answer, and not that the facts do not exist.
func TestChangePlannedNamesTheStorageThatDidNotAnswer(t *testing.T) {
	t.Parallel()

	silent := fakeProducer{group: gate.GroupPlan, fill: func(gate.Change, int, *gate.Facts) error {
		return fmt.Errorf("%w: %w", gate.ErrFactsNoAnswer, errProducer)
	}}

	e := newPlannedEnv(t, nil, changeProducer(), silent)
	e.putPlannedGate(t, newSWGate(atUnit, "g", "!context.plan.available", gate.OutcomeDeny, ""))

	d, err := e.svc.Evaluate(t.Context(), e.change(t, "web"))
	rec := e.onlyRecord(t)
	checkPlannedOutcome(t, d, err, rec, gate.ResultDeny)

	text := strings.Join(rec.Warnings, "\n")
	if !strings.Contains(text, "the plan storage did not answer") || strings.Contains(text, errProducer.Error()) {
		t.Errorf("warnings of the record = %q, want the storage and not its error", rec.Warnings)
	}
}

// checkProducerWarning checks that d warns about group and hides the cause.
func checkProducerWarning(t *testing.T, d gate.Decision, group string) {
	t.Helper()

	if d.Result != gate.ResultWarn || len(d.Warnings) != 1 ||
		!strings.HasPrefix(d.Warnings[0], group+".* facts of ") ||
		strings.Contains(d.Warnings[0], errProducer.Error()) {
		t.Fatalf("decision = %+v, want the result warn and a warning that names %s and hides the cause", d, group)
	}
}

// TestChangePlannedWithoutTheInputKeys proves that a change whose input keys the
// server does not know goes on, that the facts say so, and that a gate that names
// the flag decides about it. A producer that fails gives a warning and no partial
// value.
func TestChangePlannedWithoutTheInputKeys(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		producers []gate.Producer
		warnings  int
	}{
		"no producer":    {producers: nil, warnings: 0},
		"a nil producer": {producers: []gate.Producer{nil}, warnings: 0},
		"not known":      {producers: []gate.Producer{unknownKeysProducer()}, warnings: 0},
		"failing":        {producers: []gate.Producer{failingProducer(gate.GroupChange)}, warnings: 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			e := newPlannedEnv(t, nil, tc.producers...)

			d, err := e.svc.Evaluate(t.Context(), e.change(t, "web"))
			if err != nil {
				t.Fatalf("Evaluate() = %v, want a decision", err)
			}

			if len(d.Warnings) != tc.warnings || strings.Contains(strings.Join(d.Warnings, ""), errProducer.Error()) {
				t.Fatalf("warnings = %q, want %d that hide the cause", d.Warnings, tc.warnings)
			}

			f0 := e.onlyRecord(t).Units[0].Facts
			if f0.Change.Available || len(f0.Change.InputKeys) != 0 ||
				f0.Paths.Available || len(f0.Paths.Changed) != 0 {
				t.Fatalf("facts = %+v, want change and paths not available with no partial value", f0)
			}
		})
	}
}

// TestChangePlannedPathsNeedTheirProducer proves that the producer of the input
// keys cannot put changed paths into the facts.
func TestChangePlannedPathsNeedTheirProducer(t *testing.T) {
	t.Parallel()

	e := newPlannedEnv(t, nil, fakeProducer{
		group: gate.GroupChange, fill: func(_ gate.Change, _ int, f *gate.Facts) error {
			f.Change.Available, f.Change.InputKeys = true, []string{"cidr"}
			f.Paths.Changed = []string{"main.tf"}

			return nil
		},
	})

	if _, err := e.svc.Evaluate(t.Context(), e.change(t, "web")); err != nil {
		t.Fatal(err)
	}

	if f := e.onlyRecord(t).Units[0].Facts; !f.Change.Available || f.Paths.Available || len(f.Paths.Changed) != 0 {
		t.Fatalf("facts = %+v, want known keys and no paths", f)
	}
}

// TestChangePointsSchema proves that the save and the evaluation of each point of
// a change use the fact schema 1.1.
func TestChangePointsSchema(t *testing.T) {
	t.Parallel()

	for _, point := range []gate.DecisionPoint{
		gate.PointChangePropose, gate.PointChangePlanned, gate.PointChangeApply,
	} {
		svc, _ := newObjectService(t, cedargo.New())
		g := planGateAt(point)

		saved, err := svc.PutGate(t.Context(), g, 0, "", callerEntry())
		if err != nil {
			t.Fatalf("%s: PutGate() = %v", point, err)
		}

		if v := saved.CheckedWith.Schema; v.Subject != string(point) || v.Major != 1 || v.Minor != 1 {
			t.Errorf("%s: the gate was checked with %+v, want 1.1", point, v)
		}
	}
}

// planGateAt returns a gate at point that reads the input keys.
func planGateAt(point gate.DecisionPoint) gate.Gate {
	return gate.Gate{
		Scope: gate.NamespaceScope("acme"), ID: "keys", Version: 0, DecisionPoint: point,
		Condition: `!context.change.available || context.change.inputKeys.contains("cidr")`, Unless: "",
		Outcome: gate.OutcomeDeny, Message: "no", Mode: gate.ModeEnforce, OnError: gate.OnErrorFail, Final: false,
		CheckedWith: gate.CheckedWith{Engine: "", Schema: gate.SchemaVersion{Subject: "", Major: 0, Minor: 0}},
		State:       "", Reads: nil,
	}
}

// TestChangePlannedDropsUnknownPaths proves that a producer that gives paths and
// says that they are not known leaves no path in the facts.
func TestChangePlannedDropsUnknownPaths(t *testing.T) {
	t.Parallel()

	e := newPlannedEnv(t, nil, fakeProducer{
		group: gate.GroupPaths, fill: func(_ gate.Change, _ int, f *gate.Facts) error {
			f.Paths.Changed = []string{"stale.tf"}
			f.Paths.Touches = map[gate.ID]bool{"network": true}

			return nil
		},
	})
	e.putPathSet(t, atNamespace, "network")

	if _, err := e.svc.Evaluate(t.Context(), e.change(t, "web")); err != nil {
		t.Fatal(err)
	}

	if f := e.onlyRecord(t).Units[0].Facts.Paths; f.Available || len(f.Changed) != 0 || f.Touches["network"] {
		t.Fatalf("paths = %+v, want not available, no path and no match", f)
	}
}

// TestChangePlannedGateOnUnknownInputKeys proves that a gate that treats unknown
// keys as a match denies, and that the same gate allows a change with other keys.
func TestChangePlannedGateOnUnknownInputKeys(t *testing.T) {
	t.Parallel()

	const cidr = `!context.change.available || context.change.inputKeys.contains("cidr")`

	for name, tc := range map[string]struct {
		producers []gate.Producer
		denied    bool
	}{
		"the keys are not known": {producers: nil, denied: true},
		"the key changes":        {producers: []gate.Producer{changeProducer("cidr")}, denied: true},
		"another key changes":    {producers: []gate.Producer{changeProducer("region")}, denied: false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			e := newPlannedEnv(t, nil, tc.producers...)
			e.putPlannedGate(t, newSWGate(atUnit, "cidr", cidr, gate.OutcomeDeny, ""))

			_, err := e.svc.Evaluate(t.Context(), e.change(t, "web"))

			if _, refused := errors.AsType[*gate.RefusalError](err); refused != tc.denied || (err != nil) != tc.denied {
				t.Fatalf("Evaluate() = %v, want denied %t", err, tc.denied)
			}
		})
	}
}

// TestChangePlannedNegativeMembershipNeedsTheGuard proves that an unavailable
// value cannot make a negative membership condition pass. A gate that requires
// the flag on the evaluated branch does not match unknown keys when it checks
// absence, and a gate that matches unknown keys does so only when it names
// !change.available itself.
func TestChangePlannedNegativeMembershipNeedsTheGuard(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		condition string
		producers []gate.Producer
		denied    bool
	}{
		"guarded absence, unknown keys": {
			condition: `context.change.available && !context.change.inputKeys.contains("cidr")`,
			producers: nil, denied: false,
		},
		"guarded absence, another key": {
			condition: `context.change.available && !context.change.inputKeys.contains("cidr")`,
			producers: []gate.Producer{changeProducer("region")}, denied: true,
		},
		"guarded absence, the key": {
			condition: `context.change.available && !context.change.inputKeys.contains("cidr")`,
			producers: []gate.Producer{changeProducer("cidr")}, denied: false,
		},
		"fail-closed absence, unknown keys": {
			condition: `!context.change.available || !context.change.inputKeys.contains("cidr")`,
			producers: nil, denied: true,
		},
		"fail-closed absence, the key": {
			condition: `!context.change.available || !context.change.inputKeys.contains("cidr")`,
			producers: []gate.Producer{changeProducer("cidr")}, denied: false,
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			e := newPlannedEnv(t, nil, tc.producers...)
			e.putPlannedGate(t, newSWGate(atUnit, "absence", tc.condition, gate.OutcomeDeny, ""))

			_, err := e.svc.Evaluate(t.Context(), e.change(t, "web"))

			if _, refused := errors.AsType[*gate.RefusalError](err); refused != tc.denied || (err != nil) != tc.denied {
				t.Fatalf("Evaluate() = %v, want denied %t", err, tc.denied)
			}
		})
	}
}

// TestChangePlannedNeedsTheExternalChecks proves that a failing producer of a
// group with no flag stops the evaluation, because no fact could say that its
// value is not known.
func TestChangePlannedNeedsTheExternalChecks(t *testing.T) {
	t.Parallel()

	e := newPlannedEnv(t, nil, failingProducer(gate.GroupExternalChecks))

	_, err := e.svc.Evaluate(t.Context(), e.change(t, "web"))
	if !errors.Is(err, gate.ErrUnavailable) || strings.Contains(err.Error(), errProducer.Error()) {
		t.Fatalf("Evaluate() = %v, want ErrUnavailable that hides the cause", err)
	}

	if rec := e.onlyRecord(t); rec.Result != gate.ResultError {
		t.Fatalf("result = %s, want %s", rec.Result, gate.ResultError)
	}
}

func TestChangePlannedProducerWritesOnlyItsGroup(t *testing.T) {
	t.Parallel()

	greedy := fakeProducer{group: gate.GroupChange, fill: func(_ gate.Change, _ int, f *gate.Facts) error {
		f.Principal.Kind, f.Source.Protected, f.Plan.Available = gate.PrincipalAgent, true, true

		return nil
	}}
	e := newPlannedEnv(t, nil, greedy)
	c := e.change(t, "web")
	c.Source.Protected = false

	if _, err := e.svc.Evaluate(t.Context(), c); err != nil {
		t.Fatal(err)
	}

	f := e.onlyRecord(t).Units[0].Facts
	if f.Principal.Kind != gate.PrincipalPerson || f.Source.Protected || f.Plan.Available {
		t.Fatalf("facts = %+v, want nothing that the producer of change wrote in another group", f)
	}
}

func TestChangePlannedEngineDown(t *testing.T) {
	t.Parallel()

	enforced := newSWGate(atUnit, "g", destroys, gate.OutcomeWarn, "")

	for name, tc := range map[string]struct {
		gate    swGate
		wantErr error
	}{
		"enforce":  {gate: enforced, wantErr: gate.ErrUnavailable},
		"evaluate": {gate: enforced.inEvaluate(), wantErr: nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			e := newPlannedEnv(t, errEngineDown, changeProducer(), planProducer(1))
			e.putPlannedGate(t, tc.gate)

			if _, err := e.svc.Evaluate(t.Context(), e.change(t, "web")); !errors.Is(err, tc.wantErr) {
				t.Fatalf("Evaluate() = %v, want %v", err, tc.wantErr)
			}

			if rec := e.onlyRecord(t); !rec.Units[0].Gates[0].Error {
				t.Fatalf("record = %+v, want the gate in error", rec)
			}
		})
	}
}

func TestChangePlannedTruncatesTheLargestSet(t *testing.T) {
	t.Parallel()

	large := make([]string, 0, 3000)
	for range cap(large) {
		large = append(large, strings.Repeat("k", 100))
	}

	plan := fakeProducer{group: gate.GroupPlan, fill: func(_ gate.Change, _ int, f *gate.Facts) error {
		f.Plan = gate.PlanFacts{
			Available: true, Add: 7, Change: 0, Replace: 0, Destroy: 0, ResourceTypes: []string{"aws_vpc"},
		}

		return nil
	}}
	e := newPlannedEnv(t, nil, changeProducer(large...), plan)

	d, err := e.svc.Evaluate(t.Context(), e.change(t, "web"))
	if err != nil {
		t.Fatal(err)
	}

	f := e.onlyRecord(t).Units[0].Facts
	if !slices.Equal(f.Document.Truncated, []string{"change.inputKeys"}) || len(f.Change.InputKeys) != 0 ||
		f.Plan.Add != 7 || !slices.Equal(f.Plan.ResourceTypes, []string{"aws_vpc"}) {
		t.Fatalf("facts = %+v, want only the input keys emptied", f)
	}

	if d.Result != gate.ResultWarn || len(d.Warnings) != 1 || !strings.Contains(d.Warnings[0], "change.inputKeys") {
		t.Fatalf("decision = %+v, want a warning that names the emptied set", d)
	}
}

func TestChangePlannedDocumentAboveTheLimit(t *testing.T) {
	t.Parallel()

	// No set that the server can empty holds the name of a check.
	checks := fakeProducer{group: gate.GroupExternalChecks, fill: func(_ gate.Change, _ int, f *gate.Facts) error {
		f.ExternalChecks.Failed = []string{strings.Repeat("c", gate.MaxFactDocumentBytes)}

		return nil
	}}
	e := newPlannedEnv(t, nil, changeProducer("region"), checks)

	if _, err := e.svc.Evaluate(t.Context(), e.change(t, "web")); !errors.Is(err, gate.ErrLimit) ||
		errors.Is(err, gate.ErrUnavailable) || !strings.Contains(err.Error(), string(gate.CauseDocumentLimit)) {
		t.Fatalf("Evaluate() = %v, want ErrLimit and not ErrUnavailable, with the cause", err)
	}
}

func TestChangePlannedApprovalRules(t *testing.T) {
	t.Parallel()

	t.Run("two units with different rules of one ID", func(t *testing.T) {
		t.Parallel()

		e := newPlannedEnv(t, nil, changeProducer(), planProducer(1))
		for _, at := range []string{atUnit, atOtherUnit} {
			e.putRule(t, at, 1, "bob")
			e.putPlannedGate(t, newSWGate(at, "g", destroys, gate.ApprovalOutcome("two-eyes"), ""))
		}

		if _, err := e.svc.Evaluate(t.Context(), e.change(t, "web", "other")); !errors.Is(err, gate.ErrRuleFailed) {
			t.Fatalf("Evaluate() = %v, want ErrRuleFailed", err)
		}
	})

	t.Run("one rule for two units gives one requirement", func(t *testing.T) {
		t.Parallel()

		e := newPlannedEnv(t, nil, changeProducer(), planProducer(1))
		e.putRule(t, atNamespace, 2, "bob", "alice")
		e.putPlannedGate(t, newSWGate(atNamespace, "g", destroys, gate.ApprovalOutcome("two-eyes"), ""))

		d, err := e.svc.Evaluate(t.Context(), e.change(t, "web", "other"))
		if err != nil {
			t.Fatal(err)
		}

		if len(d.Requirements) != 1 || d.Requirements[0].Count != 2 || len(d.Requirements[0].Signatures) != 0 {
			t.Fatalf("requirements = %+v, want one of two approvals with no signature", d.Requirements)
		}
	})
}

// TestChangePlannedHostileChange gives Evaluate a change that no correct
// caller builds. Each one is refused before a record exists.
func TestChangePlannedHostileChange(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		edit func(t *testing.T, c *gate.Change)
		want error
	}{
		"the fence of another namespace": {want: gate.ErrInvalid, edit: func(_ *testing.T, c *gate.Change) {
			c.Fence = namespace.Fence{Namespace: "evil", FailoverVersion: 1}
		}},
		"no change ID": {want: gate.ErrInvalid, edit: func(_ *testing.T, c *gate.Change) { c.Ref.ID = "" }},
		"a state change": {
			want: gate.ErrInvalid,
			edit: func(_ *testing.T, c *gate.Change) { c.Ref.Kind = gate.ChangeStateWrite },
		},
		"state facts": {want: gate.ErrInvalid, edit: func(_ *testing.T, c *gate.Change) {
			c.State = &gate.StateChange{Current: "", Resources: 0, Removed: nil, Unavailable: ""}
		}},
		"a plan lock": {want: gate.ErrInvalid, edit: func(_ *testing.T, c *gate.Change) { c.PlanLock = true }},
		"path sets": {
			want: gate.ErrInvalid,
			edit: func(_ *testing.T, c *gate.Change) { c.PathSets = []gate.PathSet{} },
		},
		"a break-glass": {
			want: gate.ErrUnavailable, edit: func(_ *testing.T, c *gate.Change) { c.BreakGlass = "audit-1" },
		},
		"a state operation": {
			want: gate.ErrInvalid, edit: func(_ *testing.T, c *gate.Change) { c.Operation = gate.OperationLock },
		},
		"no source": {want: gate.ErrInvalid, edit: func(_ *testing.T, c *gate.Change) { c.Source.Kind = "" }},
		"an unknown principal": {
			want: gate.ErrInvalid,
			edit: func(_ *testing.T, c *gate.Change) { c.Subject.Kind = "root" },
		},
		"person with the server credential": {
			want: gate.ErrInvalid,
			edit: func(_ *testing.T, c *gate.Change) { c.Subject.Credential = gate.CredentialServer },
		},
		"agent with the server credential": {
			want: gate.ErrInvalid, edit: func(_ *testing.T, c *gate.Change) {
				c.Subject.Kind = gate.PrincipalAgent
				c.Subject.Credential = gate.CredentialServer
			},
		},
		"an unknown credential": {
			want: gate.ErrInvalid, edit: func(_ *testing.T, c *gate.Change) { c.Subject.Credential = "" },
		},
		"a unit twice": {want: gate.ErrInvalid, edit: func(_ *testing.T, c *gate.Change) {
			c.Units = append(c.Units, c.Units[0])
		}},
		"a unit of another namespace": {want: gate.ErrInvalid, edit: func(t *testing.T, c *gate.Change) {
			t.Helper()

			u, err := identity.UnitObject("opentofu", "evil", "web")
			if err != nil {
				t.Fatal(err)
			}

			c.Units = append(c.Units, u)
		}},
		// The gates of a holder are not read, so an allow would be wrong.
		"a holder": {want: gate.ErrUnavailable, edit: func(_ *testing.T, c *gate.Change) {
			c.Holders = []gate.Scope{gate.NamespaceScope("evil")}
		}},
		"no subject": {want: gate.ErrInvalid, edit: func(_ *testing.T, c *gate.Change) { c.Subject.ID = "" }},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			e := newPlannedEnv(t, nil, changeProducer())
			c := e.change(t, "web")
			tc.edit(t, &c)

			if _, err := e.svc.Evaluate(t.Context(), c); !errors.Is(err, tc.want) {
				t.Fatalf("Evaluate() = %v, want %v", err, tc.want)
			}

			if rs := e.plannedRecords(t); len(rs) != 0 {
				t.Fatalf("got %d records, want none", len(rs))
			}
		})
	}
}

// TestChangePlannedRefusesWhenTheRecordIsLost gives a fence that lost its
// namespace, so the store does not write the record.
func TestChangePlannedRefusesWhenTheRecordIsLost(t *testing.T) {
	t.Parallel()

	e := newPlannedEnv(t, nil, changeProducer())
	c := e.change(t, "web")
	c.Fence.FailoverVersion++

	_, err := e.svc.Evaluate(t.Context(), c)

	var refusal *gate.RefusalError
	if !errors.Is(err, gate.ErrUnavailable) || !errors.As(err, &refusal) || refusal.Record == "" {
		t.Fatalf("Evaluate() = %v, want ErrUnavailable that names the lost record", err)
	}

	if rs := e.plannedRecords(t); len(rs) != 0 {
		t.Fatalf("got %d records, want none", len(rs))
	}
}

// evaluateNoRecord evaluates c and fails the test when the service reached the
// write of the record. The store refuses that write too, so only this tells
// the check of the service from that of the store.
func (e plannedEnv) evaluateNoRecord(ctx context.Context, t *testing.T, c gate.Change) error {
	t.Helper()

	_, err := e.svc.Evaluate(ctx, c)

	if refusal, ok := errors.AsType[*gate.RefusalError](err); ok {
		t.Fatalf("Evaluate() = %v, want an error before the record %s", err, refusal.Record)
	}

	return err
}

func TestChangePlannedChecksTheFenceWithoutTheStore(t *testing.T) {
	t.Parallel()

	e := newPlannedEnv(t, nil, changeProducer())
	c := e.change(t, "web")
	c.Fence.Namespace = "evil"

	if err := e.evaluateNoRecord(t.Context(), t, c); !errors.Is(err, gate.ErrInvalid) {
		t.Fatalf("Evaluate() = %v, want ErrInvalid", err)
	}
}

func TestChangePlannedEndsWithTheContext(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(t.Context())
	stop := fakeProducer{group: gate.GroupChange, fill: func(gate.Change, int, *gate.Facts) error {
		cancel()

		return nil
	}}
	e := newPlannedEnv(t, nil, stop)

	if err := e.evaluateNoRecord(ctx, t, e.change(t, "web")); !errors.Is(err, context.Canceled) {
		t.Fatalf("Evaluate() = %v, want context.Canceled", err)
	}
}

// TestChangePlannedTwoPathSetsWithOneID gives a unit two path sets with one ID.
// The refusal shows the cause, and the log names the path set and both scopes.
func TestChangePlannedTwoPathSetsWithOneID(t *testing.T) {
	t.Parallel()

	var logs bytes.Buffer

	e := plannedEnv{newBreakGlassSWEnv(t, swSetup{
		log:   slog.New(slog.NewTextHandler(&logs, nil)),
		units: plannedUnits(t), engineErr: nil, checkErr: nil, wrap: nil, kinds: fixedKind("production"),
		producers: []gate.Producer{changeProducer(), pathProducer()}, breakGlass: nil, now: plannedNow,
	})}
	e.putPathSet(t, atUnit, "network")
	e.putPathSet(t, atCollection, "network")

	_, err := e.svc.Evaluate(t.Context(), e.change(t, "web"))
	if !errors.Is(err, gate.ErrRuleFailed) || !strings.Contains(err.Error(), string(gate.CausePathSets)) {
		t.Fatalf("Evaluate() = %v, want ErrRuleFailed with the cause", err)
	}

	for _, want := range []string{
		"network", plannedScope(t, atCollection).String(), plannedScope(t, atUnit).String(),
	} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("log = %s, want it to name %s", logs.String(), want)
		}
	}
}

// TestChangePlannedTwoObjectsWithOneID gives a unit the rule of
// its own scope and of its collection. A choice between two rules could ask for
// the weaker approval.
func TestChangePlannedTwoObjectsWithOneID(t *testing.T) {
	t.Parallel()

	t.Run("approval rule", func(t *testing.T) {
		t.Parallel()

		e := newPlannedEnv(t, nil, changeProducer(), planProducer(1))
		e.putRule(t, atUnit, 3, "security")
		e.putRule(t, atCollection, 1, "dev")
		e.putPlannedGate(t, newSWGate(atUnit, "g", destroys, gate.ApprovalOutcome("two-eyes"), ""))

		if _, err := e.svc.Evaluate(t.Context(), e.change(t, "web")); !errors.Is(err, gate.ErrRuleFailed) {
			t.Fatalf("Evaluate() = %v, want ErrRuleFailed", err)
		}

		if rec := e.onlyRecord(t); len(rec.Requirements) != 0 || rec.Result != gate.ResultError {
			t.Fatalf("record = %+v, want an error and no requirement", rec)
		}
	})

	t.Run("approval rule at state.write", func(t *testing.T) {
		t.Parallel()

		e := newPlannedEnv(t, nil)
		e.putRule(t, atUnit, 3, "security")
		e.putRule(t, atCollection, 1, "dev")
		e.putGate(t, newSWGate(atUnit, "g", "true", gate.ApprovalOutcome("two-eyes"), ""))

		_, err := e.svc.Evaluate(t.Context(), swChange(t, e.fence))
		if !errors.Is(err, gate.ErrRuleFailed) || errors.Is(err, gate.ErrDenied) ||
			!strings.Contains(err.Error(), plannedScope(t, atCollection).String()) {
			t.Fatalf("Evaluate() = %v, want ErrRuleFailed that names the scopes", err)
		}
	})
}

// engineFailure is a way in which the engine fails, with the OnError of the
// gate in enforce mode and the refusal.
type engineFailure struct {
	engineErr error
	onError   gate.OnError
	wantErr   error
}

// engineFailures returns each engine failure with each OnError. Only an engine
// that does not answer counts as no match, and only for a gate that skips.
func engineFailures() map[string]engineFailure {
	return map[string]engineFailure{
		"broken, fail":     {engineErr: errEngineDown, onError: gate.OnErrorFail, wantErr: gate.ErrUnavailable},
		"broken, skip":     {engineErr: errEngineDown, onError: gate.OnErrorSkip, wantErr: gate.ErrUnavailable},
		"bad answer, skip": {engineErr: badAnswer(), onError: gate.OnErrorSkip, wantErr: gate.ErrUnavailable},
		"no answer, fail":  {engineErr: noAnswer(), onError: gate.OnErrorFail, wantErr: gate.ErrUnavailable},
		"no answer, skip":  {engineErr: noAnswer(), onError: gate.OnErrorSkip, wantErr: nil},
	}
}

// TestStateWriteCheckOfAGateFails has an engine that cannot check a gate in
// evaluate mode, which comes before one in enforce mode. The engine is the
// fault, so the refusal is not the fault of the second gate.
func TestStateWriteCheckOfAGateFails(t *testing.T) {
	t.Parallel()

	for name, tc := range engineFailures() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			e := newPlannedEnvWith(t, plannedUnits(t), nil, tc.engineErr)
			e.putGate(t, newSWGate(atUnit, "a", "true", gate.OutcomeWarn, "").inEvaluate())

			b := newSWGate(atUnit, "b", "true", gate.OutcomeDeny, "")
			b.onError = tc.onError
			e.putGate(t, b)

			_, err := e.svc.Evaluate(t.Context(), swChange(t, e.fence))
			if !errors.Is(err, tc.wantErr) || errors.Is(err, gate.ErrRuleFailed) {
				t.Fatalf("Evaluate() = %v, want %v", err, tc.wantErr)
			}
		})
	}
}

// TestChangePlannedApproverPolicy gives a rule whose approvers do not count on a
// production installation. The change is refused, because it would wait forever.
func TestChangePlannedApproverPolicy(t *testing.T) {
	t.Parallel()

	e := plannedEnv{newBreakGlassSWEnv(t, swSetup{
		log:   slog.New(slog.DiscardHandler),
		units: plannedUnits(t), engineErr: nil, checkErr: nil, kinds: fixedKind("production"),
		wrap: func(st *sqlite.Store) gate.Store {
			return approverStore{Store: st, approvers: users("dev:admin")}
		},
		producers: []gate.Producer{changeProducer(), planProducer(1)}, breakGlass: nil, now: plannedNow,
	})}
	e.putRule(t, atNamespace, 1, "bob")
	e.putPlannedGate(t, newSWGate(atUnit, "g", destroys, gate.ApprovalOutcome("two-eyes"), ""))

	_, err := e.svc.Evaluate(t.Context(), e.change(t, "web"))

	refusal, ok := errors.AsType[*gate.RefusalError](err)
	if !ok || !errors.Is(err, gate.ErrDenied) ||
		!strings.Contains(strings.Join(refusal.Messages, ""), "The change needs") {
		t.Fatalf("Evaluate() = %#v, want a deny of the change", err)
	}
}

// TestChangePlannedCheckOfAGateFails has a gate in evaluate mode before one in
// enforce mode. The engine is the fault, so the order of the gates does not
// change the refusal.
func TestChangePlannedCheckOfAGateFails(t *testing.T) {
	t.Parallel()

	for name, tc := range engineFailures() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			e := newPlannedEnvWith(t, plannedUnits(t), nil, tc.engineErr, changeProducer(), planProducer(1))
			e.putPlannedGate(t, newSWGate(atUnit, "a", destroys, gate.OutcomeDeny, "").inEvaluate())

			enforced := newSWGate(atUnit, "b", destroys, gate.OutcomeDeny, "")
			enforced.onError = tc.onError
			e.putPlannedGate(t, enforced)

			_, err := e.svc.Evaluate(t.Context(), e.change(t, "web"))
			if !errors.Is(err, tc.wantErr) || errors.Is(err, gate.ErrRuleFailed) {
				t.Fatalf("Evaluate() = %v, want %v", err, tc.wantErr)
			}
		})
	}
}

// TestChangePlannedEngineDownPerUnit has two units, and a gate in error on one
// of them only. The other unit shows no error.
func TestChangePlannedEngineDownPerUnit(t *testing.T) {
	t.Parallel()

	e := newPlannedEnv(t, noAnswer(), changeProducer(), planProducer(1))
	e.putPlannedGate(t, newSWGate(atUnit, "g", destroys, gate.OutcomeDeny, ""))

	if _, err := e.svc.Evaluate(t.Context(), e.change(t, "web", "other")); !errors.Is(err, gate.ErrUnavailable) {
		t.Fatalf("Evaluate() = %v, want ErrUnavailable", err)
	}

	rec := e.onlyRecord(t)
	if rec.Result != gate.ResultError || rec.Units[0].Result != gate.ResultError ||
		rec.Units[1].Result != gate.ResultAllow {
		t.Fatalf("record = %+v, want an error of the change and of the first unit only", rec)
	}
}

// TestChangePlannedInvalidGateKeepsItsDiagnostic has a gate that is not valid
// beside a gate that skips an engine with no answer. The refusal is the fault of
// the first gate, and its record keeps the message of the engine.
func TestChangePlannedInvalidGateKeepsItsDiagnostic(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct{ evaluate, check error }{
		"no answer to the evaluation":      {evaluate: noAnswer(), check: nil},
		"no answer to the check of gate b": {evaluate: nil, check: lateCheckError{gate: "b", err: noAnswer()}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			e := newPlannedEnvWith(t, plannedUnits(t), tc.evaluate, tc.check, changeProducer(), planProducer(1))
			e.putPlannedGate(t, newSWGate(atUnit, "a", "context.nothing > 0", gate.OutcomeDeny, ""))
			e.putPlannedGate(t, newSWGate(atUnit, "b", destroys, gate.OutcomeDeny, "").skippingErrors())

			_, err := e.svc.Evaluate(t.Context(), e.change(t, "web"))
			if !errors.Is(err, gate.ErrRuleFailed) || errors.Is(err, gate.ErrUnavailable) {
				t.Fatalf("Evaluate() = %v, want ErrRuleFailed", err)
			}

			if d := e.onlyRecord(t).Units[0].Gates[0].Diagnostic; !strings.Contains(d, "nothing") {
				t.Fatalf("diagnostic = %q, want the message of the engine", d)
			}
		})
	}
}

// TestChangePlannedBrokenEngineKeepsTheSkipOfAnInvalidGate has a gate that is
// not valid and skips its own error. The broken engine does not take that away:
// the only valid gate is in evaluate mode.
func TestChangePlannedBrokenEngineKeepsTheSkipOfAnInvalidGate(t *testing.T) {
	t.Parallel()

	e := newPlannedEnv(t, errEngineDown, changeProducer(), planProducer(1))
	e.putPlannedGate(t, newSWGate(atUnit, "a", "context.nothing > 0", gate.OutcomeDeny, "").skippingErrors())
	e.putPlannedGate(t, newSWGate(atUnit, "b", destroys, gate.OutcomeDeny, "").inEvaluate())

	if _, err := e.svc.Evaluate(t.Context(), e.change(t, "web")); err != nil {
		t.Fatalf("Evaluate() = %v, want nil", err)
	}

	if gates := e.onlyRecord(t).Units[0].Gates; !gates[0].Skipped || gates[1].Skipped || !gates[1].Error {
		t.Fatalf("gates = %+v, want the gate a skipped and the gate b in error", gates)
	}
}

func TestChangePlannedMessageShowsNoUnknownCount(t *testing.T) {
	t.Parallel()

	e := newPlannedEnv(t, nil, changeProducer(), failingProducer(gate.GroupPlan))
	e.putPlannedGate(t, newSWGate(
		atUnit, "g", "!context.plan.available", gate.OutcomeDeny,
		"Known: {{ plan.available }}. Destroys {{ plan.destroy }}. By {{ principal.kind }}.",
	))

	_, err := e.svc.Evaluate(t.Context(), e.change(t, "web"))

	refusal, ok := errors.AsType[*gate.RefusalError](err)
	if !ok || !slices.Equal(refusal.Messages, []string{"Known: false. Destroys unavailable. By person."}) {
		t.Fatalf("Evaluate() = %#v, want a message that shows no count", err)
	}
}

// TestChangePlannedUnknownPlanIsNotNoChanges proves that a gate which names the
// unknown plan holds a change whose plan the server cannot read: with no producer of
// the plan facts, with a producer that gives no plan, and with one that fails. A count
// of 0 in such facts never reads as a plan with no changes.
func TestChangePlannedUnknownPlanIsNotNoChanges(t *testing.T) {
	t.Parallel()

	noPlan := fakeProducer{group: gate.GroupPlan, fill: func(gate.Change, int, *gate.Facts) error { return nil }}

	for name, producers := range map[string][]gate.Producer{
		"no producer":      {changeProducer()},
		"no plan":          {changeProducer(), noPlan},
		"a failed reading": {changeProducer(), failingProducer(gate.GroupPlan)},
	} {
		for _, tc := range []struct {
			condition string
			outcome   gate.Outcome
			want      gate.Result
		}{
			{"!context.plan.available", gate.OutcomeDeny, gate.ResultDeny},
			{"!context.plan.available || context.plan.destroy > 0", gate.OutcomeDeny, gate.ResultDeny},
			{
				"!context.plan.available || context.plan.destroy > 0", gate.ApprovalOutcome("two-eyes"),
				gate.ResultAwaitingApproval,
			},
		} {
			t.Run(name+"/"+string(tc.want)+"/"+tc.condition, func(t *testing.T) {
				t.Parallel()

				e := newPlannedEnv(t, nil, producers...)
				e.putRule(t, atNamespace, 1, "bob")
				e.putPlannedGate(t, newSWGate(atUnit, "g", tc.condition, tc.outcome, ""))

				d, err := e.svc.Evaluate(t.Context(), e.change(t, "web"))
				checkPlannedOutcome(t, d, err, e.onlyRecord(t), tc.want)
			})
		}
	}
}

// TestChangePlannedProducerCannotChangeTheInput has a producer that writes into
// each slice that it gets.
func TestChangePlannedProducerCannotChangeTheInput(t *testing.T) {
	t.Parallel()

	hostile := fakeProducer{group: gate.GroupChange, fill: func(c gate.Change, _ int, _ *gate.Facts) error {
		c.Units[0] = c.Units[1]
		c.PathSets[0].ID, c.PathSets[0].Version = "evil", 99
		c.PathSets[0].Globs[0] = "**"
		c.Subject.GroupIDs[0] = "exempt"
		c.Subject.Job.Units[0] = c.Units[1]
		c.Subject.Job.PassedApply = true

		return nil
	}}

	var seen gate.PathSet

	paths := pathProducer()
	fill := paths.fill
	paths.fill = func(c gate.Change, unit int, f *gate.Facts) error {
		seen = c.PathSets[0]

		return fill(c, unit, f)
	}

	e := newPlannedEnv(t, nil, hostile, paths)
	e.putPathSet(t, atNamespace, "network")
	e.putPlannedGate(t, newSWGate(
		atUnit, "g", `!(principal in OpenDustpan::Group::"exempt")`, gate.OutcomeWarn, "",
	))

	c := e.change(t, "web", "other")
	c.Subject.GroupIDs = []string{"dev"}
	c.Subject.Job = &gate.JobClaim{
		Job: "job-1", Phase: "", PassedApply: false, Units: []identity.Object{swUnit(t, "web")}, Ref: "",
		RefProtected: false, EventSource: "",
	}

	d, err := e.svc.Evaluate(t.Context(), c)
	if err != nil || d.Result != gate.ResultWarn {
		t.Fatalf("Evaluate() = %q, %v, want the warning of a principal outside the group", d.Result, err)
	}

	if c.Subject.GroupIDs[0] != "dev" || c.Subject.Job.PassedApply || c.Subject.Job.Units[0] != swUnit(t, "web") {
		t.Fatalf("subject = %+v, want it unchanged", c.Subject)
	}

	rec := e.onlyRecord(t)
	want := gate.PathSetVersion{Scope: gate.NamespaceScope("acme"), ID: "network", Version: 1}

	if c.Units[0] != swUnit(t, "web") || !slices.Equal(rec.PathSets, []gate.PathSetVersion{want}) {
		t.Fatalf("units = %v, path sets = %+v, want both unchanged", c.Units, rec.PathSets)
	}

	if seen.ID != want.ID || seen.Version != want.Version || !slices.Equal(seen.Globs, []string{"modules/**"}) {
		t.Fatalf("the next producer got %+v, want the path set of the record", seen)
	}
}

// TestChangePlannedDropsAPartialValue has a producer that gives values, no error
// and no flag.
func TestChangePlannedDropsAPartialValue(t *testing.T) {
	t.Parallel()

	partial := fakeProducer{group: gate.GroupPlan, fill: func(_ gate.Change, _ int, f *gate.Facts) error {
		f.Plan.Destroy = 99

		return nil
	}}
	e := newPlannedEnv(t, nil, changeProducer(), partial)

	if _, err := e.svc.Evaluate(t.Context(), e.change(t, "web")); err != nil {
		t.Fatal(err)
	}

	if p := e.onlyRecord(t).Units[0].Facts.Plan; p.Available || p.Destroy != 0 {
		t.Fatalf("plan = %+v, want no partial value", p)
	}
}

// TestChangePlannedTruncatesInOrder needs two sets emptied. The second largest
// goes after the largest, and the path facts stay.
func TestChangePlannedTruncatesInOrder(t *testing.T) {
	t.Parallel()

	list := func(n int) []string {
		out := make([]string, n)
		for i := range out {
			out[i] = strings.Repeat("k", 100)
		}

		return out
	}
	change := fakeProducer{group: gate.GroupChange, fill: func(_ gate.Change, _ int, f *gate.Facts) error {
		f.Change.Available, f.Change.InputKeys, f.Change.SecretKeys = true, list(10), list(3000)
		// The producer of another group cannot give the changed paths.
		f.Paths.Changed = list(1)

		return nil
	}}
	paths := fakeProducer{group: gate.GroupPaths, fill: func(c gate.Change, i int, f *gate.Facts) error {
		err := pathProducer().fill(c, i, f)
		f.Paths.Changed = list(4000)
		f.Paths.Only["network"] = true

		return err
	}}
	e := newPlannedEnv(t, nil, change, paths)
	e.putPathSet(t, atNamespace, "network")

	if _, err := e.svc.Evaluate(t.Context(), e.change(t, "web")); err != nil {
		t.Fatal(err)
	}

	f := e.onlyRecord(t).Units[0].Facts
	if !slices.Equal(f.Document.Truncated, []string{"paths.changed", "change.secretKeys"}) ||
		len(f.Change.InputKeys) != 10 || !f.Paths.Touches["network"] || !f.Paths.Only["network"] {
		t.Fatalf("truncated = %q, want the two largest sets in order and the path facts kept", f.Document.Truncated)
	}
}

func TestChangePlannedEvaluateModeRecordsTheMatch(t *testing.T) {
	t.Parallel()

	e := newPlannedEnv(t, nil, changeProducer(), planProducer(1))
	e.putPlannedGate(t, newSWGate(atUnit, "g", destroys, gate.OutcomeDeny, "").inEvaluate())

	if _, err := e.svc.Evaluate(t.Context(), e.change(t, "web")); err != nil {
		t.Fatal(err)
	}

	if g := e.onlyRecord(t).Units[0].Gates; len(g) != 1 || !g[0].Matched || g[0].Mode != gate.ModeEvaluate {
		t.Fatalf("gates = %+v, want one match in evaluate mode", g)
	}
}

func TestNewServiceRefusesAProducerThatNeverRuns(t *testing.T) {
	t.Parallel()

	for name, producers := range map[string][]gate.Producer{
		"two of one group":         {planProducer(0), planProducer(1)},
		"a group of the service":   {fakeProducer{group: gate.GroupPrincipal, fill: nil}},
		"the state of the service": {fakeProducer{group: gate.GroupState, fill: nil}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			if _, err := newServiceWithProducers(producers); !errors.Is(err, gate.ErrInvalid) {
				t.Fatalf("NewService() = %v, want ErrInvalid", err)
			}
		})
	}
}

// TestChangePlannedSourceTrigger proves that the start of a run trigger reaches
// the gates as its own source kind: a gate on schedule lets it through, and a
// gate on trigger refuses it.
func TestChangePlannedSourceTrigger(t *testing.T) {
	t.Parallel()

	for kind, denied := range map[string]bool{"schedule": false, "trigger": true} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()

			e := newPlannedEnv(t, nil, changeProducer())
			e.putPlannedGate(t, newSWGate(
				atNamespace, "no-"+kind, `context.source.kind == "`+kind+`"`, gate.OutcomeDeny, "",
			))

			c := e.change(t, "web")
			c.Source.Kind = gate.SourceTrigger

			d, err := e.svc.Evaluate(t.Context(), c)
			if (d.Result == gate.ResultAllow) == denied || errors.Is(err, gate.ErrDenied) != denied {
				t.Fatalf("result = %q, %v, want denied %v", d.Result, err, denied)
			}
		})
	}
}
