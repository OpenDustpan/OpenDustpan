package connectiontest

import (
	"errors"
	"strconv"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/forge"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/unitsettings"
)

const actionDelete = "git-host-connection:delete"

// raceInstallations is the first installation ID of the race cases.
const raceInstallations = 200

func useCases() []suiteCase {
	return []suiteCase{
		{"delete of a connection that the settings of a unit name is refused", testDeleteInUnit},
		{"delete of the only connection that a unit names is refused", testDeleteOnlyInUnit},
		{"delete of a connection that an open job names is refused in each open state", testDeleteInJob},
		{"the settings and the jobs of another namespace do not keep a connection", testDeleteUseElsewhere},
		{"a delete never follows a settings change that names the connection", testDeleteRacesUnit},
		{"a delete never follows a job start that names the connection", testDeleteRacesJob},
	}
}

// deleteConnection deletes the connection id of ns with no version condition.
func deleteConnection(t *testing.T, h Harness, ns namespace.Name, id string) error {
	t.Helper()

	return h.Store.DeleteConnection(t.Context(), ns, id, 0, h.Namespace(t, ns.String()), entry(ns, actionDelete))
}

// nameInUnit stores settings of the unit that name the connection, or none.
func nameInUnit(t *testing.T, h Harness, unit identity.Object, connection string, expected int64) {
	t.Helper()

	var s unitsettings.Settings

	s.Unit, s.Executor = unit, job.ExecutorRunner
	s.CodeLocation.Connection, s.CodeLocation.Repository = connection, "acme/infra"

	ns := unit.Namespace()

	e := entry(ns, "unit:manage")
	e.Object = unit.String()

	if _, err := h.Settings.Put(t.Context(), &s, expected, h.Namespace(t, ns.String()), e); err != nil {
		t.Fatalf("put the settings of %s: %v", unit, err)
	}
}

// refusedInUse fails the test unless the delete is refused, keeps the
// connection and appends no entry.
func refusedInUse(t *testing.T, h Harness, rec *forge.ConnectionRecord, why string) {
	t.Helper()

	before := count(t, h, rec.Namespace)

	if err := deleteConnection(t, h, rec.Namespace, rec.ID); !errors.Is(err, forge.ErrConnectionInUse) {
		t.Fatalf("delete with %s = %v, want ErrConnectionInUse", why, err)
	}

	if _, err := h.Store.GetConnection(t.Context(), rec.Namespace, rec.ID); err != nil {
		t.Fatalf("the connection is gone after a refused delete with %s: %v", why, err)
	}

	if n := count(t, h, rec.Namespace); n != before {
		t.Fatalf("a refused delete with %s wrote %d entries, want none", why, n-before)
	}
}

func testDeleteInUnit(t *testing.T, h Harness) {
	t.Helper()

	first := mustCreate(t, h, nsAcme, "101")
	second := mustCreate(t, h, nsAcme, "102")
	unit := h.Unit(t, nsAcme.String(), "net")

	nameInUnit(t, h, unit, second.ID, 0)
	refusedInUse(t, h, &second, "the settings of a unit")

	nameInUnit(t, h, unit, first.ID, 1)

	if err := deleteConnection(t, h, nsAcme, second.ID); err != nil {
		t.Fatalf("delete after the unit names another connection: %v", err)
	}
}

func testDeleteOnlyInUnit(t *testing.T, h Harness) {
	t.Helper()

	only := mustCreate(t, h, nsAcme, "101")
	unit := h.Unit(t, nsAcme.String(), "net")

	nameInUnit(t, h, unit, only.ID, 0)
	refusedInUse(t, h, &only, "the settings of a unit")

	// A unit that names no connection uses the default. It keeps none.
	nameInUnit(t, h, unit, "", 1)

	if err := deleteConnection(t, h, nsAcme, only.ID); err != nil {
		t.Fatalf("delete after the unit names no connection: %v", err)
	}
}

func testDeleteUseElsewhere(t *testing.T, h Harness) {
	t.Helper()

	rec := mustCreate(t, h, nsAcme, "101")

	elsewhere := h.Unit(t, nsBeta.String(), "net")
	nameInUnit(t, h, elsewhere, rec.ID, 0)
	nameInJob(t, h, elsewhere, rec.ID)

	if err := deleteConnection(t, h, nsAcme, rec.ID); err != nil {
		t.Fatalf("delete with a use in another namespace: %v", err)
	}
}

func testDeleteRacesUnit(t *testing.T, h Harness) {
	t.Helper()

	raceDelete(t, h, func(unit identity.Object, connection string) { nameInUnit(t, h, unit, connection, 0) })
}

func testDeleteRacesJob(t *testing.T, h Harness) {
	t.Helper()

	raceDelete(t, h, func(unit identity.Object, connection string) { nameInJob(t, h, unit, connection) })
}

// raceDelete runs a delete of a connection and use at the same time. The use can
// commit after the delete, because the store of the use does not read the
// connections. The delete must never commit after the use: a store that counts
// the uses before its transaction does that. The sequence of the audit entries
// is the order of the commits.
func raceDelete(t *testing.T, h Harness, use func(unit identity.Object, connection string)) {
	t.Helper()

	const rounds = 20

	// The first connection is the default, so each delete below is of another one.
	mustCreate(t, h, nsAcme, "1")

	for i := range rounds {
		rec := mustCreate(t, h, nsAcme, strconv.Itoa(raceInstallations+i))
		unit := h.Unit(t, nsAcme.String(), "net"+strconv.Itoa(i))
		fence := h.Namespace(t, nsAcme.String())
		deleted := make(chan error, 1)

		go func() {
			deleted <- h.Store.DeleteConnection(t.Context(), nsAcme, rec.ID, 0, fence, entry(nsAcme, actionDelete))
		}()

		use(unit, rec.ID)

		err := <-deleted
		if errors.Is(err, forge.ErrConnectionInUse) {
			continue
		}

		if err != nil {
			t.Fatalf("delete during a use: %v", err)
		}

		used := lastEntry(t, h, func(e *audit.Entry) bool { return e.Object == unit.String() })
		gone := lastEntry(t, h, func(e *audit.Entry) bool { return e.Action == actionDelete })

		if used < gone {
			t.Fatalf("round %d: the delete (entry %d) follows the use (entry %d)", i, gone, used)
		}
	}
}

// lastEntry returns the sequence of the last audit entry of acme that match
// accepts.
func lastEntry(t *testing.T, h Harness, match func(e *audit.Entry) bool) int64 {
	t.Helper()

	entries := h.Audit(t, nsAcme)
	last := int64(0)

	for i := range entries {
		if match(&entries[i]) {
			last = max(last, entries[i].Sequence)
		}
	}

	if last == 0 {
		t.Fatal("no entry of the change, so the round proves nothing")
	}

	return last
}

func testDeleteInJob(t *testing.T, h Harness) {
	t.Helper()

	rec := mustCreate(t, h, nsAcme, "101")
	id := nameInJob(t, h, h.Unit(t, nsAcme.String(), "net"), rec.ID)

	open := 0

	for _, state := range job.States() {
		if state.Terminal() {
			continue
		}

		open++

		h.SetJobState(t, id, state)
		refusedInUse(t, h, &rec, "a job in the state "+string(state))
	}

	if open == 0 {
		t.Fatal("no open state, so the case proves nothing")
	}

	for _, state := range job.States() {
		if !state.Terminal() {
			continue
		}

		h.SetJobState(t, id, state)

		if err := deleteConnection(t, h, nsAcme, rec.ID); err != nil {
			t.Fatalf("delete with a job in the state %s: %v", state, err)
		}

		// The job names the connection by its ID, so the next one has it too.
		rec = createWithID(t, h, rec.ID)
	}
}

// createWithID stores a connection of acme with the given ID.
func createWithID(t *testing.T, h Harness, id string) forge.ConnectionRecord {
	t.Helper()

	rec := newRecord(nsAcme, "101")
	rec.ID = id

	got, err := h.Store.CreateConnection(
		t.Context(), rec, h.Namespace(t, nsAcme.String()), entry(nsAcme, "git-host-connection:create"),
	)
	if err != nil {
		t.Fatalf("create the connection %s again: %v", id, err)
	}

	return got
}

// nameInJob stores a plan job of the unit whose code location names the
// connection.
func nameInJob(t *testing.T, h Harness, unit identity.Object, connection string) job.ID {
	t.Helper()

	var step job.Step

	step.Name, step.Role, step.Phase, step.Args = "plan", job.RoleTool, job.PhasePlan, []string{"tofu", "plan"}

	var j job.Job

	j.ID = job.ID("job-" + connection[len(connection)-26:])
	j.State, j.StartedBy, j.Source = job.StateQueued, subjectAlice, job.SourceAPI
	j.Phases = make([]job.Phase, 1)
	j.Phases[0].Kind = job.PhasePlan
	j.Spec.Unit, j.Spec.Operation, j.Spec.Executor = unit, job.OperationPlan, job.ExecutorRunner
	j.Spec.Location = job.Location{
		Connection: connection, Repository: "acme/infra", Ref: "main", Directory: "net", Revision: "",
	}
	j.Spec.Steps = []job.Step{step}
	j.Spec.Pool, j.Spec.Profile = "rpl-default", "prf-default"

	e := entry(unit.Namespace(), string(identity.ActionUnitRunPlan))
	e.At, e.Object = time.UnixMilli(testTimeMs).UTC(), unit.String()

	stored, created, err := h.Jobs.Create(
		t.Context(), j, nil, h.Namespace(t, unit.Namespace().String()), []audit.Entry{e},
	)
	if err != nil || !created {
		t.Fatalf("create the job = %t, %v", created, err)
	}

	return stored.ID
}
