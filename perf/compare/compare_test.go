package compare_test

import (
	"context"
	"errors"
	"io/fs"
	"maps"
	"math"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/perf/compare"
	"opendustpan.org/opendustpan/soak"
)

func m(name string, p50, p95, peak float64) compare.Measurement {
	return compare.Measurement{Name: name, P50: &p50, P95: &p95, Max: &peak, Unit: "ms", Scope: "load"}
}

func b(p50, p95, peak float64) compare.Stats {
	return compare.Stats{P50: &p50, P95: &p95, Max: &peak, Unit: "ms", Scope: "load"}
}

// maxOnly is an entry that holds only max.
func maxOnly(peak float64, unit, scope string) compare.Stats {
	return compare.Stats{P50: nil, P95: nil, Max: &peak, Unit: unit, Scope: scope}
}

func evaluate(t *testing.T, budgets compare.Budgets, ms ...compare.Measurement) compare.Result {
	t.Helper()

	res, err := compare.Evaluate(budgets, ms)
	if err != nil {
		t.Fatalf("Evaluate: %v", err)
	}

	return res
}

func wantList(t *testing.T, what string, got []string, want ...string) {
	t.Helper()

	if !slices.Equal(got, want) {
		t.Errorf("%s = %q, want %q", what, got, want)
	}
}

func fixture(t *testing.T, name string) string {
	t.Helper()

	data, err := fs.ReadFile(os.DirFS("testdata"), name)
	if err != nil {
		t.Fatal(err)
	}

	return string(data)
}

// describe renders the figures of a measurement, for a comparison in one line.
func describe(m compare.Measurement) string {
	var sb strings.Builder

	for _, f := range []struct {
		name  string
		value *float64
	}{{"p50", m.P50}, {"p95", m.P95}, {"max", m.Max}} {
		if f.value != nil {
			sb.WriteString(f.name + "=" + strconv.FormatFloat(*f.value, 'f', -1, 64) + " ")
		}
	}

	return sb.String() + m.Unit + " " + m.Scope
}

// wantMeasurements checks the names, the figures, the units and the scopes.
func wantMeasurements(t *testing.T, ms []compare.Measurement, want map[string]string) {
	t.Helper()

	got := map[string]string{}
	for _, m := range ms {
		got[m.Name] = describe(m)
	}

	if len(got) != len(ms) {
		t.Errorf("%d measurements have %d names", len(ms), len(got))
	}

	for _, name := range slices.Sorted(maps.Keys(want)) {
		if got[name] != want[name] {
			t.Errorf("%s = %q, want %q", name, got[name], want[name])
		}
	}

	for _, name := range slices.Sorted(maps.Keys(got)) {
		if _, ok := want[name]; !ok {
			t.Errorf("measurement %s = %q is not in the field map", name, got[name])
		}
	}
}

func TestEvaluate(t *testing.T) {
	t.Parallel()

	res := evaluate(t, compare.Budgets{
		"a.within": b(10, 20, 30),
		"a.breach": b(10, 20, 30),
		"a.equal":  b(10, 20, 30),
		"a.stale":  b(1, 1, 1),
	}, m("a.within", 5, 6, 7), m("a.breach", 11, 20, 31), m("a.equal", 10, 20, 30), m("a.new", 1, 2, 3))

	if len(res.Breaches) != 1 || len(res.Breaches["a.breach"]) != 2 {
		t.Errorf("Breaches = %v, want p50 and max of a.breach only", res.Breaches)
	}

	wantList(t, "Checked", res.Checked, "a.breach", "a.equal", "a.within")
	wantList(t, "Within", res.Within, "a.equal", "a.within")
	wantList(t, "RecordOnly", res.RecordOnly, "a.new")
	wantList(t, "Stale", res.Stale, "a.stale")
}

func TestEvaluateBudgetWithOneField(t *testing.T) {
	t.Parallel()

	res := evaluate(t, compare.Budgets{"a.x": maxOnly(10, "ms", "load")}, m("a.x", 99, 99, 10))
	if len(res.Breaches) != 0 {
		t.Errorf("Breaches = %v, want none: p50 and p95 have no budget", res.Breaches)
	}

	wantList(t, "Within", res.Within, "a.x")
}

// A budget field that the run did not produce gives a warning. The measurement
// is then not within its budget, so its issue stays open.
func TestEvaluateStaleField(t *testing.T) {
	t.Parallel()

	peak := 5.0
	one := compare.Measurement{Name: "a.x", P50: nil, P95: nil, Max: &peak, Unit: "ms", Scope: "load"}
	res := evaluate(t, compare.Budgets{"a.x": b(10, 10, 10)}, one)

	wantList(t, "Stale", res.Stale, "a.x (p50)", "a.x (p95)")
	wantList(t, "Checked", res.Checked, "a.x")
	wantList(t, "Within", res.Within)

	if len(res.Breaches) != 0 {
		t.Errorf("Breaches = %v, want none", res.Breaches)
	}
}

func TestEvaluateUnitMismatch(t *testing.T) {
	t.Parallel()

	for _, budget := range []compare.Stats{maxOnly(1e9, "s", "load"), maxOnly(1e9, "ms", "soak")} {
		_, err := compare.Evaluate(compare.Budgets{"a.x": budget}, []compare.Measurement{m("a.x", 1, 1, 1)})
		if !errors.Is(err, compare.ErrUnitMismatch) {
			t.Errorf("unit %s, scope %s: err = %v, want ErrUnitMismatch", budget.Unit, budget.Scope, err)
		}
	}
}

func TestEvaluateNoMeasurement(t *testing.T) {
	t.Parallel()

	_, err := compare.Evaluate(compare.Budgets{"a": b(1, 1, 1)}, nil)
	if !errors.Is(err, compare.ErrNoMeasurement) {
		t.Fatalf("err = %v, want ErrNoMeasurement", err)
	}
}

func TestEvaluateNegativeSlope(t *testing.T) {
	t.Parallel()

	falling := -3.5
	slope := compare.Measurement{
		Name: "soak.heap.slope", P50: nil, P95: nil, Max: &falling, Unit: "bytes-per-minute", Scope: "soak",
	}

	res := evaluate(t, compare.Budgets{"soak.heap.slope": maxOnly(0, "bytes-per-minute", "soak")}, slope)
	wantList(t, "Within", res.Within, "soak.heap.slope")
}

func TestParseBudgetsStrict(t *testing.T) {
	t.Parallel()

	budgets, err := compare.ParseBudgets(strings.NewReader(`{"a.b":{"max":3,"unit":"ms","scope":"load"}}`))
	if err != nil {
		t.Fatalf("good budgets: %v", err)
	}

	if got := budgets["a.b"]; got.P50 != nil || got.P95 != nil || got.Max == nil || *got.Max != 3 {
		t.Errorf("budget = %+v, want only max 3", got)
	}

	for _, in := range []string{``, `[]`, `null`, `{"a":{"unit":"ms","scope":"load"}}`} {
		if _, err := compare.ParseBudgets(strings.NewReader(in)); err == nil {
			t.Errorf("ParseBudgets accepted %q", in)
		}
	}
}

func TestBudgetsFile(t *testing.T) {
	t.Parallel()

	file, err := os.Open("../budgets.json")
	if err != nil {
		t.Fatal(err)
	}

	budgets, parseErr := compare.ParseBudgets(file)
	if err := errors.Join(parseErr, file.Close()); err != nil {
		t.Fatalf("perf/budgets.json: %v", err)
	}

	// A failed fault test must fail the night, so each one has a budget of 0.
	ms, extractErr := compare.ExtractFaults(strings.NewReader(fixture(t, "faults.jsonl")))
	if extractErr != nil {
		t.Fatal(extractErr)
	}

	for _, got := range ms {
		if !strings.HasPrefix(got.Name, "faults.failed.") {
			continue
		}

		if limit := budgets[got.Name].Max; limit == nil || *limit != 0 {
			t.Errorf("perf/budgets.json has no max of 0 for %s", got.Name)
		}
	}
}

var errGh = errors.New("gh failed")

// fakeIssues is a tracker whose search returns each open issue, as the loosest
// text search could. It records the calls that change an issue.
type fakeIssues struct {
	open   []compare.Issue
	calls  []string
	bodies []string
	failOn string
	next   int
}

// nightlyJob is the author of the issues that the workflow token opens.
func nightlyJob() compare.Author {
	return compare.Author{Login: compare.IssueAuthor, Type: "Bot"}
}

func newFakeIssues(titles ...string) *fakeIssues {
	f := &fakeIssues{open: nil, calls: nil, bodies: nil, failOn: "", next: 1}
	for _, title := range titles {
		f.add(title)
	}

	return f
}

func (f *fakeIssues) Find(_ context.Context, title string) ([]compare.Issue, error) {
	if f.failOn == "find "+title {
		return nil, errGh
	}

	return f.open, nil
}

func (f *fakeIssues) Open(_ context.Context, title, body string) error {
	if err := f.step("open "+title, body); err != nil {
		return err
	}

	f.add(title)

	return nil
}

func (f *fakeIssues) Comment(_ context.Context, number int, body string) error {
	return f.step("comment "+strconv.Itoa(number), body)
}

func (f *fakeIssues) Close(_ context.Context, number int, body string) error {
	if err := f.step("close "+strconv.Itoa(number), body); err != nil {
		return err
	}

	f.open = slices.DeleteFunc(f.open, func(i compare.Issue) bool { return i.Number == number })

	return nil
}

func (f *fakeIssues) add(title string) {
	f.open = append(f.open, compare.Issue{Number: f.next, Title: title, Author: nightlyJob()})
	f.next++
}

func (f *fakeIssues) step(call, body string) error {
	if f.failOn == call {
		return errGh
	}

	f.calls = append(f.calls, call)
	f.bodies = append(f.bodies, body)

	return nil
}

func TestSyncLifecycle(t *testing.T) {
	t.Parallel()

	budgets := compare.Budgets{"a.x": b(10, 10, 10)}
	breach := evaluate(t, budgets, m("a.x", 99, 5, 5))
	within := evaluate(t, budgets, m("a.x", 1, 1, 1))
	issues := newFakeIssues()

	for i, res := range []compare.Result{breach, breach, within, within} {
		if err := compare.Sync(t.Context(), issues, res, "run-"+strconv.Itoa(i)); err != nil {
			t.Fatalf("run %d: %v", i, err)
		}
	}

	wantList(t, "calls", issues.calls, "open [nightly-perf] a.x", "comment 1", "close 1")

	want := "a.x is over its budget in run run-0.\n\n" +
		"| Measurement | Figure | Measured | Budget | Unit | Scope | Run |\n" +
		"| --- | --- | --- | --- | --- | --- | --- |\n" +
		"| a.x | p50 | 99 | 10 | ms | load | run-0 |\n\n" +
		"Show the run: `gh run view run-0`\n"
	if issues.bodies[0] != want {
		t.Errorf("issue body = %q, want %q", issues.bodies[0], want)
	}

	if !strings.Contains(issues.bodies[2], "within its budget in run run-2") {
		t.Errorf("recovery comment = %q", issues.bodies[2])
	}
}

func TestSyncRecordOnlyAndStaleTouchNothing(t *testing.T) {
	t.Parallel()

	issues := newFakeIssues("[nightly-perf] a.new", "[nightly-perf] a.stale", "[nightly-perf] a.part")
	peak := 1.0
	part := compare.Measurement{Name: "a.part", P50: nil, P95: nil, Max: &peak, Unit: "ms", Scope: "load"}
	res := evaluate(t, compare.Budgets{"a.stale": b(1, 1, 1), "a.part": b(1, 1, 1)}, m("a.new", 9e9, 9e9, 9e9), part)

	if err := compare.Sync(t.Context(), issues, res, "r"); err != nil {
		t.Fatal(err)
	}

	wantList(t, "calls", issues.calls)
}

func TestSyncIssueCallFailureFailsClosed(t *testing.T) {
	t.Parallel()

	// Sync still reports the other breaches, but it closes no issue.
	budgets := compare.Budgets{"a.x": b(10, 10, 10), "a.y": b(10, 10, 10), "a.z": b(10, 10, 10)}
	res := evaluate(t, budgets, m("a.x", 99, 99, 99), m("a.y", 99, 99, 99), m("a.z", 1, 1, 1))

	for failOn, done := range map[string][]string{
		"find [nightly-perf] a.x": {"comment 1"},
		"open [nightly-perf] a.x": {"comment 1"},
		"comment 1":               {"open [nightly-perf] a.x"},
		"find [nightly-perf] a.z": {"open [nightly-perf] a.x", "comment 1"},
		"close 2":                 {"open [nightly-perf] a.x", "comment 1"},
	} {
		issues := newFakeIssues("[nightly-perf] a.y", "[nightly-perf] a.z")
		issues.failOn = failOn

		if err := compare.Sync(t.Context(), issues, res, "r"); !errors.Is(err, errGh) {
			t.Errorf("%s fails: err = %v, want the error of the call", failOn, err)
		}

		wantList(t, "calls when "+failOn+" fails", issues.calls, done...)
	}
}

func TestReportTable(t *testing.T) {
	t.Parallel()

	res := evaluate(t, compare.Budgets{"a.x": maxOnly(10, "ms", "load")}, m("a.x", 5, 5, 1048576.5), m("a.y", 1, 2, 3))
	out := compare.Table(res, "4242")

	for _, want := range []string{
		"| a.x | max | 1048576.5 | 10 | ms | load | 4242 |", "`gh run view 4242`", "| a.y | p50 | 1 | none | ms | load | 4242 |",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("table lacks %q:\n%s", want, out)
		}
	}

	stale := evaluate(t, compare.Budgets{"a.x": b(9, 9, 9), "a.y": b(9, 9, 9)}, m("a.y", 1, 2, 3))
	if got := compare.Table(stale, "4242"); !strings.Contains(got, "\nBudgets with no measurement:\n\n- a.x\n") {
		t.Errorf("table with a stale budget:\n%s", got)
	}

	clean := compare.Table(evaluate(t, compare.Budgets{}, m("a.y", 1, 2, 3)), "4242")
	if !strings.HasPrefix(clean, "No measurement is over its budget.\n") || strings.Contains(clean, "gh run view") {
		t.Errorf("table with no breach:\n%s", clean)
	}
}

func TestExtractLoad(t *testing.T) {
	t.Parallel()

	ms, err := compare.ExtractLoad(strings.NewReader(fixture(t, "load.json")))
	if err != nil {
		t.Fatal(err)
	}

	wantMeasurements(t, ms, map[string]string{
		"load.checkpoint.full.256k":         "max=28.075256 ms load",
		"load.checkpoint.delta.256k":        "max=19.279988 ms load",
		"load.checkpoint.full-alloc.256k":   "max=11653736 bytes load",
		"load.checkpoint.delta-alloc.256k":  "max=9264432 bytes load",
		"load.checkpoint.full.1024k":        "max=44.196852 ms load",
		"load.checkpoint.delta.1024k":       "max=20.941606 ms load",
		"load.checkpoint.full-alloc.1024k":  "max=16104592 bytes load",
		"load.checkpoint.delta-alloc.1024k": "max=18585904 bytes load",
		"load.checkpoint.full.4096k":        "max=172.804675 ms load",
		"load.checkpoint.delta.4096k":       "max=70.265324 ms load",
		"load.checkpoint.full-alloc.4096k":  "max=32215608 bytes load",
		"load.checkpoint.delta-alloc.4096k": "max=48057624 bytes load",
		"load.import.256k":                  "max=74.548063 ms load",
		"load.import-alloc.256k":            "max=15463624 bytes load",
		"load.import.1024k":                 "max=82.285819 ms load",
		"load.import-alloc.1024k":           "max=17175512 bytes load",
		"load.import.4096k":                 "max=198.712185 ms load",
		"load.import-alloc.4096k":           "max=34800096 bytes load",
		"load.workspace-lock.attempt":       "p50=38.790244 ms load",
		"load.update-conflict.start":        "p50=435.166688 ms load",
		"load.namespace-update.start":       "p50=367.603568 ms load",
		"load.database.first":               "p50=8.151938 ms load",
		"load.database.second":              "p50=12.150637 ms load",
		"load.list.workspace-page":          "p50=40.301284 ms load",
		"load.list.workspace-walk":          "max=16.221957 ms load",
		"load.list.inventory":               "max=13.694667 ms load",
		"load.journal.append.2":             "p50=9.507261 max=25.744435 ms load",
		"load.journal.complete.2":           "max=103.585696 ms load",
		"load.journal.alloc.2":              "max=10851344 bytes load",
		"load.journal.append.20":            "p50=16.6517 max=24.369694 ms load",
		"load.journal.complete.20":          "max=125.589315 ms load",
		"load.journal.alloc.20":             "max=14901264 bytes load",
		"load.journal.append.200":           "p50=67.474937 max=118.952562 ms load",
		"load.journal.complete.200":         "max=335.667298 ms load",
		"load.journal.alloc.200":            "max=15000072 bytes load",
		"load.access.runner.gate-off":       "p50=0.679879 ms load",
		"load.access.runner.gate-no-list":   "p50=1.074713 ms load",
		"load.access.runner.gate-list":      "p50=1.055298 ms load",
		"load.access.runner.gate-refused":   "p50=0.945672 ms load",
		"load.access.jobs.gate-off":         "p50=1.139424 ms load",
		"load.access.jobs.gate-no-list":     "p50=1.616176 ms load",
		"load.access.jobs.gate-list":        "p50=1.584237 ms load",
		"load.access.jobs.gate-refused":     "p50=1.206946 ms load",
	})

	// The command that reads the file must accept what the adapter gives.
	if _, err := compare.Evaluate(compare.Budgets{}, ms); err != nil {
		t.Errorf("Evaluate: %v", err)
	}
}

// The nightly run always has two instances and the journal, so a report without
// them has lost a part.
func TestExtractLoadLostPart(t *testing.T) {
	t.Parallel()

	report := fixture(t, "load.json")

	for _, flag := range []string{"secondPresent", "supported"} {
		lost := strings.Replace(report, `"`+flag+`": true`, `"`+flag+`": false`, 1)
		if lost == report {
			t.Fatalf("the fixture has no flag %s", flag)
		}

		if _, err := compare.ExtractLoad(strings.NewReader(lost)); !errors.Is(err, compare.ErrMissingField) {
			t.Errorf("%s is false: err = %v, want ErrMissingField", flag, err)
		}
	}
}

// Each mapped field, and each size, count and flag that the map needs, must be
// in the report.
func TestExtractLoadMissingField(t *testing.T) {
	t.Parallel()

	report := fixture(t, "load.json")

	for _, key := range []string{
		"checkpoints", "sizeBytes", "fullMs", "deltaMs", "fullPeakAllocBytes", "deltaPeakAllocBytes",
		"imports", "importMs", "peakAllocBytes", "workspaceLocks", "updateConflicts", "namespaceUpdates", "p50Ms",
		"database", "firstP50Ms", "secondP50Ms", "secondPresent",
		"lists", "workspaceListP50Ms", "workspaceListFullMs", "inventoryMs",
		"journal", "supported", "runs", "entriesPerBatch", "appendP50Ms", "appendMaxMs", "completeMs",
		"access", "runnerRoute", "jobsRoute", "gateOffP50Ms", "gateNoListP50Ms", "gateListP50Ms", "gateRefusedP50Ms",
	} {
		cut := strings.Replace(report, `"`+key+`":`, `"other":`, 1)
		if cut == report {
			t.Fatalf("the fixture has no field %s", key)
		}

		if _, err := compare.ExtractLoad(strings.NewReader(cut)); !errors.Is(err, compare.ErrMissingField) {
			t.Errorf("no %s: err = %v, want ErrMissingField", key, err)
		}
	}
}

const soakHeader = "elapsed_s,goroutines,heap_bytes,fds,db_conns,runs,failures,error_rate\n"

// soakCSV renders samples as the soak run does.
func soakCSV(t *testing.T, samples []soak.Sample) string {
	t.Helper()

	var sb strings.Builder
	if err := soak.WriteCSV(&sb, samples); err != nil {
		t.Fatal(err)
	}

	return sb.String()
}

// soakSamples answers n samples with a rising heap and a falling goroutine
// count. The file descriptors have no data.
func soakSamples(n int) []soak.Sample {
	samples := make([]soak.Sample, 0, n)
	for i := range n {
		samples = append(samples, soak.Sample{
			ElapsedSeconds: float64(10 * (i + 1)), Goroutines: float64(1000 - i), HeapBytes: float64(1000 * i),
			FDs: -1, DBConns: -1, Runs: 4, Failures: i % 2, ErrorRate: float64(i%2) / 4,
		})
	}

	return samples
}

func TestExtractSoak(t *testing.T) {
	t.Parallel()

	samples := soakSamples(9)

	assessed, err := soak.Assess("postgres", samples)
	if err != nil {
		t.Fatal(err)
	}

	slope := func(name string) string {
		i := slices.IndexFunc(assessed.Metrics, func(v soak.MetricVerdict) bool { return v.Name == name })

		return "max=" + strconv.FormatFloat(assessed.Metrics[i].SlopePerMinute, 'f', -1, 64)
	}

	ms, err := compare.ExtractSoak(strings.NewReader(soakCSV(t, samples)))
	if err != nil {
		t.Fatal(err)
	}

	// The file descriptors have no data, so they give no measurement.
	wantMeasurements(t, ms, map[string]string{
		"soak.goroutines.slope": slope(soak.MetricGoroutines) + " per-minute soak",
		"soak.heap.slope":       slope(soak.MetricHeapBytes) + " bytes-per-minute soak",
		"soak.error-rate":       "max=" + strconv.FormatFloat(assessed.ErrorRate, 'f', -1, 64) + " ratio soak",
	})

	if !strings.HasPrefix(slope(soak.MetricGoroutines), "max=-") {
		t.Error("the samples must have a falling series")
	}

	for _, n := range []int{0, soak.MinSamples - 1} {
		_, err := compare.ExtractSoak(strings.NewReader(soakCSV(t, soakSamples(n))))
		if !errors.Is(err, compare.ErrTooFewSamples) {
			t.Errorf("%d samples: err = %v, want ErrTooFewSamples", n, err)
		}
	}
}

// The fixture is a run of 2 minutes against PostgreSQL. The CSV holds the time of
// a sample in tenths of a second, so its slopes differ a little from the
// verdict that the run wrote: -1.635, 993819.832 and -2.315.
func TestExtractSoakFixture(t *testing.T) {
	t.Parallel()

	ms, err := compare.ExtractSoak(strings.NewReader(fixture(t, "soak.csv")))
	if err != nil {
		t.Fatal(err)
	}

	got := map[string]string{}
	for _, m := range ms {
		got[m.Name] = strconv.FormatFloat(*m.Max, 'f', 3, 64) + " " + m.Unit
	}

	want := map[string]string{
		"soak.goroutines.slope": "-1.639 per-minute",
		"soak.heap.slope":       "992134.453 bytes-per-minute",
		"soak.fds.slope":        "-2.317 per-minute",
		"soak.error-rate":       "0.000 ratio",
	}
	if !maps.Equal(got, want) {
		t.Errorf("measurements = %v, want %v", got, want)
	}

	if _, err := compare.Evaluate(compare.Budgets{}, ms); err != nil {
		t.Errorf("Evaluate: %v", err)
	}
}

// soakCase is a change of a run of 9 samples and the error that it gives.
type soakCase struct {
	name   string
	change func(i int, sample *soak.Sample)
	want   error
}

func checkSoak(t *testing.T, cases []soakCase) {
	t.Helper()

	for _, tc := range cases {
		samples := soakSamples(9)
		for i := range samples {
			tc.change(i, &samples[i])
		}

		if err := soakErr(soakCSV(t, samples)); !errors.Is(err, tc.want) {
			t.Errorf("%s: err = %v, want %v", tc.name, err, tc.want)
		}
	}
}

func TestExtractSoakLostPart(t *testing.T) {
	t.Parallel()

	checkSoak(t, []soakCase{
		{"no goroutines", func(_ int, s *soak.Sample) { s.Goroutines = -1 }, compare.ErrMissingField},
		{"no goroutines in a late sample", func(i int, s *soak.Sample) {
			if i == 6 {
				s.Goroutines = -1
			}
		}, compare.ErrMissingField},
		{"no heap in one of 6 samples", func(i int, s *soak.Sample) {
			if i == 3 {
				s.HeapBytes = -1
			}
		}, compare.ErrMissingField},
		{"no heap before the growth rule starts", func(i int, s *soak.Sample) {
			if i < 3 {
				s.HeapBytes = -1
			}
		}, nil},
	})
}

func TestExtractSoakEnd(t *testing.T) {
	t.Parallel()

	checkSoak(t, []soakCase{
		{"only failed CLI runs at the end", func(i int, s *soak.Sample) {
			if i >= 5 {
				s.Failures = s.Runs
			}
		}, compare.ErrIncomplete},
		{"no heap", func(_ int, s *soak.Sample) { s.HeapBytes = -1 }, compare.ErrMissingField},
		{"no CLI run at the end", func(i int, s *soak.Sample) {
			if i >= 5 {
				s.Runs, s.Failures = 0, 0
			}
		}, compare.ErrIncomplete},
		{"one CLI run at the end", func(i int, s *soak.Sample) {
			if i >= 6 {
				s.Runs, s.Failures = 0, 0
			}
		}, nil},
		{"the same time twice", func(i int, s *soak.Sample) {
			if i == 4 {
				s.ElapsedSeconds -= 10
			}
		}, compare.ErrBadCSV},
		{"the time goes back at the end", func(i int, s *soak.Sample) {
			if i == 8 {
				s.ElapsedSeconds -= 11
			}
		}, compare.ErrBadCSV},
		{"the run ends just after a sample", func(i int, s *soak.Sample) {
			if i == 8 {
				s.ElapsedSeconds -= 10
			}
		}, nil},
	})
}

// The fixture is a run of the four fault tests through a real Toxiproxy server.
// go test gives 0 seconds for a test whose work is in a parallel subtest.
// One failed read of the metrics is no lost series in a run of 30 minutes, but a
// server that stops after a third of the run is.
func TestExtractSoakLongRun(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name          string
		first, beyond int
		failed        bool
		want          error
	}{
		{"6 of 120 samples", 60, 66, false, nil},
		{"7 of 120 samples", 60, 67, false, compare.ErrMissingField},
		{"the server stopped", 63, 180, true, compare.ErrMissingField},
		{"one of the last 4 samples", 176, 177, false, compare.ErrMissingField},
		{"the sample before the last 4", 175, 176, false, nil},
	} {
		samples := soakSamples(180)
		for i := tc.first; i < tc.beyond; i++ {
			samples[i].Goroutines, samples[i].HeapBytes = -1, -1

			if tc.failed {
				samples[i].Failures = samples[i].Runs
			}
		}

		if err := soakErr(soakCSV(t, samples)); !errors.Is(err, tc.want) {
			t.Errorf("%s: err = %v, want %v", tc.name, err, tc.want)
		}
	}
}

// The name of a size stays the same when the size differs by a few bytes.
func TestExtractLoadRoundsSizes(t *testing.T) {
	t.Parallel()

	for size, want := range map[string]string{
		"1048999": "1024k", "1048575": "1024k", "1048064": "1024k", "1048063": "1023k",
	} {
		report := strings.Replace(fixture(t, "load.json"), `"sizeBytes": 1048999`, `"sizeBytes": `+size, 1)

		ms, err := compare.ExtractLoad(strings.NewReader(report))
		if err != nil {
			t.Fatal(err)
		}

		if !slices.ContainsFunc(
			ms,
			func(m compare.Measurement) bool { return m.Name == "load.checkpoint.full."+want },
		) {
			t.Errorf("a body of %s bytes gives no load.checkpoint.full.%s", size, want)
		}
	}
}

// The harness gives 0 for a median without samples.
func TestExtractLoadZero(t *testing.T) {
	t.Parallel()

	report := fixture(t, "load.json")

	for _, field := range []string{"fullMs", "fullPeakAllocBytes", "secondP50Ms", "gateRefusedP50Ms"} {
		zero := regexp.MustCompile(`"`+field+`": [0-9.]+`).ReplaceAllString(report, `"`+field+`": 0`)
		if _, err := compare.ExtractLoad(strings.NewReader(zero)); !errors.Is(err, compare.ErrInvalidFigure) {
			t.Errorf("%s is 0: err = %v, want ErrInvalidFigure", field, err)
		}
	}
}

func TestExtractFaultsFixture(t *testing.T) {
	t.Parallel()

	ms, err := compare.ExtractFaults(strings.NewReader(fixture(t, "faults.jsonl")))
	if err != nil {
		t.Fatal(err)
	}

	wantMeasurements(t, ms, map[string]string{
		"faults.test.TestLatencyThroughProxy":       "max=1.05 s faults",
		"faults.failed.TestLatencyThroughProxy":     "max=0 tests faults",
		"faults.test.TestLimitDataKeepsOldState":    "max=0.58 s faults",
		"faults.failed.TestLimitDataKeepsOldState":  "max=0 tests faults",
		"faults.test.TestPostgresCutThroughProxy":   "max=0 s faults",
		"faults.failed.TestPostgresCutThroughProxy": "max=0 tests faults",
		"faults.test.TestTimeoutThroughProxy":       "max=1.42 s faults",
		"faults.failed.TestTimeoutThroughProxy":     "max=0 tests faults",
	})
}

func TestExtractFaults(t *testing.T) {
	t.Parallel()

	in := `{"Action":"start","Package":"p"}
{"Action":"run","Package":"p","Test":"TestA"}
{"Action":"run","Package":"p","Test":"TestA/sub"}
{"Action":"output","Package":"p","Test":"TestA","Output":"x"}
{"Action":"pass","Package":"p","Test":"TestA/sub","Elapsed":0.5}
{"Action":"pass","Package":"p","Test":"TestA","Elapsed":1.5}
{"Action":"run","Package":"p","Test":"TestB"}
{"Action":"fail","Package":"p","Test":"TestB","Elapsed":2}
{"Action":"run","Package":"p","Test":"TestC"}
{"Action":"skip","Package":"p","Test":"TestC","Elapsed":0}
{"Action":"fail","Package":"p","Elapsed":9}
`

	ms, err := compare.ExtractFaults(strings.NewReader(in))
	if err != nil {
		t.Fatal(err)
	}

	wantMeasurements(t, ms, map[string]string{
		"faults.test.TestA":   "max=1.5 s faults",
		"faults.failed.TestA": "max=0 tests faults",
		"faults.failed.TestB": "max=1 tests faults",
	})
}

// A run that stopped or failed outside a test is no measurement of a test.
func TestExtractFaultsNotComplete(t *testing.T) {
	t.Parallel()

	const finished = `{"Action":"run","Test":"TestA"}{"Action":"pass","Test":"TestA","Elapsed":1}`

	for _, tc := range []struct {
		name, in string
		want     error
	}{
		{"empty stream", ``, compare.ErrNoMeasurement},
		{"no test", `{"Action":"start"}{"Action":"pass","Elapsed":0}`, compare.ErrNoMeasurement},
		{"build failure", `{"Action":"build-fail"}{"Action":"fail","Elapsed":0}`, compare.ErrIncomplete},
		{"time limit in a test", finished + `{"Action":"run","Test":"TestB"}{"Action":"fail"}`, compare.ErrIncomplete},
		{
			"time limit after a failed test",
			`{"Action":"fail","Test":"TestA","Elapsed":1}{"Action":"run","Test":"TestB"}{"Action":"fail"}`,
			compare.ErrIncomplete,
		},
		{"failure after the tests", finished + `{"Action":"fail"}`, compare.ErrIncomplete},
		{"cut after a test", finished, compare.ErrIncomplete},
		{
			"second package with no result",
			finished + `{"Action":"pass"}{"Action":"start","Package":"q"}`, compare.ErrIncomplete,
		},
		{
			"second package cut in a test",
			finished + `{"Action":"pass"}{"Action":"skip","Package":"q","Test":"TestB"}`, compare.ErrIncomplete,
		},
		{
			"second package failed outside a test",
			`{"Action":"fail","Test":"TestA"}{"Action":"fail"}{"Action":"fail","Package":"q"}`, compare.ErrIncomplete,
		},
		{"a pass after the failure of a package", finished + `{"Action":"fail"}{"Action":"pass"}`, compare.ErrDuplicate},
	} {
		if _, err := compare.ExtractFaults(strings.NewReader(tc.in)); !errors.Is(err, tc.want) {
			t.Errorf("%s: err = %v, want %v", tc.name, err, tc.want)
		}
	}
}

// TestHostileAdapter sends hostile reports directly to each adapter.
func TestHostileAdapter(t *testing.T) {
	t.Parallel()

	report := fixture(t, "load.json")
	load := func(old, hostile string) string {
		t.Helper()

		out := strings.Replace(report, old, hostile, 1)
		if out == report {
			t.Fatalf("the fixture has no %q", old)
		}

		return out
	}

	const (
		event = `{"Action":"run","Test":"TestA"}{"Action":"pass","Test":"TestA","Elapsed":ELAPSED}{"Action":"pass"}`
		named = `{"Action":"pass","Test":"NAME","Elapsed":1}{"Action":"pass"}`
		row   = "10.0,1.0,1.0,1.0,,1,0,0.0000\n"
	)

	const (
		none = ".0,1.0,1.0,1.0,,0,0,0.0000\n"
		idle = soakHeader + "10" + none + "20" + none + "30" + none + "40" + none
	)

	elapsed := func(v string) string { return strings.Replace(event, "ELAPSED", v, 1) }
	test := func(name string) string { return strings.Replace(named, "NAME", name, 1) }

	for _, tc := range []struct {
		name    string
		extract func(string) error
		in      string
		want    error
	}{
		{"load: negative timing", loadErr, load(`"fullMs": 28`, `"fullMs": -28`), compare.ErrInvalidFigure},
		{"load: negative append", loadErr, load(`"appendMaxMs": 25`, `"appendMaxMs": -25`), compare.ErrInvalidFigure},
		{"load: negative size", loadErr, load(`"sizeBytes": 262409`, `"sizeBytes": -1`), compare.ErrInvalidFigure},
		{"load: count of zero", loadErr, load(`"entriesPerBatch": 2,`, `"entriesPerBatch": 0,`), compare.ErrInvalidFigure},
		{"load: infinite timing", loadErr, load(`"fullMs": 28.075256`, `"fullMs": 1e999`), errAny},
		{"load: text as a size", loadErr, load(`"sizeBytes": 262409`, `"sizeBytes": "@all"`), errAny},
		{"load: null timing", loadErr, load(`"fullMs": 28.075256`, `"fullMs": null`), compare.ErrMissingField},
		{"load: data after the report", loadErr, report + `{}`, errAny},
		{"load: too large", loadErr, report + strings.Repeat(" ", 16<<20), compare.ErrTooLarge},
		{"soak: NaN", soakErr, soakHeader + strings.Replace(row, "1.0", "NaN", 1), compare.ErrInvalidFigure},
		{"soak: infinite", soakErr, soakHeader + strings.Replace(row, "1.0", "+Inf", 1), compare.ErrInvalidFigure},
		{"soak: -1 is not no data", soakErr, soakHeader + strings.Replace(row, "1.0", "-1", 1), compare.ErrInvalidFigure},
		{"soak: negative count", soakErr, soakHeader + strings.Replace(row, ",1,0,", ",1,-5,", 1), compare.ErrInvalidFigure},
		{"soak: text", soakErr, soakHeader + strings.Replace(row, "1.0", "@all", 1), compare.ErrBadCSV},
		{"soak: text as a count", soakErr, soakHeader + strings.Replace(row, ",1,0,", ",x,0,", 1), compare.ErrBadCSV},
		{"soak: short row", soakErr, soakHeader + "10.0,1.0\n", compare.ErrBadCSV},
		{"soak: other columns", soakErr, "fds," + strings.Replace(soakHeader, "fds,", "", 1) + row, compare.ErrBadCSV},
		{"soak: no header", soakErr, "", compare.ErrBadCSV},
		{"soak: no CLI run", soakErr, idle, compare.ErrNoMeasurement},
		{"faults: negative time", faultsErr, elapsed("-1"), compare.ErrInvalidFigure},
		{"faults: no time", faultsErr, elapsed("null"), compare.ErrMissingField},
		{"faults: infinite time", faultsErr, elapsed("1e999"), errAny},
		{"faults: test twice", faultsErr, `{"Action":"fail","Test":"TestA"}` + elapsed("1"), compare.ErrDuplicate},
		{"faults: new line in a name", faultsErr, test(`TestA\n::error::x`), compare.ErrInvalidName},
		{"faults: mention in a name", faultsErr, test(`Test@all`), compare.ErrInvalidName},
		{"faults: markdown in a name", faultsErr, test("Test`A`|"), compare.ErrInvalidName},
		{"faults: shell in a name", faultsErr, test(`Test$(id)`), compare.ErrInvalidName},
		{"faults: long name", faultsErr, test("Test" + strings.Repeat("a", 200)), compare.ErrInvalidName},
		{"faults: text in the stream", faultsErr, elapsed("1") + "FAIL", errAny},
	} {
		err := tc.extract(tc.in)
		if err == nil || !errors.Is(tc.want, errAny) && !errors.Is(err, tc.want) {
			t.Errorf("%s: err = %v, want %v", tc.name, err, tc.want)
		}
	}
}

// errAny accepts each error in a table.
var errAny = errors.New("any error")

func loadErr(in string) error {
	_, err := compare.ExtractLoad(strings.NewReader(in))

	return err
}

func soakErr(in string) error {
	_, err := compare.ExtractSoak(strings.NewReader(in))

	return err
}

func faultsErr(in string) error {
	_, err := compare.ExtractFaults(strings.NewReader(in))

	return err
}

// Text of the load report never goes into a name.
func TestHostileLoadText(t *testing.T) {
	t.Parallel()

	report := fixture(t, "load.json")

	want, err := compare.ExtractLoad(strings.NewReader(report))
	if err != nil {
		t.Fatal(err)
	}

	const text = "@all\\n::error::`id` $(id) | x"

	hostile := strings.NewReplacer(
		`"postgres"`, `"`+text+`"`, `"load"`, `"`+text+`"`, `"GET"`, `"`+text+`"`,
		`"/api/dustpan/v1/namespaces/{namespace}/runner-pools"`, `"`+text+`"`,
		`"access.ip-not-allowed"`, `"`+text+`"`,
	).Replace(report)
	if !strings.Contains(hostile, text) {
		t.Fatal("the hostile text is not in the report")
	}

	got, err := compare.ExtractLoad(strings.NewReader(hostile))
	if err != nil {
		t.Fatal(err)
	}

	if !slices.EqualFunc(got, want, func(a, b compare.Measurement) bool { return a.Name == b.Name }) {
		t.Errorf("names = %v, want the names of the same report without the text", got)
	}
}

// hostileEntries are entries that neither file may hold. The keys are the raw
// JSON name and the raw JSON fields of the entry.
func hostileEntries() []struct {
	name, key, fields string
	want              error
} {
	const labels = `"unit":"ms","scope":"load"`

	return []struct {
		name, key, fields string
		want              error
	}{
		{"space in the name", `a b`, `"max":1,` + labels, compare.ErrInvalidName},
		{"new line in the name", `a\nb`, `"max":1,` + labels, compare.ErrInvalidName},
		{"new line after the name", `a\n`, `"max":1,` + labels, compare.ErrInvalidName},
		{"mention in the name", `@all`, `"max":1,` + labels, compare.ErrInvalidName},
		{"flag as a name", `--repo`, `"max":1,` + labels, compare.ErrInvalidName},
		{"empty name", ``, `"max":1,` + labels, compare.ErrInvalidName},
		{"long name", strings.Repeat("a", 129), `"max":1,` + labels, compare.ErrInvalidName},
		{"markdown in the unit", `a`, `"max":1,"unit":"ms | @all","scope":"load"`, compare.ErrInvalidLabel},
		{"new line in the scope", `a`, `"max":1,"unit":"ms","scope":"load\n# x"`, compare.ErrInvalidLabel},
		{"no unit", `a`, `"max":1,"scope":"load"`, compare.ErrInvalidLabel},
		{"negative p50", `a`, `"p50":-1,` + labels, compare.ErrInvalidFigure},
		{"negative p95", `a`, `"p95":-1,` + labels, compare.ErrInvalidFigure},
		{"negative max", `a`, `"max":-1,` + labels, compare.ErrInvalidFigure},
		{"infinite max", `a`, `"max":1e999,` + labels, errAny},
		{"NaN max", `a`, `"max":NaN,` + labels, errAny},
		{"no figure", `a`, labels, compare.ErrMissingField},
		{"unknown field", `a`, `"max":1,"tolerance":9,` + labels, errAny},
	}
}

// TestHostileFiles sends hostile budgets and measurements to the parsers.
func TestHostileFiles(t *testing.T) {
	t.Parallel()

	check := func(name string, err, want error) {
		t.Helper()

		if err == nil || !errors.Is(want, errAny) && !errors.Is(err, want) {
			t.Errorf("%s: err = %v, want %v", name, err, want)
		}
	}

	for _, tc := range hostileEntries() {
		_, err := compare.ParseBudgets(strings.NewReader(`{"` + tc.key + `":{` + tc.fields + `}}`))
		check("budgets: "+tc.name, err, tc.want)

		_, err = compare.ParseMeasurements(strings.NewReader(`[{"name":"` + tc.key + `",` + tc.fields + `}]`))
		check("measurements: "+tc.name, err, tc.want)
	}

	// Only a measured slope may be negative.
	_, slopeErr := compare.ParseBudgets(strings.NewReader(`{"a":{"max":-1,"unit":"per-minute","scope":"soak"}}`))
	check("budgets: negative slope", slopeErr, compare.ErrInvalidFigure)

	for _, tail := range []string{`{}`, `x`, `]`} {
		_, err := compare.ParseBudgets(strings.NewReader(`{}` + tail))
		check("budgets: "+tail+" after the value", err, compare.ErrTrailingData)

		_, err = compare.ParseMeasurements(strings.NewReader(`[]` + tail))
		check("measurements: "+tail+" after the value", err, compare.ErrTrailingData)
	}

	for _, in := range []string{`[]`, `null`} {
		_, err := compare.ParseMeasurements(strings.NewReader(in))
		check("measurements: "+in, err, compare.ErrNoMeasurement)
	}

	const limit = `{"max":1,"unit":"ms","scope":"load"}`

	for _, in := range []string{
		`{"a":` + limit + `,"a":` + limit + `}`,
		`{"load.a":` + limit + `,"b":` + limit + `,"LOAD.A":` + limit + `}`,
		`{"a":{"max":1,"max":9,"unit":"ms","scope":"load"}}`,
		`{"a":{"max":1,"MAX":9,"unit":"ms","scope":"load"}}`,
		`{"a":{"max":1,"unit":"ms","scope":"load","\u017fcope":"load"}}`,
	} {
		_, err := compare.ParseBudgets(strings.NewReader(in))
		check("budgets: "+in, err, compare.ErrDuplicate)
	}

	_, twiceErr := compare.ParseMeasurements(
		strings.NewReader(`[{"name":"a","max":1,"Max":2,"unit":"ms","scope":"load"}]`),
	)
	check("measurements: a key twice", twiceErr, compare.ErrDuplicate)

	_, largeErr := compare.ParseBudgets(strings.NewReader(`{}` + strings.Repeat(" ", 16<<20)))
	check("budgets: too large", largeErr, compare.ErrTooLarge)
}

// TestHostileEvaluate gives hostile values to the comparison as if the parsers
// had let them through.
func TestHostileEvaluate(t *testing.T) {
	t.Parallel()

	label := func(unit, scope string) compare.Measurement {
		hostile := m("a", 1, 1, 1)
		hostile.Unit, hostile.Scope = unit, scope

		return hostile
	}

	for _, tc := range []struct {
		name string
		m    compare.Measurement
		want error
	}{
		{"negative", m("a", -1, 0, 0), compare.ErrInvalidFigure},
		{"NaN", m("a", 0, math.NaN(), 0), compare.ErrInvalidFigure},
		{"infinite", m("a", 0, 0, math.Inf(1)), compare.ErrInvalidFigure},
		{"shell in the name", m("a; rm -r x", 1, 1, 1), compare.ErrInvalidName},
		{"new line in the name", m("a\nb", 1, 1, 1), compare.ErrInvalidName},
		{"unit", label("ms\n# x", "load"), compare.ErrInvalidLabel},
		{"scope", label("ms", "@all"), compare.ErrInvalidLabel},
	} {
		if _, err := compare.Evaluate(compare.Budgets{}, []compare.Measurement{tc.m}); !errors.Is(err, tc.want) {
			t.Errorf("measurement, %s: err = %v, want %v", tc.name, err, tc.want)
		}

		budgets := compare.Budgets{tc.m.Name: {
			P50: tc.m.P50, P95: tc.m.P95, Max: tc.m.Max, Unit: tc.m.Unit, Scope: tc.m.Scope,
		}}
		if _, err := compare.Evaluate(budgets, []compare.Measurement{m("ok", 1, 1, 1)}); !errors.Is(err, tc.want) {
			t.Errorf("budget, %s: err = %v, want %v", tc.name, err, tc.want)
		}
	}

	twice := []compare.Measurement{m("a", 1, 1, 1), m("a", 9, 9, 9)}
	if _, err := compare.Evaluate(compare.Budgets{}, twice); !errors.Is(err, compare.ErrDuplicate) {
		t.Errorf("the same name twice: err = %v, want ErrDuplicate", err)
	}
}

// TestHostileIssues gives hostile titles and a hostile run id to the issue sync.
func TestHostileIssues(t *testing.T) {
	t.Parallel()

	budgets := compare.Budgets{"a.x": b(10, 10, 10)}
	breach := evaluate(t, budgets, m("a.x", 99, 99, 99))
	within := evaluate(t, budgets, m("a.x", 1, 1, 1))

	for _, near := range []string{
		"[nightly-perf] a.x2", "[nightly-perf] A.X", "[nightly-perf]  a.x", " [nightly-perf] a.x",
		"[nightly-perf] a.x ", "Re: [nightly-perf] a.x", "[nightly-perf] a.x is slow", "a.x",
	} {
		issues := newFakeIssues(near)
		if err := compare.Sync(t.Context(), issues, breach, "r"); err != nil {
			t.Fatal(err)
		}

		wantList(t, "calls on a breach with the title "+near, issues.calls, "open [nightly-perf] a.x")

		issues = newFakeIssues(near)
		if err := compare.Sync(t.Context(), issues, within, "r"); err != nil {
			t.Fatal(err)
		}

		wantList(t, "calls on a recovery with the title "+near, issues.calls)
	}

	const hostileRun = "7`; rm -r x\n| @all <b>"

	issues := newFakeIssues("[nightly-perf] a.x")
	for _, res := range []compare.Result{breach, within} {
		if err := compare.Sync(t.Context(), issues, res, hostileRun); err != nil {
			t.Fatal(err)
		}
	}

	for _, text := range append(issues.bodies, compare.Table(breach, hostileRun)) {
		if !strings.Contains(text, "7rm-rxallb") || strings.ContainsAny(text, "@;<") {
			t.Errorf("the run id is not contained:\n%s", text)
		}
	}
}

// TestHostileIssuesAuthor gives an issue with the exact title that the nightly
// job did not open. The fake returns it, as if the creator filter failed.
func TestHostileIssuesAuthor(t *testing.T) {
	t.Parallel()

	budgets := compare.Budgets{"a.x": b(10, 10, 10)}
	breach := evaluate(t, budgets, m("a.x", 99, 99, 99))
	within := evaluate(t, budgets, m("a.x", 1, 1, 1))

	for _, author := range []compare.Author{
		{Login: "stranger", Type: "User"},
		{Login: "github-actions", Type: "Bot"},
		{Login: "GitHub-Actions[bot]", Type: "Bot"},
		{Login: "other[bot]", Type: "Bot"},
		{Login: compare.IssueAuthor, Type: "User"},
		{Login: compare.IssueAuthor, Type: ""},
		{Login: "", Type: ""},
	} {
		for _, res := range []compare.Result{breach, within} {
			issues := newFakeIssues("[nightly-perf] a.x")
			issues.open[0].Author = author

			err := compare.Sync(t.Context(), issues, res, "r")
			if !errors.Is(err, compare.ErrIssueAuthor) || len(issues.calls) != 0 {
				t.Errorf(
					"an issue of %+v: calls = %q, err = %v, want none and ErrIssueAuthor",
					author,
					issues.calls,
					err,
				)
			}
		}
	}
}
