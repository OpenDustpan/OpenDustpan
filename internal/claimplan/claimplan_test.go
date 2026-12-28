package claimplan_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/claimplan"
	"opendustpan.org/opendustpan/internal/claimplan/claimplantest"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
)

var errFault = errors.New("fault")

const managedPlan = `{"format_version":"1.2","configuration":{"root_module":{}}}`

// fakeJobs holds jobs by ID.
type fakeJobs map[job.ID]job.Job

func (f fakeJobs) Get(_ context.Context, id job.ID) (job.Job, error) {
	j, ok := f[id]
	if !ok {
		return j, fmt.Errorf("%w: %s", job.ErrNotFound, id)
	}

	return j, nil
}

// fakeParts holds the readable plans by namespace and plan ID.
type fakeParts map[string]string

func (f fakeParts) OpenPlanPart(
	_ context.Context, ns namespace.Name, plan string, k job.OutputKind,
) (io.ReadCloser, error) {
	text, ok := f[ns.String()+"/"+plan]
	if !ok || k != job.OutputPlanDisplay {
		return nil, fmt.Errorf("%w: %s", job.ErrNotFound, plan)
	}

	return io.NopCloser(strings.NewReader(text)), nil
}

// unitOf returns the unit object of a workspace.
func unitOf(t *testing.T, tool string, ns namespace.Name, ws workspace.ID) identity.Object {
	t.Helper()

	unit, err := identity.UnitObject(tool, ns, "network")
	if err != nil {
		t.Fatal(err)
	}

	return unit.WithUnitID(string(ws))
}

// jobOf returns a job with one plan phase for each plan ID. An empty ID is a
// phase with no plan.
func jobOf(id string, unit identity.Object, plans ...string) job.Job {
	var j job.Job

	j.ID = job.ID(id)
	j.Spec.Unit = unit

	for _, plan := range plans {
		var p job.Phase

		p.Kind = job.PhasePlan

		if plan != "" {
			var ref job.PlanRef

			ref.ID = plan
			p.Plan = &ref
		}

		j.Phases = append(j.Phases, p)
	}

	j.Current = len(j.Phases)

	return j
}

func newReader(t *testing.T, jobs claimplan.Jobs, parts claimplan.Parts) *claimplan.Reader {
	t.Helper()

	r, err := claimplan.New(jobs, parts, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}

	return r
}

func TestReaderConformance(t *testing.T) {
	t.Parallel()

	claimplantest.Run(t, func(t *testing.T, held []claimplantest.Job) claimplantest.Plans {
		t.Helper()

		jobs, parts := fakeJobs{}, fakeParts{}

		for _, h := range held {
			ids := make([]string, len(h.Plans))

			for i, text := range h.Plans {
				if text == "" {
					continue
				}

				ids[i] = claimplantest.PlanID(h.ID, i)
				// The plan is in each namespace, so that the check of the
				// job alone refuses another namespace.
				parts[h.Namespace.String()+"/"+ids[i]] = text
				parts["globex/"+ids[i]] = text
			}

			jobs[job.ID(h.ID)] = jobOf(h.ID, unitOf(t, "opentofu", h.Namespace, h.Workspace), ids...)
		}

		return newReader(t, jobs, parts)
	})
}

// jobsFunc and partsFunc are ports that return a chosen answer.
type (
	jobsFunc  func() (job.Job, error)
	partsFunc func() (io.ReadCloser, error)
)

func (f jobsFunc) Get(context.Context, job.ID) (job.Job, error) { return f() }

func (f partsFunc) OpenPlanPart(
	context.Context, namespace.Name, string, job.OutputKind,
) (io.ReadCloser, error) {
	return f()
}

// closeFault is a plan part whose close fails, as a part with a wrong hash can.
type closeFault struct{ io.Reader }

func (closeFault) Close() error { return errFault }

// TestReaderHostile sends each bad answer of a port straight to the adapter.
func TestReaderHostile(t *testing.T) {
	t.Parallel()

	good := jobOf("job-1", unitOf(t, "opentofu", "acme", "ws-1"), "pln-1")

	var applyPhase job.Phase

	applyPhase.Kind = job.PhaseApply

	applyOnly := good
	applyOnly.Phases = []job.Phase{applyPhase}

	noPlanID := jobOf("job-1", good.Spec.Unit, "pln-1")
	noPlanID.Phases[0].Plan.ID = ""

	ahead := good
	ahead.Current = -1

	part := func() (io.ReadCloser, error) { return io.NopCloser(strings.NewReader(managedPlan)), nil }

	cases := map[string]struct {
		job   job.Job
		err   error
		parts partsFunc
		// plan is the ID that the reader still names.
		plan string
	}{
		"no job":                     {good, job.ErrNotFound, part, ""},
		"a job that does not decode": {good, job.ErrDamaged, part, ""},
		"another job":                {jobOf("job-2", good.Spec.Unit, "pln-1"), nil, part, ""},
		"a job of the Pulumi CLI":    {jobOf("job-1", unitOf(t, "pulumi", "acme", "ws-1"), "pln-1"), nil, part, ""},
		"a job with no phase":        {jobOf("job-1", good.Spec.Unit), nil, part, ""},
		"a job with no plan phase":   {applyOnly, nil, part, ""},
		"a job before its first one": {ahead, nil, part, ""},
		"a plan with no ID":          {noPlanID, nil, part, ""},
		"the part does not open":     {good, nil, func() (io.ReadCloser, error) { return nil, errFault }, "pln-1"},
		"the part fails at its close": {good, nil, func() (io.ReadCloser, error) {
			return closeFault{strings.NewReader(managedPlan)}, nil
		}, "pln-1"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			r := newReader(t, jobsFunc(func() (job.Job, error) { return tc.job, tc.err }), tc.parts)

			got, data, err := r.ReadClaimPlan(t.Context(), "acme", "ws-1", "job-1")
			if got != tc.plan || data || !errors.Is(err, claimplan.ErrUnproven) {
				t.Fatalf("ReadClaimPlan = %q, %t, %v, want plan %q and ErrUnproven", got, data, err, tc.plan)
			}
		})
	}
}

// TestReaderReportsAStoreThatDoesNotAnswer proves that an error of the job store
// is no answer about the plan: the caller tries again.
func TestReaderReportsAStoreThatDoesNotAnswer(t *testing.T) {
	t.Parallel()

	r := newReader(t, jobsFunc(func() (job.Job, error) { return job.Job{}, errFault }), fakeParts{})

	got, data, err := r.ReadClaimPlan(t.Context(), "acme", "ws-1", "job-1")
	if got != "" || data || !errors.Is(err, namespace.ErrUnavailable) || errors.Is(err, claimplan.ErrUnproven) {
		t.Fatalf("ReadClaimPlan = %q, %t, %v, want ErrUnavailable alone", got, data, err)
	}
}

// TestReaderRefusesAnEmptyID sends an empty ID that the record of a damaged
// job would match.
func TestReaderRefusesAnEmptyID(t *testing.T) {
	t.Parallel()

	part := func() (io.ReadCloser, error) { return io.NopCloser(strings.NewReader(managedPlan)), nil }

	cases := map[string]struct {
		ws  workspace.ID
		job string
	}{
		"no job":       {"ws-1", ""},
		"no workspace": {"", "job-1"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			j := jobOf(tc.job, unitOf(t, "opentofu", "acme", tc.ws), "pln-1")
			r := newReader(t, jobsFunc(func() (job.Job, error) { return j, nil }), partsFunc(part))

			got, data, err := r.ReadClaimPlan(t.Context(), "acme", tc.ws, tc.job)
			if got != "" || data ||
				!errors.Is(err, claimplan.ErrUnproven) {
				t.Fatalf("ReadClaimPlan = %q, %t, %v, want ErrUnproven", got, data, err)
			}
		})
	}
}

// TestReaderReadsThePlanOfAnApply reads a job in its apply phase, which is the
// phase that registers a claim. The apply phase holds no plan of its own.
func TestReaderReadsThePlanOfAnApply(t *testing.T) {
	t.Parallel()

	var applyPhase job.Phase

	applyPhase.Kind = job.PhaseApply

	j := jobOf("job-1", unitOf(t, "opentofu", "acme", "ws-1"), "pln-1")
	j.Phases = append(j.Phases, applyPhase)
	j.Current = 1

	r := newReader(t, fakeJobs{"job-1": j}, fakeParts{"acme/pln-1": managedPlan})

	got, data, err := r.ReadClaimPlan(t.Context(), "acme", "ws-1", "job-1")
	if got != "pln-1" || data || err != nil {
		t.Fatalf("ReadClaimPlan = %q, %t, %v, want pln-1 with no data source", got, data, err)
	}
}

// TestReaderReportsAnEndedContext ends the context during a read. The answer
// is the end of the context, not a plan that proves nothing.
func TestReaderReportsAnEndedContext(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	r := newReader(t, jobsFunc(func() (job.Job, error) {
		cancel()

		return job.Job{}, errFault
	}), fakeParts{})

	_, _, err := r.ReadClaimPlan(ctx, "acme", "ws-1", "job-1")
	if !errors.Is(err, context.Canceled) || errors.Is(err, claimplan.ErrUnproven) {
		t.Fatalf("ReadClaimPlan = %v, want context.Canceled alone", err)
	}
}

// TestReaderErrorsHoldNoPlanText sends plans whose refused values carry a text
// that the runner chose. The text is in no error.
func TestReaderErrorsHoldNoPlanText(t *testing.T) {
	t.Parallel()

	const text = "chosen-by-the-runner"

	cases := map[string]string{
		"the format version": `{"format_version":"` + text + `"}`,
		"the mode": `{"format_version":"1.2","configuration":{"root_module":{"resources":[{"mode":"` + text +
			`"}]}}}`,
		"a member name": `{"format_version":"1.2","` + text + `":1,"` + text + `":2}`,
	}
	for name, plan := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			j := jobOf("job-1", unitOf(t, "opentofu", "acme", "ws-1"), "pln-1")
			r := newReader(t, fakeJobs{"job-1": j}, fakeParts{"acme/pln-1": plan})

			_, _, err := r.ReadClaimPlan(t.Context(), "acme", "ws-1", "job-1")
			if !errors.Is(err, claimplan.ErrUnproven) || strings.Contains(err.Error(), text) {
				t.Fatalf("ReadClaimPlan = %v, want ErrUnproven with no text of the plan", err)
			}
		})
	}
}

func TestNewRefusesAMissingPort(t *testing.T) {
	t.Parallel()

	logger := slog.New(slog.DiscardHandler)

	if _, err := claimplan.New(nil, fakeParts{}, logger); !errors.Is(err, claimplan.ErrMissingDependency) {
		t.Errorf("New with no jobs = %v, want ErrMissingDependency", err)
	}

	if _, err := claimplan.New(fakeJobs{}, nil, logger); !errors.Is(err, claimplan.ErrMissingDependency) {
		t.Errorf("New with no parts = %v, want ErrMissingDependency", err)
	}

	if _, err := claimplan.New(fakeJobs{}, fakeParts{}, nil); !errors.Is(err, claimplan.ErrMissingDependency) {
		t.Errorf("New with no logger = %v, want ErrMissingDependency", err)
	}
}

// TestReaderLogsWhyAPlanProvesNothing proves that an operator finds the job, the
// plan and the reason of a claim that takes turns.
func TestReaderLogsWhyAPlanProvesNothing(t *testing.T) {
	t.Parallel()

	var out bytes.Buffer

	good := jobOf("job-1", unitOf(t, "opentofu", "acme", "ws-1"), "pln-1")
	part := partsFunc(func() (io.ReadCloser, error) { return nil, errFault })

	r, err := claimplan.New(
		jobsFunc(func() (job.Job, error) { return good, nil }), part, slog.New(slog.NewTextHandler(&out, nil)),
	)
	if err != nil {
		t.Fatal(err)
	}

	if _, _, err := r.ReadClaimPlan(t.Context(), "acme", "ws-1", "job-1"); !errors.Is(err, claimplan.ErrUnproven) {
		t.Fatalf("ReadClaimPlan = %v, want ErrUnproven", err)
	}

	for _, want := range []string{"level=WARN", "job=job-1", "plan=pln-1", errFault.Error()} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("log = %q, want %q", out.String(), want)
		}
	}
}
