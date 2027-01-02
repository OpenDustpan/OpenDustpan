package runnerapi_test

import (
	"context"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"opendustpan.org/opendustpan/internal/api/runnerapi"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/job/jobtest"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// assignmentFields lists the JSON fields of protocol.Assignment of each
// assignment version. A field that an older launcher must honor adds a row for
// a new version. runner.AssignmentVersion rises to that version when the
// launcher honors its fields. The proxy session has its own message,
// protocol.ProxyAssignment, so it adds no field here.
func assignmentFields() map[int][]string {
	return map[int][]string{
		1: {
			"namespace", "unit", "tool", "job", "phase", "sweep", "serverURL", "source", "steps", "plan",
			"gitCredentials", "gitHelper", "profile",
		},
		2: {
			"namespace", "unit", "tool", "job", "phase", "sweep", "serverURL", "source", "steps", "timeLimit",
			"plan", "gitCredentials", "gitHelper", "profile",
		},
		3: {
			"namespace", "unit", "tool", "job", "phase", "sweep", "serverURL", "source", "steps", "timeLimit",
			"plan", "gitCredentials", "gitHelper", "profile", "profiles",
		},
		runner.FileSetAssignmentVersion: {
			"namespace", "unit", "tool", "job", "phase", "sweep", "serverURL", "source", "fileSet", "variables",
			"steps", "timeLimit", "plan", "gitCredentials", "gitHelper", "profile", "profiles",
		},
	}
}

// TestAssignmentVersionFields checks that the fields of protocol.Assignment
// are the fields of the row of the highest version, and that this release does
// not claim an assignment with a file set or variables, which its launcher
// refuses.
func TestAssignmentVersionFields(t *testing.T) {
	t.Parallel()

	rows := assignmentFields()
	highest := slices.Max(slices.Collect(maps.Keys(rows)))
	want := rows[highest]

	if runner.AssignmentVersion != 3 || runner.AssignmentVersion >= runner.FileSetAssignmentVersion {
		t.Errorf("runner.AssignmentVersion = %d, want 3: the launcher refuses the fields of version %d",
			runner.AssignmentVersion, runner.FileSetAssignmentVersion)
	}

	fields := reflect.VisibleFields(reflect.TypeFor[protocol.Assignment]())
	got := make([]string, 0, len(fields))

	for _, f := range fields {
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		got = append(got, name)
	}

	if !slices.Equal(got, want) {
		t.Errorf("fields of protocol.Assignment = %v, want %v of version %d", got, want, highest)
	}
}

type assignmentCase struct {
	name      string
	files     *job.FileSet
	names     []string
	requested int
	timed     bool
	version   int
}

func assignmentFiles() *job.FileSet {
	return &job.FileSet{
		Digest: "sha256:" + strings.Repeat("a", 64), ManifestSize: 60, TarSize: 1024,
		Limits: job.FileSetLimits{Manifest: 100, Tar: 2048, Content: 800, File: 500, Entries: 5},
	}
}

// TestAssignmentDispatch follows the stored phase through a real claim and
// handoff. An older caller can ask for more or less than the phase needs.
func TestAssignmentDispatch(t *testing.T) {
	t.Parallel()
	files := assignmentFiles()
	for _, b := range backends() {
		for _, tc := range []assignmentCase{
			{"ordinary", nil, nil, 1, false, 1},
			{"queued untimed", nil, nil, 2, false, 2},
			{"time limit", nil, nil, 1, true, 2},
			{"files", files, nil, 2, false, runner.FileSetAssignmentVersion},
			{"variables", nil, []string{"region"}, 2, false, runner.FileSetAssignmentVersion},
			{"both", files, []string{"region"}, 2, false, runner.FileSetAssignmentVersion},
		} {
			t.Run(b.name+"/"+tc.name, func(t *testing.T) {
				t.Parallel()
				s := tc.claim(t, b)
				tc.exchange(t, s, job.ID(s.work.Job))
			})
		}
	}
}

func (tc assignmentCase) claim(t *testing.T, b backend) *sessionEnv {
	t.Helper()
	e := newEnvServing(t, b.open, func(s stores, o *serveOptions) {
		o.claimer = job.NewClaimer(
			s.jobs,
			s.operations,
			s.namespaces,
			jobtest.NoGates{},
			job.WithRevisionCheck(testRevisions{}),
		)
		o.jobs = s.jobs
		o.recorder = newSessionJobs()
	})
	pool := e.createPool()
	r := e.newRunner("builder-1")
	if status, _ := r.join(pool, e.joinToken(pool)); status != http.StatusOK {
		t.Fatalf("join = %d", status)
	}
	spec := dispatchSpec{pool: pool, unit: unitOf(t, e.store, e.fence, "network"), operation: job.OperationPlan}
	j := dispatchWithInputs(t, e, "job-inputs", spec, func(s *job.Spec) int {
		if !tc.timed {
			*s = s.WithExecution(job.Execution{})
		}
		s.Location = job.Location{Connection: "", Repository: "", Ref: "", Directory: "", Revision: ""}
		s.LocationSource = ""
		var err error
		*s, err = s.WithRunInputs(tc.files, tc.names)
		if err != nil {
			t.Fatal(err)
		}

		return tc.requested
	})
	op, err := e.store.operations.Get(t.Context(), durable.ID(j.Phases[0].Operation))
	if err != nil || op.Version != tc.version {
		t.Fatalf("operation version = %d, %v, want %d", op.Version, err, tc.version)
	}
	if tc.version > 1 && r.pollAt(0, tc.version-1) != nil {
		t.Fatal("an older runner claimed the phase")
	}
	work := r.pollAt(0, tc.version)
	if work == nil || work.Job != string(j.ID) {
		t.Fatal("runner did not claim the job")
	}
	return &sessionEnv{env: e, jobs: nil, claimer: nil, logs: nil, pool: pool, runner: r, work: work}
}

func (tc assignmentCase) matchesFiles(got *protocol.FileSet) bool {
	want := tc.files
	if got == nil || want == nil {
		return got == nil && want == nil
	}

	return got.Digest == want.Digest && got.ManifestSize == want.ManifestSize &&
		got.TarSize == want.TarSize && job.FileSetLimits(got.Limits) == want.Limits
}

func (tc assignmentCase) exchange(t *testing.T, s *sessionEnv, id job.ID) {
	t.Helper()
	x := s.newExchange(s.runner.handoff(s.work.Operation))
	status, body := s.sendExchange(x)
	if status != http.StatusOK {
		t.Fatalf("session = %d, want 200", status)
	}
	var resp protocol.SessionResponse
	decode(t, body, &resp)
	a := resp.Assignment
	if resp.AssignmentVersion != tc.version || !tc.matchesFiles(a.FileSet) ||
		a.Variables != (len(tc.names) > 0) ||
		a.Source != nil ||
		(a.TimeLimit != 0) != tc.timed {
		t.Fatalf(
			"session version %d, files %t, variables %t, time limit %v",
			resp.AssignmentVersion,
			a.FileSet != nil,
			a.Variables,
			a.TimeLimit,
		)
	}
	if tc.version == 1 {
		l := &launcher{e: s, id: resp.Session, pub: x.pub, priv: x.priv}
		finishOrdinaryPlan(t, s, l, id)
	}
}

func finishOrdinaryPlan(t *testing.T, s *sessionEnv, l *launcher, id job.ID) {
	t.Helper()

	records, ok := s.store.jobs.(job.RecordStore)
	if !ok {
		t.Fatal("the job store cannot record steps")
	}
	pc := job.PhaseClaim{Job: id, Phase: 0, Fence: s.fence, Claim: s.opState().Claim}
	if err := records.BeginStep(t.Context(), pc, "plan"); err != nil {
		t.Fatal(err)
	}
	end := job.StepEndRecord{Exit: 0, Closing: nil, CleanupMode: "", RunAs: nil}
	if err := records.EndStep(t.Context(), pc, "plan", end); err != nil {
		t.Fatal(err)
	}

	finish := protocol.Finish{Succeeded: true, Message: "", ResourcesLeft: nil, LeaseLost: false, UnstoredState: nil}
	l.expect(t, "finish", l.post(protocol.PathSessionFinish, finish), http.StatusNoContent, "")
	stored, err := s.store.jobs.Get(t.Context(), id)
	if err != nil || stored.State != job.StateSucceeded {
		t.Fatalf("job after finish = %s, %v", stored.State, err)
	}
}

func TestSessionRefusesWrongAssignmentVersion(t *testing.T) {
	t.Parallel()
	for _, version := range []int{1, runner.FileSetAssignmentVersion} {
		t.Run(strconv.Itoa(version), func(t *testing.T) {
			t.Parallel()
			s := newSessionEnvWith(t, backends()[0], func(cfg *runnerapi.Config) {
				cfg.Operations = doctoredOps{Store: cfg.Operations, change: func(op *durable.Operation) error {
					op.Version = version
					return nil
				}}
			})
			status, _ := s.sendExchange(s.newExchange(s.runner.handoff(s.work.Operation)))
			if status != http.StatusBadRequest {
				t.Fatalf("session with version %d = %d, want 400", version, status)
			}
		})
	}
}

// inputReader changes the job read during the exchange. Poll and handoff
// still use the stored job and the live claim.
type inputReader struct {
	runnerapi.JobReader

	change func(*job.Job)
}

func (r inputReader) Get(ctx context.Context, id job.ID) (job.Job, error) {
	j, err := r.JobReader.Get(ctx, id)
	if err == nil {
		r.change(&j)
	}
	return j, err
}

func TestInputsOfAnotherJob(t *testing.T) {
	t.Parallel()
	other, err := identity.UnitObject("opentofu", "other", "network")
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range backends() {
		for _, tc := range []struct {
			name   string
			change func(*job.Job)
		}{
			{"job", func(j *job.Job) { j.ID = "another-job" }},
			{"phase", func(j *job.Job) { j.Current++ }},
			{"operation", func(j *job.Job) { j.Phases[0].Operation = "another-operation" }},
			{"executor", func(j *job.Job) { j.Phases[0].Executor = "another-runner" }},
			{"namespace", func(j *job.Job) { j.Spec.Unit = other.WithUnitID(j.Spec.Unit.UnitID()) }},
			{"pool", func(j *job.Job) { j.Spec.Pool = "another-pool" }},
			{"ended", func(j *job.Job) { j.State = job.StateSucceeded }},
			{"lost claim", nil},
		} {
			t.Run(b.name+"/"+tc.name, func(t *testing.T) {
				t.Parallel()
				checkInputRefusal(t, b, tc.change)
			})
		}
	}
}

func checkInputRefusal(t *testing.T, b backend, change func(*job.Job)) {
	t.Helper()
	log := newTestAudit()
	inputs := assignmentCase{
		name: "variables", files: nil, names: []string{"region"},
		requested: 2, timed: false, version: runner.FileSetAssignmentVersion,
	}
	if change == nil {
		inputs.name, inputs.files, inputs.names = "files", assignmentFiles(), nil
	}
	s := inputs.claim(t, b)
	x := s.newExchange(s.runner.handoff(s.work.Operation))
	if change == nil {
		claim := s.opState().Claim
		expire := sync.OnceFunc(func() { s.store.expireClaim(claim) })
		change = func(*job.Job) { expire() }
	}
	url := s.replica(func(cfg *runnerapi.Config) {
		cfg.Audit = log
		cfg.Jobs = inputReader{JobReader: s.store.jobs, change: change}
	})
	status, body := s.exchangeAt(url, x)
	if status != http.StatusConflict || errorCode(t, body) != protocol.ErrorClaimLost {
		t.Fatalf("session = %d, want 409 claim-lost", status)
	}
	entries := log.entriesOf(sessionRefusedAction)
	if len(entries) != 1 || entries[0].Outcome != audit.OutcomeDenied || entries[0].Subject != s.runner.id ||
		!strings.Contains(entries[0].Reason, "inputs refused: reason claim-lost") {
		t.Fatal("want one claim-lost denial for the runner")
	}
}
