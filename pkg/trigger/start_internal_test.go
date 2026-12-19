package trigger

import (
	"context"
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/graph"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// recordingStarter counts the plans that reach it and accepts each one.
type recordingStarter struct{ calls int }

func (s *recordingStarter) StartPlan(context.Context, job.Actor, graph.Unit, PlanRequest) (job.ID, error) {
	s.calls++

	return "job-1", nil
}

// recordingAudit keeps each entry and accepts it.
type recordingAudit struct{ entries []audit.Entry }

func (a *recordingAudit) Append(_ context.Context, _ namespace.Fence, e audit.Entry) (audit.Entry, error) {
	a.entries = append(a.entries, e)

	return e, nil
}

type zeroFences struct{}

func (zeroFences) Fence(context.Context, namespace.Name) (namespace.Fence, error) {
	var f namespace.Fence

	return f, nil
}

type liveUnits struct{}

func (liveUnits) Object(_ context.Context, u graph.Unit) (identity.Object, error) {
	obj, err := identity.UnitObject(u.Tool, u.Namespace, u.ID)
	if err != nil {
		return identity.Object{}, err
	}

	return obj.WithUnitID(u.ID), nil
}

func (liveUnits) Find(context.Context, namespace.Name, string) (graph.Unit, error) {
	return graph.Unit{Namespace: "", Tool: "", ID: ""}, ErrUnitGone
}

// testRow returns an enabled row of kind on the unit a of acme. A follows row
// follows the unit a.
func testRow(kind Kind) Trigger {
	unitA := graph.Unit{Namespace: "acme", Tool: "opentofu", ID: "a"}
	source := graph.Unit{Namespace: "", Tool: "", ID: ""}

	if kind == KindFollows {
		source = unitA
	}

	return Trigger{
		ID: "t1", Unit: unitA, Kind: kind, Frequency: Frequency{Preset: "", Cron: ""}, Source: source,
		Enabled: true, LastSaver: "user:ada", LastSaverID: "prn-user:ada", RunAsID: "",
	}
}

// testDispatcher returns a dispatcher with a starter and an audit log that
// accept each call.
func testDispatcher() (*dispatcher, *recordingStarter, *recordingAudit) {
	starter, log := &recordingStarter{calls: 0}, &recordingAudit{entries: nil}
	d := &dispatcher{
		follows: nil, store: nil, starter: starter, savers: nil, units: liveUnits{}, audit: log,
		fences: zeroFences{}, versions: nil, now: time.Now,
	}

	return d, starter, log
}

// testPlan returns the plan of an automatic start with the source kind source.
func testPlan(source job.SourceKind) startPlan {
	return startPlan{
		version: "", actor: nil, key: "k", cause: "test", source: source, location: noLocation(),
		request: RequestInfo{Channel: "", SourceIP: "", UserAgent: "", RequestID: ""}, auditPoolRefusal: true,
	}
}

// stolenActor returns the actor of a service identity of the namespace acme:
// what a broken actorOf could give an automatic start.
func stolenActor(t *testing.T) job.Actor {
	t.Helper()

	service, err := identity.NamespaceService("acme")
	if err != nil {
		t.Fatal(err)
	}

	var a job.Actor
	a.Principal = service

	return a
}

// TestStartAuthorizedRefusesEachAutomaticStart sends an automatic start
// straight to startAuthorized with an actor, as if actorOf had given a
// schedule or a follows trigger a service identity of the namespace. The
// check of startAuthorized must refuse it on its own, with one denied entry.
func TestStartAuthorizedRefusesEachAutomaticStart(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		kind   Kind
		source job.SourceKind
	}{
		{"a schedule slot", KindSchedule, job.SourceSchedule},
		{"a follows event", KindFollows, job.SourceTrigger},
		{"a schedule slot with no source kind", KindSchedule, ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			d, starter, log := testDispatcher()
			row, plan, actor := testRow(tt.kind), testPlan(tt.source), stolenActor(t)

			id, err := d.startAuthorized(t.Context(), &row, &plan, &actor)
			if !errors.Is(err, ErrRunAs) || id != "" || starter.calls != 0 {
				t.Fatalf("startAuthorized = %q, %v, %d starts; want %v and no start", id, err, starter.calls, ErrRunAs)
			}

			if len(log.entries) != 1 || log.entries[0].Reason != "trigger.run-as-denied" ||
				log.entries[0].Outcome != audit.OutcomeDenied {
				t.Fatalf("entries = %+v, want one run-as denial", log.entries)
			}
		})
	}
}

// TestStartAuthorizedPassesAManualFire checks that the check of an automatic
// start lets a fire with its own caller through.
func TestStartAuthorizedPassesAManualFire(t *testing.T) {
	t.Parallel()

	d, starter, log := testDispatcher()
	row, plan, actor := testRow(KindSchedule), testPlan(""), stolenActor(t)
	plan.actor = &actor

	id, err := d.startAuthorized(t.Context(), &row, &plan, &actor)
	if err != nil || id == "" || starter.calls != 1 || len(log.entries) != 0 {
		t.Fatalf("manual = %q, %v, %d starts, %d entries; want one start", id, err, starter.calls, len(log.entries))
	}
}
