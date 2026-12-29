package planfacts_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"slices"
	"strings"
	"testing"
	"testing/iotest"
	"testing/synctest"
	"time"

	"opendustpan.org/opendustpan/internal/planfacts"
	"opendustpan.org/opendustpan/internal/planread"
	"opendustpan.org/opendustpan/internal/plansummary"
	"opendustpan.org/opendustpan/internal/pulumiplan"
	"opendustpan.org/opendustpan/internal/tofuplan"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/gate/gatetest"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/secret"
)

const (
	testJob  = "job-1"
	testPlan = "pln-1"
	// tofuPlanFile and pulumiPlanFile are plans that the real tools wrote.
	tofuPlanFile   = "tofuplan/testdata/summary/plan.json"
	pulumiPlanFile = "pulumiplan/testdata/preview.json"
)

var errFault = errors.New("fault")

// jobsFunc and partsFunc are ports from a function.
type (
	jobsFunc func(ctx context.Context, id job.ID) (job.Job, error)
	// partsFunc holds its plan in each namespace, so that only the checks of the
	// producer refuse another one.
	partsFunc func(ctx context.Context, plan string, k job.OutputKind) (io.ReadCloser, error)
)

func (f jobsFunc) Get(ctx context.Context, id job.ID) (job.Job, error) { return f(ctx, id) }

func (f partsFunc) OpenPlanPart(
	ctx context.Context, _ namespace.Name, plan string, k job.OutputKind,
) (io.ReadCloser, error) {
	return f(ctx, plan, k)
}

// closer is a reader whose Close returns err.
type closer struct {
	io.Reader

	err error
}

func (c closer) Close() error { return c.err }

// text returns parts that hold one plan with the readable part body.
func text(body string) partsFunc {
	return func(_ context.Context, plan string, k job.OutputKind) (io.ReadCloser, error) {
		if plan != testPlan || k != job.OutputPlanDisplay {
			return nil, job.ErrNotFound
		}

		return io.NopCloser(strings.NewReader(body)), nil
	}
}

func unitOf(t *testing.T, tool string, ns namespace.Name, id string) identity.Object {
	t.Helper()

	name := "network"
	if tool == "pulumi" {
		name = "shop/prod"
	}

	u, err := identity.UnitObject(tool, ns, name)
	if err != nil {
		t.Fatal(err)
	}

	return u.WithUnitID(id)
}

// plannedJob returns a job whose apply phase waits for the decision about its plan.
func plannedJob(unit identity.Object) *job.Job {
	var (
		j           job.Job
		plan        job.PlanRef
		display     job.PlanPart
		apply       job.PlanPart
		first, next job.Phase
	)

	display.Kind, display.Size = job.OutputPlanDisplay, 10
	apply.Kind, apply.Size = job.OutputPlanApply, 10
	plan.ID, plan.Parts = testPlan, []job.PlanPart{display, apply}
	first.Kind, first.Plan = job.PhasePlan, &plan
	next.Kind = job.PhaseApply

	j.ID, j.Spec.Unit = testJob, unit
	j.Phases, j.Current = []job.Phase{first, next}, 1

	return &j
}

func holding(j *job.Job) jobsFunc {
	return func(context.Context, job.ID) (job.Job, error) { return *j, nil }
}

func changeOf(unit identity.Object) gate.Change {
	var c gate.Change

	c.Point, c.Namespace = gate.PointChangePlanned, unit.Namespace()
	c.Ref = gate.ChangeRef{Kind: gate.ChangeJob, ID: testJob}
	c.Units = []identity.Object{unit}

	return c
}

func newProducer(t *testing.T, jobs planfacts.Jobs, parts planfacts.Parts) *planfacts.Producer {
	t.Helper()

	p, err := planfacts.New(jobs, parts, tofuplan.SummaryReader{}, pulumiplan.SummaryReader{})
	if err != nil {
		t.Fatal(err)
	}

	return p
}

// tofuPlan returns an OpenTofu plan with one change for each list of actions.
func tofuPlan(changes ...string) string {
	return `{"format_version":"1.2","planned_values":{"root_module":{}},"resource_changes":[` +
		strings.Join(changes, ",") + `]}`
}

func change(i int, kind, actions, more string) string {
	after := 2
	if actions == `"no-op"` {
		after = 1
	}

	return fmt.Sprintf(`{"address":"%[2]s.r%[1]d","mode":"managed","type":"%[2]s","name":"r%[1]d",`+
		`"change":{"actions":[%[3]s],"before":{"a":1},"after":{"a":%[5]d}%[4]s}}`,
		i, kind, actions, more, after)
}

// readablePulumiPlan is a plan that the reader of Pulumi reads.
const readablePulumiPlan = `{"config":{},"steps":[{"op":"delete","urn":"urn:pulumi:prod::shop::a:b:C::r",` +
	`"oldState":{"urn":"urn:pulumi:prod::shop::a:b:C::r","custom":true,"type":"a:b:C"}}],"changeSummary":{"delete":1}}`

// namespaceOf records the namespace of each read of a plan.
type namespaceOf struct {
	partsFunc

	got *namespace.Name
}

func (p namespaceOf) OpenPlanPart(
	ctx context.Context, ns namespace.Name, plan string, k job.OutputKind,
) (io.ReadCloser, error) {
	*p.got = ns

	return p.partsFunc(ctx, plan, k)
}

// TestProduceReadsInTheNamespace proves that the read of the plan names the
// namespace of the change, and that the Pulumi plan of the cases is readable.
func TestProduceReadsInTheNamespace(t *testing.T) {
	t.Parallel()

	var (
		got namespace.Name
		f   gate.Facts
	)

	unit := unitOf(t, "pulumi", "acme", "stk-1")
	parts := namespaceOf{partsFunc: text(readablePulumiPlan), got: &got}

	err := newProducer(t, holding(plannedJob(unit)), parts).Produce(t.Context(), changeOf(unit), 0, &f)
	if err != nil || got != "acme" || f.Plan.Destroy != 1 {
		t.Fatalf("Produce() = %v in %q with %+v, want one delete in acme", err, got, f.Plan)
	}
}

func readFile(t *testing.T, name string) string {
	t.Helper()

	b, err := fs.ReadFile(os.DirFS(".."), name)
	if err != nil {
		t.Fatal(err)
	}

	return string(b)
}

func TestProducerConformance(t *testing.T) {
	t.Parallel()

	unit := unitOf(t, "opentofu", "acme", "ws-1")
	unknown := changeOf(unit)
	unknown.Ref.ID = "job-other"

	gatetest.RunProducer(t,
		newProducer(t, holding(plannedJob(unit)), text(tofuPlan(change(1, "aws_vpc", `"delete"`, "")))),
		changeOf(unit), unknown)
}

func TestProduceCounts(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		plan string
		want gate.PlanFacts
	}{
		"each kind": {
			plan: tofuPlan(
				change(1, "a", `"create"`, ""), change(2, "b", `"update"`, ""),
				change(3, "c", `"delete","create"`, ""), change(4, "c", `"create","delete"`, ""),
				change(5, "d", `"delete"`, ""), change(6, "d", `"delete"`, ""), change(7, "d", `"delete"`, ""),
				change(8, "e", `"read"`, ""), change(9, "f", `"no-op"`, ""), change(10, "g", `"forget"`, ""),
				change(11, "h", `"no-op"`, `,"importing":{"id":"x"}`),
			),
			want: gate.PlanFacts{
				Available: true, Add: 1, Change: 3, Replace: 2, Destroy: 3,
				ResourceTypes: []string{"a", "b", "c", "d", "g", "h"},
			},
		},
		"no change is known": {
			plan: tofuPlan(),
			want: gate.PlanFacts{Available: true, Add: 0, Change: 0, Replace: 0, Destroy: 0, ResourceTypes: nil},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			unit := unitOf(t, "opentofu", "acme", "ws-1")

			var f gate.Facts
			err := newProducer(t, holding(plannedJob(unit)), text(tc.plan)).Produce(t.Context(), changeOf(unit), 0, &f)
			if err != nil {
				t.Fatal(err)
			}

			wantPlan(t, f.Plan, tc.want)
		})
	}
}

func wantPlan(t *testing.T, got, want gate.PlanFacts) {
	t.Helper()

	types := slices.Equal(got.ResourceTypes, want.ResourceTypes)
	if !types || got.Available != want.Available || got.Add != want.Add || got.Change != want.Change ||
		got.Replace != want.Replace || got.Destroy != want.Destroy {
		t.Fatalf("plan = %+v, want %+v", got, want)
	}
}

// TestProduceReadsThePlansOfTheTools compares the counts with the summary that a
// person sees, for a plan that each real tool wrote.
func TestProduceReadsThePlansOfTheTools(t *testing.T) {
	t.Parallel()

	for tool, tc := range map[string]struct {
		file   string
		reader plansummary.PlanReader
	}{
		"opentofu": {tofuPlanFile, tofuplan.SummaryReader{}},
		"pulumi":   {pulumiPlanFile, pulumiplan.SummaryReader{}},
	} {
		t.Run(tool, func(t *testing.T) {
			t.Parallel()

			unit, body := unitOf(t, tool, "acme", "unt-1"), readFile(t, tc.file)

			s, err := tc.reader.Summarize(t.Context(), strings.NewReader(body))
			if err != nil {
				t.Fatal(err)
			}

			by := map[plansummary.ChangeKind]int64{}
			for i := range s.Changes {
				by[s.Changes[i].Kind]++
			}

			var f gate.Facts
			err = newProducer(t, holding(plannedJob(unit)), text(body)).Produce(t.Context(), changeOf(unit), 0, &f)
			if err != nil {
				t.Fatal(err)
			}

			if f.Plan.Add != by[plansummary.ChangeCreate] || f.Plan.Replace != by[plansummary.ChangeReplace] ||
				f.Plan.Destroy != by[plansummary.ChangeDelete] || len(f.Plan.ResourceTypes) == 0 {
				t.Fatalf("plan = %+v, want the counts of the summary %v", f.Plan, by)
			}
		})
	}
}

// hostileCase is a change, a job or a plan whose counts are not known.
type hostileCase struct {
	job    func(*job.Job)
	change func(*testing.T, *gate.Change)
	parts  partsFunc
	want   error
}

// destroyPlan is a plan that deletes one resource.
func destroyPlan() string { return tofuPlan(change(1, "a", `"delete"`, "")) }

// hostileJob returns the case of a job that edit changed. Its plan is readable.
func hostileJob(edit func(*job.Job)) hostileCase {
	return hostileCase{job: edit, change: nil, parts: text(destroyPlan()), want: planfacts.ErrUnknown}
}

// hostilePlan returns the case of a job whose plan record edit changed.
func hostilePlan(edit func(*job.PlanRef)) hostileCase {
	return hostileJob(func(j *job.Job) { edit(j.Phases[0].Plan) })
}

// hostileChange returns the case of a change that edit changed. body is the plan.
func hostileChange(body string, edit func(*testing.T, *gate.Change)) hostileCase {
	return hostileCase{job: nil, change: edit, parts: text(body), want: planfacts.ErrUnknown}
}

// hostileText returns the case of a plan with the readable part body.
func hostileText(body string) hostileCase {
	return hostileCase{job: nil, change: nil, parts: text(body), want: planfacts.ErrUnknown}
}

// refusedOpen returns the case of a plan whose open gives err.
func refusedOpen(err, want error) hostileCase {
	return hostileCase{
		job: nil, change: nil, want: want,
		parts: func(context.Context, string, job.OutputKind) (io.ReadCloser, error) { return nil, err },
	}
}

// brokenRead returns the case of a plan whose content is what content returns, for each
// open, and whose Close gives err.
func brokenRead(content func() io.Reader, err, want error) hostileCase {
	return hostileCase{
		job: nil, change: nil, want: want,
		parts: func(context.Context, string, job.OutputKind) (io.ReadCloser, error) {
			return closer{Reader: content(), err: err}, nil
		},
	}
}

// failingRead returns a content whose read gives err.
func failingRead(err error) func() io.Reader {
	return func() io.Reader { return iotest.ErrReader(err) }
}

func unknownPlans() map[string]hostileCase {
	whole := destroyPlan()

	return map[string]hostileCase{
		"no stored plan":            hostileJob(func(j *job.Job) { j.Phases[0].Plan = nil }),
		"phase is not after a plan": hostileJob(func(j *job.Job) { j.Current = 0 }),
		"job with another ID":       hostileJob(func(j *job.Job) { j.ID = "job-2" }),
		"job of another unit":       hostileJob(func(j *job.Job) { j.Spec.Unit = j.Spec.Unit.WithUnitID("ws-2") }),

		"plan phase after a plan": hostileJob(func(j *job.Job) { j.Phases[1].Kind = job.PhasePlan }),
		"apply after an apply":    hostileJob(func(j *job.Job) { j.Phases[0].Kind = job.PhaseApply }),

		"only the apply part": hostilePlan(func(p *job.PlanRef) { p.Parts = p.Parts[1:] }),
		"redacted":            hostilePlan(func(p *job.PlanRef) { p.RedactedAt = time.Unix(1, 0) }),
		"too large in the record": hostilePlan(func(p *job.PlanRef) {
			p.Parts[0].Size = planread.MaxBytes + 1
		}),

		"change of another tool": hostileChange(readablePulumiPlan, func(t *testing.T, c *gate.Change) {
			t.Helper()
			c.Units[0] = unitOf(t, "pulumi", "acme", "ws-1")
		}),
		"unit of another namespace": hostileChange(whole, func(t *testing.T, c *gate.Change) {
			t.Helper()
			c.Units[0], c.Namespace = unitOf(t, "opentofu", "globex", "ws-1"), "globex"
		}),
		"change of another namespace": hostileChange(whole, func(_ *testing.T, c *gate.Change) {
			c.Namespace = "globex"
		}),
		"change order": hostileChange(whole, func(_ *testing.T, c *gate.Change) {
			c.Ref.Kind = gate.ChangeChangeOrder
		}),
		"unit with no stable ID": {
			job:    func(j *job.Job) { j.Spec.Unit = j.Spec.Unit.WithUnitID("") },
			change: func(_ *testing.T, c *gate.Change) { c.Units[0] = c.Units[0].WithUnitID("") },
			parts:  text(whole), want: planfacts.ErrUnknown,
		},

		"action that is not known": hostileText(
			tofuPlan(change(1, "a", `"delete"`, ""), change(2, "a", `"explode"`, "")),
		),
		"change with no type": hostileText(
			strings.ReplaceAll(whole, `"type":`, `"other":`),
		),
		"cut off":    hostileText(whole[:len(whole)-2]),
		"not a plan": hostileText(`{"format_version":"1.2"}`),
		"errored":    hostileText(strings.Replace(whole, `{`, `{"errored":true,`, 1)),

		"content deleted":              refusedOpen(fmt.Errorf("part: %w", job.ErrNotFound), planfacts.ErrUnknown),
		"key shredded":                 refusedOpen(secret.ErrShredded, planfacts.ErrUnknown),
		"store fault":                  refusedOpen(errFault, errFault),
		"no key":                       refusedOpen(secret.ErrKeyNotFound, planfacts.ErrUnknown),
		"no configured key":            refusedOpen(secret.ErrKeyNotConfigured, planfacts.ErrUnknown),
		"key of another server":        refusedOpen(secret.ErrWrapperMismatch, planfacts.ErrUnknown),
		"content of another namespace": refusedOpen(blob.ErrOutOfScope, planfacts.ErrUnknown),
		"plan ID that is not valid":    refusedOpen(job.ErrInvalid, planfacts.ErrUnknown),
		"key of another record":        refusedOpen(secret.ErrItemKeyBlobMismatch, planfacts.ErrUnknown),
		"record that is not valid":     refusedOpen(secret.ErrInvalidItemRef, planfacts.ErrUnknown),
		"namespace deleted":            refusedOpen(namespace.ErrNotFound, planfacts.ErrUnknown),
		"damaged row":                  refusedOpen(job.ErrDamaged, planfacts.ErrUnknown),
		"damaged":                      brokenRead(failingRead(secret.ErrDecrypt), nil, planfacts.ErrUnknown),
		"read fault":                   brokenRead(failingRead(errFault), nil, errFault),
		"fault at the end": brokenRead(
			func() io.Reader { return strings.NewReader(whole) },
			errFault,
			errFault,
		),
	}
}

// TestProduceUnknownPlan proves that no plan that the server cannot read completely,
// and no plan of another unit, gives a count.
func TestProduceUnknownPlan(t *testing.T) {
	t.Parallel()

	for name, tc := range unknownPlans() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			unit := unitOf(t, "opentofu", "acme", "ws-1")
			j, c := plannedJob(unit), changeOf(unit)

			if tc.job != nil {
				tc.job(j)
			}

			if tc.change != nil {
				tc.change(t, &c)
			}

			var f gate.Facts

			err := newProducer(t, holding(j), tc.parts).Produce(t.Context(), c, 0, &f)
			if !errors.Is(err, tc.want) || errors.Is(tc.want, errFault) == errors.Is(err, planfacts.ErrUnknown) {
				t.Fatalf("Produce() = %v, want %v", err, tc.want)
			}

			if f.Plan.Available || f.Plan.Destroy != 0 {
				t.Fatalf("plan = %+v, want no count", f.Plan)
			}
		})
	}
}

// TestProduceTheJobCannotBeRead proves that a fault of the job store gives no count.
func TestProduceTheJobCannotBeRead(t *testing.T) {
	t.Parallel()

	unit := unitOf(t, "opentofu", "acme", "ws-1")
	jobs := jobsFunc(func(context.Context, job.ID) (job.Job, error) { return *plannedJob(unit), errFault })

	var f gate.Facts

	err := newProducer(t, jobs, text(tofuPlan())).Produce(t.Context(), changeOf(unit), 0, &f)
	if !errors.Is(err, errFault) || f.Plan.Available {
		t.Fatalf("Produce() = %v with %+v, want the fault and no count", err, f.Plan)
	}
}

// leakyReader is a reader of plans whose refusal holds a text of the plan.
type leakyReader struct{ err error }

func (leakyReader) Tool() string { return "opentofu" }

func (r leakyReader) Summarize(context.Context, io.Reader) (plansummary.UnitSummary, error) {
	var none plansummary.UnitSummary

	return none, fmt.Errorf("%w: made-up-password", r.err)
}

// kindReader is a reader of OpenTofu plans that finds one change of a fixed kind.
type kindReader struct {
	tofuplan.SummaryReader

	kind plansummary.ChangeKind
}

func (r kindReader) Summarize(context.Context, io.Reader) (plansummary.UnitSummary, error) {
	var (
		out plansummary.UnitSummary
		c   plansummary.ResourceChange
	)

	c.Kind, c.Type = r.kind, "aws_instance"
	out.Changes = []plansummary.ResourceChange{c}

	return out, nil
}

// TestProduceUnknownKind proves that a kind of change that the producer does not
// know makes the plan unknown.
func TestProduceUnknownKind(t *testing.T) {
	t.Parallel()

	unit := unitOf(t, "opentofu", "acme", "ws-1")

	p, err := planfacts.New(
		holding(plannedJob(unit)), text(""), kindReader{SummaryReader: tofuplan.SummaryReader{}, kind: "later"},
	)
	if err != nil {
		t.Fatal(err)
	}

	var f gate.Facts
	if err = p.Produce(t.Context(), changeOf(unit), 0, &f); !errors.Is(err, planfacts.ErrUnknown) {
		t.Fatalf("Produce() = %v, want ErrUnknown", err)
	}
}

// TestProduceToolWithNoReader proves that the plan of a tool with no reader is unknown.
func TestProduceToolWithNoReader(t *testing.T) {
	t.Parallel()

	unit := unitOf(t, "pulumi", "acme", "stk-1")

	p, err := planfacts.New(holding(plannedJob(unit)), text(readablePulumiPlan), tofuplan.SummaryReader{})
	if err != nil {
		t.Fatal(err)
	}

	var f gate.Facts
	if err = p.Produce(t.Context(), changeOf(unit), 0, &f); !errors.Is(err, planfacts.ErrUnknown) {
		t.Fatalf("Produce() = %v, want ErrUnknown", err)
	}
}

func TestProduceErrorHoldsNoTextOfThePlan(t *testing.T) {
	t.Parallel()

	for _, refusal := range []error{plansummary.ErrPlanFormat, plansummary.ErrPlanTooLarge} {
		unit := unitOf(t, "opentofu", "acme", "ws-1")

		p, err := planfacts.New(holding(plannedJob(unit)), text(""), leakyReader{err: refusal})
		if err != nil {
			t.Fatal(err)
		}

		var f gate.Facts

		err = p.Produce(t.Context(), changeOf(unit), 0, &f)
		if err == nil || !errors.Is(err, planfacts.ErrUnknown) || !errors.Is(err, refusal) ||
			strings.Contains(err.Error(), "made-up-password") {
			t.Fatalf("Produce() = %v, want %v with no text of the plan", err, refusal)
		}
	}
}

// TestProduceJobIsGone proves that a job that does not exist, or whose row is damaged,
// is not a fault of a store.
func TestProduceJobIsGone(t *testing.T) {
	t.Parallel()

	for _, fault := range []error{job.ErrNotFound, job.ErrDamaged} {
		gone := jobsFunc(func(context.Context, job.ID) (job.Job, error) {
			var none job.Job

			return none, fault
		})

		var f gate.Facts

		unit := unitOf(t, "opentofu", "acme", "ws-1")

		err := newProducer(t, gone, text("")).Produce(t.Context(), changeOf(unit), 0, &f)
		if !errors.Is(err, planfacts.ErrUnknown) || errors.Is(err, gate.ErrFactsNoAnswer) {
			t.Fatalf("Produce() = %v for %v, want ErrUnknown and not ErrFactsNoAnswer", err, fault)
		}
	}
}

// faultyParts holds a plan after faults opens that give fault. It counts the opens in
// tries.
func faultyParts(tries *int, faults int, fault error) partsFunc {
	return func(context.Context, string, job.OutputKind) (io.ReadCloser, error) {
		*tries++
		if *tries <= faults {
			return nil, fault
		}

		return io.NopCloser(strings.NewReader(destroyPlan())), nil
	}
}

// takes runs run in a bubble of synctest and checks that it ends exactly d later on the
// clock of the bubble: a context that ends just before that time is over, and one that
// ends just after it is not.
func takes(t *testing.T, d time.Duration, run func()) {
	t.Helper()

	before, cancelBefore := context.WithTimeout(t.Context(), d-time.Nanosecond)
	defer cancelBefore()

	after, cancelAfter := context.WithTimeout(t.Context(), d+time.Nanosecond)
	defer cancelAfter()

	run()

	if before.Err() == nil || after.Err() != nil {
		t.Errorf("the end is not after %v: ended earlier = %t, ended later = %t",
			d, before.Err() == nil, after.Err() != nil)
	}
}

// TestProduceTriesAStorageFaultAgain proves that a short fault of a store costs a pause
// and not the plan, that three faults end the read, and that a plan which no later read
// can make known gets one try.
func TestProduceTriesAStorageFaultAgain(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		faults int
		fault  error
		tries  int
		took   time.Duration
		want   error
	}{
		"no fault":     {faults: 0, fault: nil, tries: 1, took: 0, want: nil},
		"one fault":    {faults: 1, fault: errFault, tries: 2, took: 500 * time.Millisecond, want: nil},
		"two faults":   {faults: 2, fault: errFault, tries: 3, took: 1500 * time.Millisecond, want: nil},
		"three faults": {faults: 3, fault: errFault, tries: 3, took: 1500 * time.Millisecond, want: gate.ErrFactsNoAnswer},
		"deleted plan": {faults: 3, fault: job.ErrNotFound, tries: 1, took: 0, want: planfacts.ErrUnknown},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				unit, tries := unitOf(t, "opentofu", "acme", "ws-1"), 0
				parts := faultyParts(&tries, tc.faults, tc.fault)

				var (
					f   gate.Facts
					err error
				)

				takes(t, tc.took, func() {
					err = newProducer(t, holding(plannedJob(unit)), parts).Produce(t.Context(), changeOf(unit), 0, &f)
				})

				if !errors.Is(err, tc.want) || f.Plan.Available != (tc.want == nil) {
					t.Fatalf("Produce() = %v with %+v, want %v", err, f.Plan, tc.want)
				}

				if tries != tc.tries {
					t.Errorf("%d tries, want %d", tries, tc.tries)
				}
			})
		})
	}
}

// TestProduceLimitsTheTime proves that a store that never answers holds the caller for
// one minute in all, and that the end of the context of the caller stops a pause.
func TestProduceLimitsTheTime(t *testing.T) {
	t.Parallel()

	unit := unitOf(t, "opentofu", "acme", "ws-1")

	synctest.Test(t, func(t *testing.T) {
		tries := 0
		silent := partsFunc(func(ctx context.Context, _ string, _ job.OutputKind) (io.ReadCloser, error) {
			tries++

			<-ctx.Done()

			return nil, ctx.Err()
		})

		var f gate.Facts

		takes(t, time.Minute, func() {
			err := newProducer(t, holding(plannedJob(unit)), silent).Produce(t.Context(), changeOf(unit), 0, &f)
			if !errors.Is(err, gate.ErrFactsNoAnswer) || tries != 1 {
				t.Errorf("Produce() = %v after %d tries, want ErrFactsNoAnswer after 1", err, tries)
			}
		})
	})

	// A store that is slow and then fails gets one minute for all tries, not for each.
	synctest.Test(t, func(t *testing.T) {
		slow := partsFunc(func(ctx context.Context, _ string, _ job.OutputKind) (io.ReadCloser, error) {
			timer := time.NewTimer(40 * time.Second)
			defer timer.Stop()

			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-timer.C:
				return nil, errFault
			}
		})

		var f gate.Facts

		takes(t, time.Minute, func() {
			err := newProducer(t, holding(plannedJob(unit)), slow).Produce(t.Context(), changeOf(unit), 0, &f)
			if !errors.Is(err, gate.ErrFactsNoAnswer) {
				t.Errorf("Produce() = %v, want ErrFactsNoAnswer", err)
			}
		})
	})

	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), time.Millisecond)
		defer cancel()

		var f gate.Facts

		faulty := refusedOpen(errFault, nil).parts

		takes(t, time.Millisecond, func() {
			err := newProducer(t, holding(plannedJob(unit)), faulty).Produce(ctx, changeOf(unit), 0, &f)
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("Produce() = %v, want the end of the context", err)
			}
		})
	})
}

func TestNewNeedsItsPorts(t *testing.T) {
	t.Parallel()

	var (
		jobs  = holding(plannedJob(unitOf(t, "opentofu", "acme", "ws-1")))
		parts = text("")
		tofu  = tofuplan.SummaryReader{}
	)

	for name, build := range map[string]func() (*planfacts.Producer, error){
		"no jobs":      func() (*planfacts.Producer, error) { return planfacts.New(nil, parts, tofu) },
		"no parts":     func() (*planfacts.Producer, error) { return planfacts.New(jobs, nil, tofu) },
		"no reader":    func() (*planfacts.Producer, error) { return planfacts.New(jobs, parts) },
		"a nil reader": func() (*planfacts.Producer, error) { return planfacts.New(jobs, parts, tofu, nil) },
	} {
		if p, err := build(); !errors.Is(err, planfacts.ErrMissingDependency) || p != nil {
			t.Errorf("%s: New() = %v, %v, want ErrMissingDependency", name, p, err)
		}
	}
}
