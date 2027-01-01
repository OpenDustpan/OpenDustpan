package job_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/freshstep"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/runner"
)

var (
	errDriver   = errors.New("driver: connection reset")
	errPolicy   = errors.New("policy engine is down")
	errNoRights = errors.New("grants store is down")
)

// svcStore is a job.Store that keeps what Create and Apply get. It fails the
// first creates with the errors in createErrs, in order.
type svcStore struct {
	// StartStore is nil: codePorts has CreateWithSource, and svcStore has JobOfKey.
	job.StartStore

	mu      sync.Mutex
	creates []createCall
	applies []job.Change
	// applyEntries holds the audit entries of each Apply, in the order of
	// applies.
	applyEntries    [][]audit.Entry
	createErrs      []error
	onCreateFailure func()
	// applyErr fails every Apply.
	applyErr error
	// conflicts counts concurrent writes to simulate before the next Apply.
	conflicts int
	jobs      map[job.ID]job.Job
	// keys holds the job of each idempotency key, as the store contract says.
	keys map[string]job.Job
	// keyErr fails JobOfKey.
	keyErr error
	// hideKeys makes JobOfKey find nothing, as it does for the second of two
	// starts at the same time. Create still finds the job of the key.
	hideKeys bool
	// damaged holds the rows that Get reports as damaged: the row and the
	// namespace of the row.
	damaged map[job.ID]damagedRow
	// damagedCancels holds the calls of CancelDamaged.
	damagedCancels []damagedCancel
	// getDamagedErr fails GetDamaged. cancelDamagedErr fails CancelDamaged.
	getDamagedErr, cancelDamagedErr error
	// liveUnits maps the ID of each live unit to its namespace. When it is
	// not nil, Create refuses a job with job.ErrInvalid unless its unit ID
	// names a live unit of the namespace of the fence, as a store does.
	liveUnits map[string]namespace.Name
	// unitReadErr fails the unit read of Create: Create refuses the job with
	// job.ErrInvalid and the cause, as a store does when the read fails.
	unitReadErr error
	// denials holds the entries of the calls of DenyStart. denyErr fails
	// DenyStart.
	denials []audit.Entry
	denyErr error
}

// svcDenials is a job.DenialAuditor that keeps what it gets, with the
// namespace of the fence of each append. With appendErr set, Append keeps
// nothing and returns appendErr.
type svcDenials struct {
	mu        sync.Mutex
	entries   []audit.Entry
	fences    []namespace.Fence
	appendErr error
}

func (d *svcDenials) Append(_ context.Context, f namespace.Fence, e audit.Entry) (audit.Entry, error) {
	d.mu.Lock()
	defer d.mu.Unlock()

	if d.appendErr != nil {
		return audit.Entry{}, d.appendErr
	}

	d.entries = append(d.entries, e)
	d.fences = append(d.fences, f)

	return e, nil
}

func (s *svcStore) DenyStart(_ context.Context, _ namespace.Fence, e audit.Entry) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.denyErr != nil {
		return s.denyErr
	}

	s.denials = append(s.denials, e)

	return nil
}

// damagedCreatedAt and damagedChangedAt are the times that the fake store
// gives for a canceled damaged row.
func damagedCreatedAt() time.Time { return time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC) }

func damagedChangedAt() time.Time { return time.Date(2026, 1, 9, 3, 4, 5, 0, time.UTC) }

type damagedRow struct {
	row job.DamagedRow
	ns  namespace.Name
}

type damagedCancel struct {
	id      job.ID
	fence   namespace.Fence
	entries []audit.Entry
}

type createCall struct {
	job      job.Job
	dispatch *durable.StartRequest
	fence    namespace.Fence
	entries  []audit.Entry
}

func newSvcStore() *svcStore {
	return &svcStore{
		StartStore:       nil,
		damaged:          nil,
		damagedCancels:   nil,
		getDamagedErr:    nil,
		cancelDamagedErr: nil,
		liveUnits:        nil,
		unitReadErr:      nil,
		denials:          nil,
		denyErr:          nil,
		mu:               sync.Mutex{},
		creates:          nil,
		applies:          nil,
		applyEntries:     nil,
		createErrs:       nil,
		onCreateFailure:  nil,
		applyErr:         nil,
		conflicts:        0,
		jobs:             map[job.ID]job.Job{},
		keys:             map[string]job.Job{},
		keyErr:           nil,
		hideKeys:         false,
	}
}

// errSvcUnitRead is the unit read error of svcStore.
var errSvcUnitRead = errors.New("unit read failed")

// checkSvcUnit refuses j with job.ErrInvalid when readErr is set, or when
// liveUnits is set and the unit ID of j names no live unit of the namespace of
// f, as a store does.
func checkSvcUnit(readErr error, liveUnits map[string]namespace.Name, j *job.Job, f namespace.Fence) error {
	if readErr != nil {
		return fmt.Errorf("read the unit: %w: %w: %w: %w",
			job.ErrInvalid, job.ErrUnitOutsideFence, job.ErrCheckUnavailable, readErr)
	}

	if liveUnits == nil {
		return nil
	}

	if ns, live := liveUnits[j.Spec.Unit.UnitID()]; !live || ns != f.Namespace {
		return fmt.Errorf("unit ID %q is not a live unit of namespace %q: %w: %w",
			j.Spec.Unit.UnitID(), f.Namespace, job.ErrInvalid, job.ErrUnitOutsideFence)
	}

	return nil
}

//nolint:gocritic // The signature is fixed by job.Store.
func (s *svcStore) Create(
	_ context.Context, j job.Job, d *durable.StartRequest, f namespace.Fence, e []audit.Entry,
) (job.Job, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if err := checkSvcUnit(s.unitReadErr, s.liveUnits, &j, f); err != nil {
		return job.Job{}, false, err
	}

	s.creates = append(s.creates, createCall{job: j, dispatch: d, fence: f, entries: e})

	if len(s.createErrs) > 0 {
		err := s.createErrs[0]
		s.createErrs = s.createErrs[1:]

		if err != nil {
			if s.onCreateFailure != nil {
				s.onCreateFailure()
			}
			return job.Job{}, false, err
		}
	}

	// A key that names a job with another request hash fails, as the store
	// contract says; a key that names the same request gives the stored job.
	if j.IdempotencyKey != "" {
		stored, ok := s.keys[j.IdempotencyKey]
		if ok {
			if stored.RequestHash != j.RequestHash {
				return job.Job{}, false, job.ErrKeyConflict
			}

			return stored, false, nil
		}
	}

	j.Version = 1
	if d != nil {
		j.State = job.StateDispatched
	}

	s.jobs[j.ID] = j
	if j.IdempotencyKey != "" {
		s.keys[j.IdempotencyKey] = j
	}

	return j, true, nil
}

func (s *svcStore) JobOfKey(_ context.Context, _ namespace.Name, key string) (job.Job, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.hideKeys {
		return job.Job{}, false, s.keyErr
	}

	j, ok := s.keys[key]

	return j, ok, s.keyErr
}

func (s *svcStore) Get(_ context.Context, id job.ID) (job.Job, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if _, ok := s.damaged[id]; ok {
		return job.Job{}, fmt.Errorf("%w: job %s", job.ErrDamaged, id)
	}

	j, ok := s.jobs[id]
	if !ok {
		return job.Job{}, job.ErrNotFound
	}

	return j, nil
}

func (s *svcStore) Apply(_ context.Context, c job.Change, _ namespace.Fence, e []audit.Entry) (job.Job, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.conflicts > 0 {
		s.conflicts--
		current := s.jobs[c.Job]
		current.Version++
		s.jobs[c.Job] = current
		return job.Job{}, job.ErrConflict
	}

	s.applies = append(s.applies, c)
	s.applyEntries = append(s.applyEntries, e)

	if s.applyErr != nil {
		return job.Job{}, s.applyErr
	}

	j := s.jobs[c.Job]
	if c.Event == job.EventNeedApproval {
		j.State = job.StateAwaitingApproval
	}

	j.Version++
	s.jobs[c.Job] = j

	return j, nil
}

func (*svcStore) List(context.Context, job.Filter) (job.Page, error) {
	return job.Page{Jobs: nil, Damaged: nil, After: ""}, nil
}

func (*svcStore) SetVerification(context.Context, job.ID, job.VerificationResult, namespace.Fence, []audit.Entry,
) error {
	return nil
}

func (*svcStore) SetCleanup(context.Context, job.ID, job.Cleanup, namespace.Fence, []audit.Entry) error {
	return nil
}

func (*svcStore) Orphans(context.Context, int) ([]job.Orphan, []job.DamagedRow, error) {
	return nil, nil, nil
}

func (s *svcStore) CancelDamaged(_ context.Context, id job.ID, f namespace.Fence, e []audit.Entry,
) (job.DamagedCancel, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.damagedCancels = append(s.damagedCancels, damagedCancel{id: id, fence: f, entries: e})

	if s.cancelDamagedErr != nil {
		return job.DamagedCancel{}, s.cancelDamagedErr
	}

	return job.DamagedCancel{
		Version: s.damaged[id].row.Version + 1, CreatedAt: damagedCreatedAt(), ChangedAt: damagedChangedAt(),
	}, nil
}

func (s *svcStore) GetDamaged(_ context.Context, id job.ID) (job.DamagedRow, namespace.Name, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.getDamagedErr != nil {
		return job.DamagedRow{ID: "", UnitID: "", Reason: "", State: "", Version: 0}, "", s.getDamagedErr
	}

	d, ok := s.damaged[id]
	if !ok {
		return job.DamagedRow{ID: "", UnitID: "", Reason: "", State: "", Version: 0}, "", job.ErrNotFound
	}

	return d.row, d.ns, nil
}

type svcUnits struct {
	unit identity.Object
	err  error
	// other is returned in place of the unit when it is set.
	other *identity.Object
	// byID is returned by UnitByID in place of the unit when it is set, with
	// no check of the namespace or the unit ID that the caller asked for.
	byID *identity.Object
}

func (u svcUnits) Unit(_ context.Context, ref identity.Object) (identity.Object, error) {
	if u.err != nil {
		return identity.Object{}, u.err
	}

	if u.other != nil {
		return *u.other, nil
	}

	if ref.String() != u.unit.String() {
		return identity.Object{}, job.ErrNotFound
	}

	return u.unit, nil
}

func (u svcUnits) UnitByID(_ context.Context, ns namespace.Name, unitID string) (identity.Object, error) {
	if u.err != nil {
		return identity.Object{}, u.err
	}

	if u.byID != nil {
		return *u.byID, nil
	}

	if u.unit.Namespace() != ns || u.unit.UnitID() != unitID || unitID == "" {
		return identity.Object{}, job.ErrNotFound
	}

	return u.unit, nil
}

type svcPlanner struct {
	mu    sync.Mutex
	calls int
	spec  func(unit identity.Object, req *job.StartRequest) job.Spec
	err   error
}

func (p *svcPlanner) Plan(_ context.Context, unit identity.Object, req *job.StartRequest) (job.Spec, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	p.calls++

	if p.err != nil {
		return job.Spec{}, p.err
	}

	return p.spec(unit, req), nil
}

type svcExecutor struct {
	kind job.ExecutorKind
	err  error
}

func (e svcExecutor) Kind() job.ExecutorKind { return e.kind }

func (e svcExecutor) Phases(_ context.Context, spec job.Spec) ([]job.PhaseKind, error) {
	if e.err != nil {
		return nil, e.err
	}

	return job.PhasesFor(e.kind, spec.Operation, spec.Purpose)
}

type svcDecider struct {
	mu       sync.Mutex
	decision job.Decision
	err      error
	inputs   []job.DecisionInput
}

//nolint:gocritic // The signature is fixed by job.Decider.
func (d *svcDecider) Decide(_ context.Context, in job.DecisionInput) (job.Decision, error) {
	d.mu.Lock()
	defer d.mu.Unlock()

	d.inputs = append(d.inputs, in)

	return d.decision, d.err
}

// svcAuthorizer allows the pairs of action and object in allow, and returns
// err for the pairs in fail.
type svcAuthorizer struct {
	// denied is a subject that holds no action at all.
	denied string
	allow  map[string]bool
	fail   map[string]error
	asked  []string
}

func (a *svcAuthorizer) Authorize(_ context.Context, p identity.Principal, action identity.Action, obj identity.Object,
) error {
	key := string(action) + " " + obj.String()
	a.asked = append(a.asked, key)

	if p.Subject == a.denied {
		return identity.ErrDenied
	}

	if err := a.fail[key]; err != nil {
		return err
	}

	if a.allow[key] {
		return nil
	}

	return identity.ErrDenied
}

func (*svcAuthorizer) ListObjects(context.Context, identity.Principal, identity.Action) (identity.Scope, error) {
	return identity.Scope{Namespaces: nil, Collections: nil, Units: nil, Principals: nil}, nil
}

// svcGates is a job.GateGuard that returns the gates in enforced, or err.
type svcGates struct {
	mu       sync.Mutex
	enforced []job.EnforcedGate
	err      error
	// missing is the answer of MissingParts.
	missing error
	asked   []string
}

func (g *svcGates) MissingParts() error { return g.missing }

func (g *svcGates) Enforced(_ context.Context, unit identity.Object) ([]job.EnforcedGate, error) {
	g.mu.Lock()
	defer g.mu.Unlock()

	g.asked = append(g.asked, unit.String())

	return g.enforced, g.err
}

type svcFences struct{ err error }

func (f svcFences) Fence(_ context.Context, ns namespace.Name) (namespace.Fence, error) {
	if f.err != nil {
		return namespace.Fence{}, f.err
	}

	return namespace.Fence{Namespace: ns, FailoverVersion: 3}, nil
}

type svcFreezes struct {
	list []job.Freeze
	err  error
}

func (f svcFreezes) CreateFreeze(context.Context, job.Freeze, namespace.Fence, audit.Entry) error {
	return nil
}

func (f svcFreezes) EndFreeze(context.Context, string, string, namespace.Fence, audit.Entry) error {
	return nil
}

func (f svcFreezes) ListFreezes(
	context.Context, namespace.Name, time.Time, job.FreezePage,
) ([]job.Freeze, error) {
	return f.list, f.err
}

// rig holds a service and the fakes behind it.
type rig struct {
	svc          job.Starter
	store        *svcStore
	planner      *svcPlanner
	decider      *svcDecider
	authz        *svcAuthorizer
	gates        *svcGates
	denials      *svcDenials
	refProtected job.RefProtected
	profiles     *svcProfiles
	unit         identity.Object
	now          time.Time
}

type rigOption func(*job.ServiceConfig, *rig)

func newRig(t *testing.T, opts ...rigOption) *rig {
	t.Helper()

	ns, err := namespace.ParseName("acme")
	if err != nil {
		t.Fatalf("ParseName = %v", err)
	}

	base, err := identity.UnitObject("opentofu", ns, "web")
	if err != nil {
		t.Fatalf("UnitObject = %v", err)
	}

	unit := base.WithUnitID("unt-web")
	nsObj := identity.NamespaceObject(ns)

	r := &rig{
		svc:          nil,
		store:        newSvcStore(),
		refProtected: nil,
		profiles: &svcProfiles{
			mu:     sync.Mutex{},
			asked:  nil,
			pins:   nil,
			own:    true,
			hasErr: nil,
			ownErr: nil,
			fixErr: nil,
		},
		planner: &svcPlanner{
			mu: sync.Mutex{}, calls: 0, err: nil,
			spec: func(u identity.Object, req *job.StartRequest) job.Spec {
				return job.Spec{
					Unit:      u,
					Operation: req.Operation,
					Purpose:   req.Purpose,
					Executor:  job.ExecutorRunner,
					Location: job.Location{
						Connection: "",
						Repository: "acme/infra",
						Ref:        "main",
						Directory:  "",
						Revision:   "",
					},
					LocationSource: job.LocationSourceRequest,
					Steps: []job.Step{
						{
							Name:             "plan",
							Role:             job.RoleTool,
							Phase:            job.PhasePlan,
							Args:             []string{"tofu", "plan"},
							Env:              nil,
							Dir:              "",
							Timeout:          0,
							AllowFailure:     false,
							ChangesResources: false,
							Outputs:          nil,
						},
					},
					Pool:         "pool-1",
					Profiles:     nil,
					Edits:        nil,
					Delivery:     "",
					Defaulted:    nil,
					RefProtected: false,
				}
			},
		},
		decider: &svcDecider{
			mu: sync.Mutex{}, decision: job.Decision{Allow: true, Reason: "", Gates: nil, PolicyVersion: "v1"},
			err: nil, inputs: nil,
		},
		authz: &svcAuthorizer{
			allow: map[string]bool{
				string(job.ActionUnitRunPlan) + " " + unit.String():                    true,
				string(job.ActionJobRead) + " " + unit.String():                        true,
				string(job.ActionNamespaceBreakFreeze) + " " + nsObj.String():          true,
				string(job.ActionNamespaceManageRunners) + " " + nsObj.String():        true,
				string(job.ActionNamespaceUseGitHostConnection) + " " + nsObj.String(): true,
				string(job.ActionUnitDefineSteps) + " " + unit.String():                true,
			},
			fail: map[string]error{}, asked: nil, denied: "bob",
		},
		gates:   &svcGates{mu: sync.Mutex{}, enforced: nil, err: nil, missing: nil, asked: nil},
		denials: &svcDenials{mu: sync.Mutex{}, entries: nil, fences: nil, appendErr: nil},
		unit:    unit,
		now:     time.Date(2026, 10, 21, 12, 0, 0, 0, time.UTC),
	}

	cfg := job.ServiceConfig{
		Store: r.store, Units: svcUnits{unit: unit, err: nil, other: nil, byID: nil}, Planner: r.planner,
		SourceLimit:   job.NewSourceLimit(),
		RefProtected:  r.refProtected,
		ResolveCommit: nil, SourceFilter: nil,
		Executors:     []job.Executor{svcExecutor{kind: job.ExecutorRunner, err: nil}},
		Decider:       r.decider,
		Authorizer:    r.authz,
		FreshAccess:   access.WithRequestCache,
		Reviews:       nil,
		DeletedLimits: nil,
		Gates:         r.gates,
		Fences:        svcFences{err: nil},
		Denials:       r.denials,
		Freezes:       svcFreezes{list: nil, err: nil}, Switches: nil,
		Profiles:  r.profiles,
		Now:       func() time.Time { return r.now },
		NewID:     func() job.ID { return job.ID("job-fixed") },
		Log:       slog.New(slog.DiscardHandler),
		Approvers: nil, MaxPlanAge: 0, Groups: nil, Principals: nil,
		Owners: nil, GroupNames: nil, Artifacts: nil, FreshGuard: freshstep.Guard{},
		Execution:      nil,
		DispatchQueued: nil,
	}

	for _, o := range opts {
		o(&cfg, r)
	}

	svc, err := job.NewService(cfg)
	if err != nil {
		t.Fatalf("NewService = %v", err)
	}

	r.svc = svc

	return r
}

func actorOf(subject string) job.Actor {
	return job.Actor{
		Principal: identity.Principal{
			Subject: subject, DisplayName: "", Admin: false, TokenID: "", TokenExpiresAt: time.Time{},
			TemporaryAdministrator: false, TemporaryExpiresAt: time.Time{}, Kind: identity.KindPerson,
			Credential: identity.CredentialSession, JobID: "",
		},
		Agent: "", Mode: "", ConfirmAuth: "", AuthAt: time.Time{},
	}
}

func (r *rig) plan(key string) job.StartRequest {
	return job.StartRequest{
		Unit:           r.unit,
		Operation:      job.OperationPlan,
		Purpose:        "",
		Executor:       "",
		Location:       emptyLocation(),
		Pool:           "",
		RequiredLabels: nil,
		Edits:          nil,
		Delivery:       "",
		Source:         "",
		IdempotencyKey: key,
		Reason:         "",
		BreakGlass:     nil,
		Trigger:        nil,
		Channel:        audit.ChannelAPI,
		SourceIP:       "192.0.2.7",
		UserAgent:      "test",
		RequestID:      "req-1",
	}
}

func TestStartPlan(t *testing.T) {
	t.Parallel()

	r := newRig(t)

	j, created, err := r.svc.StartOnce(t.Context(), actorOf("ada"), r.plan("client-key"))
	if err != nil || !created {
		t.Fatalf("StartOnce = created %v, error %v; want a new job", created, err)
	}

	if len(r.store.creates) != 1 {
		t.Fatalf("Create calls = %d, want 1", len(r.store.creates))
	}

	c := r.store.creates[0]
	checkPlanStored(t, &c)

	if j.Source != job.SourceAPI || j.StartedBy != "ada" || len(j.Phases) != 1 || j.Phases[0].Kind != job.PhasePlan {
		t.Fatalf(
			"job = source %q, starter %q, phases %+v; want an api plan job of ada",
			j.Source,
			j.StartedBy,
			j.Phases,
		)
	}

	if len(c.entries) != 1 {
		t.Fatalf("audit entries = %d, want 1", len(c.entries))
	}

	checkPlanAudit(t, r, &c.entries[0])
}

// checkPlanStored checks the dispatch, the fence and the key of a stored plan job.
func checkPlanStored(t *testing.T, c *createCall) {
	t.Helper()

	if c.dispatch == nil || c.dispatch.Key != job.PhaseKey("job-fixed", 0) ||
		c.dispatch.Kind != job.RunnerKind("pool-1") ||
		c.dispatch.Version != job.PhaseVersion {
		t.Fatalf("dispatch = %+v, want the operation of phase 0 in the runner kind of the pool", c.dispatch)
	}

	if c.fence.Namespace != "acme" || c.fence.FailoverVersion != 3 {
		t.Fatalf("fence = %+v, want the fence of the namespace", c.fence)
	}

	if strings.Contains(c.job.IdempotencyKey, "client-key") || !strings.HasPrefix(c.job.IdempotencyKey, "k1:") {
		t.Fatalf("stored key = %q, want a hash that does not hold the key", c.job.IdempotencyKey)
	}
}

// checkPlanAudit checks the audit entry of the start of a plan by ada.
func checkPlanAudit(t *testing.T, r *rig, e *audit.Entry) {
	t.Helper()

	if e.Action != string(job.ActionUnitRunPlan) || e.Object != r.unit.String() || e.ObjectID != "unt-web" ||
		e.Subject != "ada" || e.Kind != audit.KindChange || e.Outcome != audit.OutcomeSuccess {
		t.Fatalf("audit entry = %+v, want the start of the plan by ada", e)
	}

	checkPlanAuditOrigin(t, r, e)

	if err := e.Validate(); err != nil {
		t.Fatalf("audit entry does not validate: %v", err)
	}

	checkPlanAuditChanges(t, e.Changes)
}

// checkPlanAuditOrigin checks the channel, the time and the request data of the entry.
func checkPlanAuditOrigin(t *testing.T, r *rig, e *audit.Entry) {
	t.Helper()

	if e.Channel != audit.ChannelAPI || !e.At.Equal(r.now) || e.SourceIP != "192.0.2.7" || e.UserAgent != "test" ||
		e.RequestID != "req-1" {
		t.Fatalf("audit entry = %+v, want the channel, time and request data of the start", e)
	}
}

// checkPlanAuditChanges checks the changes of the audit entry of a plan start.
func checkPlanAuditChanges(t *testing.T, changes []audit.Change) {
	t.Helper()

	got := map[string]string{}
	for _, ch := range changes {
		got[ch.Key] = ch.New
	}

	if got["policy-version"] != "v1" {
		t.Fatalf("audit changes = %v, want the decision policy version v1", got)
	}

	if got["job"] != "job-fixed" || got["source"] != "api" || got["operation"] != "plan" {
		t.Fatalf("audit changes = %v, want the job, the source and the operation", got)
	}
}

// TestStartRecordsTheStarterID proves that a start stores the stable ID of the
// principal record of the starter next to its subject, and that a starter with
// no record stores no ID. A read error of the principal store fails the start.
func TestStartRecordsTheStarterID(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name    string
		ids     *fakePrincipalIDs
		want    string
		wantErr error
	}{
		{"a starter with a record", &fakePrincipalIDs{id: "prn-ada", err: nil, asked: nil}, "prn-ada", nil},
		{"a starter with no record", &fakePrincipalIDs{id: "", err: nil, asked: nil}, "", nil},
		{"a read error", &fakePrincipalIDs{id: "", err: errGroupsDown, asked: nil}, "", errGroupsDown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			r := newRig(t, func(cfg *job.ServiceConfig, _ *rig) { cfg.Principals = tc.ids })

			j, _, err := r.svc.StartOnce(t.Context(), actorOf("ada"), r.plan("client-key"))
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("StartOnce = %v, want %v", err, tc.wantErr)
			}

			if err != nil {
				return
			}

			if j.StartedBy != "ada" || j.StartedByID != tc.want {
				t.Fatalf("starter = %q with ID %q, want ada with ID %q", j.StartedBy, j.StartedByID, tc.want)
			}

			if got := tc.ids.asked; len(got) != 2 || got[0] != "ada" || got[1] != "ada" {
				t.Fatalf("principal reads = %v, want ada at job creation and before the write", got)
			}
		})
	}
}

func TestStartSource(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		agent  string
		source job.SourceKind
		want   job.SourceKind
	}{
		{"default is api", "", "", job.SourceAPI},
		{"agent default", "dusty", "", job.SourceAgent},
		{"schedule", "", job.SourceSchedule, job.SourceSchedule},
		{"forge", "", job.SourceForge, job.SourceForge},
		{"self-service", "", job.SourceSelfService, job.SourceSelfService},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			r := newRig(t)
			a := actorOf("ada")
			a.Agent = agentRefOf(tt.agent)

			req := r.plan("")
			req.Source = tt.source

			j, err := r.svc.Start(t.Context(), a, req)
			if err != nil {
				t.Fatalf("Start = %v", err)
			}

			if j.Source != tt.want {
				t.Fatalf("source = %q, want %q", j.Source, tt.want)
			}

			// The policy sees the source of the start.
			if got := r.decider.inputs[0].Source; got != tt.want {
				t.Fatalf("decision input source = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestStartSourceRefused(t *testing.T) {
	t.Parallel()

	for name, source := range map[string]job.SourceKind{"unknown": "cron", "upper case": "API"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			r := newRig(t)

			req := r.plan("")
			req.Source = source

			if _, err := r.svc.Start(t.Context(), actorOf("ada"), req); !errors.Is(err, job.ErrInvalid) {
				t.Fatalf("Start = %v, want %v", err, job.ErrInvalid)
			}

			if len(r.store.creates) != 0 {
				t.Fatalf("Create calls = %d, want none for a request that is not valid", len(r.store.creates))
			}
		})
	}
}

// refusal is one start that the service must refuse. Rows are positional.
type refusal struct {
	name    string
	who     string
	wantErr error
	// planned is the number of calls of the planner that the case allows.
	planned int
	mutate  func(req *job.StartRequest)
	rig     rigOption
}

// mustUnit returns the unit object of the tool opentofu, or panics.
func mustUnit(ns namespace.Name, name string) identity.Object {
	u, err := identity.UnitObject("opentofu", ns, name)
	if err != nil {
		panic(err)
	}

	return u
}

func runRefusals(t *testing.T, tests []refusal) {
	t.Helper()

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var opts []rigOption
			if tt.rig != nil {
				opts = append(opts, tt.rig)
			}

			r := newRig(t, opts...)
			req := r.plan("")

			if tt.mutate != nil {
				tt.mutate(&req)
			}

			j, err := r.svc.Start(t.Context(), actorOf(tt.who), req)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("Start = %v, want %v", err, tt.wantErr)
			}

			checkStartRefused(t, r, &j, tt.planned)
		})
	}
}

// checkStartRefused checks that a refused start left no job and no write behind.
func checkStartRefused(t *testing.T, r *rig, j *job.Job, planned int) {
	t.Helper()

	if j.ID != "" {
		t.Fatalf("Start gave job %q with an error, want no job", j.ID)
	}

	if r.planner.calls != planned {
		t.Fatalf("planner calls = %d, want %d: a refused caller must not reach the planner", r.planner.calls, planned)
	}

	if planned == 0 && len(r.store.creates) != 0 {
		t.Fatalf("Create calls = %d, want none", len(r.store.creates))
	}

	if len(r.store.applies) != 0 {
		t.Fatalf("Apply calls = %d, want none after a refusal", len(r.store.applies))
	}
}

func TestStartRefusesBadRequests(t *testing.T) {
	t.Parallel()

	long := strings.Repeat("k", job.MaxIdempotencyKey+1)

	runRefusals(t, []refusal{
		{"no principal", "", job.ErrInvalid, 0, nil, nil},
		{"unknown operation", "ada", job.ErrInvalid, 0, func(r *job.StartRequest) { r.Operation = "reboot" }, nil},
		{"unknown executor", "ada", job.ErrInvalid, 0, func(r *job.StartRequest) { r.Executor = "ssh" }, nil},
		{"key too long", "ada", job.ErrInvalid, 0, func(r *job.StartRequest) { r.IdempotencyKey = long }, nil},
		{
			"key with a control character", "ada", job.ErrInvalid, 0,
			func(r *job.StartRequest) { r.IdempotencyKey = "a\nb" }, nil,
		},
		{"reason with a line break", "ada", job.ErrInvalid, 0, func(r *job.StartRequest) { r.Reason = "a\nb" }, nil},
		{
			"user agent too long", "ada", audit.ErrInvalidEntry, 1,
			func(r *job.StartRequest) { r.UserAgent = strings.Repeat("a", audit.MaxUserAgentLen+1) }, nil,
		},
		{
			"object is not a unit", "ada", job.ErrInvalid, 0,
			func(r *job.StartRequest) { r.Unit = identity.NamespaceObject("acme") }, nil,
		},
	})
}

// TestStartUnitNameWithHiddenRuneStopsAtUnitObject proves that a unit name
// with a hidden rune cannot become the unit of a start request: the unit
// reference refuses it. The internal test of checkUnitName sends such names
// to the check of Start directly.
func TestStartUnitNameWithHiddenRuneStopsAtUnitObject(t *testing.T) {
	t.Parallel()

	_, err := identity.UnitObject("opentofu", "acme", "a\nb")
	if !errors.Is(err, identity.ErrInvalidObject) {
		t.Fatalf("UnitObject with a line feed = %v, want ErrInvalidObject", err)
	}
}

func TestStartRefusesCallers(t *testing.T) {
	t.Parallel()

	runRefusals(t, []refusal{
		{"no run-plan action", "bob", identity.ErrDenied, 0, nil, func(_ *job.ServiceConfig, r *rig) {
			delete(r.authz.allow, string(job.ActionUnitRunPlan)+" "+r.unit.String())
		}},
		{
			"unknown unit", "ada", identity.ErrDenied, 0,
			func(r *job.StartRequest) { r.Unit = mustUnit("acme", "other") }, nil,
		},
		{"authorizer fails", "ada", errNoRights, 0, nil, func(_ *job.ServiceConfig, r *rig) {
			r.authz.fail[string(job.ActionUnitRunPlan)+" "+r.unit.String()] = errNoRights
		}},
		{"resolver fails", "ada", errDriver, 0, nil, func(cfg *job.ServiceConfig, r *rig) {
			cfg.Units = svcUnits{unit: r.unit, err: errDriver, other: nil, byID: nil}
		}},
		{"resolver gives another namespace", "ada", job.ErrInvalid, 0, nil, func(cfg *job.ServiceConfig, r *rig) {
			v := mustUnit("other", "web").WithUnitID("unt-x")
			cfg.Units = svcUnits{unit: r.unit, err: nil, other: &v, byID: nil}
		}},
		{"resolver gives no unit ID", "ada", job.ErrInvalid, 0, nil, func(cfg *job.ServiceConfig, r *rig) {
			u := mustUnit("acme", "web")
			cfg.Units = svcUnits{unit: r.unit, err: nil, other: &u, byID: nil}
		}},
	})
}

func TestStartRefusesWhenPortsFail(t *testing.T) {
	t.Parallel()

	runRefusals(t, []refusal{
		{"planner refuses", "ada", job.ErrUnsupported, 1, nil, func(_ *job.ServiceConfig, r *rig) {
			r.planner.err = job.ErrUnsupported
		}},
		{"planner changes the operation", "ada", job.ErrInvalid, 1, nil, func(_ *job.ServiceConfig, r *rig) {
			r.planner.spec = func(u identity.Object, _ *job.StartRequest) job.Spec {
				return job.Spec{
					Unit: u, Operation: job.OperationDestroy, Purpose: "", Executor: job.ExecutorRunner,
					Location: emptyLocation(), LocationSource: "", Steps: nil, Pool: "p", Profiles: nil, Edits: nil,
					Delivery: "", Defaulted: nil,
					RefProtected: false,
				}
			}
		}},
		{"executor refuses the spec", "ada", job.ErrInvalid, 1, nil, func(cfg *job.ServiceConfig, _ *rig) {
			cfg.Executors = []job.Executor{svcExecutor{kind: job.ExecutorRunner, err: job.ErrInvalid}}
		}},
		{"no executor of the kind", "ada", job.ErrUnsupported, 1, nil, func(cfg *job.ServiceConfig, _ *rig) {
			cfg.Executors = []job.Executor{svcExecutor{kind: job.ExecutorWriteBack, err: nil}}
		}},
		{"policy denies", "ada", job.ErrPolicyDenied, 1, nil, func(_ *job.ServiceConfig, r *rig) {
			r.decider.decision = job.Decision{
				Allow:         false,
				Reason:        "plans are off today",
				Gates:         nil,
				PolicyVersion: "v1",
			}
		}},
		{"policy fails", "ada", errPolicy, 1, nil, func(_ *job.ServiceConfig, r *rig) {
			r.decider.err = errPolicy
			// A decision that allows must not count when the policy failed.
			r.decider.decision = job.Decision{Allow: true, Reason: "", Gates: nil, PolicyVersion: ""}
		}},
		{"fence fails", "ada", namespace.ErrNotFound, 1, nil, func(cfg *job.ServiceConfig, _ *rig) {
			cfg.Fences = svcFences{err: namespace.ErrNotFound}
		}},
		{"store refuses a key", "ada", job.ErrKeyConflict, 1, nil, storeFails(job.ErrKeyConflict)},
		{"store above a limit", "ada", job.ErrLimit, 1, nil, storeFails(job.ErrLimit)},
		{"store fails", "ada", errDriver, 1, nil, storeFails(errDriver)},
		{"stale fence", "ada", namespace.ErrFenced, 1, nil, storeFails(namespace.ErrFenced)},
	})
}

// storeFails returns a rig option that makes the first create of the store fail with err.
func storeFails(err error) rigOption {
	return func(_ *job.ServiceConfig, r *rig) { r.store.createErrs = []error{err} }
}

// emptyLocation returns a location with no field set.
func emptyLocation() job.Location {
	return job.Location{Connection: "", Repository: "", Ref: "", Directory: "", Revision: ""}
}

// TestUnknownUnitLooksLikeDenied proves that a caller cannot tell a unit that
// does not exist from a unit that it may not use.
func TestUnknownUnitLooksLikeDenied(t *testing.T) {
	t.Parallel()

	r := newRig(t)

	other, err := identity.UnitObject("opentofu", "acme", "other")
	if err != nil {
		t.Fatalf("UnitObject = %v", err)
	}

	missing := r.plan("")
	missing.Unit = other

	_, errMissing := r.svc.Start(t.Context(), actorOf("ada"), missing)

	delete(r.authz.allow, string(job.ActionUnitRunPlan)+" "+r.unit.String())

	_, errDenied := r.svc.Start(t.Context(), actorOf("ada"), r.plan(""))

	if !errors.Is(errMissing, identity.ErrDenied) || !errors.Is(errDenied, identity.ErrDenied) {
		t.Fatalf("errors = %v and %v, want identity.ErrDenied for both", errMissing, errDenied)
	}

	if strings.Contains(errMissing.Error(), "other") {
		t.Fatalf("error %q names the unit that the caller asked for", errMissing)
	}
}

// TestStartRefusesUnitIDOfOtherNamespace proves that a start whose unit has the
// ID of a unit of another namespace, the ID of no live unit, or a unit that the
// store fails to read, starts no job,
// answers job.ErrInvalid, and writes one denial entry in the namespace of the
// fence and none in the namespace of the unit.
func TestStartRefusesUnitIDOfOtherNamespace(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		unitID  string
		readErr error
	}{
		{name: "a unit ID of a unit of another namespace", unitID: "unt-beta", readErr: nil},
		{name: "a unit ID that names no live unit", unitID: "unt-nowhere", readErr: nil},
		{name: "a failed read of the unit", unitID: "unt-web", readErr: errSvcUnitRead},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			r := newRig(t)
			r.store.liveUnits = map[string]namespace.Name{"unt-web": "acme", "unt-beta": "beta"}
			r.store.unitReadErr = tc.readErr

			hostile := r.unit.WithUnitID(tc.unitID)
			r.rebuild(t, func(c *job.ServiceConfig) {
				c.Units = svcUnits{unit: r.unit, err: nil, other: &hostile, byID: nil}
			})

			_, err := r.svc.Start(t.Context(), actorOf("ada"), r.plan(""))
			if !errors.Is(err, job.ErrInvalid) {
				t.Fatalf("Start = %v, want job.ErrInvalid", err)
			}

			checkRefusedStart(t, r, unitRefusedReason)
		})
	}
}

// errSvcDenialAppend is the append error of svcDenials. Its text stands for
// driver text that the refusal must not show.
var errSvcDenialAppend = errors.New("denial store connection reset")

// TestStartFailsClosedWhenTheDenialIsNotWritten proves that a start that the
// store refused, and whose denial entry the auditor fails to append, starts no
// job, still answers the refusal, and says in fixed text that the denial entry
// was not written, with no driver text, no namespace name and no job ID.
func TestStartFailsClosedWhenTheDenialIsNotWritten(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		readErr   error
		createErr error
		wantAlso  []error
	}{
		{
			name: "a failed read of the unit", readErr: errSvcUnitRead, createErr: nil,
			wantAlso: []error{job.ErrUnitOutsideFence, job.ErrCheckUnavailable},
		},
		{
			name: "a refusal of the job request", readErr: nil,
			createErr: fmt.Errorf("%w: phase 0 has no gate", job.ErrInvalid), wantAlso: nil,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			r := newRig(t)
			r.store.unitReadErr = tc.readErr
			if tc.createErr != nil {
				r.store.createErrs = []error{tc.createErr}
			}
			r.denials.appendErr = errSvcDenialAppend

			_, err := r.svc.Start(t.Context(), actorOf("ada"), r.plan(""))
			checkUnrecordedMatches(t, err, tc.wantAlso)

			if len(r.store.jobs) != 0 {
				t.Fatalf("the store holds %d jobs, want none", len(r.store.jobs))
			}

			checkUnrecordedRefusalText(t, err.Error())
		})
	}
}

// checkUnrecordedMatches fails t unless err matches job.ErrInvalid, and of
// job.ErrUnitOutsideFence and job.ErrCheckUnavailable only those in also.
func checkUnrecordedMatches(t *testing.T, err error, also []error) {
	t.Helper()

	if !errors.Is(err, job.ErrInvalid) {
		t.Fatalf("Start = %v, want job.ErrInvalid", err)
	}

	for _, sentinel := range []error{job.ErrUnitOutsideFence, job.ErrCheckUnavailable} {
		if want := slices.Contains(also, sentinel); errors.Is(err, sentinel) != want {
			t.Fatalf("Start = %v, want a match of %q %t", err, sentinel, want)
		}
	}
}

// checkUnrecordedRefusalText fails t unless text says that the denial entry
// was not written and holds no driver text, no namespace name and no job ID.
func checkUnrecordedRefusalText(t *testing.T, text string) {
	t.Helper()

	if !strings.Contains(text, "the denial entry of the refused start was not written") {
		t.Fatalf("Start = %q, want the text that the denial entry was not written", text)
	}

	for _, leak := range []string{
		errSvcUnitRead.Error(), errSvcDenialAppend.Error(), "phase 0 has no gate", "acme", "job-fixed",
	} {
		if strings.Contains(text, leak) {
			t.Fatalf("Start = %q, holds %q", text, leak)
		}
	}
}

// unitRefusedReason and requestRefusedReason are the reasons of the denial
// entry of a start that the store refused for its unit and for another cause.
const (
	unitRefusedReason    = "start refused: the job store did not accept the unit of the job"
	requestRefusedReason = "start refused: the job store did not accept the job request"
)

// TestStartRefusalReasonNamesTheCause proves that the denial entry of a start
// that the store refused as not valid for a cause other than the unit does not
// say that the store refused the unit.
func TestStartRefusalReasonNamesTheCause(t *testing.T) {
	t.Parallel()

	r := newRig(t)
	r.store.createErrs = []error{fmt.Errorf("%w: phase 0 has no gate", job.ErrInvalid)}

	_, err := r.svc.Start(t.Context(), actorOf("ada"), r.plan(""))
	if !errors.Is(err, job.ErrInvalid) || errors.Is(err, job.ErrUnitOutsideFence) {
		t.Fatalf("Start = %v, want job.ErrInvalid and not job.ErrUnitOutsideFence", err)
	}

	checkRefusedStart(t, r, requestRefusedReason)
}

// rebuild builds the service of r again with the config changed by change.
func (r *rig) rebuild(t *testing.T, change func(*job.ServiceConfig)) {
	t.Helper()

	cfg := job.ServiceConfig{
		Store: r.store, Units: svcUnits{unit: r.unit, err: nil, other: nil, byID: nil}, Planner: r.planner,
		SourceLimit:   job.NewSourceLimit(),
		RefProtected:  r.refProtected,
		ResolveCommit: nil, SourceFilter: nil,
		Executors:     []job.Executor{svcExecutor{kind: job.ExecutorRunner, err: nil}},
		Decider:       r.decider,
		Authorizer:    r.authz,
		FreshAccess:   access.WithRequestCache,
		DeletedLimits: nil,
		Reviews:       nil,
		Gates:         r.gates,
		Fences:        svcFences{err: nil},
		Denials:       r.denials,
		Freezes:       svcFreezes{list: nil, err: nil}, Switches: nil,
		Profiles:  r.profiles,
		Now:       func() time.Time { return r.now },
		NewID:     func() job.ID { return job.ID("job-fixed") },
		Log:       slog.New(slog.DiscardHandler),
		Approvers: nil, MaxPlanAge: 0, Groups: nil, Principals: nil,
		Owners: nil, GroupNames: nil, Artifacts: nil, FreshGuard: freshstep.Guard{},
		Execution:      nil,
		DispatchQueued: nil,
	}

	change(&cfg)

	svc, err := job.NewService(cfg)
	if err != nil {
		t.Fatalf("NewService = %v", err)
	}

	r.svc = svc
}

// checkRefusedStart fails t unless r holds one denial entry of acme for the
// start of its unit with the reason reason, and the store holds no job.
func checkRefusedStart(t *testing.T, r *rig, reason string) {
	t.Helper()

	if len(r.store.jobs) != 0 {
		t.Fatalf("the store holds %d jobs, want none", len(r.store.jobs))
	}

	r.denials.mu.Lock()
	defer r.denials.mu.Unlock()

	if len(r.denials.entries) != 1 {
		t.Fatalf("denial entries = %d, want 1", len(r.denials.entries))
	}

	e, f := r.denials.entries[0], r.denials.fences[0]
	if f.Namespace != "acme" || e.Namespace != "acme" || e.Outcome != audit.OutcomeDenied ||
		e.Object != r.unit.String() || e.Reason != reason {
		t.Fatalf("denial entry = %+v with fence %+v, want a denied entry of acme for %s with reason %q",
			e, f, r.unit, reason)
	}

	if err := e.Validate(); err != nil {
		t.Fatalf("the denial entry is not valid: %v", err)
	}
}

// startRefusalCase is one case of TestStartRefusalCodes.
type startRefusalCase struct {
	name string
	who  string
	// jobToken makes the caller the job token of a job. The rig grants the
	// start action to every subject but its denied one, so the refusal does
	// not come from a missing permission.
	jobToken bool
	// jobID gives the caller a job ID with another credential.
	jobID bool
	// wantErr is the sentinel of the refusal.
	wantErr error
	// notErr is the sentinel that the refusal must not wrap. A refusal that
	// wraps identity.ErrDenied answers access.denied, because a denial wins
	// over the other refusals.
	notErr error
	// wantAsked is false for a refusal before the authorizer runs.
	wantAsked bool
}

// TestStartRefusalCodes proves that a job token with the start grants is
// refused as a policy refusal and not as a denial, and that a principal
// without the start grant is denied.
func TestStartRefusalCodes(t *testing.T) {
	t.Parallel()

	tests := []startRefusalCase{
		{
			name:      "a job token with the start grants",
			who:       "ada",
			jobToken:  true,
			jobID:     false,
			wantErr:   job.ErrPolicyDenied,
			notErr:    identity.ErrDenied,
			wantAsked: false,
		},
		{
			name: "only a job ID with the start grants", who: "ada", jobToken: false, jobID: true,
			wantErr: job.ErrPolicyDenied, notErr: identity.ErrDenied, wantAsked: false,
		},
		{
			name:      "a principal without the start grant",
			who:       "bob",
			jobToken:  false,
			jobID:     false,
			wantErr:   identity.ErrDenied,
			notErr:    job.ErrPolicyDenied,
			wantAsked: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			checkStartRefusal(t, tt)
		})
	}
}

// checkStartRefusal starts a job for one case of TestStartRefusalCodes.
func checkStartRefusal(t *testing.T, tt startRefusalCase) {
	t.Helper()

	r := newRig(t)
	a := actorOf(tt.who)

	if tt.jobToken {
		a.Principal.Credential = identity.CredentialJobToken
	}

	if tt.jobID {
		a.Principal.JobID = "job-1"
	}

	_, err := r.svc.Start(t.Context(), a, r.plan(""))
	if !errors.Is(err, tt.wantErr) || errors.Is(err, tt.notErr) {
		t.Fatalf("Start = %v, want %v and not %v", err, tt.wantErr, tt.notErr)
	}

	if asked := len(r.authz.asked) > 0; asked != tt.wantAsked {
		t.Fatalf("authorizer asked = %v, want %v", asked, tt.wantAsked)
	}

	if len(r.store.creates) != 0 {
		t.Fatalf("Create calls = %d, want none", len(r.store.creates))
	}
}

func TestStartGateOnFirstPhase(t *testing.T) {
	t.Parallel()

	r := newRig(t, func(_ *job.ServiceConfig, r *rig) {
		r.decider.decision = job.Decision{
			Allow:         true,
			Reason:        "",
			PolicyVersion: "v1",
			Gates: map[job.PhaseKind][]job.Gate{
				job.PhasePlan: {{
					Type: "", Name: "",
					Approvals:  1,
					Groups:     nil,
					GroupIDs:   nil,
					MachineIDs: nil, HumansOnly: false,
					AllowSelf:  false,
					Timeout:    0,
					BindPlan:   false,
					FreshAuth:  gate.NoFreshAuth(),
					Users:      nil,
					UserIDs:    nil,
					UnitOwners: false,
					Scope:      gate.Scope{},
				}},
			},
		}
	})

	j, err := r.svc.Start(t.Context(), actorOf("ada"), r.plan(""))
	if err != nil {
		t.Fatalf("Start = %v", err)
	}

	if r.store.creates[0].dispatch != nil {
		t.Fatal("Create got a dispatch for a phase that waits for an approval")
	}

	// The first state is stored by the create itself: no second transaction.
	if len(r.store.applies) != 0 || r.store.creates[0].job.State != job.StateAwaitingApproval {
		t.Fatalf("applies = %+v, created state %s; want no change and awaiting-approval in the create",
			r.store.applies, r.store.creates[0].job.State)
	}

	if j.State != job.StateAwaitingApproval || len(j.Phases[0].Gates) != 1 ||
		j.Phases[0].Gates[0].Type != job.GateApproval {
		t.Fatalf("job = state %s, gates %+v; want awaiting-approval with the approval gate", j.State, j.Phases[0].Gates)
	}
}

func TestStartQueuesWhenHeld(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		err      error
		wantWait job.WaitReason
	}{
		{"unit busy", job.ErrUnitBusy, job.WaitUnitBusy},
		{"manual lock", job.ErrLocked, job.WaitLocked},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			r := newRig(t, storeFails(tt.err))

			j, err := r.svc.Start(t.Context(), actorOf("ada"), r.plan(""))
			if err != nil {
				t.Fatalf("Start = %v", err)
			}

			checkQueued(t, r, &j, tt.wantWait)
		})
	}
}

// checkQueued checks that the service stored j twice: dispatched first, then queued.
func checkQueued(t *testing.T, r *rig, j *job.Job, wantWait job.WaitReason) {
	t.Helper()

	if len(r.store.creates) != 2 || r.store.creates[0].dispatch == nil || r.store.creates[1].dispatch != nil {
		t.Fatalf("creates = %d, want a dispatch first and a queued job second", len(r.store.creates))
	}

	if j.Wait != wantWait || j.State == job.StateDispatched {
		t.Fatalf("job = state %s, wait %q; want queued with wait %q", j.State, j.Wait, wantWait)
	}

	// The queued job is the same job: same ID, same key, same entry.
	if r.store.creates[1].job.ID != r.store.creates[0].job.ID || len(r.store.creates[1].entries) != 1 {
		t.Fatal("the second create must store the same job with its audit entry")
	}
}

func TestStartRefusesWhenFrozen(t *testing.T) {
	t.Parallel()

	r := newRig(t, storeFails(job.ErrFrozen))

	if _, err := r.svc.Start(t.Context(), actorOf("ada"), r.plan("")); !errors.Is(err, job.ErrFrozen) {
		t.Fatalf("Start = %v, want %v", err, job.ErrFrozen)
	}
}

func TestStartIdempotency(t *testing.T) {
	t.Parallel()

	r := newRig(t)

	if _, _, err := r.svc.StartOnce(t.Context(), actorOf("ada"), r.plan("same")); err != nil {
		t.Fatalf("first StartOnce = %v", err)
	}

	_, created, err := r.svc.StartOnce(t.Context(), actorOf("ada"), r.plan("same"))
	if err != nil || created {
		t.Fatalf("second StartOnce = created %v, error %v; want the first job again", created, err)
	}

	if _, err := r.svc.Start(t.Context(), actorOf("bob"), r.plan("same")); !errors.Is(err, identity.ErrDenied) {
		t.Fatalf("Start by bob = %v, want denied (bob has no right)", err)
	}

	r.authz.denied = ""

	if _, _, err := r.svc.StartOnce(t.Context(), actorOf("bob"), r.plan("same")); err != nil {
		t.Fatalf("StartOnce by bob = %v", err)
	}

	keys := map[string]string{}
	for _, c := range r.store.creates {
		keys[c.job.StartedBy] = c.job.IdempotencyKey
	}

	if keys["ada"] == "" || keys["ada"] == keys["bob"] {
		t.Fatalf("stored keys = %v, want one key for each principal, so that bob can never read the job of ada", keys)
	}

	none := r.plan("")
	if _, _, err := r.svc.StartOnce(t.Context(), actorOf("ada"), none); err != nil {
		t.Fatalf("StartOnce with no key = %v", err)
	}

	if last := r.store.creates[len(r.store.creates)-1].job.IdempotencyKey; last != "" {
		t.Fatalf("stored key = %q, want none for a start with no key", last)
	}
}

// TestStartKeyConflictForAnotherRequest proves that two starts with one key
// and one principal are the same request only when their edits and their
// resolved source kind are the same. The second start of another request
// fails with ErrKeyConflict instead of replaying the first job.
func TestStartKeyConflictForAnotherRequest(t *testing.T) {
	t.Parallel()

	editsOne := []job.FileEdit{
		{Path: "a", Keys: map[string][]byte{"b": []byte("c")}},
		{Path: "d", Keys: map[string][]byte{}},
	}
	editsTwo := []job.FileEdit{
		{Path: "a", Keys: map[string][]byte{}},
		{Path: "b", Keys: map[string][]byte{"c": []byte("d")}},
	}

	tests := []struct {
		name   string
		first  func(*job.StartRequest)
		second func(*job.StartRequest)
	}{
		{
			"another edit structure",
			func(req *job.StartRequest) { req.Edits = editsOne },
			func(req *job.StartRequest) { req.Edits = editsTwo },
		},
		{
			"another source kind",
			func(req *job.StartRequest) { req.Source = job.SourceAPI },
			func(req *job.StartRequest) { req.Source = job.SourceSelfService },
		},
		{
			// Without the trigger marker, the trigger fields "p" and "0"
			// read as one edit at path "p" with no keys.
			"a trigger against an edit",
			func(req *job.StartRequest) { req.Trigger = &job.TriggerRef{ID: "p", Saver: "0"} },
			func(req *job.StartRequest) { req.Edits = []job.FileEdit{{Path: "p", Keys: map[string][]byte{}}} },
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			r := newRig(t)
			r.authz.allow[string(job.ActionUnitWriteBack)+" "+r.unit.String()] = true

			first := r.plan("same-key")
			tt.first(&first)

			if _, err := r.svc.Start(t.Context(), actorOf("ada"), first); err != nil {
				t.Fatalf("first Start = %v", err)
			}

			second := r.plan("same-key")
			tt.second(&second)

			if _, err := r.svc.Start(t.Context(), actorOf("ada"), second); !errors.Is(err, job.ErrKeyConflict) {
				t.Fatalf("second Start = %v, want %v", err, job.ErrKeyConflict)
			}
		})
	}
}

func TestStartAgent(t *testing.T) {
	t.Parallel()

	r := newRig(t)

	a := actorOf("ada")
	a.Agent, a.Mode = agentRefOf("dusty"), job.AgentModeApproveFirst

	j, err := r.svc.Start(t.Context(), a, r.plan(""))
	if err != nil {
		t.Fatalf("Start = %v", err)
	}

	// A runner plan changes nothing, so it needs no confirmation in any mode.
	if j.Agent != "dusty" || j.AgentMode != job.AgentModeApproveFirst || len(j.Phases[0].Gates) != 0 {
		t.Fatalf("job = agent %q, mode %q, gates %+v; want the agent and no gate", j.Agent, j.AgentMode,
			j.Phases[0].Gates)
	}

	if r.decider.inputs[0].Agent != "dusty" || r.decider.inputs[0].AgentMode != job.AgentModeApproveFirst {
		t.Fatalf("decision input = %+v, want the agent and its mode", r.decider.inputs[0])
	}
}

// TestStartWritesAgentBlock proves that the start of an agent writes the
// agent block of the audit entry instead of an agent change key: the run ID
// for a call of the built-in agent, the MCP session ID for an outside
// agent, and an empty tool, arguments digest and secret stage.
func TestStartWritesAgentBlock(t *testing.T) {
	t.Parallel()

	tests := []startAgentCase{
		{
			"built-in agent", agentRefOf("run-1"),
			audit.ChannelAgent, "run-1", "run-1",
		},
		{
			"outside agent", agentRefOf("ses-1"),
			audit.ChannelMCP, "", "ses-1",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			checkStartWritesAgentBlock(t, newRig(t), tt)
		})
	}
}

// startAgentCase is one agent start of TestStartWritesAgentBlock: the agent
// reference of the actor, the channel of the request, and the block that the
// audit entry must hold.
type startAgentCase struct {
	name    string
	agent   job.AgentRef
	channel audit.Channel
	run     string
	session string
}

// checkStartWritesAgentBlock starts a job with an agent actor and proves
// that its audit entry holds the agent block and no agent change key.
func checkStartWritesAgentBlock(t *testing.T, r *rig, tc startAgentCase) {
	t.Helper()

	a := actorOf("ada")
	a.Agent, a.Mode = tc.agent, job.AgentModeApproveFirst

	req := r.plan("")
	req.Channel = tc.channel

	j, err := r.svc.Start(t.Context(), a, req)
	if err != nil {
		t.Fatalf("Start = %v", err)
	}

	if j.Source != job.SourceAgent {
		t.Fatalf("source = %q, want %q", j.Source, job.SourceAgent)
	}

	checkStartAgentBlock(t, r.store.creates[0].entries[0], tc)
}

// checkStartAgentBlock proves that e holds the agent block of tc and no
// agent change key.
func checkStartAgentBlock(t *testing.T, e audit.Entry, tc startAgentCase) {
	t.Helper()

	o := e.Origin
	if o == nil || o.Run() != tc.run || o.Session() != tc.session || o.Tool() != "" || o.ArgsDigest() != "" ||
		o.SecretStage() != "" || o.BreakGlass() {
		t.Fatalf(
			"audit entry block = run %q, session %q, tool %q, digest %q, stage %q, break-glass %t; "+
				"want run %q, session %q and the rest empty",
			o.Run(), o.Session(), o.Tool(), o.ArgsDigest(), o.SecretStage(), o.BreakGlass(),
			tc.run, tc.session,
		)
	}

	for _, ch := range e.Changes {
		if ch.Key == "agent" {
			t.Fatalf("audit changes hold an agent key: %+v", e.Changes)
		}
	}

	if err := e.Validate(); err != nil {
		t.Fatalf("audit entry does not validate: %v", err)
	}
}

// freezeRig returns a rig whose service reads the freezes from fz.
func freezeRig(t *testing.T, fz job.FreezeStore, opts ...rigOption) *rig {
	t.Helper()

	opts = append(opts, func(cfg *job.ServiceConfig, _ *rig) { cfg.Freezes = fz })

	return newRig(t, opts...)
}

// dropBreakFreeze removes the break-freeze action of the caller.
func dropBreakFreeze(_ *job.ServiceConfig, r *rig) {
	delete(r.authz.allow, string(job.ActionNamespaceBreakFreeze)+" "+identity.NamespaceObject("acme").String())
}

func activeFreeze() job.Freeze {
	return job.Freeze{
		ID: "frz-1", Namespace: "acme", Reason: "incident", StartsAt: time.Date(2026, 10, 21, 0, 0, 0, 0, time.UTC),
		EndsAt: time.Time{}, CreatedBy: "ops", EndedBy: "",
	}
}

func futureFreeze() job.Freeze {
	return job.Freeze{
		ID: "frz-2", Namespace: "acme", Reason: "later", StartsAt: time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC),
		EndsAt: time.Time{}, CreatedBy: "ops", EndedBy: "",
	}
}

func TestStartBreakGlass(t *testing.T) {
	t.Parallel()

	r := freezeRig(t, svcFreezes{list: []job.Freeze{futureFreeze(), activeFreeze()}, err: nil})

	req := r.plan("")
	req.BreakGlass = &job.BreakGlass{Reason: "outage", Freeze: "frz-spoofed"}

	j, err := r.svc.Start(t.Context(), actorOf("ada"), req)
	if err != nil {
		t.Fatalf("Start = %v", err)
	}

	if j.BreakGlass == nil || j.BreakGlass.Freeze != "frz-1" || j.BreakGlass.Reason != "outage" {
		t.Fatalf("break-glass = %+v, want the active freeze frz-1 and the reason, never the caller's freeze ID",
			j.BreakGlass)
	}

	e := r.store.creates[0].entries[0]
	if e.Kind != audit.KindOverride || e.Reason != "outage" || e.Subject != "ada" {
		t.Fatalf("audit entry = kind %s, reason %q, subject %q; want ada's override with the reason",
			e.Kind, e.Reason, e.Subject)
	}

	foundFreeze := false
	for _, change := range e.Changes {
		if change.Key == "freeze" && change.New == "frz-1" {
			foundFreeze = true
		}
	}
	if !foundFreeze {
		t.Fatalf("audit changes = %+v, want the freeze frz-1", e.Changes)
	}
}

// allowApply grants the caller the apply action on the unit of the rig.
func allowApply(_ *job.ServiceConfig, r *rig) {
	r.authz.allow[string(job.ActionUnitRunApply)+" "+r.unit.String()] = true
}

// noFreezeStore removes the freeze store of the service, so that the service
// has no freeze to read.
func noFreezeStore(cfg *job.ServiceConfig, _ *rig) {
	cfg.Freezes = nil
}

// Layer: the freeze gate of the service. The fake store has no freeze rule, so
// only the gate of the service can refuse the start of a changing phase. Remove
// the gate and the first case starts the job.
func TestStartInFreezeIsRefusedByTheServiceGate(t *testing.T) {
	t.Parallel()

	r := freezeRig(t, svcFreezes{list: []job.Freeze{activeFreeze()}, err: nil}, allowApply)

	req := r.plan("")
	req.Operation = job.OperationRefresh

	if _, err := r.svc.Start(t.Context(), actorOf("ada"), req); !errors.Is(err, job.ErrFrozen) {
		t.Fatalf("Start of a refresh in a freeze = %v, want ErrFrozen", err)
	}

	if len(r.store.creates) != 0 {
		t.Fatalf("Create calls = %d, want none", len(r.store.creates))
	}

	if _, err := r.svc.Start(t.Context(), actorOf("ada"), r.plan("")); err != nil {
		t.Fatalf("Start of a plan in a freeze = %v, want nil", err)
	}
}

// A service with no freeze store cannot read a freeze, so a start with a
// dispatch is refused with ErrNoFreezeStore and nothing reaches the store.
func TestStartWithoutFreezeStoreRefusesTheDispatch(t *testing.T) {
	t.Parallel()

	r := newRig(t, allowApply, noFreezeStore)

	req := r.plan("")
	req.Operation = job.OperationRefresh

	if _, err := r.svc.Start(t.Context(), actorOf("ada"), req); !errors.Is(err, job.ErrNoFreezeStore) {
		t.Fatalf("Start with no freeze store = %v, want ErrNoFreezeStore", err)
	}

	if len(r.store.creates) != 0 {
		t.Fatalf("Create calls = %d, want none", len(r.store.creates))
	}
}

func TestStartBreakGlassRefused(t *testing.T) {
	t.Parallel()

	activeOnly := svcFreezes{list: []job.Freeze{activeFreeze()}, err: nil}

	tests := []struct {
		name    string
		freezes job.FreezeStore
		agent   string
		reason  string
		noRight bool
		wantErr error
	}{
		{
			"no active freeze",
			svcFreezes{list: []job.Freeze{futureFreeze()}, err: nil},
			"",
			"outage",
			false,
			job.ErrInvalid,
		},
		{"no freeze store", nil, "", "outage", false, job.ErrInvalid},
		{"freeze store fails", svcFreezes{list: nil, err: errDriver}, "", "outage", false, errDriver},
		{"no reason", activeOnly, "", "", false, job.ErrInvalid},
		{"reason with a line break", activeOnly, "", "a\nb", false, job.ErrInvalid},
		{"agent", activeOnly, "dusty", "outage", false, job.ErrAgentDenied},
		{"no break-freeze action", activeOnly, "", "outage", true, job.ErrFrozen},
		{
			"no break-freeze action and no active freeze",
			svcFreezes{list: []job.Freeze{futureFreeze()}, err: nil},
			"",
			"outage",
			true,
			identity.ErrDenied,
		},
		{"no break-freeze action and no freeze store", nil, "", "outage", true, identity.ErrDenied},
		{
			"no break-freeze action and a failed freeze read",
			svcFreezes{list: nil, err: errDriver},
			"",
			"outage",
			true,
			identity.ErrDenied,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var opts []rigOption
			if tt.noRight {
				opts = append(opts, dropBreakFreeze)
			}

			r := freezeRig(t, tt.freezes, opts...)

			a := actorOf("ada")
			a.Agent = agentRefOf(tt.agent)

			req := r.plan("")
			req.BreakGlass = &job.BreakGlass{Reason: tt.reason, Freeze: ""}

			if _, err := r.svc.Start(t.Context(), a, req); !errors.Is(err, tt.wantErr) {
				t.Fatalf("Start = %v, want %v", err, tt.wantErr)
			}

			if len(r.store.creates) != 0 {
				t.Fatalf("Create calls = %d, want none", len(r.store.creates))
			}
		})
	}
}

func TestGet(t *testing.T) {
	t.Parallel()

	r := newRig(t)

	started, err := r.svc.Start(t.Context(), actorOf("ada"), r.plan(""))
	if err != nil {
		t.Fatalf("Start = %v", err)
	}

	tests := []struct {
		name    string
		id      job.ID
		deny    bool
		fail    error
		wantErr error
	}{
		{"reads", started.ID, false, nil, nil},
		{"unknown job", "job-unknown", false, nil, job.ErrNotFound},
		{"not a job ID", "unt-web", false, nil, job.ErrNotFound},
		{"no job:read", started.ID, true, nil, job.ErrNotFound},
		{"authorizer fails", started.ID, false, errNoRights, errNoRights},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			rr := newRig(t)
			if _, err := rr.svc.Start(t.Context(), actorOf("ada"), rr.plan("")); err != nil {
				t.Fatalf("Start = %v", err)
			}

			key := string(job.ActionJobRead) + " " + rr.unit.String()
			if tt.deny {
				delete(rr.authz.allow, key)
			}

			if tt.fail != nil {
				rr.authz.fail[key] = tt.fail
			}

			got, err := rr.svc.Get(t.Context(), actorOf("cy"), tt.id)
			checkGet(t, &got, err, tt.wantErr, started.ID)
		})
	}
}

// checkGet checks the result of a Get against the wanted error.
func checkGet(t *testing.T, got *job.Job, err, wantErr error, want job.ID) {
	t.Helper()

	if !errors.Is(err, wantErr) {
		t.Fatalf("Get = %v, want %v", err, wantErr)
	}

	if wantErr == nil && got.ID != want {
		t.Fatalf("Get = %q, want %q", got.ID, want)
	}

	if wantErr != nil && got.ID != "" {
		t.Fatalf("Get gave job %q with an error", got.ID)
	}
}

func TestRedactLogWithoutAnArtifactStoreIsUnsupported(t *testing.T) {
	t.Parallel()

	r := newRig(t)

	_, err := r.svc.RedactLog(t.Context(), actorOf("ada"), "job-1", redactReq("why", "a"))
	if !errors.Is(err, job.ErrUnsupported) {
		t.Errorf("RedactLog = %v, want ErrUnsupported", err)
	}
}

func TestNewServiceRefusesAPartialConfig(t *testing.T) {
	t.Parallel()

	full := func(r *rig) job.ServiceConfig {
		return job.ServiceConfig{
			Execution:     nil,
			Reviews:       nil,
			Store:         r.store,
			Units:         svcUnits{unit: r.unit, err: nil, other: nil, byID: nil},
			Planner:       r.planner,
			DeletedLimits: nil,
			Executors: []job.Executor{
				svcExecutor{kind: job.ExecutorRunner, err: nil},
			},
			Decider:       r.decider,
			Authorizer:    r.authz,
			FreshAccess:   access.WithRequestCache,
			Gates:         r.gates,
			Fences:        svcFences{err: nil},
			Denials:       r.denials,
			Freezes:       nil,
			Switches:      nil,
			SourceLimit:   job.NewSourceLimit(),
			RefProtected:  r.refProtected,
			ResolveCommit: nil, SourceFilter: nil,
			Profiles:   r.profiles,
			Now:        nil,
			NewID:      nil,
			Log:        slog.New(slog.DiscardHandler),
			Approvers:  nil,
			MaxPlanAge: 0,
			Groups:     nil,
			Principals: nil,
			Owners:     nil, GroupNames: nil,
			Artifacts:  nil,
			FreshGuard: freshstep.Guard{}, DispatchQueued: nil,
		}
	}

	tests := []struct {
		name   string
		mutate func(*job.ServiceConfig)
	}{
		{name: "no store", mutate: func(c *job.ServiceConfig) { c.Store = nil }},
		{name: "no fresh access", mutate: func(c *job.ServiceConfig) { c.FreshAccess = nil }},
		{name: "no units", mutate: func(c *job.ServiceConfig) { c.Units = nil }},
		{name: "no planner", mutate: func(c *job.ServiceConfig) { c.Planner = nil }},
		{name: "no decider", mutate: func(c *job.ServiceConfig) { c.Decider = nil }},
		{name: "no authorizer", mutate: func(c *job.ServiceConfig) { c.Authorizer = nil }},
		{name: "no gates", mutate: func(c *job.ServiceConfig) { c.Gates = nil }},
		{name: "no profile port", mutate: func(c *job.ServiceConfig) { c.Profiles = nil }},
		{name: "no fences", mutate: func(c *job.ServiceConfig) { c.Fences = nil }},
		{name: "no denial auditor", mutate: func(c *job.ServiceConfig) { c.Denials = nil }},
		{name: "no source limit", mutate: func(c *job.ServiceConfig) { c.SourceLimit = nil }},
		{name: "no logger", mutate: func(c *job.ServiceConfig) { c.Log = nil }},
		{name: "no executor", mutate: func(c *job.ServiceConfig) { c.Executors = nil }},
		{name: "a nil executor", mutate: func(c *job.ServiceConfig) { c.Executors = []job.Executor{nil} }},
		{name: "an unknown kind", mutate: func(c *job.ServiceConfig) {
			c.Executors = []job.Executor{svcExecutor{kind: "ssh", err: nil}}
		}},
		{name: "two executors of one kind", mutate: func(c *job.ServiceConfig) {
			c.Executors = []job.Executor{
				svcExecutor{kind: job.ExecutorRunner, err: nil},
				svcExecutor{kind: job.ExecutorRunner, err: nil},
			}
		}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			cfg := full(newRig(t))
			tt.mutate(&cfg)

			if _, err := job.NewService(cfg); !errors.Is(err, job.ErrInvalid) {
				t.Fatalf("NewService = %v, want ErrInvalid", err)
			}
		})
	}
}

// gateCase is one case of TestStartGateGuard.
type gateCase struct {
	name      string
	enforced  []job.EnforcedGate
	guardErr  error
	wantErr   error
	wantNamed []string
}

func gateCases() []gateCase {
	stateWrite := job.EnforcedGate{Scope: "unit/acme/opentofu/web", ID: "no-plans", Point: "state.write"}
	propose := job.EnforcedGate{Scope: "namespace/acme", ID: "review-first", Point: "change.propose"}

	return []gateCase{
		{"no gate", nil, nil, nil, nil},
		{
			"an enforced gate at state.write",
			[]job.EnforcedGate{stateWrite},
			nil, job.ErrGateEnforced,
			[]string{"no-plans", "state.write"},
		},
		{
			"an enforced gate at change.propose",
			[]job.EnforcedGate{propose},
			nil, job.ErrGateEnforced,
			[]string{"review-first", "change.propose"},
		},
		{
			"two enforced gates",
			[]job.EnforcedGate{stateWrite, propose},
			nil, job.ErrGateEnforced,
			[]string{"no-plans", "review-first"},
		},
		{"the guard cannot answer", nil, errDriver, job.ErrGateEnforced, nil},
	}
}

func TestStartGateGuard(t *testing.T) {
	t.Parallel()

	for _, tt := range gateCases() {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			r := newRig(t)
			r.gates.enforced, r.gates.err = tt.enforced, tt.guardErr

			j, err := r.svc.Start(t.Context(), actorOf("ada"), r.plan(""))
			if errors.Is(err, job.ErrCheckUnavailable) != (tt.guardErr != nil) {
				t.Fatalf("Start = %v, want unavailable only for a failed read", err)
			}

			if tt.wantErr == nil {
				if err != nil || j.ID == "" || len(r.store.creates) != 1 {
					t.Fatalf("Start = %v, creates %d; want a job", err, len(r.store.creates))
				}

				return
			}

			checkGateRefusal(t, r, err, &tt)
		})
	}
}

// TestStartWithEditsAsksTheGateFirst proves that a gate refuses an edit before
// the planner runs, because the planner calls the Git host.
func TestStartWithEditsAsksTheGateFirst(t *testing.T) {
	t.Parallel()

	r := newRig(t)
	r.gates.enforced = []job.EnforcedGate{{Scope: "installation", ID: "no-edits", Point: "state.write"}}
	r.authz.allow[string(job.ActionUnitWriteBack)+" "+r.unit.String()] = true

	req := r.plan("")
	req.Operation, req.Executor, req.Pool = job.OperationApply, job.ExecutorWriteBack, ""
	req.Location = emptyLocation()
	req.Edits = []job.FileEdit{{Path: "a.tfvars.json", Keys: map[string][]byte{"b": []byte("1")}}}

	_, err := r.svc.Start(t.Context(), actorOf("ada"), req)
	if !errors.Is(err, job.ErrGateEnforced) || r.planner.calls != 0 {
		t.Fatalf("Start = %v after %d plans, want ErrGateEnforced and no plan", err, r.planner.calls)
	}

	refused, ok := errors.AsType[*job.StartRefusalError](err)
	if !ok || refused.Action != job.ActionUnitWriteBack {
		t.Fatalf("refusal = %+v, want the action %s", refused, job.ActionUnitWriteBack)
	}
}

// TestStartWithEditsNeedsTheWriteBackActionFirst sends edits with no executor. A
// caller with a different start action learns no gate and starts no plan.
func TestStartWithEditsNeedsTheWriteBackActionFirst(t *testing.T) {
	t.Parallel()

	r := newEditRig(t)
	r.gates.enforced = []job.EnforcedGate{{Scope: "installation", ID: "no-edits", Point: "state.write"}}
	delete(r.authz.allow, string(job.ActionUnitWriteBack)+" "+r.unit.String())
	r.authz.allow[string(job.ActionUnitRunApply)+" "+r.unit.String()] = true

	req := r.edit("", "3")
	req.Executor = ""

	_, err := r.svc.Start(t.Context(), actorOf("ada"), req)

	denied, ok := errors.AsType[*job.DeniedError](err)
	if !ok || denied.Action != job.ActionUnitWriteBack || r.planner.calls != 0 {
		t.Fatalf("Start = %v after %d plans, want a denial of %s", err, r.planner.calls, job.ActionUnitWriteBack)
	}
}

// TestStartWithEditsAsksTheGateAgain saves a gate while the planner runs.
func TestStartWithEditsAsksTheGateAgain(t *testing.T) {
	t.Parallel()

	r := newEditRig(t)
	plan := r.planner.spec
	r.planner.spec = func(u identity.Object, req *job.StartRequest) job.Spec {
		r.gates.enforced = []job.EnforcedGate{{Scope: "installation", ID: "no-edits", Point: "state.write"}}

		return plan(u, req)
	}

	_, err := r.svc.Start(t.Context(), actorOf("ada"), r.edit("", "3"))
	if !errors.Is(err, job.ErrGateEnforced) || len(r.store.creates) != 0 {
		t.Fatalf("Start = %v with %d jobs, want ErrGateEnforced and no job", err, len(r.store.creates))
	}
}

// TestStartWithEditsNeedsNoPartOfAnApply proves that a write-back starts while the
// server cannot run an apply, and with a gate that only an apply meets.
func TestStartWithEditsNeedsNoPartOfAnApply(t *testing.T) {
	t.Parallel()

	r := newEditRig(t)
	r.gates.missing = job.ErrNoSource
	r.gates.enforced = []job.EnforcedGate{
		{Scope: "installation", ID: "no-applies", Point: "change.apply"},
		{Scope: "installation", ID: "no-plans", Point: "change.planned"},
	}

	if _, err := r.svc.Start(t.Context(), actorOf("ada"), r.edit("", "3")); err != nil || len(r.store.creates) != 1 {
		t.Fatalf("Start = %v with %d jobs, want one job", err, len(r.store.creates))
	}
}

// checkGateRefusal checks a start that a gate refused: the error, no job, the
// names of the gates, and no detail of the guard.
func checkGateRefusal(t *testing.T, r *rig, err error, tt *gateCase) {
	t.Helper()

	if !errors.Is(err, tt.wantErr) {
		t.Fatalf("Start = %v, want %v", err, tt.wantErr)
	}

	if len(r.store.creates) != 0 {
		t.Fatalf("Create calls = %d, want none: a covered unit starts no job", len(r.store.creates))
	}

	for _, want := range tt.wantNamed {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not name %q", err, want)
		}
	}

	if tt.guardErr != nil && strings.Contains(err.Error(), "driver") {
		t.Errorf("error %q holds the detail of the guard", err)
	}
}

func TestStartOnceGateReadFailure(t *testing.T) {
	t.Parallel()

	var logs bytes.Buffer

	r := newRig(t, func(c *job.ServiceConfig, _ *rig) { c.Log = slog.New(slog.NewTextHandler(&logs, nil)) })
	r.gates.enforced = []job.EnforcedGate{{Scope: "namespace/foreign", ID: "hidden-gate", Point: "state.write"}}
	r.gates.err = fmt.Errorf("driver-canary: %w: %w", identity.ErrDenied, errDriver)

	j, created, err := r.svc.StartOnce(t.Context(), actorOf("ada"), r.plan("client-key"))
	checkGateReadError(t, r, err)

	var empty job.Job

	if created || !reflect.DeepEqual(j, empty) || len(r.store.creates) != 0 || len(r.store.applies) != 0 {
		t.Fatal("a failed gate read returned or wrote a job")
	}

	if len(r.store.denials) != 0 || len(r.denials.entries) != 0 {
		t.Fatal("the service recorded a denial that the caller must record")
	}

	// The client reads a fixed text, so the log is the only place of the cause.
	line := logs.String()
	if strings.Count(line, "\n") != 1 || !strings.Contains(line, "level=ERROR") ||
		!strings.Contains(line, "driver-canary") {
		t.Fatalf("log = %q, want one error record with the cause", line)
	}
}

func checkGateReadError(t *testing.T, r *rig, err error) {
	t.Helper()

	if !errors.Is(err, job.ErrCheckUnavailable) || !errors.Is(err, job.ErrGateEnforced) {
		t.Fatalf("StartOnce = %v, want both a failed check and the gate refusal", err)
	}

	const want = "an enforced gate covers the unit: the gates of the unit cannot be read, so the start is refused"

	_, hasGates := errors.AsType[*job.GateError](err)
	if err.Error() != want || errors.Is(err, identity.ErrDenied) || errors.Is(err, errDriver) || hasGates {
		t.Fatalf("StartOnce exposed the cause or the partial result: %v", err)
	}

	refusal, ok := errors.AsType[*job.StartRefusalError](err)
	if !ok || refusal.Action != identity.ActionUnitRunPlan || refusal.Object != r.unit {
		t.Fatalf("StartOnce = %v, want the plan action on the requested unit", err)
	}
}

// TestStartGateGuardComesAfterTheActions proves that a caller without the
// start action learns nothing about the gates of the unit.
func TestStartGateGuardComesAfterTheActions(t *testing.T) {
	t.Parallel()

	r := newRig(t)
	r.gates.enforced = []job.EnforcedGate{{Scope: "installation", ID: "secret-gate", Point: "state.write"}}

	_, err := r.svc.Start(t.Context(), actorOf("bob"), r.plan(""))
	if !errors.Is(err, identity.ErrDenied) || errors.Is(err, job.ErrGateEnforced) {
		t.Fatalf("Start by bob = %v, want denied with no word of the gate", err)
	}

	if len(r.gates.asked) != 0 {
		t.Fatalf("the guard was asked %d times for a caller without rights", len(r.gates.asked))
	}
}

// TestStartIsAtomicAtTheFirstGate proves failure injection at the second
// transaction: the create stores awaiting-approval, so a failing Apply
// changes nothing, and a failing create leaves no job.
func TestStartIsAtomicAtTheFirstGate(t *testing.T) {
	t.Parallel()

	gated := func(_ *job.ServiceConfig, r *rig) {
		r.decider.decision = job.Decision{
			Allow: true, Reason: "", PolicyVersion: "v1",
			Gates: map[job.PhaseKind][]job.Gate{
				job.PhasePlan: {{
					Type: "", Name: "",
					Approvals:  1,
					Groups:     nil,
					GroupIDs:   nil,
					MachineIDs: nil, HumansOnly: false,
					AllowSelf:  false,
					Timeout:    0,
					BindPlan:   false,
					FreshAuth:  gate.NoFreshAuth(),
					Users:      nil,
					UserIDs:    nil,
					UnitOwners: false,
					Scope:      gate.Scope{},
				}},
			},
		}
	}

	t.Run("a failing second transaction cannot strand the job", func(t *testing.T) {
		t.Parallel()

		r := newRig(t, gated)
		r.store.applyErr = errDriver

		j, err := r.svc.Start(t.Context(), actorOf("ada"), r.plan("k"))
		if err != nil || j.State != job.StateAwaitingApproval {
			t.Fatalf("Start = state %s, error %v; want awaiting-approval though Apply fails", j.State, err)
		}

		if len(r.store.applies) != 0 {
			t.Fatalf("applies = %d, want none", len(r.store.applies))
		}
	})

	t.Run("a failing create leaves no job, and the retry stores one", func(t *testing.T) {
		t.Parallel()

		r := newRig(t, gated)
		r.store.createErrs = []error{errDriver}

		if _, err := r.svc.Start(t.Context(), actorOf("ada"), r.plan("k")); err == nil {
			t.Fatal("Start with a failing create = nil, want an error")
		}

		if len(r.store.jobs) != 0 {
			t.Fatalf("stored jobs = %d, want none after a failed create", len(r.store.jobs))
		}

		j, created, err := r.svc.StartOnce(t.Context(), actorOf("ada"), r.plan("k"))
		if err != nil || !created || j.State != job.StateAwaitingApproval {
			t.Fatalf("retry = state %s, created %v, error %v; want a new awaiting-approval job", j.State, created, err)
		}
	})
}

func TestStartRequestHash(t *testing.T) {
	t.Parallel()

	hashOf := func(t *testing.T, mutate func(*job.StartRequest, *rig)) string {
		t.Helper()

		r := newRig(t)
		req := r.plan("k")
		req.Reason = "first reason"

		if mutate != nil {
			mutate(&req, r)
		}

		j, err := r.svc.Start(t.Context(), actorOf("ada"), req)
		if err != nil {
			t.Fatalf("Start = %v", err)
		}

		return j.RequestHash
	}

	base := hashOf(t, nil)
	if !strings.HasPrefix(base, "r1:") || base != hashOf(t, nil) {
		t.Fatalf("hash = %q, want a stable r1: hash for one request", base)
	}

	tests := []struct {
		name   string
		mutate func(*job.StartRequest, *rig)
	}{
		{"another reason", func(q *job.StartRequest, _ *rig) { q.Reason = "second reason" }},
		{"another pool name", func(q *job.StartRequest, _ *rig) { q.Pool = "other" }},
		{"another location", func(q *job.StartRequest, _ *rig) { q.Location.Ref = "dev" }},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if got := hashOf(t, tt.mutate); got == base {
				t.Fatalf("hash with %s = hash of the base request", tt.name)
			}
		})
	}

	r := newRig(t)
	if j, err := r.svc.Start(t.Context(), actorOf("ada"), r.plan("")); err != nil || j.RequestHash != "" {
		t.Fatalf("Start with no key = hash %q, error %v; want no hash", j.RequestHash, err)
	}
}

// fieldCase is one case of TestStartChecksTheActionsOfThePoolAndTheLocation.
type fieldCase struct {
	name     string
	pool     string
	location job.Location
	revoke   identity.Action
	wantErr  error
}

func fieldCases() []fieldCase {
	repo := job.Location{Connection: "", Repository: "acme/infra", Ref: "main", Directory: "", Revision: ""}
	revisionOnly := job.Location{Connection: "", Repository: "", Ref: "", Directory: "", Revision: "abcdef0"}
	none := emptyLocation()
	connected := repo
	connected.Connection = "gitconn-1"
	connectionOnly := none
	connectionOnly.Connection = "gitconn-1"

	return []fieldCase{
		{"a connection with both actions", "", connected, "", nil},
		{
			"a connection without namespace:use-git-host-connection", "", connected,
			job.ActionNamespaceUseGitHostConnection, identity.ErrDenied,
		},
		{"a connection without unit:define-steps", "", connected, job.ActionUnitDefineSteps, identity.ErrDenied},
		{
			"only a connection without namespace:use-git-host-connection", "", connectionOnly,
			job.ActionNamespaceUseGitHostConnection, identity.ErrDenied,
		},
		{"no connection without its action", "", repo, job.ActionNamespaceUseGitHostConnection, nil},
		{"neither field", "", none, "", nil},
		{"a pool with the action", "ci", none, "", nil},
		{"a location with the action", "", repo, "", nil},
		{"both with both actions", "ci", repo, "", nil},
		{"a pool without namespace:manage-runners", "ci", none, job.ActionNamespaceManageRunners, identity.ErrDenied},
		{"a location without unit:define-steps", "", repo, job.ActionUnitDefineSteps, identity.ErrDenied},
		{
			"a revision-only location without unit:define-steps", "", revisionOnly, job.ActionUnitDefineSteps,
			identity.ErrDenied,
		},
		{"both without namespace:manage-runners", "ci", repo, job.ActionNamespaceManageRunners, identity.ErrDenied},
		{"both without unit:define-steps", "ci", repo, job.ActionUnitDefineSteps, identity.ErrDenied},
		{"no fields without the action of the pool", "", none, job.ActionNamespaceManageRunners, nil},
	}
}

// TestStartChecksTheActionsOfThePoolAndTheLocation proves a request that names
// a pool needs namespace:manage-runners, a request that names a code location
// needs unit:define-steps, and a request that names a connection also needs
// namespace:use-git-host-connection. The planner never runs for a caller
// without them, and no job is stored.
func TestStartChecksTheActionsOfThePoolAndTheLocation(t *testing.T) {
	t.Parallel()

	for _, tt := range fieldCases() {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			r := newRig(t)

			for key := range r.authz.allow {
				if tt.revoke != "" && strings.HasPrefix(key, string(tt.revoke)+" ") {
					delete(r.authz.allow, key)
				}
			}

			req := r.plan("")
			req.Pool, req.Location = tt.pool, tt.location

			_, err := r.svc.Start(t.Context(), actorOf("ada"), req)
			checkFieldResult(t, r, err, &tt)
		})
	}
}

// checkFieldResult checks the error, the planner calls and the stored jobs of
// a start that names a pool or a location.
func checkFieldResult(t *testing.T, r *rig, err error, tt *fieldCase) {
	t.Helper()

	if tt.wantErr == nil && err != nil || tt.wantErr != nil && !errors.Is(err, tt.wantErr) {
		t.Fatalf("Start = %v, want %v", err, tt.wantErr)
	}

	refused := tt.wantErr != nil
	if (r.planner.calls > 0) == refused {
		t.Fatalf("planner calls = %d for error %v: the planner runs only for a caller with the actions",
			r.planner.calls, tt.wantErr)
	}

	if stored := len(r.store.creates); refused == (stored == 1) {
		t.Fatalf("Create calls = %d for error %v", stored, tt.wantErr)
	}
}

// TestStartRefusesWhenThePlannerRefuses proves a refusal of the planner
// (zero pools, two pools, a unit with no code location, a connection of
// another namespace) stores no job and asks for no gate.
func TestStartRefusesWhenThePlannerRefuses(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		err  error
		want error
	}{
		{"zero pools", fmt.Errorf("%w: no pool", runner.ErrPoolRequired), runner.ErrPoolRequired},
		{"two pools", fmt.Errorf("%w: two pools", job.ErrUnsupported), job.ErrUnsupported},
		{"no code location", fmt.Errorf("%w: no location", job.ErrUnsupported), job.ErrUnsupported},
		{"a connection of another namespace", fmt.Errorf("%w: connection", identity.ErrDenied), identity.ErrDenied},
		{"a pool of another namespace", fmt.Errorf("%w: no pool", runner.ErrPoolRequired), runner.ErrPoolRequired},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			r := newRig(t)
			r.planner.err = tt.err

			_, err := r.svc.Start(t.Context(), actorOf("ada"), r.plan(""))
			if !errors.Is(err, tt.want) {
				t.Fatalf("Start = %v, want %v", err, tt.want)
			}

			if len(r.store.creates) != 0 || len(r.gates.asked) != 0 {
				t.Fatalf("creates %d, gate checks %d; want none", len(r.store.creates), len(r.gates.asked))
			}
		})
	}
}

// TestCancelRefusesAJob proves that the service refuses a cancel by a principal with
// each mark of a job token, although the rig grants the cancel, and that the job runs
// on. The person with the same grants then cancels it.
func TestCancelRefusesAJob(t *testing.T) {
	t.Parallel()

	r := newRig(t)
	r.authz.allow[string(job.ActionJobCancel)+" "+r.unit.String()] = true

	j, err := r.svc.Start(t.Context(), actorOf("ada"), r.plan(""))
	if err != nil {
		t.Fatalf("start: %v", err)
	}

	token, onlyID := actorOf("ada"), actorOf("ada")
	token.Principal.Credential, token.Principal.JobID = identity.CredentialJobToken, string(j.ID)
	onlyID.Principal.JobID = string(j.ID)

	for name, a := range map[string]job.Actor{"job token": token, "job ID only": onlyID} {
		if _, err := r.svc.Cancel(t.Context(), a, j.ID, "stop"); !errors.Is(err, job.ErrPolicyDenied) {
			t.Errorf("cancel by a %s = %v, want ErrPolicyDenied", name, err)
		}
	}

	if _, err := r.svc.Cancel(t.Context(), actorOf("ada"), j.ID, "stop"); err != nil {
		t.Fatalf("cancel by the person = %v, want nil", err)
	}
}
