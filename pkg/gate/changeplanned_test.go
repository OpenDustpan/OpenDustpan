package gate_test

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/collection"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// errProducer is the error of a producer that fails.
var errProducer = errors.New("secret detail of the producer")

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
		f.Change.InputKeys = keys

		return nil
	}}
}

// pathProducer says that each path set of the unit is touched.
func pathProducer() fakeProducer {
	return fakeProducer{group: gate.GroupPaths, fill: func(c gate.Change, _ int, f *gate.Facts) error {
		f.Paths = gate.PathFacts{Available: true, Touches: map[gate.ID]bool{}, Only: map[gate.ID]bool{}}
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

// failingProducer writes a partial value and fails.
func failingProducer(group gate.Group) fakeProducer {
	return fakeProducer{group: group, fill: func(_ gate.Change, _ int, f *gate.Facts) error {
		f.Plan.Available, f.Plan.Destroy = true, 99
		f.Change.InputKeys = []string{"partial"}

		return errProducer
	}}
}

// plannedEnv is a service over a real store with the producers of a test.
type plannedEnv struct{ swEnv }

func newPlannedEnv(t *testing.T, engineErr error, producers ...gate.Producer) plannedEnv {
	t.Helper()

	return plannedEnv{newBreakGlassSWEnv(t, swSetup{
		units: swUnits{
			collections: map[string]collection.Name{},
			labels:      map[string][]string{swUnit(t, "web").String(): {"env=prod"}},
		},
		engineErr:  engineErr,
		wrap:       nil,
		kinds:      fixedKind("production"),
		producers:  producers,
		breakGlass: nil,
		now:        nil,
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
			ID: "alice", PrincipalID: "", GroupIDs: nil, Kind: gate.PrincipalPerson,
			Credential: gate.CredentialAccessToken, AuthAt: time.Now(), BreakGlassAccount: false, Job: nil,
		},
		Source: gate.SourceFacts{
			Kind: gate.SourceForge, Ref: "refs/heads/main", Protected: true, Commit: "abc123", UpstreamUnit: "",
		},
		Author: "alice", Operation: gate.OperationApply, Units: objs, Holders: nil, PlanLock: false, BreakGlass: "",
		Fence: e.fence, State: nil, PathSets: nil,
	}
}

func (e plannedEnv) putPlannedGate(t *testing.T, g swGate) {
	t.Helper()

	obj := gate.Gate{
		Scope: scopeAt(t, g.at), ID: gate.ID(g.id), Version: 0, DecisionPoint: gate.PointChangePlanned,
		Condition: g.condition, Unless: "", Outcome: g.outcome, Message: g.message, Mode: g.mode, OnError: g.onError,
		Final: false, State: "", Reads: nil,
		CheckedWith: gate.CheckedWith{
			Engine: "test/1", Schema: gate.SchemaVersion{Subject: string(gate.PointChangePlanned), Major: 1, Minor: 0},
		},
	}

	if _, err := e.store.Gates().Put(t.Context(), obj, 0, e.fence, swEntry()); err != nil {
		t.Fatalf("put gate %s: %v", g.id, err)
	}
}

func (e plannedEnv) putPathSet(t *testing.T, at, id string) {
	t.Helper()

	set := gate.PathSet{Scope: scopeAt(t, at), ID: gate.ID(id), Version: 0, Globs: []string{"modules/**"}}
	if _, err := e.store.PathSets().Put(t.Context(), set, 0, e.fence, swEntry()); err != nil {
		t.Fatalf("put path set %s: %v", id, err)
	}
}

func (e plannedEnv) putRule(t *testing.T, at, id string, count int, users ...string) {
	t.Helper()

	rule := gate.ApprovalRule{
		Scope: scopeAt(t, at), ID: gate.ID(id), Version: 0,
		Approvers: gate.Approvers{Groups: nil, GroupIDs: nil, Users: users, UnitOwners: false, UserIDs: nil},
		Count:     count, AuthorMayApprove: false, FreshAuth: gate.NoFreshAuth(), Timeout: 0,
	}
	if _, err := e.store.ApprovalRules().Put(t.Context(), rule, 0, e.fence, swEntry()); err != nil {
		t.Fatalf("put rule %s: %v", id, err)
	}
}

func (e plannedEnv) plannedRecords(t *testing.T) []gate.Record {
	t.Helper()

	rs, err := e.store.Records().Query(t.Context(), "acme", gate.RecordQuery{
		Point: gate.PointChangePlanned, From: time.Unix(0, 0), To: time.Now().Add(time.Hour),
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
			e.putRule(t, atNamespace, "two-eyes", 2, "bob")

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
		rec.Schema.String() != "change.planned/1.0" {
		t.Fatalf("record = %+v, want job-1 of alice with the schema change.planned/1.0", rec)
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
		gate.GroupUnit:           `{"tool":"opentofu","collection":"","labels":["env=prod"]}`,
		gate.GroupOperation:      `{"kind":"apply"}`,
		gate.GroupChange:         `{"inputKeys":["region"],"secretKeys":[],"truncatedKeys":[],"paths":[]}`,
		gate.GroupPlan:           `{"available":true,"add":0,"change":0,"replace":0,"destroy":2,"resourceTypes":[]}`,
		gate.GroupPaths:          `{"available":true,"touches":{"network":true},"only":{"network":false}}`,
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
			f.Paths = gate.PathFacts{Available: true, Touches: map[gate.ID]bool{}, Only: map[gate.ID]bool{}}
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
			if f.Plan.Available || f.Plan.Destroy != 0 || len(f.Change.InputKeys) != 0 {
				t.Fatalf("facts = %+v, want no partial value", f)
			}

			none := map[gate.ID]bool{"network": false}
			if f.Paths.Available || !maps.Equal(f.Paths.Touches, none) || !maps.Equal(f.Paths.Only, none) {
				t.Fatalf("paths = %+v, want one false entry for each path set", f.Paths)
			}
		})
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

func TestChangePlannedNeedsTheChangeFacts(t *testing.T) {
	t.Parallel()

	for name, producers := range map[string][]gate.Producer{
		"no producer":    nil,
		"failing":        {failingProducer(gate.GroupChange)},
		"another group":  {planProducer(0)},
		"a nil producer": {nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			e := newPlannedEnv(t, nil, producers...)

			if _, err := e.svc.Evaluate(t.Context(), e.change(t, "web")); !errors.Is(err, gate.ErrUnavailable) {
				t.Fatalf("Evaluate() = %v, want ErrUnavailable", err)
			}

			if rs := e.plannedRecords(t); len(rs) != 0 {
				t.Fatalf("got %d records, want none", len(rs))
			}
		})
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

	if _, err := e.svc.Evaluate(t.Context(), e.change(t, "web")); !errors.Is(err, gate.ErrLimit) {
		t.Fatalf("Evaluate() = %v, want ErrLimit", err)
	}
}

func TestChangePlannedApprovalRules(t *testing.T) {
	t.Parallel()

	t.Run("two units with different rules of one ID", func(t *testing.T) {
		t.Parallel()

		e := newPlannedEnv(t, nil, changeProducer(), planProducer(1))
		for _, at := range []string{atUnit, atOtherUnit} {
			e.putRule(t, at, "two-eyes", 1, "bob")
			e.putPlannedGate(t, newSWGate(at, "g", destroys, gate.ApprovalOutcome("two-eyes"), ""))
		}

		if _, err := e.svc.Evaluate(t.Context(), e.change(t, "web", "other")); !errors.Is(err, gate.ErrRuleFailed) {
			t.Fatalf("Evaluate() = %v, want ErrRuleFailed", err)
		}
	})

	t.Run("one rule for two units gives one requirement", func(t *testing.T) {
		t.Parallel()

		e := newPlannedEnv(t, nil, changeProducer(), planProducer(1))
		e.putRule(t, atNamespace, "two-eyes", 2, "bob")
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
		"a namespace as a holder": {want: gate.ErrInvalid, edit: func(_ *testing.T, c *gate.Change) {
			c.Holders = []gate.Scope{gate.NamespaceScope("evil")}
		}},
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

// lostRecords is a gate store whose records cannot be written.
type lostRecords struct{ *sqlite.Store }

//nolint:ireturn // The method implements gate.Store, which returns the port.
func (s lostRecords) Records() gate.Records { return failPut{s.Store.Records()} }

type failPut struct{ gate.Records }

func (failPut) Put(context.Context, gate.Record, namespace.Fence) error { return errProducer }

func TestChangePlannedRefusesWhenTheRecordIsLost(t *testing.T) {
	t.Parallel()

	e := plannedEnv{newBreakGlassSWEnv(t, swSetup{
		units: swUnits{collections: nil, labels: nil}, engineErr: nil,
		wrap: func(s *sqlite.Store) gate.Store { return lostRecords{s} }, kinds: fixedKind("production"),
		producers: []gate.Producer{changeProducer()}, breakGlass: nil, now: nil,
	})}

	if _, err := e.svc.Evaluate(t.Context(), e.change(t, "web")); !errors.Is(err, gate.ErrUnavailable) {
		t.Fatalf("Evaluate() = %v, want ErrUnavailable", err)
	}
}

// keepRecords is a gate store that accepts each record and checks nothing, so
// a test reaches the check of the service and not that of the store.
type keepRecords struct{ *sqlite.Store }

//nolint:ireturn // The method implements gate.Store, which returns the port.
func (s keepRecords) Records() gate.Records { return keepPut{s.Store.Records()} }

type keepPut struct{ gate.Records }

func (keepPut) Put(context.Context, gate.Record, namespace.Fence) error { return nil }

// newKeepRecordsEnv is newPlannedEnv with a store that accepts each record.
func newKeepRecordsEnv(t *testing.T, producer gate.Producer) plannedEnv {
	t.Helper()

	return plannedEnv{newBreakGlassSWEnv(t, swSetup{
		units: swUnits{collections: nil, labels: nil}, engineErr: nil,
		wrap: func(s *sqlite.Store) gate.Store { return keepRecords{s} }, kinds: fixedKind("production"),
		producers: []gate.Producer{producer}, breakGlass: nil, now: nil,
	})}
}

func TestChangePlannedChecksTheFenceWithoutTheStore(t *testing.T) {
	t.Parallel()

	e := newKeepRecordsEnv(t, changeProducer())
	c := e.change(t, "web")
	c.Fence.Namespace = "evil"

	if _, err := e.svc.Evaluate(t.Context(), c); !errors.Is(err, gate.ErrInvalid) {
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
	e := newKeepRecordsEnv(t, stop)

	if _, err := e.svc.Evaluate(ctx, e.change(t, "web")); !errors.Is(err, context.Canceled) {
		t.Fatalf("Evaluate() = %v, want context.Canceled", err)
	}
}
