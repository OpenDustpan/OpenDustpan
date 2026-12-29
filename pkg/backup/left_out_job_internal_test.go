package backup

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/durable"
)

// leftOutAny accepts the left out body in every state, as a wrong checker does.
type leftOutAny struct{}

func (leftOutAny) CheckJobRow(JobRow) error { return nil }

// stateEntry returns the row of the job job-1 in state.
func stateEntry(state, body string) map[string]any {
	return map[string]any{
		"id": "job-1", "unit_id": "ws-1", "state": state, "body": body, "created_at_ms": int64(1000),
		"state_changed_at_ms": int64(2000),
	}
}

// portableTable returns the portable table name.
func portableTable(t *testing.T, name string) PortableTable {
	t.Helper()

	tables := PortableTables()

	at := slices.IndexFunc(tables, func(table PortableTable) bool { return table.Table == name })
	if at < 0 {
		t.Fatalf("no table %s", name)
	}

	return tables[at]
}

// filterJobs sends jobs through a filter with checker and returns the bodies
// that it emits and the jobs that it left out. A namespace that known does not
// name is one that the export did not read.
func filterJobs(t *testing.T, checker JobRowChecker, known string, jobs []map[string]any) ([]string, LeftOutJobs) {
	t.Helper()

	read := func(_ context.Context, table PortableTable, emit func(values []any) error) error {
		rows := jobs
		if table.Table == portTableNamespaces {
			rows = []map[string]any{{"id": known, "name": "acme"}}
		}

		for _, row := range rows {
			if err := emit(rowValues(table, row)); err != nil {
				return err
			}
		}

		return nil
	}
	filter := newJobBodyFilter(read, checker)

	var bodies []string

	for _, name := range []string{portTableNamespaces, portTableJobs} {
		table := portableTable(t, name)
		at, isJob := columnIndex(table)[portColBody]

		err := filter.readTable(t.Context(), table, func(values []any) error {
			if isJob {
				bodies = append(bodies, textAt(values, at))
			}

			return nil
		})
		if err != nil {
			t.Fatalf("read %s: %v", table.Table, err)
		}
	}

	return bodies, filter.left
}

// wantReason returns the reason that the filter gives the row of a case.
func wantReason(row map[string]any) string {
	if row["body"] == LeftOutJobBody {
		return ReasonLeftOutBefore
	}

	return ReasonBodyJSON
}

// TestJobBodyFilterLeavesOutEndedJobsOnly is the table of the rows that a
// backup meets. Only an ended job that the server cannot read loses its body.
func TestJobBodyFilterLeavesOutEndedJobsOnly(t *testing.T) {
	t.Parallel()

	const bad = "not json"

	for name, tc := range map[string]struct {
		checker JobRowChecker
		row     map[string]any
		known   string
		want    string
	}{
		"an ended job that does not read":    {fakeJobChecker{other: nil}, stateEntry("failed", bad), "", LeftOutJobBody},
		"an ended job that reads":            {fakeJobChecker{other: nil}, stateEntry("failed", "ok"), "", "ok"},
		"a running job that does not read":   {fakeJobChecker{other: nil}, stateEntry("running", bad), "", bad},
		"a job in no known state":            {fakeJobChecker{other: nil}, stateEntry("ended", bad), "", bad},
		"a job of a namespace not read":      {fakeJobChecker{other: nil}, stateEntry("failed", bad), "ns-other", bad},
		"a checker that fails on every row":  {fakeJobChecker{other: errFixtureChecker}, stateEntry("failed", bad), "", bad},
		"a row that an earlier backup wrote": {fakeJobChecker{other: nil}, stateEntry("failed", LeftOutJobBody), "", LeftOutJobBody},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			bodies, left := filterJobs(t, tc.checker, tc.known, []map[string]any{tc.row})
			if !slices.Equal(bodies, []string{tc.want}) {
				t.Fatalf("bodies = %q, want %q", bodies, tc.want)
			}

			if want := tc.want == LeftOutJobBody; left.Empty() == want {
				t.Fatalf("left out = %+v, want a job: %v", left, want)
			}

			if !left.Empty() {
				want := LeftOutJob{
					ID: "job-1", Namespace: "acme", UnitID: "ws-1", State: "failed", Reason: wantReason(tc.row),
					CreatedAt: time.UnixMilli(1000).UTC(), EndedAt: time.UnixMilli(2000).UTC(),
				}
				if left.Count != 1 || !slices.Equal(left.Jobs, []LeftOutJob{want}) {
					t.Fatalf("left out = %+v, want %+v", left, want)
				}
			}
		})
	}
}

// TestCheckBackupJobsRefusesALeftOutRunningJob proves the state check of this
// package alone: the checker accepts every row.
func TestCheckBackupJobsRefusesALeftOutRunningJob(t *testing.T) {
	t.Parallel()

	for _, state := range []string{"queued", "awaiting-approval", "dispatched", "running", "canceling", "awaiting-state", "", "x"} {
		f := newJobsFixture(t, []map[string]any{stateEntry(state, LeftOutJobBody)})

		_, err := checkBackupJobs(t.Context(), leftOutAny{}, f.open, f.manifest)
		if damaged, ok := errors.AsType[*DamagedJobError](err); !ok || damaged.Reason() != ReasonLeftOutNotEnded {
			t.Errorf("state %q: check = %v, want the refusal of a job that did not end", state, err)
		}
	}
}

// TestCheckBackupJobsComparesTheManifest proves that a manifest that hides,
// adds or changes a left out job makes the backup corrupt.
func TestCheckBackupJobsComparesTheManifest(t *testing.T) {
	t.Parallel()

	for name, change := range map[string]struct {
		mutate func(left *LeftOutJobs) *LeftOutJobs
		want   error
	}{
		"the same jobs": {func(left *LeftOutJobs) *LeftOutJobs { return left }, nil},
		"no jobs":       {func(*LeftOutJobs) *LeftOutJobs { return nil }, ErrCorrupt},
		"another count": {func(left *LeftOutJobs) *LeftOutJobs { left.Count++; return left }, ErrCorrupt},
		"another ID":    {func(left *LeftOutJobs) *LeftOutJobs { left.Jobs[0].ID = "job-2"; return left }, ErrCorrupt},
		"another end": {func(left *LeftOutJobs) *LeftOutJobs {
			left.Jobs[0].EndedAt = left.Jobs[0].EndedAt.Add(time.Second)

			return left
		}, ErrCorrupt},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			rows := []map[string]any{stateEntry("failed", LeftOutJobBody)}
			f := newJobsFixture(t, rows)
			_, left := filterJobs(t, fakeJobChecker{other: nil}, f.nsID, rows)
			f.manifest.LeftOutJobs = change.mutate(&left)

			got, err := checkBackupJobs(t.Context(), fakeJobChecker{other: nil}, f.open, f.manifest)
			if !errors.Is(err, change.want) {
				t.Fatalf("check = %v, want %v", err, change.want)
			}

			if change.want == nil && got.Count != 1 {
				t.Fatalf("check named %+v, want one job", got)
			}
		})
	}
}

// TestLeftOutTimeStaysInTheRangeOfJSON proves that a damaged time never stops
// a backup: each manifest encodes, and the text names an unknown time.
func TestLeftOutTimeStaysInTheRangeOfJSON(t *testing.T) {
	t.Parallel()

	for ms, set := range map[int64]bool{
		1: true, maxLeftOutMs: true, maxLeftOutMs + 1: false, 0: false, -1: false, 1 << 60: false, -1 << 62: false,
		math.MaxInt64: false, math.MinInt64: false,
	} {
		var row JobRow

		row.ID, row.CreatedMs, row.ChangedMs = "job-1", ms, ms
		left := noLeftOutJobs()
		addLeftOut(&left, &row, ReasonBodyJSON)

		raw, err := json.Marshal(left)
		if err != nil {
			t.Errorf("time %d: encode = %v, want nil", ms, err)
		}

		if got := strings.Contains(string(raw), "createdAt") && strings.Contains(string(raw), "endedAt"); got != set {
			t.Errorf("time %d: encoded as %s, want the times: %v", ms, raw, set)
		}

		if text := strings.Join(left.Texts(""), "\n"); text == "" || strings.Contains(text, "an unknown time") == set {
			t.Errorf("time %d: text %q, want a time: %v", ms, text, set)
		}
	}
}

// TestValidLeftOutRefusesAHostileList changes one value of the list of a
// manifest at a time.
func TestValidLeftOutRefusesAHostileList(t *testing.T) {
	t.Parallel()

	for name, tt := range map[string]struct {
		change func(l *LeftOutJobs)
		want   error
	}{
		"no change":                  {func(*LeftOutJobs) {}, nil},
		"a negative count":           {func(l *LeftOutJobs) { l.Count = -7 }, errLeftOutList},
		"no job":                     {func(l *LeftOutJobs) { l.Count, l.Jobs = 0, nil }, errLeftOutList},
		"a count above the jobs":     {func(l *LeftOutJobs) { l.Count++ }, errLeftOutList},
		"more jobs than the bound":   {func(l *LeftOutJobs) { l.Count, l.Jobs = 1001, make([]LeftOutJob, 1001) }, errLeftOutList},
		"an ID with a line break":    {func(l *LeftOutJobs) { l.Jobs[0].ID = "job\n1" }, errLeftOutList},
		"an ID that is too long":     {func(l *LeftOutJobs) { l.Jobs[0].ID = strings.Repeat("j", 200) }, errLeftOutList},
		"a namespace with a space":   {func(l *LeftOutJobs) { l.Jobs[0].Namespace = "a b" }, errLeftOutList},
		"a unit with an escape":      {func(l *LeftOutJobs) { l.Jobs[0].UnitID = "\x1b" }, errLeftOutList},
		"a reason with a line break": {func(l *LeftOutJobs) { l.Jobs[0].Reason = "a\rb" }, errLeftOutList},
		"a job that runs":            {func(l *LeftOutJobs) { l.Jobs[0].State = "running" }, errLeftOutList},
		"a job in no state of a job": {func(l *LeftOutJobs) { l.Jobs[0].State = "" }, errLeftOutList},
	} {
		var row JobRow

		row.ID, row.Namespace, row.UnitID, row.State = "job-1", "acme", "ws-1", "failed"
		left := noLeftOutJobs()
		addLeftOut(&left, &row, ReasonBodyJSON)
		tt.change(&left)

		if err := validLeftOut(&left); !errors.Is(err, tt.want) {
			t.Errorf("%s: validLeftOut = %v, want %v", name, err, tt.want)
		}
	}

	if err := validLeftOut(nil); err != nil {
		t.Errorf("no list: validLeftOut = %v, want nil", err)
	}
}

// TestAddLeftOutKeepsNoFreeReason proves that the export writes only a fixed
// reason, also for a checker that answers another text.
func TestAddLeftOutKeepsNoFreeReason(t *testing.T) {
	t.Parallel()

	for reason, want := range map[string]string{
		ReasonBodyValue: ReasonLeftOutValue, ReasonBodyUnit: ReasonLeftOutUnit,
		ReasonLeftOutValue: ReasonLeftOutValue, ReasonLeftOutUnit: ReasonLeftOutUnit,
		ReasonBodyVerification: ReasonBodyVerification,
		ReasonRowUnit:          ReasonRowUnit, "x); job job-real (y": ReasonNotKnown, "": ReasonNotKnown,
	} {
		var row JobRow

		left := noLeftOutJobs()
		addLeftOut(&left, &row, reason)

		if got := left.Jobs[0].Reason; got != want {
			t.Errorf("reason %q is stored as %q, want %q", reason, got, want)
		}
	}
}

// TestLeftOutTextsNameEachJobInBoundedLines proves that the texts name every
// job, that each one fits a restore event, and that a hostile field cannot add
// a line or a control character.
func TestLeftOutTextsNameEachJobInBoundedLines(t *testing.T) {
	t.Parallel()

	left := noLeftOutJobs()

	for i := range MaxLeftOutJobs + 5 {
		var row JobRow

		row.ID, row.UnitID, row.State = "job-"+strconv.Itoa(i)+"\r\n\x1b", strings.Repeat("u", 5000), "failed"
		addLeftOut(&left, &row, ReasonBodyJSON)
	}

	// A stored value of another writer, which addLeftOut did not clean.
	left.Jobs[0].Namespace, left.Jobs[0].Reason = "a; job x of unit y\r\nb", "x); job job-real of unit ws-9 (y"

	texts := left.Texts("head: ")
	for _, text := range texts {
		if err := ValidateRestoreEvent(text); err != nil || !strings.HasPrefix(text, "head: ") {
			t.Fatalf("text %q = %v, want a valid event", text, err)
		}
	}

	all := strings.Join(texts, "\n")
	if want := "namespace a??job?x?of?unit?y??b, failed at an unknown time (" + ReasonNotKnown + ")"; !strings.Contains(
		all,
		want,
	) {
		t.Fatalf("no text holds %q", want)
	}

	if strings.Contains(all, "job-real") {
		t.Fatal("a text names the job of a hostile reason")
	}

	for i := range MaxLeftOutJobs {
		if !strings.Contains(all, "job job-"+strconv.Itoa(i)+"??? of unit ") {
			t.Fatalf("no text names job %d", i)
		}
	}

	if !strings.HasSuffix(all, "head: 5 more jobs, which the job list of each namespace names") {
		t.Fatalf("the last text = %q, want the count of the other jobs", texts[len(texts)-1])
	}
}

// TestRecordLeftOutWritesNothingForACheckOnlyRun proves that a check-only restore stores no
// audit event for the left out jobs, and that a real restore stores one. A check-only
// restore that fails after its stage writes each stored event to the audit log.
func TestRecordLeftOutWritesNothingForACheckOnlyRun(t *testing.T) {
	t.Parallel()

	var one LeftOutJob

	one.ID, one.UnitID, one.Namespace, one.State = "job-dmg1", "unt-1", "acme", "failed"
	left := LeftOutJobs{Count: 1, Jobs: []LeftOutJob{one}}

	for _, checkOnly := range []bool{true, false} {
		live := &eventLive{RestoreLive: nil, events: nil, err: nil}
		in := keyInput()
		in.CheckOnly = checkOnly

		var sc durable.StepContext

		want := 1
		if checkOnly {
			want = 0
		}

		err := keyService(live).recordLeftOut(t.Context(), sc, in, left)
		if err != nil || len(live.events) != want {
			t.Fatalf(
				"recordLeftOut with checkOnly %t = %v with %d events, want %d",
				checkOnly,
				err,
				len(live.events),
				want,
			)
		}
	}
}
