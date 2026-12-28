package outputsharesvc_test

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/outputsharesvc"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/outputshare"
)

// changeText returns the new text of the change with this key, or a text that
// says that the entry has none.
func changeText(e *audit.Entry, key string) string {
	for _, c := range e.Changes {
		if c.Key == key {
			return c.New
		}
	}

	return "(no change " + key + ")"
}

func selectOutputs(t *testing.T, plain, secret []string) outputshare.Selection {
	t.Helper()

	s, err := outputshare.OnlyNamed(plain, secret)
	if err != nil {
		t.Fatalf("OnlyNamed: %v", err)
	}

	return s
}

// share gives the unit of the job one rule with the selection s.
func (f *jobReadFixture) share(s outputshare.Selection) {
	unit := f.jobs.current.Spec.Unit
	f.rules.all = []outputshare.Rule{{
		CreatedAt: time.Time{}, ID: "rule-1", CreatedBy: "admin", Producer: f.request.Producer.Unit,
		Consumer: outputshare.Consumer{
			Kind: outputshare.ConsumerUnit, Namespace: unit.Namespace(), ID: unit.UnitID(),
		},
		Shares: s, Version: 1,
	}}
}

// loadHook is a source that runs after during each load.
type loadHook struct {
	recordingSource

	after func()
}

func (s *loadHook) Outputs(ctx context.Context, u identity.Object, id string) ([]outputshare.Output, error) {
	s.after()

	return s.recordingSource.Outputs(ctx, u, id)
}

func namedOutputs() []outputshare.Output {
	return []outputshare.Output{
		{Name: "password", Secret: true, Value: []byte(`"hidden-value"`), HoldsSecret: false},
		{Name: "vpc", Secret: false, Value: []byte(`"v"`), HoldsSecret: false},
		{Name: "zone", Secret: false, Value: []byte(`"z"`), HoldsSecret: false},
	}
}

// jobSources returns the two kinds of a source: one that reads the current
// state, as a workspace, and one that pins a checkpoint, as a stack. Each runs
// after during the load.
func jobSources(outputs []outputshare.Output, after func()) map[string]outputshare.Outputs {
	current := &loadHook{
		outputs: outputs, err: nil, reads: 0, gotID: "", after: after,
	}
	pinned := &pinnedSource{
		outputs: outputs, err: nil, reads: 0, gotID: "",
		state: outputshare.State{ID: latestID, ClientEncrypted: false}, stateErr: nil, after: after,
	}

	return map[string]outputshare.Outputs{"current state": current, "pinned checkpoint": pinned}
}

func (f *jobReadFixture) read(t *testing.T, source outputshare.Outputs) (outputsharesvc.Result, error) {
	t.Helper()

	reader, err := outputsharesvc.NewReader(outputsharesvc.ReaderConfig{
		States: f.states, Checker: f.checker, Sources: map[string]outputshare.Outputs{"opentofu": source},
	})
	if err != nil {
		t.Fatalf("NewReader: %v", err)
	}

	return reader.Read(t.Context(), f.request.Caller, f.request.Producer.Unit)
}

func outputLines(res *outputsharesvc.Result) string {
	lines := make([]string, 0, len(res.Outputs))
	for _, o := range res.Outputs {
		lines = append(lines, o.Name+"="+string(o.Value))
	}

	return strings.Join(lines, " ")
}

// wantReadEntry requires one entry of an allowed read with these outputs.
func wantReadEntry(t *testing.T, f *jobReadFixture, outputs string) {
	t.Helper()

	if len(f.audit.entries) != 1 {
		t.Fatalf("entries = %+v, want one", f.audit.entries)
	}

	e := &f.audit.entries[0]
	if e.Outcome != audit.OutcomeSuccess || e.Version != latestID ||
		changeText(e, "outputs") != outputs || changeText(e, "rules") != "rule-1" {
		t.Errorf("entry = %+v, want the outputs %q", e, outputs)
	}
}

// TestJobReadGivesTheNamedOutputs proves what a job of another unit gets for
// each kind of a selection, from each kind of a source, and what the entry
// says.
func TestJobReadGivesTheNamedOutputs(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name          string
		shares        outputshare.Selection
		want, entries string
	}{
		{"each plain", outputshare.AllPlain(), `vpc="v" zone="z"`, "\"vpc\" rule-1\n\"zone\" rule-1"},
		{"one name", selectOutputs(t, []string{"vpc"}, nil), `vpc="v"`, `"vpc" rule-1`},
		{"a secret in the plain list", selectOutputs(t, []string{"password"}, nil), "", ""},
		{"a named secret", selectOutputs(t, nil, []string{"password"}), "password=", `"password" rule-1`},
		{"a name that is gone", selectOutputs(t, []string{"gone"}, nil), "", ""},
	} {
		for kind, source := range jobSources(namedOutputs(), func() {}) {
			t.Run(tt.name+", "+kind, func(t *testing.T) {
				t.Parallel()

				f := newJobReadFixture(t)
				f.share(tt.shares)

				res, err := f.read(t, source)
				if err != nil || outputLines(&res) != tt.want {
					t.Fatalf("outputs = %q, %v, want %q", outputLines(&res), err, tt.want)
				}

				wantReadEntry(t, f, tt.entries)
			})
		}
	}
}

// TestJobReadNarrowedRule narrows the rule during the load. The final check
// reads the live rules, so the job gets only what they share now.
func TestJobReadNarrowedRule(t *testing.T) {
	t.Parallel()

	for _, kind := range []string{"current state", "pinned checkpoint"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()

			f := newJobReadFixture(t)
			f.share(outputshare.AllPlain())
			narrowed := selectOutputs(t, []string{"zone"}, nil)

			res, err := f.read(t, jobSources(namedOutputs(), func() { f.share(narrowed) })[kind])
			if err != nil || outputLines(&res) != `zone="z"` {
				t.Fatalf("outputs = %q, %v, want zone only", outputLines(&res), err)
			}
		})
	}
}

// TestJobReadStateMoved saves a new state during the load of a source that
// cannot pin one. The read answers no value, and no entry says that the job
// read a state. A rule that is removed at the same time still gives a denial.
func TestJobReadStateMoved(t *testing.T) {
	t.Parallel()

	f := newJobReadFixture(t)
	f.share(outputshare.AllPlain())

	move := func() { f.states.state.ID = "state-after-the-load" }

	res, err := f.read(t, jobSources(namedOutputs(), move)["current state"])
	if !errors.Is(err, outputshare.ErrStateMoved) || errors.Is(err, identity.ErrDenied) || len(res.Outputs) != 0 {
		t.Fatalf("Read = %+v, %v, want ErrStateMoved", res, err)
	}

	if len(f.audit.entries) != 0 {
		t.Fatalf("entries = %+v, want none", f.audit.entries)
	}

	f.states.state.ID = latestID
	_, err = f.read(
		t,
		jobSources(namedOutputs(), func() { move(); f.rules.all = []outputshare.Rule{} })["current state"],
	)
	wantDenial(t, err, outputshare.CheckRule, identity.ErrDenied)
}

// TestJobReadHostileName reads outputs whose names an audit entry refuses, and
// a list that is longer than one change of an entry. The job still gets them,
// and the entry stays valid.
func TestJobReadHostileName(t *testing.T) {
	t.Parallel()

	long := strings.Repeat("n", 300)
	outputs := []outputshare.Output{
		{Name: "a\nrule-9 forged\u202e", Secret: false, Value: []byte("1"), HoldsSecret: false},
		{Name: "b\xff", Secret: false, Value: []byte("2"), HoldsSecret: false},
		{Name: long, Secret: false, Value: []byte("3"), HoldsSecret: false},
	}

	f := newJobReadFixture(t)
	f.share(outputshare.AllPlain())

	res, err := f.read(t, jobSources(outputs, func() {})["current state"])
	if err != nil || len(res.Outputs) != len(outputs) {
		t.Fatalf("Read = %+v, %v, want each output", res, err)
	}

	e := &f.audit.entries[0]
	if vErr := e.Validate(); vErr != nil {
		t.Fatalf("the entry is not valid: %v", vErr)
	}

	lines := strings.Split(changeText(e, "outputs"), "\n")
	if len(lines) != len(outputs) || lines[0] != `"a\nrule-9 forged\u202e" rule-1` || lines[1] != `"b\xff" rule-1` ||
		!strings.HasPrefix(lines[2], `"`+long[:200]+`" sha256:`) || strings.Contains(lines[2], long[:201]) {
		t.Errorf("outputs of the entry = %q", lines)
	}
}

func TestJobReadLongList(t *testing.T) {
	t.Parallel()

	const count = 6000

	outputs := make([]outputshare.Output, 0, count)
	for i := range count {
		name := strings.Repeat(
			"n",
			200,
		) + string(
			rune('a'+i%26),
		) + strings.Repeat(
			"x",
			i/26%40,
		) + time.Duration(i).
			String()
		outputs = append(outputs, outputshare.Output{Name: name, Secret: false, Value: []byte("1"), HoldsSecret: false})
	}

	f := newJobReadFixture(t)
	f.share(outputshare.AllPlain())

	if _, err := f.read(t, jobSources(outputs, func() {})["current state"]); err != nil {
		t.Fatalf("Read: %v", err)
	}

	e := &f.audit.entries[0]
	if err := e.Validate(); err != nil {
		t.Fatalf("the entry is not valid: %v", err)
	}

	first, second := changeText(e, "outputs"), changeText(e, "outputs-2")
	if n := strings.Count(first+"\n"+second, "\n") + 1; n != count {
		t.Errorf("the entry has %d outputs in 2 changes, want %d", n, count)
	}
}

// TestJobReadNoRuleEntry and TestJobReadNamedSecretEntry prove the entry of a
// read of one output by its name.
func TestJobReadNoRuleEntry(t *testing.T) {
	t.Parallel()

	f := newJobReadFixture(t)
	f.rules.missing = true
	f.request.Single = true
	f.request.Loaded = []outputshare.OutputName{{Name: "password", Secret: true}}

	_, err := f.checker.CheckRead(t.Context(), &f.request)
	wantDenial(t, err, outputshare.CheckRule, identity.ErrDenied)

	if len(f.audit.entries) != 1 || f.audit.entries[0].Outcome != audit.OutcomeDenied ||
		len(f.audit.entries[0].Changes) != 0 || strings.Contains(f.audit.entries[0].Reason, "password") {
		t.Errorf("entries = %+v, want one denial with no name", f.audit.entries)
	}
}

func TestJobReadNamedSecretEntry(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name   string
		shares outputshare.Selection
		single bool
		denied bool
	}{
		{"one named secret", selectOutputs(t, nil, []string{"password"}), true, true},
		{"one secret that no rule names", outputshare.AllPlain(), true, false},
		{"a list with a named secret", selectOutputs(t, nil, []string{"password"}), false, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			f := newJobReadFixture(t)
			f.share(tt.shares)
			f.request.Single = tt.single
			f.request.Loaded = []outputshare.OutputName{{Name: "password", Secret: true}}

			_, err := f.checker.CheckRead(t.Context(), &f.request)
			if !tt.denied {
				if err != nil || f.audit.entries[0].Outcome != audit.OutcomeSuccess {
					t.Fatalf("CheckRead = %v, entries = %+v, want an allowed read", err, f.audit.entries)
				}

				return
			}

			wantDenial(t, err, outputshare.CheckSecrets, identity.ErrDenied)

			if len(f.audit.entries) != 1 || f.audit.entries[0].Outcome != audit.OutcomeDenied ||
				!strings.Contains(f.audit.entries[0].Reason, "check "+outputshare.CheckSecrets) {
				t.Errorf("entries = %+v, want one denial by the check secrets", f.audit.entries)
			}
		})
	}
}

// TestJobReadHugeList reads more names than an entry can hold. The entry stays
// valid and says how many names it leaves out.
func TestJobReadHugeList(t *testing.T) {
	t.Parallel()

	const count = 24_000

	outputs := make([]outputshare.Output, 0, count)
	for i := range count {
		name := strings.Repeat("n", 240) + strconv.Itoa(i)
		outputs = append(outputs, outputshare.Output{Name: name, Secret: false, Value: []byte("1"), HoldsSecret: false})
	}

	f := newJobReadFixture(t)
	f.share(outputshare.AllPlain())

	if _, err := f.read(t, jobSources(outputs, func() {})["current state"]); err != nil {
		t.Fatalf("Read: %v", err)
	}

	e := &f.audit.entries[0]
	if err := e.Validate(); err != nil {
		t.Fatalf("the entry is not valid: %v", err)
	}

	listed := 0
	for _, key := range []string{"outputs", "outputs-2", "outputs-3", "outputs-4"} {
		listed += strings.Count(changeText(e, key), "\n") + 1
	}

	more := changeText(e, "outputs-more")
	if !strings.HasPrefix(more, strconv.Itoa(count-listed)+" more outputs, sha256:") {
		t.Errorf("the entry lists %d outputs and says %q, want %d in all", listed, more, count)
	}

	if len(e.Changes) != 6 {
		t.Errorf("%d changes, want the rules, 4 lists and the rest", len(e.Changes))
	}
}

// TestJobReadDamagedRule proves that a stored rule that is not valid gives no
// access.
func TestJobReadDamagedRule(t *testing.T) {
	t.Parallel()

	f := newJobReadFixture(t)
	f.share(outputshare.AllPlain())
	f.rules.all[0].ID = "BAD ID"

	_, err := f.checker.CheckRead(t.Context(), &f.request)
	wantDenial(t, err, outputshare.CheckRule, identity.ErrDenied)
}

// TestCheckReadKeepsTheRequest proves that a check does not change the request of
// its caller.
func TestCheckReadKeepsTheRequest(t *testing.T) {
	t.Parallel()

	f := newJobReadFixture(t)
	f.share(outputshare.AllPlain())
	f.request.Loaded = []outputshare.OutputName{{Name: "vpc", Secret: false}}

	before := f.request
	before.Loaded = slices.Clone(before.Loaded)

	if _, err := f.checker.CheckRead(t.Context(), &f.request); err != nil {
		t.Fatalf("CheckRead: %v", err)
	}

	if !reflect.DeepEqual(f.request, before) {
		t.Errorf("request = %+v, want %+v", f.request, before)
	}
}

// TestJobReadsItsOwnSecretName proves that no rule limits the read of one output
// of the own unit.
func TestJobReadsItsOwnSecretName(t *testing.T) {
	t.Parallel()

	f := newJobReadFixture(t)
	f.request.Producer.Unit = f.jobs.current.Spec.Unit
	f.request.Single = true
	f.request.Loaded = []outputshare.OutputName{{Name: "token", Secret: true}}

	decision, err := f.checker.CheckRead(t.Context(), &f.request)
	if err != nil || decision.Limited() {
		t.Fatalf("CheckRead = %+v, %v, want a read that no rule limits", decision, err)
	}
}

// TestCheckReadNeedsTheState proves that the check of a job never takes the
// latest state for a caller that names none.
func TestCheckReadNeedsTheState(t *testing.T) {
	t.Parallel()

	f := newJobReadFixture(t)
	f.share(outputshare.AllPlain())
	f.request.Latest = ""

	_, err := f.checker.CheckRead(t.Context(), &f.request)
	wantDenial(t, err, outputshare.CheckLatest, identity.ErrDenied)
}
