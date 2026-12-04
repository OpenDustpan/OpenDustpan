//go:build e2e

package e2e_test

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"opendustpan.org/opendustpan/e2e"
)

const (
	// haScheduleEvery is the interval that the test gives to each job schedule.
	haScheduleEvery = 10 * time.Second
	// haScheduleRun is how long the test observes the schedules.
	haScheduleRun = 60 * time.Second
	// haScheduleSettle bounds the wait for each schedule to tick after the
	// restart of the instances. A schedule waits a random first delay of up
	// to one minute before its first claim.
	haScheduleSettle = 3 * time.Minute
	// haScheduleFirstDelay is the longest first delay of a schedule loop plus
	// a margin. After this time since the last start, every loop of every
	// instance has made its schedule.
	haScheduleFirstDelay = 65 * time.Second
	// haScheduleMinTicks and haScheduleMaxTicks bound the ticks of one
	// schedule in the observed run: 6 at an interval of 10 s, less one for
	// the clock slack at each end and plus one for a tick at the very start.
	haScheduleMinTicks = 4
	haScheduleMaxTicks = 8
	// haTickLog is the message that an instance logs when it claims a tick.
	haTickLog = "durable schedule tick claimed"
)

// haFastSchedules is the test setting of the schedule interval: a trigger on
// the schedule table gives every schedule an interval of 10 s and a first tick
// within 10 s. The server has no setting for the interval of a job schedule,
// and it writes the interval of its own code when it starts, so a trigger in
// the test database is the one place that sets the interval for every
// instance. The trigger changes the database of this test only.
const haFastSchedules = `
CREATE OR REPLACE FUNCTION e2e_ha_fast_schedules() RETURNS trigger AS $$
BEGIN
  NEW.interval_ms := 10000;
  NEW.next_run_at_ms := LEAST(NEW.next_run_at_ms, (extract(epoch FROM clock_timestamp()) * 1000)::bigint + 10000);
  RETURN NEW;
END
$$ LANGUAGE plpgsql;
DROP TRIGGER IF EXISTS e2e_ha_fast_schedules ON durable_schedules;
CREATE TRIGGER e2e_ha_fast_schedules BEFORE INSERT OR UPDATE ON durable_schedules
  FOR EACH ROW EXECUTE FUNCTION e2e_ha_fast_schedules();
UPDATE durable_schedules SET interval_ms = interval_ms;
`

// haTick is one tick of a job schedule: the operation that the tick started.
type haTick struct {
	ID       string
	StartKey string
	State    string
	Attempt  int64
}

// haScheduleRow is the stored state of one job schedule.
type haScheduleRow struct {
	Name     string
	Interval int64
	Claimed  int64
}

// haSchedules sets every job schedule to an interval of 10 s through a test
// setting, runs the instances for 60 s and checks that each tick ran on
// exactly one instance: one operation for each start key, and one claim in the
// logs of all instances for each operation.
func haSchedules(t *testing.T, env *e2e.Env) {
	t.Helper()

	ctx := t.Context()
	cluster := env.HA(t)
	conn := haConnect(ctx, t, env)

	if _, err := conn.Exec(ctx, haFastSchedules); err != nil {
		t.Fatalf("set the schedule interval: %v", err)
	}

	// Each instance reads the interval at its start and then waits for its
	// next tick, so the instances start again one after the other. The
	// pool keeps serving through the others.
	for i := range cluster.Size() {
		if err := cluster.Stop(i); err != nil {
			t.Fatalf("stop instance %d: %v", i, err)
		}

		if err := cluster.Start(ctx, i); err != nil {
			t.Fatalf("start instance %d: %v", i, err)
		}
	}

	if err := cluster.WaitHealthy(ctx); err != nil {
		t.Fatalf("%v", err)
	}

	restarted := haDatabaseNow(ctx, t, conn)
	names := haWaitForSchedules(ctx, t, conn, restarted)

	t.Logf("schedules at an interval of %s: %v", haScheduleEvery, names)

	from := haDatabaseNow(ctx, t, conn)

	select {
	case <-ctx.Done():
		t.Fatalf("observe the schedules: %v", ctx.Err())
	case <-time.After(haScheduleRun):
	}

	to := haDatabaseNow(ctx, t, conn)

	haCheckTicks(t, cluster, names, haTicksBetween(ctx, t, conn, from, to))
}

// haDatabaseNow returns the clock of the database in milliseconds.
func haDatabaseNow(ctx context.Context, t *testing.T, conn *pgx.Conn) int64 {
	t.Helper()

	var now int64

	err := conn.QueryRow(ctx, `SELECT (extract(epoch FROM clock_timestamp()) * 1000)::bigint`).Scan(&now)
	if err != nil {
		t.Fatalf("read the database clock: %v", err)
	}

	return now
}

// haQuery runs a query and returns its rows as values of T, with the columns
// in the order of the fields.
func haQuery[T any](ctx context.Context, t *testing.T, conn *pgx.Conn, sql string, args ...any) []T {
	t.Helper()

	rows, err := conn.Query(ctx, sql, args...)
	if err != nil {
		t.Fatalf("query the database: %v", err)
	}

	out, err := pgx.CollectRows(rows, pgx.RowToStructByPos[T])
	if err != nil {
		t.Fatalf("read the rows: %v", err)
	}

	return out
}

// haSchedulesReady reports whether every schedule has an interval of 10 s and
// a tick that an instance claimed after since.
func haSchedulesReady(rows []haScheduleRow, since int64) bool {
	for _, row := range rows {
		if row.Interval != haScheduleEvery.Milliseconds() || row.Claimed < since {
			return false
		}
	}

	return len(rows) > 0
}

// haWaitForSchedules waits until every schedule that the instances made has
// an interval of 10 s and a tick that an instance claimed after since, and
// until every loop of every instance has made its schedule. It returns the
// names of the schedules.
func haWaitForSchedules(ctx context.Context, t *testing.T, conn *pgx.Conn, since int64) []string {
	t.Helper()

	ctx, cancel := context.WithTimeout(ctx, haScheduleSettle)
	defer cancel()

	for {
		rows := haQuery[haScheduleRow](ctx, t, conn,
			`SELECT name, interval_ms, COALESCE(last_claimed_at_ms, 0) FROM durable_schedules ORDER BY name`)

		if haSchedulesReady(rows, since) && haDatabaseNow(ctx, t, conn) >= since+haScheduleFirstDelay.Milliseconds() {
			names := make([]string, 0, len(rows))
			for _, row := range rows {
				names = append(names, row.Name)
			}

			return names
		}

		select {
		case <-ctx.Done():
			t.Fatalf("the schedules %v did not tick at an interval of %s: %v", rows, haScheduleEvery, ctx.Err())
		case <-time.After(time.Second):
		}
	}
}

// haTicksBetween returns the operations that schedule ticks started from
// "from" (inclusive) up to "to" (exclusive) on the clock of the database. It
// waits for each of them to end, so the state is final.
func haTicksBetween(ctx context.Context, t *testing.T, conn *pgx.Conn, from, to int64) []haTick {
	t.Helper()

	ctx, cancel := context.WithTimeout(ctx, haLease+haBackupGrace)
	defer cancel()

	for {
		ticks := haQuery[haTick](ctx, t, conn,
			`SELECT id, start_key, state, attempt FROM durable_operations `+
				`WHERE start_key LIKE 'schedule:%' AND created_at_ms >= $1 AND created_at_ms < $2 `+
				`ORDER BY start_key`, from, to)

		if !slices.ContainsFunc(
			ticks,
			func(tick haTick) bool { return tick.State == "pending" || tick.State == "running" },
		) {
			return ticks
		}

		select {
		case <-ctx.Done():
			t.Fatalf("the ticks did not end: %v", ctx.Err())
		case <-time.After(time.Second):
		}
	}
}

// haCountClaims returns how many lines of the logs of all instances record the
// claim of the tick that started operation id, and the claims of each
// instance.
func haCountClaims(cluster *e2e.HACluster, id string, perInstance map[int]int) int {
	claims := 0

	for i := range cluster.Size() {
		n := haClaimLines(cluster.Logs(i), id)
		claims += n
		perInstance[i] += n
	}

	return claims
}

// haCheckTicks checks the ticks of the observed run: every schedule ticked
// about once for each interval, every start key has one operation, every
// operation succeeded on its first attempt, and exactly one instance claimed
// each tick.
func haCheckTicks(t *testing.T, cluster *e2e.HACluster, names []string, ticks []haTick) {
	t.Helper()

	perSchedule := map[string]int{}
	perKey := map[string]int{}
	perInstance := map[int]int{}

	for _, tick := range ticks {
		name, _, _ := strings.Cut(strings.TrimPrefix(tick.StartKey, "schedule:"), "@")
		perSchedule[name]++
		perKey[tick.StartKey]++

		if tick.State != "succeeded" || tick.Attempt != 1 {
			t.Errorf("tick %s (operation %s) reads state %q on attempt %d, want succeeded on attempt 1",
				tick.StartKey, tick.ID, tick.State, tick.Attempt)
		}

		if claims := haCountClaims(cluster, tick.ID, perInstance); claims != 1 {
			t.Errorf("tick %s (operation %s) was claimed %d times in the logs of the instances, want 1",
				tick.StartKey, tick.ID, claims)
		}
	}

	for key, n := range perKey {
		if n != 1 {
			t.Errorf("start key %s has %d operations, want 1", key, n)
		}
	}

	for _, name := range names {
		if n := perSchedule[name]; n < haScheduleMinTicks || n > haScheduleMaxTicks {
			t.Errorf("schedule %s ticked %d times in %s, want %d to %d",
				name, n, haScheduleRun, haScheduleMinTicks, haScheduleMaxTicks)
		}
	}

	t.Logf("ticks of the schedules in %s: %v", haScheduleRun, perSchedule)
	t.Logf("ticks claimed by each instance: %v", perInstance)
}

// haClaimLines counts the lines of logs that record the claim of the tick
// that started operation id.
func haClaimLines(logs, id string) int {
	count := 0

	for line := range strings.SplitSeq(logs, "\n") {
		if strings.Contains(line, haTickLog) && strings.Contains(line, id) {
			count++
		}
	}

	return count
}

// The constants of the decision record prune step.
const (
	// haPruneAge is how far the step moves its records into the past. It is
	// above the 24 hour floor of the setting, so the prune deletes them.
	haPruneAge = 25 * time.Hour
	// haPruneWait bounds each wait of the step: the tick of the schedule at
	// an interval of 10 s, the run, and the read of the audit log.
	haPruneWait = 2 * time.Minute
	// haPrunePoint is the decision point of a lock of OpenTofu.
	haPrunePoint = "state.write"
	// haPruneAction is the action of the audit entry of one batch.
	haPruneAction = "decision-record.pruned"
	// haPruneTickSkew is the margin that the step subtracts from the clock
	// of the database, so a small skew between the clock of the server and
	// the clock of the database cannot lose the tick that the step waits for.
	haPruneTickSkew = 5 * time.Second
)

// haPruneRecordConfig is the configuration of the decision record prune step.
// It holds no resource, so a plan locks the workspace, writes the decision
// record of the lock and runs without a provider download.
func haPruneRecordConfig(host string) string {
	return `terraform {
  cloud {
    hostname     = ` + strconv.Quote(host) + `
    organization = ` + strconv.Quote(e2e.Namespace) + `
    workspaces {
      name = "retention"
    }
  }
}

output "greeting" {
  value = "hello"
}
`
}

// haIDRow is one ID cell of a query.
type haIDRow struct{ ID string }

// haRecordIDs returns the set of IDs of the state.write decision records of
// acme in the table now.
func haRecordIDs(ctx context.Context, t *testing.T, conn *pgx.Conn) map[string]bool {
	t.Helper()

	rows := haQuery[haIDRow](ctx, t, conn,
		`SELECT r.id FROM gate_records r JOIN namespaces n ON n.id = r.namespace_id `+
			`WHERE n.name = $1 AND r.point = $2`, e2e.Namespace, haPrunePoint)

	ids := make(map[string]bool, len(rows))
	for _, row := range rows {
		ids[row.ID] = true
	}

	return ids
}

// haRecordCount returns how many records of the IDs are in the table now.
func haRecordCount(ctx context.Context, t *testing.T, conn *pgx.Conn, ids []string) int64 {
	t.Helper()

	var n int64

	err := conn.QueryRow(ctx, `SELECT count(*) FROM gate_records WHERE id = ANY($1)`, ids).Scan(&n)
	if err != nil {
		t.Fatalf("count the decision records: %v", err)
	}

	return n
}

// haIDList returns the IDs of the set in no order.
func haIDList(ids map[string]bool) []string {
	out := make([]string, 0, len(ids))
	for id := range ids {
		out = append(out, id)
	}

	return out
}

// haNewIDs returns the IDs that are in now and not in before.
func haNewIDs(now, before map[string]bool) map[string]bool {
	out := map[string]bool{}

	for id := range now {
		if !before[id] {
			out[id] = true
		}
	}

	return out
}

// haPruneOps waits until the ticks of the prune schedule in the window from
// since are final, and returns them. It fails the test when no tick arrives
// in the window.
func haPruneOps(ctx context.Context, t *testing.T, conn *pgx.Conn, since int64) []haTick {
	t.Helper()

	ctx, cancel := context.WithTimeout(ctx, haPruneWait)
	defer cancel()

	for {
		ops := haQuery[haTick](ctx, t, conn,
			`SELECT id, start_key, state, attempt FROM durable_operations `+
				`WHERE start_key LIKE 'schedule:decision-record-prune@%' AND created_at_ms >= $1 `+
				`ORDER BY created_at_ms`, since)

		busy := slices.ContainsFunc(ops, func(op haTick) bool {
			return op.State == "pending" || op.State == "running"
		})

		if len(ops) > 0 && !busy {
			return ops
		}

		select {
		case <-ctx.Done():
			t.Fatalf("the ticks of the decision record prune did not end: %v (%v)", ctx.Err(), ops)
		case <-time.After(time.Second):
		}
	}
}

// haCheckPruneTicks checks the ticks of the prune in the window: each one
// succeeded on its first attempt, and the logs of all instances hold one
// claim of each tick.
func haCheckPruneTicks(t *testing.T, cluster *e2e.HACluster, ops []haTick) {
	t.Helper()

	perInstance := map[int]int{}

	for _, op := range ops {
		if op.State != "succeeded" || op.Attempt != 1 {
			t.Errorf("prune tick %s (operation %s) reads state %q on attempt %d, want succeeded on attempt 1",
				op.StartKey, op.ID, op.State, op.Attempt)
		}

		// The instances claim against one row of the schedule, so two
		// processes on one database write one run for the tick.
		if claims := haCountClaims(cluster, op.ID, perInstance); claims != 1 {
			t.Errorf("prune tick %s (operation %s) was claimed %d times in the logs of the instances, want 1",
				op.StartKey, op.ID, claims)
		}
	}
}

// haWaitRecordsGone waits until no record of the IDs is in the table, and
// fails the test when they stay.
func haWaitRecordsGone(ctx context.Context, t *testing.T, conn *pgx.Conn, ids []string) {
	t.Helper()

	ctx, cancel := context.WithTimeout(ctx, haPruneWait)
	defer cancel()

	for {
		if haRecordCount(ctx, t, conn, ids) == 0 {
			return
		}

		select {
		case <-ctx.Done():
			t.Fatalf("%d aged decision records stayed in the table: %v",
				haRecordCount(context.WithoutCancel(ctx), t, conn, ids), ctx.Err())
		case <-time.After(time.Second):
		}
	}
}

// haPruneEntryChange is one change of the audit entry of a batch.
type haPruneEntryChange struct {
	Key string `json:"key"`
	New string `json:"new"`
}

// haPruneEntry is one audit entry of the prune, with its changes.
type haPruneEntry struct {
	Sequence      int64                `json:"sequence"`
	Subject       string               `json:"subject"`
	Action        string               `json:"action"`
	Outcome       string               `json:"outcome"`
	PrincipalKind string               `json:"principalKind"`
	Changes       []haPruneEntryChange `json:"changes"`
}

// change returns the value of the change with the key.
func (e *haPruneEntry) change(key string) (string, bool) {
	for _, c := range e.Changes {
		if c.Key == key {
			return c.New, true
		}
	}

	return "", false
}

// haPruneEntries reads the audit entries of the prune through the audit route
// with the access token of the site administrator, and reads the changes of
// each one by its sequence.
func haPruneEntries(ctx context.Context, t *testing.T, env *e2e.Env) []haPruneEntry {
	t.Helper()

	list := readAuditEntries(ctx, t, env, e2e.Namespace)

	var entries []haPruneEntry

	for i := range list {
		if list[i].Action != haPruneAction {
			continue
		}

		path := "/api/audit/entries/" + strconv.FormatInt(list[i].Sequence, 10) +
			"?organization=" + url.QueryEscape(e2e.Namespace)

		status, body, err := env.APIStatus(ctx, http.MethodGet, path, "")
		if err != nil || status != http.StatusOK {
			t.Fatalf("GET %s answers %d, want 200 (%v, %s)", path, status, err, body)
		}

		var entry haPruneEntry
		if err := json.Unmarshal([]byte(body), &entry); err != nil {
			t.Fatalf("decode the entry %d: %v (%s)", list[i].Sequence, err, body)
		}

		entries = append(entries, entry)
	}

	return entries
}

// haCheckPruneEntries checks the entries of the prune in the audit log: each
// one names the server subject, the namespace of its batch and the count of
// its batch, and the counts of acme add up to the records that the run
// deleted.
func haCheckPruneEntries(ctx context.Context, t *testing.T, env *e2e.Env, deleted int) {
	t.Helper()

	entries := haPruneEntries(ctx, t, env)
	if len(entries) == 0 {
		t.Fatal("the audit log holds no decision-record.pruned entry")
	}

	pruned := int64(0)

	for i := range entries {
		if counted, countedOK := haCheckPruneEntry(t, &entries[i]); countedOK {
			pruned += counted
		}
	}

	if pruned != int64(deleted) {
		t.Errorf("the prune entries name %d deleted records of %s, want %d", pruned, e2e.Namespace, deleted)
	}
}

// haCheckPruneEntry checks one entry of the prune: the server subject, the
// namespace of its batch and a count from 0. It returns the count, and true
// when the entry names the namespace of acme.
func haCheckPruneEntry(t *testing.T, entry *haPruneEntry) (int64, bool) {
	t.Helper()

	if entry.Subject != "@server" {
		t.Errorf("prune entry %d has subject %q, want @server", entry.Sequence, entry.Subject)
	}

	if entry.PrincipalKind != "service" {
		t.Errorf("prune entry %d has principal kind %q, want service", entry.Sequence, entry.PrincipalKind)
	}

	if entry.Outcome != "success" {
		t.Errorf("prune entry %d has outcome %q, want success", entry.Sequence, entry.Outcome)
	}

	ns, nsOK := entry.change("namespace")
	if !nsOK || ns != e2e.Namespace {
		t.Errorf("prune entry %d names the namespace %q (found %t), want %s",
			entry.Sequence, ns, nsOK, e2e.Namespace)
	}

	count, countOK := entry.change("pruned")
	if !countOK {
		t.Errorf("prune entry %d names no count: %v", entry.Sequence, entry.Changes)

		return 0, false
	}

	n, err := strconv.ParseInt(count, 10, 64)
	if err != nil || n < 0 {
		t.Errorf("prune entry %d has count %q, want a number from 0", entry.Sequence, count)

		return 0, false
	}

	return n, nsOK && ns == e2e.Namespace
}

// haRecordPrune runs the decision record prune step of the HA suite: it
// writes the decision records of the locks of the real OpenTofu CLI, sets the
// retention to 24 hours, moves the records of the first lock into the past
// and waits for one run of the schedule. It checks that the run deleted the
// aged records, kept the newer record, wrote the audit entry of each batch
// with the namespace and the count, and that one instance claimed each tick.
func haRecordPrune(t *testing.T, env *e2e.Env, pair backupPair) {
	t.Helper()

	ctx := t.Context()
	cluster := env.HA(t)
	conn := haConnect(ctx, t, env)

	// The schedules step put the trigger in place. The step applies it
	// again, so the step does not depend on the order of the steps.
	if _, err := conn.Exec(ctx, haFastSchedules); err != nil {
		t.Fatalf("set the schedule interval: %v", err)
	}

	tofu := haCLI{env: env, install: pair.tofu, dir: t.TempDir()}
	haWriteFile(t, filepath.Join(tofu.dir, "main.tf"), haPruneRecordConfig(env.Host()))

	tofu.run(ctx, t, "init", "-input=false", "-no-color")

	before := haRecordIDs(ctx, t, conn)

	tofu.run(ctx, t, "plan", "-input=false", "-no-color")

	// The records of the first plan. The prune deletes these.
	aged := haNewIDs(haRecordIDs(ctx, t, conn), before)
	if len(aged) == 0 {
		t.Fatal("the plan wrote no state.write decision record")
	}

	agedIDs := haIDList(aged)

	// The default keeps the records forever. The step sets 24 hours with the
	// token of the administrator, as the docs page does.
	read, doc := settingsRead(ctx, t, env, settingsRoute)
	if item := settingFor(t, doc, retentionKey); item.Value != float64(0) {
		t.Fatalf("%s = %+v, want the default 0", retentionKey, item)
	}

	resp, _ := settingsPatch(ctx, t, env, settingsReq{
		path: settingsRoute, ifMatch: read.Header.Get("ETag"), body: `{"` + retentionKey + `":24}`,
	})
	if resp.Status != http.StatusOK {
		t.Fatalf("PATCH %s = 24 answers %d (%s), want 200", retentionKey, resp.Status, resp.Body)
	}

	// Move the records of the first plan into the past with SQL. The clock
	// of the server cannot age a record in a test of minutes.
	ageRecords := `UPDATE gate_records SET at_ms = at_ms - $1 WHERE id = ANY($2)`

	if _, err := conn.Exec(ctx, ageRecords, haPruneAge.Milliseconds(), agedIDs); err != nil {
		t.Fatalf("age the decision records: %v", err)
	}

	tofu.run(ctx, t, "plan", "-input=false", "-no-color")

	// The records of the second plan. They are newer than the period, so the
	// prune keeps them.
	seen := make(map[string]bool, len(before)+len(aged))
	maps.Copy(seen, before)
	maps.Copy(seen, aged)

	kept := haNewIDs(haRecordIDs(ctx, t, conn), seen)
	if len(kept) == 0 {
		t.Fatal("the second plan wrote no state.write decision record")
	}

	// The window of the ticks: from a little before the read of the clock of
	// the database, so a small skew between the clocks cannot lose the tick.
	since := haDatabaseNow(ctx, t, conn) - int64(haPruneTickSkew/time.Millisecond)

	// Wait for the run: every schedule, the prune schedule among them, must
	// claim a tick after since.
	haWaitForSchedules(ctx, t, conn, since)

	// The ticks of the prune in the window, final, for the check that two
	// processes wrote one run for each tick.
	ops := haPruneOps(ctx, t, conn, since)

	haCheckPruneTicks(t, cluster, ops)

	haWaitRecordsGone(ctx, t, conn, agedIDs)

	keptIDs := haIDList(kept)
	if n := haRecordCount(ctx, t, conn, keptIDs); n != int64(len(keptIDs)) {
		t.Fatalf("%d of the %d newer decision records are gone, want them to stay",
			int64(len(keptIDs))-n, len(keptIDs))
	}

	haCheckPruneEntries(ctx, t, env, len(agedIDs))

	// The step leaves the default in place, so the records of the steps
	// after it stay forever.
	read, _ = settingsRead(ctx, t, env, settingsRoute)
	resp, _ = settingsPatch(ctx, t, env, settingsReq{
		path: settingsRoute, ifMatch: read.Header.Get("ETag"), body: `{"` + retentionKey + `":0}`,
	})
	if resp.Status != http.StatusOK {
		t.Fatalf("PATCH %s = 0 answers %d (%s), want 200", retentionKey, resp.Status, resp.Body)
	}

	t.Logf("the prune deleted %d aged records after %d ticks in the window, %d newer records stay",
		len(agedIDs), len(ops), len(keptIDs))
}
