package jobtest_test

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/collection"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/durable/durabletest"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/idempotency"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/job/jobtest"
	"opendustpan.org/opendustpan/pkg/manuallock"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/profile"
)

// TestMemConformance runs the suite against the reference adapter in
// memory, so that the cases of the suite run before the first SQL adapter.
func TestMemConformance(t *testing.T) {
	t.Parallel()

	jobtest.Run(t, func(t *testing.T) jobtest.Harness {
		t.Helper()

		db := newMemDB()
		return jobtest.Harness{
			Classes:  db.classes,
			Classify: db.classes.classify,
			Tokens:   nil,
			Claims:   nil,
			Outbox:   nil, KeyRecords: nil,
			Jobs:       db,
			Durable:    db.durable,
			Freezes:    db,
			Claimer:    allowApplyClaimer(t, db, db.durable, db),
			Namespaces: db,
			Domain:     db,
			WriteState: nil,
			FailAudit: func(*testing.T) {
				db.mu.Lock()
				defer db.mu.Unlock()

				db.failAudit = true
			},
			AgeJob: nil,
		}
	})
}

// memClasses is the reader of the classifications in memory.
type memClasses struct {
	ids map[string]bool
	mu  sync.Mutex
}

// IsClassified reads the classification of id.
func (c *memClasses) IsClassified(_ context.Context, id string) (bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.ids[id], nil
}

func (c *memClasses) classify(_ *testing.T, id string) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.ids[id] = true
}

// allowApplyGate accepts every apply phase: the cases of the suite do not
// check the claim gate.
type allowApplyGate struct{}

func (allowApplyGate) ApplyClaimHeld(context.Context, job.PhaseClaim) error { return nil }

// dropDenials keeps no entry: allowApplyGate denies nothing.
type dropDenials struct{}

func (dropDenials) Append(_ context.Context, _ namespace.Fence, e audit.Entry) (audit.Entry, error) {
	return e, nil
}

// allowApplyClaimer returns a claimer over the stores with allowApplyGate.
func allowApplyClaimer(
	t *testing.T, jobs job.Store, operations durable.Store, namespaces job.NamespaceReader,
) *job.DurableClaimer {
	t.Helper()

	c, err := job.NewApplyClaimer(job.ApplyClaimerConfig{
		Jobs: jobs, Operations: operations, Namespaces: namespaces, Gates: jobtest.NoGates{},
		Gate: allowApplyGate{}, Denials: dropDenials{},
	})
	if err != nil {
		t.Fatalf("claimer with the apply gate: %v", err)
	}

	return c
}

// errAuditAppend is the error of an audit append that the fault of the memory
// database makes fail.
var errAuditAppend = errors.New("forced audit failure")

// errPrincipalExists is the error of a principal with a subject that is taken.
var errPrincipalExists = errors.New("the principal exists")

// errNotInInventory is the error for a unit that the inventory does not hold.
var errNotInInventory = errors.New("the unit is not in the inventory")

// memDB is the reference adapter of job.Store, job.FreezeStore and the
// domain of the suite, in memory. One mutex stands for the transaction of
// each write. It checks every rule before it changes anything, so a write
// that fails changes nothing, its audit entries included. The durable
// operations live in the durable store in memory of package durabletest.
type memDB struct {
	mu      sync.Mutex
	durable durable.Store
	// operations is the store that durable is a handle on.
	operations *durabletest.Mem
	fences     map[namespace.Name]int64
	// nsIDs maps a namespace to its ID, which names its blob scope.
	nsIDs map[namespace.Name]namespace.ID
	// records holds the rows that the recorder adds to the jobs.
	records memRecords
	// itemKeys holds the item keys that the recorder makes in a write.
	itemKeys *memKeyIndex
	jobs     map[job.ID]*job.Job
	order    []job.ID
	keys     map[string]job.ID
	// damaged maps the ID of a job whose stored body does not decode to the
	// kind of the damage, as DamageJobBody marks it.
	damaged map[job.ID]string
	freezes map[string]*job.Freeze
	audit   map[namespace.Name][]audit.Entry
	// locks maps the String of a manual lock target to the lock.
	locks map[string]manuallock.Lock
	// failAudit makes the append of the audit entries of a create fail after
	// the write of the job, as a failed transaction does.
	failAudit bool
	// units maps a unit ID to the unit in the inventory, under its current name.
	units map[string]collection.UnitRef
	// members maps a group ID to its only member.
	members map[string]string
	classes *memClasses
	// principals maps the subject of a principal to its kind. The check of a
	// destroy approval reads the kind of the approver here.
	principals map[string]identity.Kind
	// profiles holds the live profiles of each namespace.
	profiles map[[2]string]bool
}

func newMemDB() *memDB {
	operations := durabletest.NewMem()

	return &memDB{
		mu:         sync.Mutex{},
		durable:    operations.Store(),
		operations: operations,
		fences:     map[namespace.Name]int64{},
		itemKeys:   nil,
		nsIDs:      map[namespace.Name]namespace.ID{},
		records:    newMemRecords(),
		jobs:       map[job.ID]*job.Job{},
		order:      nil,
		keys:       map[string]job.ID{},
		damaged:    map[job.ID]string{},
		freezes:    map[string]*job.Freeze{},
		profiles:   map[[2]string]bool{},
		audit:      map[namespace.Name][]audit.Entry{},
		locks:      map[string]manuallock.Lock{},
		units:      map[string]collection.UnitRef{},
		members:    map[string]string{},
		principals: map[string]identity.Kind{},
		classes:    &memClasses{mu: sync.Mutex{}, ids: map[string]bool{}},
		failAudit:  false,
	}
}

// IDOf returns the stable ID of the fixture principal.
func (m *memDB) IDOf(_ context.Context, subject string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.principals[subject]; !ok {
		return "", nil
	}
	return "prn-" + subject, nil
}

// CreatePrincipal implements jobtest.Domain.
func (m *memDB) CreatePrincipal(_ context.Context, subject string, kind identity.Kind) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if _, ok := m.principals[subject]; ok {
		return fmt.Errorf("%w: %q", errPrincipalExists, subject)
	}

	m.principals[subject] = kind

	return nil
}

// DisablePrincipal implements jobtest.Domain. The fake keeps no disabled
// row: it removes the principal, so its kind and its ID read as missing.
func (m *memDB) DisablePrincipal(_ context.Context, subject string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if _, ok := m.principals[subject]; !ok {
		return principal.ErrNotFound
	}

	delete(m.principals, subject)

	return nil
}

// CreateGroupWithMember implements jobtest.Domain. Each fixture group has one member.
func (m *memDB) CreateGroupWithMember(_ context.Context, _, subject string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if _, ok := m.principals[subject]; !ok {
		return "", principal.ErrNotFound
	}

	id := ident.NewID("grp-")
	m.members[id] = subject

	return id, nil
}

// RemoveGroupMember implements jobtest.Domain.
func (m *memDB) RemoveGroupMember(_ context.Context, groupID, subject string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if member, ok := m.members[groupID]; !ok || member != subject {
		return principal.ErrNotFound
	}

	delete(m.members, groupID)

	return nil
}

// CreateNamespace implements jobtest.Domain.
func (m *memDB) CreateNamespace(_ context.Context, name namespace.Name) (namespace.Fence, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.fences[name] = 1
	m.nsIDs[name] = namespace.NewID()

	return namespace.Fence{Namespace: name, FailoverVersion: 1}, nil
}

// CreateUnit implements jobtest.Domain.
func (m *memDB) CreateUnit(_ context.Context, fence namespace.Fence, tool, name string) (identity.Object, error) {
	o, err := identity.UnitObject(tool, fence.Namespace, name)
	if err != nil {
		return o, fmt.Errorf("unit object: %w", err)
	}

	o = o.WithUnitID(ident.NewID("unt-"))

	m.mu.Lock()
	defer m.mu.Unlock()

	m.units[o.UnitID()] = collection.UnitRef{Namespace: o.Namespace(), Tool: o.Tool(), Name: o.UnitName()}

	return o, nil
}

// RenameUnit implements jobtest.Domain. The locks of the unit follow it.
func (m *memDB) RenameUnit(
	_ context.Context, fence namespace.Fence, unit identity.Object, newName string,
) (identity.Object, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if err := m.checkFence(fence); err != nil {
		return identity.Object{}, err
	}

	old, ok := m.units[unit.UnitID()]
	if !ok {
		return identity.Object{}, fmt.Errorf("unit %s: %w", unit, job.ErrNotFound)
	}

	renamed := collection.UnitRef{Namespace: old.Namespace, Tool: old.Tool, Name: newName}

	if l, ok := m.locks[manuallock.UnitTarget(old).String()]; ok {
		delete(m.locks, manuallock.UnitTarget(old).String())

		l.Target = manuallock.UnitTarget(renamed)
		m.locks[l.Target.String()] = l
	}

	m.units[unit.UnitID()] = renamed

	o, err := identity.UnitObject(renamed.Tool, renamed.Namespace, renamed.Name)
	if err != nil {
		return identity.Object{}, fmt.Errorf("unit object: %w", err)
	}

	return o.WithUnitID(unit.UnitID()), nil
}

// RemoveUnit implements jobtest.Domain.
func (m *memDB) RemoveUnit(_ context.Context, fence namespace.Fence, unit identity.Object) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if err := m.checkFence(fence); err != nil {
		return err
	}

	delete(m.units, unit.UnitID())

	return nil
}

// PutManualLock implements jobtest.Domain.
func (m *memDB) PutManualLock(
	_ context.Context, fence namespace.Fence, target manuallock.Target, holder, reason string,
) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if err := m.checkFence(fence); err != nil {
		return err
	}

	m.locks[target.String()] = manuallock.Lock{Since: time.Now().UTC(), Target: target, Holder: holder, Reason: reason}

	return nil
}

// RemoveManualLock implements jobtest.Domain.
func (m *memDB) RemoveManualLock(_ context.Context, fence namespace.Fence, target manuallock.Target) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if err := m.checkFence(fence); err != nil {
		return err
	}

	delete(m.locks, target.String())

	return nil
}

// BumpFence implements jobtest.Domain.
func (m *memDB) BumpFence(_ context.Context, fence namespace.Fence) (namespace.Fence, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.fences[fence.Namespace]++

	return namespace.Fence{Namespace: fence.Namespace, FailoverVersion: m.fences[fence.Namespace]}, nil
}

// GetNamespace implements job.NamespaceReader: it answers the name, the ID
// and the failover version, which is all that the claimer reads.
func (m *memDB) GetNamespace(_ context.Context, name namespace.Name) (namespace.Namespace, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	return m.namespaceLocked(name)
}

// RecordStepBegin implements jobtest.Domain. It checks the claim as the SQL
// adapters do in the transaction of the write.
func (m *memDB) RecordStepBegin(ctx context.Context, pc job.PhaseClaim, r job.StepRecord) error {
	if r.Token != pc.Claim.Token {
		return fmt.Errorf("%w: the record carries token %d, the claim has token %d", job.ErrInvalid, r.Token,
			pc.Claim.Token)
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	if err := m.checkFence(pc.Fence); err != nil {
		return err
	}

	j, ok := m.lookup(pc.Job)
	if !ok || j.Spec.Unit.Namespace() != pc.Fence.Namespace {
		return job.ErrNotFound
	}

	runs := j.State == job.StateRunning || j.State == job.StateCanceling
	if !runs || j.Current != pc.Phase || pc.Phase < 0 || pc.Phase >= len(j.Phases) ||
		j.Phases[pc.Phase].Operation != string(pc.Claim.Operation) {
		return fmt.Errorf("%w: %w: job %s is %s at phase %d", job.ErrClaimLost, durable.ErrClaimLost, j.ID, j.State,
			j.Current)
	}

	if err := m.checkClaim(ctx, pc.Claim); err != nil {
		return fmt.Errorf("%w: %w", job.ErrClaimLost, err)
	}

	j.Phases[pc.Phase].Steps = append(j.Phases[pc.Phase].Steps, r)
	j.Version++

	return nil
}

// AuditEntries implements jobtest.Domain.
func (m *memDB) AuditEntries(_ context.Context, ns namespace.Name) ([]audit.Entry, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	return slices.Clone(m.audit[ns]), nil
}

// CreateWithSource stores the job alone: the fake has no source snapshots.
func (m *memDB) CreateWithSource(ctx context.Context, w *job.SourceWrite) (job.Job, bool, error) {
	loc := w.Job.Spec.Location
	if loc.Connection == "" || loc.Repository == "" || len(loc.Revision) != 40 {
		return job.Job{}, false, job.ErrInvalid
	}

	return m.Create(ctx, *w.Job, w.Dispatch, w.Fence, w.Entries)
}

// sameSpec compares two specs with no commit when the server got both from the
// ref.
func sameSpec(a, b *job.Spec) bool {
	x := *a
	if a.RevisionSource().Resolved() && b.RevisionSource().Resolved() {
		x.Location.Revision = b.Location.Revision
	}

	return reflect.DeepEqual(&x, b)
}

// Create implements job.Store.
//
//nolint:gocritic // hugeParam: the signature of job.Store takes the job by value.
func (m *memDB) Create(ctx context.Context, j job.Job, d *durable.StartRequest, fence namespace.Fence,
	e []audit.Entry,
) (job.Job, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if err := m.admit(&j, d, fence, e); err != nil {
		return job.Job{}, false, err
	}

	ns := j.Spec.Unit.Namespace()
	key := string(ns) + "/" + j.IdempotencyKey

	if first, ok := m.byKey(key, &j); ok {
		if !sameStart(first, &j) {
			return job.Job{}, false, job.ErrKeyConflict
		}

		return copyJob(first), false, nil
	}

	if err := m.checkNew(&j); err != nil {
		return job.Job{}, false, err
	}

	now := time.Now().UTC()
	stored := copyJob(&j)
	stored.NamespaceID = m.nsIDs[ns]
	stored.State, stored.Version, stored.CreatedAt, stored.UpdatedAt = job.StateQueued, 1, now, now
	stored.StateChangedAt = now

	if j.State == job.StateAwaitingApproval {
		stored.State, stored.Wait, stored.WaitsFor = job.StateAwaitingApproval, job.WaitNone, ""
	}

	if d != nil {
		if err := m.dispatchNew(ctx, &stored, d, now); err != nil {
			return job.Job{}, false, err
		}
	}

	m.jobs[stored.ID] = &stored
	m.order = append(m.order, stored.ID)

	if j.IdempotencyKey != "" {
		m.keys[key] = stored.ID
	}

	return m.appendAudit(&stored, e, key)
}

// sameStart reports whether b can be a retry of the start of a. Two jobs with one hash can
// have other steps and other evidence.
func sameStart(a, b *job.Job) bool {
	x, y := a.Spec, b.Spec
	x.Profiles = y.Profiles

	if a.RequestHash != "" {
		x, y = x.WithExecution(job.Execution{}), y.WithExecution(job.Execution{})
		x.Steps, y.Steps = nil, nil
	}

	return job.SameEditStart(a, b) || sameSpec(&x, &y) && a.RequestHash == b.RequestHash
}

// damagedBodyReason is the kind of the damage that DamageJobBody marks: the
// SQL adapters store a body that is not JSON.
const damagedBodyReason = "the body is not JSON"

// CreateProfile implements jobtest.Domain.
func (m *memDB) CreateProfile(_ context.Context, ns namespace.Name, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.profiles[[2]string{ns.String(), id}] = true

	return nil
}

// DeleteProfile implements jobtest.Domain.
func (m *memDB) DeleteProfile(_ context.Context, fence namespace.Fence, id string, _ audit.Entry) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	inUse := &profile.InUseError{
		Profile: profile.Name(id), Referrers: nil, Attached: nil, AttachedCount: 0, Jobs: map[job.ID]identity.Object{},
		JobsCount: 0, JobsUnchecked: false,
	}

	for _, jobID := range m.order {
		j := m.jobs[jobID]
		if j == nil || j.State.Terminal() || j.Spec.Unit.Namespace() != fence.Namespace ||
			!slices.Contains(profileIDs(j), id) {
			continue
		}

		inUse.JobsCount++

		if inUse.JobsCount > profile.MaxNamedJobs {
			continue
		}

		inUse.Jobs[j.ID] = j.Spec.Unit
		if m.damaged[jobID] != "" {
			inUse.Jobs[j.ID] = identity.Object{}
		}
	}

	if inUse.JobsCount > 0 {
		return inUse
	}

	delete(m.profiles, [2]string{fence.Namespace.String(), id})

	return nil
}

// profileIDs returns the ID of each profile that j reads.
func profileIDs(j *job.Job) []string {
	var out []string

	for i := range j.Spec.Profiles {
		for _, r := range j.Spec.Profiles[i].Revisions() {
			out = append(out, r.ID)
		}
	}

	return out
}

// DamageJobBody implements jobtest.Domain. It marks the job id as a row whose
// stored body does not decode, as a restore or another version of the server
// leaves one. The SQL adapters write a body that is not JSON.
func (m *memDB) DamageJobBody(_ context.Context, id job.ID) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if _, ok := m.lookup(id); !ok {
		return job.ErrNotFound
	}

	m.damaged[id] = damagedBodyReason

	return nil
}

// CutJobBody implements jobtest.Domain. It marks the job as DamageJobBody does.
func (m *memDB) CutJobBody(ctx context.Context, id job.ID) error { return m.DamageJobBody(ctx, id) }

// ReplaceInJobBody implements jobtest.Domain. The store in memory holds no text, and
// the new body has the same meaning.
func (*memDB) ReplaceInJobBody(context.Context, job.ID, string, string) error { return nil }

// SetJobUnitID implements jobtest.Domain. It replaces the unit ID of the
// stored job with no check. The store in memory has no inventory, so no case
// that reads the inventory runs on it.
func (m *memDB) SetJobUnitID(_ context.Context, id job.ID, unitID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	j, ok := m.lookup(id)
	if !ok {
		return job.ErrNotFound
	}

	j.Spec.Unit = j.Spec.Unit.WithUnitID(unitID)

	return nil
}

// SetJobStates implements jobtest.Domain. It replaces the state of each stored
// job of ns with no check.
func (m *memDB) SetJobStates(_ context.Context, ns namespace.Name, state job.State) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	for _, j := range m.jobs {
		if j.Spec.Unit.Namespace() == ns {
			j.State = state
		}
	}

	return nil
}

// SetJobOperation implements jobtest.Domain. The store in memory keeps no
// operation column and no inventory, so no case that calls it runs on it.
func (m *memDB) SetJobOperation(_ context.Context, id job.ID, _ durable.ID) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if _, ok := m.lookup(id); !ok {
		return job.ErrNotFound
	}

	return nil
}

// SetOperationClaim implements jobtest.Domain. The store in memory has no
// inventory, so no case that calls it runs on it.
func (m *memDB) SetOperationClaim(context.Context, durable.ID, string, string, time.Time) error {
	return nil
}

// Get implements job.Store.
func (m *memDB) Get(_ context.Context, id job.ID) (job.Job, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if _, ok := m.damaged[id]; ok {
		return job.Job{}, fmt.Errorf("%w: job %s", job.ErrDamaged, id)
	}

	j, ok := m.lookup(id)
	if !ok {
		return job.Job{}, job.ErrNotFound
	}

	return copyJob(j), nil
}

// JobOfKey implements job.Store.
func (m *memDB) JobOfKey(_ context.Context, ns namespace.Name, key string) (job.Job, bool, error) {
	var none job.Job

	m.mu.Lock()
	defer m.mu.Unlock()

	id, ok := m.keys[string(ns)+"/"+key]
	if key == "" || !ok {
		return none, false, nil
	}

	j, ok := m.lookup(id)
	if !ok || time.Since(j.CreatedAt) > idempotency.MinRetention {
		return none, false, nil
	}

	return copyJob(j), true, nil
}

// List implements job.Store.
func (m *memDB) List(_ context.Context, f job.Filter) (job.Page, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	var (
		out  job.Page
		read int
	)

	// After is the last row of the previous page: the page starts behind it.
	passed := f.After == ""

	for _, id := range slices.Backward(m.order) {
		if !passed {
			passed = id == f.After

			continue
		}

		j, ok := m.lookup(id)
		if !ok {
			continue
		}

		if !selects(&f, j) {
			continue
		}

		read++

		if reason, damaged := m.damaged[id]; damaged {
			out.Damaged = append(out.Damaged, job.DamagedRow{
				ID: id, UnitID: j.Spec.Unit.UnitID(), Reason: reason, State: j.State, Version: j.Version,
			})
		} else {
			out.Jobs = append(out.Jobs, copyJob(j))
		}

		if f.Limit > 0 && read == f.Limit {
			out.After = id

			break
		}
	}

	return out, nil
}

// selects reports whether the filter f selects the job j.
func selects(f *job.Filter, j *job.Job) bool {
	switch {
	case f.Namespace != "" && j.Spec.Unit.Namespace() != f.Namespace:
		return false
	case f.UnitID != "" && j.Spec.Unit.UnitID() != f.UnitID:
		return false
	case len(f.States) > 0 && !slices.Contains(f.States, j.State):
		return false
	case !f.StateChangedAfter.IsZero() && !j.StateChangedAt.After(f.StateChangedAfter):
		return false
	default:
		return f.StateChangedBefore.IsZero() || j.StateChangedAt.Before(f.StateChangedBefore)
	}
}

// Apply implements job.Store.
func (m *memDB) Apply(ctx context.Context, c job.Change, fence namespace.Fence, e []audit.Entry) (job.Job, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if err := m.checkFence(fence); err != nil {
		return job.Job{}, err
	}

	cur, ok := m.lookup(c.Job)
	if !ok || cur.Spec.Unit.Namespace() != fence.Namespace {
		return job.Job{}, job.ErrNotFound
	}

	if _, damaged := m.damaged[c.Job]; damaged {
		return job.Job{}, fmt.Errorf("%w: job %s", job.ErrDamaged, c.Job)
	}

	if err := m.checkEntries(fence, e); err != nil {
		return job.Job{}, err
	}

	if err := c.ValidateEnd(); err != nil {
		return job.Job{}, err
	}

	if err := c.ValidateClaim(); err != nil {
		return job.Job{}, err
	}

	if cur.Version != c.Version {
		return job.Job{}, job.ErrConflict
	}

	if _, err := cur.Next(c.Event); err != nil {
		return job.Job{}, err
	}

	next := copyJob(cur)
	now := time.Now().UTC()

	if err := m.applyIn(ctx, cur, &next, &c, now); err != nil {
		return job.Job{}, err
	}

	m.jobs[next.ID] = &next
	m.audit[next.Spec.Unit.Namespace()] = append(m.audit[next.Spec.Unit.Namespace()], e...)

	return copyJob(&next), nil
}

// GetDamaged implements job.Store.
func (m *memDB) GetDamaged(_ context.Context, id job.ID) (job.DamagedRow, namespace.Name, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	cur, ok := m.lookup(id)
	if !ok {
		return job.DamagedRow{ID: "", UnitID: "", Reason: "", State: "", Version: 0}, "", job.ErrNotFound
	}

	reason, damaged := m.damaged[id]
	if !damaged {
		return job.DamagedRow{ID: "", UnitID: "", Reason: "", State: "", Version: 0}, "",
			fmt.Errorf("%w: job %s is not damaged", job.ErrInvalid, id)
	}

	return job.DamagedRow{
		ID: id, UnitID: cur.Spec.Unit.UnitID(), Reason: reason, State: cur.State, Version: cur.Version,
	}, cur.Spec.Unit.Namespace(), nil
}

// CancelDamaged implements job.Store. It reads no body: a row that a reader
// cannot decode can still be canceled by its ID.
func (m *memDB) CancelDamaged(_ context.Context, id job.ID, fence namespace.Fence, e []audit.Entry,
) (job.DamagedCancel, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if err := m.checkFence(fence); err != nil {
		return job.DamagedCancel{}, err
	}

	cur, ok := m.lookup(id)
	if !ok || cur.Spec.Unit.Namespace() != fence.Namespace {
		return job.DamagedCancel{}, job.ErrNotFound
	}

	// A cancel through this path does not stop the durable operation of
	// the job, so it is only for a row that no other path can read.
	// Defense in depth: the caller checks that Get gives ErrDamaged;
	// this check stays so that a new caller cannot cancel a readable
	// job here.
	if _, damaged := m.damaged[id]; !damaged {
		return job.DamagedCancel{}, fmt.Errorf("%w: job %s is not damaged", job.ErrInvalid, id)
	}

	if cur.State.Terminal() {
		return job.DamagedCancel{}, fmt.Errorf("%w: job %s is %s", job.ErrFinished, id, cur.State)
	}

	if err := checkNamespace(fence.Namespace, fence, e); err != nil {
		return job.DamagedCancel{}, err
	}

	next := copyJob(cur)
	now := time.Now().UTC()
	next.State, next.Wait, next.WaitsFor, next.Version = job.StateFailed, job.WaitNone, "", cur.Version+1
	next.UpdatedAt, next.StateChangedAt = now, now

	m.jobs[id] = &next
	m.audit[next.Spec.Unit.Namespace()] = append(m.audit[next.Spec.Unit.Namespace()], e...)

	return job.DamagedCancel{Version: next.Version, CreatedAt: next.CreatedAt, ChangedAt: now}, nil
}

// settle sets the state, the version, the wait reason and the reason of next
// after the event of c moved the job from the version prev to state to.
func settle(next *job.Job, to job.State, c *job.Change, prev int64, now time.Time) {
	from := next.State
	next.State, next.Version, next.UpdatedAt = to, prev+1, now

	next.Wait, next.WaitsFor = job.WaitNone, ""
	if to == job.StateQueued || to == job.StateDispatched && (c.Event == job.EventRelease || c.Event == job.EventHeld) {
		next.Wait = c.Wait
	}

	if job.SetsReason(from, to, c.Event) || c.SetsReason(to, next.Phases, next.Current) && from != job.StateCanceling {
		next.Reason = c.Reason
	}
}

// SetVerification implements job.Store.
func (m *memDB) SetVerification(_ context.Context, id job.ID, r job.VerificationResult, fence namespace.Fence,
	e []audit.Entry,
) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if err := m.checkFence(fence); err != nil {
		return err
	}

	j, ok := m.lookup(id)
	if !ok || j.Spec.Unit.Namespace() != fence.Namespace {
		return job.ErrNotFound
	}

	next := copyJob(j)

	changed, err := job.SetVerificationRecord(&next, r)
	if err != nil {
		return fmt.Errorf("set verification: %w", err)
	}

	if !changed {
		return nil
	}

	next.Version++
	m.jobs[id] = &next
	m.audit[next.Spec.Unit.Namespace()] = append(m.audit[next.Spec.Unit.Namespace()], e...)

	return nil
}

// SetCleanup implements job.Store.
func (m *memDB) SetCleanup(_ context.Context, id job.ID, c job.Cleanup, fence namespace.Fence,
	e []audit.Entry,
) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if err := m.checkFence(fence); err != nil {
		return err
	}

	j, ok := m.lookup(id)
	if !ok || j.Spec.Unit.Namespace() != fence.Namespace {
		return job.ErrNotFound
	}

	if err := checkNamespace(fence.Namespace, fence, e); err != nil {
		return err
	}

	next := copyJob(j)

	changed, err := job.SetCleanupRecord(&next, c, time.Now().UTC())
	if err != nil {
		return fmt.Errorf("set cleanup: %w", err)
	}

	if !changed {
		return nil
	}

	next.Version++
	m.jobs[id] = &next
	m.audit[next.Spec.Unit.Namespace()] = append(m.audit[next.Spec.Unit.Namespace()], e...)

	return nil
}

// Orphans implements job.Store.
func (m *memDB) Orphans(ctx context.Context, limit int) ([]job.Orphan, []job.DamagedRow, error) {
	if limit <= 0 {
		return nil, nil, nil
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	var (
		out     []job.Orphan
		damaged []job.DamagedRow
	)

	for _, id := range m.order {
		j, ok := m.lookup(id)
		if !ok || !j.State.HoldsUnit() || j.Current >= len(j.Phases) {
			continue
		}

		end, err := m.endedOperation(ctx, j)
		if err != nil {
			return nil, nil, err
		}

		if !end.ended {
			continue
		}

		if reason, isDamaged := m.damaged[id]; isDamaged {
			damaged = append(damaged, job.DamagedRow{
				ID: id, UnitID: j.Spec.Unit.UnitID(), Reason: reason, State: j.State, Version: j.Version,
			})
		} else {
			out = append(out, job.Orphan{Job: copyJob(j), Missing: end.missing})
		}

		if len(out)+len(damaged) == limit {
			break
		}
	}

	return out, damaged, nil
}

// CreateFreeze implements job.FreezeStore. The mutex is the namespace row
// lock of the SQL adapters: the active check and the insert run under one
// lock, as they run in the transaction of a create, so a dispatch and a
// create have one serial order.
func (m *memDB) CreateFreeze(_ context.Context, f job.Freeze, fence namespace.Fence, e audit.Entry) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if err := m.checkFence(fence); err != nil {
		return err
	}

	if err := f.Validate(); err != nil {
		return err
	}

	if id, active := m.activeFreeze(f.Namespace, time.Now()); active {
		return fmt.Errorf("%w: freeze %s is active", job.ErrFreezeActive, id)
	}

	m.freezes[f.ID] = &f
	m.audit[f.Namespace] = append(m.audit[f.Namespace], e)

	return nil
}

// DenyStart implements job.StartDenier.
func (m *memDB) DenyStart(_ context.Context, fence namespace.Fence, e audit.Entry) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if err := m.checkFence(fence); err != nil {
		return err
	}

	if e.Outcome != audit.OutcomeDenied {
		return fmt.Errorf("%w: the entry of a denied start has the outcome denied", job.ErrInvalid)
	}

	if err := e.Validate(); err != nil {
		return fmt.Errorf("%w: %w", job.ErrInvalid, err)
	}

	if e.Namespace != fence.Namespace {
		return fmt.Errorf("%w: the entry names another namespace than the fence", job.ErrInvalid)
	}

	m.audit[fence.Namespace] = append(m.audit[fence.Namespace], e)

	return nil
}

// EndFreeze implements job.FreezeStore.
func (m *memDB) EndFreeze(_ context.Context, id, by string, fence namespace.Fence, e audit.Entry) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if err := m.checkFence(fence); err != nil {
		return err
	}

	f, ok := m.freezes[id]
	if !ok {
		return job.ErrNotFound
	}

	now := time.Now()
	if !f.ActiveAt(now) && !f.EndsAt.IsZero() {
		return job.ErrFinished
	}

	f.EndsAt, f.EndedBy = now, by
	m.audit[f.Namespace] = append(m.audit[f.Namespace], e)

	return nil
}

// ListFreezes implements job.FreezeStore.
func (m *memDB) ListFreezes(
	_ context.Context, ns namespace.Name, since time.Time, page job.FreezePage,
) ([]job.Freeze, error) {
	if err := page.Validate(); err != nil {
		return nil, err
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	var out []job.Freeze

	for _, f := range m.freezes {
		if f.Namespace == ns && (f.EndsAt.IsZero() || f.EndsAt.After(since)) {
			out = append(out, *f)
		}
	}

	slices.SortFunc(out, func(a, b job.Freeze) int {
		return cmp.Or(cmp.Compare(a.StartsAt.UnixMilli(), b.StartsAt.UnixMilli()), cmp.Compare(a.ID, b.ID))
	})

	if page.After.ID != "" {
		after := page.After
		out = slices.DeleteFunc(out, func(f job.Freeze) bool {
			return cmp.Or(cmp.Compare(f.StartsAt.UnixMilli(), after.StartsAt.UnixMilli()),
				cmp.Compare(f.ID, after.ID)) <= 0
		})
	}

	return out[:min(len(out), page.Limit)], nil
}

func (m *memDB) RequireDefaults(
	_ context.Context,
	q *job.Job,
	defaults []job.Gate,
	f namespace.Fence,
	e audit.Entry,
) error {
	if !defaultEntryOf(q, &e) {
		return job.ErrInvalid
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.checkFence(f); err != nil {
		return err
	}
	cur, ok := m.lookup(q.ID)
	if !ok || cur.Spec.Unit.Namespace() != f.Namespace {
		return job.ErrNotFound
	}
	if staleQueued(cur, q) {
		return job.ErrConflict
	}
	gates, changed, err := job.QueuedDefaults(cur, defaults)
	if err != nil || !changed {
		return job.ErrInvalid
	}
	if m.failAudit {
		return errAuditAppend
	}
	cur.Phases[cur.Current].Gates = gates
	cur.State = job.StateAwaitingApproval
	cur.Reason = job.ReasonApprovalDefault
	cur.Wait, cur.WaitsFor = job.WaitNone, ""
	cur.Version++
	cur.UpdatedAt = cur.UpdatedAt.Add(time.Millisecond)
	cur.StateChangedAt = cur.UpdatedAt
	m.audit[f.Namespace] = append(m.audit[f.Namespace], e)
	return nil
}

func (m *memDB) Hold(
	_ context.Context, q *job.Job, h job.WaitHold, f namespace.Fence, e audit.Entry,
) error {
	if h.Validate() != nil {
		return job.ErrInvalid
	}

	return m.editQueued(q, f, e, func(cur *job.Job) (bool, error) {
		cur.Wait, cur.WaitsFor = h.Reason, h.For

		return true, nil
	})
}

// HoldPlan implements the plan decision store of the suite.
func (m *memDB) HoldPlan(_ context.Context, q *job.Job, h job.PlanHolder, f namespace.Fence, e audit.Entry) error {
	if !h.Valid() {
		return job.ErrInvalid
	}

	return m.editQueued(q, f, e, func(cur *job.Job) (bool, error) {
		if err := m.checkStoredPlan(cur); err != nil {
			return false, err
		}

		return cur.HoldPlan(h), nil
	})
}

// DecidePlan implements the plan decision store of the suite.
func (m *memDB) DecidePlan(
	_ context.Context, q *job.Job, d job.PlanDecision, f namespace.Fence, e audit.Entry,
) error {
	want := audit.OutcomeSuccess
	if d.Result != gate.ResultAllow {
		want = audit.OutcomeDenied
	}

	if e.Outcome != want {
		return job.ErrInvalid
	}

	e.Outcome = audit.OutcomeDenied

	return m.editQueued(q, f, e, func(cur *job.Job) (bool, error) {
		if err := job.QueuedPlanDecision(cur, &d); err != nil {
			return false, err
		}

		if err := m.checkStoredPlan(cur); err != nil {
			return false, err
		}

		d.At = time.Now().UTC()
		cur.Phases[cur.Current].Decision = &d
		cur.Wait, cur.WaitsFor = d.Wait(), ""

		return true, nil
	}, want)
}

// StartPlan implements the plan decision store of the suite.
func (m *memDB) StartPlan(
	_ context.Context, q *job.Job, start job.PlanStart, f namespace.Fence, e audit.Entry,
) error {
	if start.Subject == "" || start.PrincipalID == "" || start.Subject != e.Subject ||
		e.Outcome != audit.OutcomeSuccess {
		return job.ErrInvalid
	}

	e.Outcome = audit.OutcomeDenied

	return m.editQueued(q, f, e, func(cur *job.Job) (bool, error) {
		if err := job.QueuedPlanStart(cur, start.Decision); err != nil {
			return false, err
		}

		if err := m.checkStoredPlan(cur); err != nil {
			return false, err
		}

		start.At = time.Now().UTC()
		d := *cur.Phases[cur.Current].Decision
		d.Start = &start
		cur.Phases[cur.Current].Decision = &d
		cur.Wait, cur.WaitsFor = job.WaitNone, ""

		return true, nil
	}, audit.OutcomeSuccess)
}

// checkStoredPlan checks the unit and the plan of j before a write of the plan
// decision or of its wait. The caller holds m.mu.
func (m *memDB) checkStoredPlan(j *job.Job) error {
	if !job.NeedsPlanDecision(j) {
		return job.ErrInvalid
	}

	if _, ok := m.units[j.Spec.Unit.UnitID()]; !ok {
		return job.ErrUnitGone
	}

	if err := job.CheckPlan(j.Phases[j.Current-1].Plan, nil, "", time.Time{}); err != nil {
		return fmt.Errorf("check the stored plan: %w", err)
	}

	return nil
}

// lookupQueued returns the stored job of the queued copy q. The caller holds m.mu.
func (m *memDB) lookupQueued(q *job.Job, ns namespace.Name) (*job.Job, error) {
	cur, ok := m.lookup(q.ID)
	if !ok || cur.Spec.Unit.Namespace() != ns {
		return nil, job.ErrNotFound
	}

	if staleQueued(cur, q) || cur.Spec.Operation != q.Spec.Operation || cur.State != job.StateQueued {
		return nil, job.ErrConflict
	}

	return cur, nil
}

// editQueued makes the change edit of the queued job q and appends e. A value of
// outcome replaces the outcome of the entry that it stores.
func (m *memDB) editQueued(
	q *job.Job, f namespace.Fence, e audit.Entry, edit func(*job.Job) (bool, error), outcome ...audit.Outcome,
) error {
	if !holdEntryOf(q, &e) {
		return job.ErrInvalid
	}
	if err := checkNamespace(f.Namespace, f, []audit.Entry{e}); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.checkFence(f); err != nil {
		return err
	}
	cur, err := m.lookupQueued(q, f.Namespace)
	if err != nil {
		return err
	}
	if m.failAudit {
		return errAuditAppend
	}
	if write, err := edit(cur); err != nil || !write {
		return err
	}
	for _, o := range outcome {
		e.Outcome = o
	}
	cur.Version++
	cur.UpdatedAt = cur.UpdatedAt.Add(time.Millisecond)
	m.audit[f.Namespace] = append(m.audit[f.Namespace], e)
	return nil
}

// checkNew checks the profiles of a new job and the limits of open jobs.
func (m *memDB) checkNew(j *job.Job) error {
	ns := j.Spec.Unit.Namespace()

	for _, id := range profileIDs(j) {
		if !m.profiles[[2]string{ns.String(), id}] {
			return fmt.Errorf("%w: %s", profile.ErrNotFound, id)
		}
	}

	if err := job.CheckUnitOpen(j.Spec.Unit.UnitID(), m.open(ns, j.Spec.Unit.UnitID())); err != nil {
		return err
	}

	return job.CheckNamespaceOpen(ns, m.open(ns, ""))
}

// operationEnd is what Orphans reads of the durable operation of the current
// phase of a job: whether it has ended, and whether the durable store does not
// hold it.
type operationEnd struct {
	ended   bool
	missing bool
}

// activeFreeze returns the ID of the freeze of ns that is active at now, and
// false when no freeze of ns is active. The caller holds m.mu.
func (m *memDB) activeFreeze(ns namespace.Name, now time.Time) (string, bool) {
	for _, f := range m.freezes {
		if f.Namespace == ns && f.ActiveAt(now) {
			return f.ID, true
		}
	}

	return "", false
}

// endedOperation returns the end of the durable operation of the current phase
// of j.
func (m *memDB) endedOperation(ctx context.Context, j *job.Job) (operationEnd, error) {
	op, err := m.durable.Get(ctx, durable.ID(j.Phases[j.Current].Operation))
	if errors.Is(err, durable.ErrNotFound) {
		// The operation of a job that a restore of the control tables left
		// out is a missing orphan.
		return operationEnd{ended: true, missing: true}, nil
	}

	if err != nil {
		return operationEnd{ended: false, missing: false}, fmt.Errorf("get operation: %w", err)
	}

	return operationEnd{ended: op.State.Terminal(), missing: false}, nil
}

// namespaceLocked returns the namespace name. The caller holds m.mu.
func (m *memDB) namespaceLocked(name namespace.Name) (namespace.Namespace, error) {
	v, ok := m.fences[name]
	if !ok {
		return namespace.Namespace{}, namespace.ErrNotFound
	}

	return namespace.Namespace{
		ID: m.nsIDs[name], CreatedAt: time.Time{}, Name: name, PrimaryInstallation: "", FailoverVersion: v,
		Overrides: namespace.Overrides{Forced: false, Unlocked: false},
	}, nil
}

// lookup returns the job id, and false when the store does not know it.
func (m *memDB) lookup(id job.ID) (*job.Job, bool) {
	j, ok := m.jobs[id]
	if !ok || j == nil {
		return nil, false
	}

	return j, true
}

// admit returns the error of a create that the store refuses before it looks
// at the key: a stale fence, entries of another namespace, an entry that
// fails validation, a unit ID that names no live unit of the namespace of the
// fence, and a first state other than queued, or awaiting-approval with no
// dispatch.
func (m *memDB) admit(j *job.Job, d *durable.StartRequest, fence namespace.Fence, e []audit.Entry) error {
	if err := job.CheckProfilePins(j.Spec.Unit, j.Spec.Profiles); err != nil {
		return fmt.Errorf("create job %s: %w", j.ID, err)
	}

	if err := m.checkFence(fence); err != nil {
		return err
	}

	if err := checkNamespace(j.Spec.Unit.Namespace(), fence, e); err != nil {
		return err
	}

	for i := range e {
		if err := e[i].Validate(); err != nil {
			return fmt.Errorf("audit entry %d: %w", i, err)
		}
	}

	// The unit ID must name a live unit of the namespace of the fence.
	// Defense in depth: this check is independent of the store layer (the
	// unit read of createIn in the SQL stores), of checkNamespace above,
	// which compares only the namespace name of the reference, and of the
	// service, which checks the unit when it plans the job. It stays so that
	// a create with a unit ID of another namespace fails in this double even
	// when each of those checks is skipped.
	ref, live := m.units[j.Spec.Unit.UnitID()]
	if !live || ref.Namespace != fence.Namespace {
		return fmt.Errorf("the unit of the job is not a live unit of the namespace of the fence: %w: %w",
			job.ErrInvalid, job.ErrUnitOutsideFence)
	}

	queued := j.State == job.StateQueued
	waits := j.State == job.StateAwaitingApproval && d == nil

	if !queued && !waits {
		return job.ErrInvalid
	}

	return m.checkCreateNoneKind(j)
}

// byKey returns the job that the idempotency key of j already names, as
// key, and false when j has no key or the key names no job.
func (m *memDB) byKey(key string, j *job.Job) (*job.Job, bool) {
	if j.IdempotencyKey == "" {
		return nil, false
	}

	id, ok := m.keys[key]
	if !ok {
		return nil, false
	}

	return m.lookup(id)
}

// checkFence returns namespace.ErrFenced when f is stale.
func (m *memDB) checkFence(f namespace.Fence) error {
	if v, ok := m.fences[f.Namespace]; !ok || v != f.FailoverVersion {
		return namespace.ErrFenced
	}

	return nil
}

// open counts the jobs that are not terminal, of the unit unitID, or of the
// namespace ns when unitID is empty.
func (m *memDB) open(ns namespace.Name, unitID string) int {
	n := 0

	for _, j := range m.jobs {
		if j.State.Terminal() || j.Spec.Unit.Namespace() != ns {
			continue
		}

		if unitID == "" || j.Spec.Unit.UnitID() == unitID {
			n++
		}
	}

	return n
}

// checkDispatch checks the rules of the dispatch of the current phase of j
// at now: the unit index, the freeze and the plans.
func (m *memDB) checkDispatch(j *job.Job, notBefore, now time.Time) error {
	if j.Current >= len(j.Phases) {
		return nil
	}

	// The manual lock stops the dispatch of every phase, and no break-glass
	// passes it.
	if err := m.checkManualLock(j); err != nil {
		return err
	}

	if !j.Phases[j.Current].Kind.Changes() {
		return nil
	}

	if err := m.checkUnit(j); err != nil {
		return err
	}

	if err := m.checkFreeze(j, now); err != nil {
		return err
	}

	return m.checkPlans(j, notBefore)
}

// checkManualLock returns ErrLocked when a manual lock covers the unit of j: the
// lock of the unit, else the lock of its namespace. It finds the unit by its
// ID, as the transaction of a dispatch does, and fails closed for a unit that
// is not in the inventory.
func (m *memDB) checkManualLock(j *job.Job) error {
	unit := j.Spec.Unit

	ref, ok := m.units[unit.UnitID()]
	if !ok || ref.Namespace != unit.Namespace() {
		return fmt.Errorf("check the manual locks of unit %s: %w: %w", unit, job.ErrUnitGone, errNotInInventory)
	}

	for _, t := range []manuallock.Target{manuallock.UnitTarget(ref), manuallock.NamespaceTarget(unit.Namespace())} {
		if l, ok := m.locks[t.String()]; ok {
			return fmt.Errorf(
				"%w: %w",
				job.ErrLocked,
				&manuallock.LockedError{
					Lock: l,
					Unit: collection.UnitRef{Namespace: unit.Namespace(), Tool: unit.Tool(), Name: unit.UnitName()},
					Noun: "unit",
					Name: unit.String(),
				},
			)
		}
	}

	return nil
}

// checkUnit stands for the partial unique index on the unit of the jobs
// that hold it.
func (m *memDB) checkUnit(j *job.Job) error {
	for _, other := range m.jobs {
		if other.ID != j.ID && other.Spec.Unit.UnitID() == j.Spec.Unit.UnitID() && holds(other) {
			return &job.BusyError{Holder: other.ID, Unit: j.Spec.Unit}
		}
	}

	return nil
}

// checkFreeze returns ErrFrozen when a freeze of the namespace of j is
// active at now and j has no break-glass that names that freeze.
func (m *memDB) checkFreeze(j *job.Job, now time.Time) error {
	for _, f := range m.freezes {
		if f.Namespace != j.Spec.Unit.Namespace() || !f.ActiveAt(now) {
			continue
		}

		if j.BreakGlass != nil && j.BreakGlass.Freeze == f.ID {
			return nil
		}

		return &job.FrozenError{Freeze: f.ID}
	}

	return nil
}

// checkPlans checks the plans of the plan phase before the current phase
// of j, and the binding of each approval of the current phase.
func (m *memDB) checkPlans(j *job.Job, notBefore time.Time) error {
	if j.Current == 0 || j.Phases[j.Current-1].Kind != job.PhasePlan {
		return nil
	}

	plan := j.Phases[j.Current-1].Plan
	current := ""
	bindings := []*job.PlanBinding{nil}

	approvals := j.Phases[j.Current].Approvals
	for i := range approvals {
		if approvals[i].Plan != nil {
			bindings = append(bindings, approvals[i].Plan)
		}
	}

	for _, b := range bindings {
		if err := job.CheckPlan(plan, b, current, notBefore); err != nil {
			return fmt.Errorf("dispatch of phase %d: %w", j.Current, err)
		}
	}

	if err := job.CheckPlanDecision(j); err != nil {
		return fmt.Errorf("dispatch of phase %d: %w", j.Current, err)
	}

	return nil
}

// startOp starts the operation of req and returns its ID.
func (m *memDB) startOp(ctx context.Context, req *durable.StartRequest) (string, error) {
	op, _, err := m.durable.Start(ctx, *req)
	if err != nil {
		return "", fmt.Errorf("start %s: %w", req.Kind, err)
	}

	if !job.AssignmentMatches(op.Version, req.Version) {
		return "", durable.ErrKeyConflict
	}

	return string(op.ID), nil
}

// startPhaseOp starts the operation of the current phase of j with the
// required labels of the spec of j, whatever labels req holds.
func (m *memDB) startPhaseOp(ctx context.Context, j *job.Job, req *durable.StartRequest) (string, error) {
	start := req.WithLabels(j.Spec.RequiredLabels())
	version, err := j.Spec.AssignmentVersion(j.Phases[j.Current].Kind)
	if err != nil {
		return "", err
	}

	start.Version = max(start.Version, version)
	if !job.AssignmentMatches(start.Version, version) {
		return "", job.ErrInvalid
	}

	op, err := m.startOp(ctx, &start)
	if err != nil {
		return "", err
	}

	p := &j.Phases[j.Current]
	last := int64(-1)

	switch {
	case p.Kind.Changes() && p.Claims > 0 && !j.CanRunHeldAgain():
		return "", fmt.Errorf("%w: the phase %s had a claim, and it was not held", job.ErrInvalid, p.Kind)
	case p.Kind.Changes():
		last = p.HeldToken
	case p.Claims == 0:
		return op, nil
	default:
	}

	p.HeldToken = 0

	return op, m.operations.Restart(durable.ID(op), last)
}

// followUp starts the follow-up operation of kind k of the job j.
func (m *memDB) followUp(ctx context.Context, j *job.Job, k durable.Kind) error {
	key := job.FollowUpKey(j.ID, k)

	switch k {
	case job.KindAbandon:
		key = job.AbandonKey(j.ID, j.StateChangedAt)
	case job.KindVerify:
		key = job.VerifyKey(j.ID, j.StateChangedAt)
	default:
	}

	_, err := m.startOp(ctx, &durable.StartRequest{Key: key, Kind: k, Version: 1, Input: nil})

	return err
}

// countWait adds 1 to Phase.Waits when the end of c has a delay, as the store
// does.
func countWait(next *job.Job, c *job.Change) {
	if c.End != nil && c.Event == job.EventRelease && c.End.Delay > 0 {
		next.Phases[next.Current].Waits++
	}
}

// change makes the fields of c on next, and checks the rules of its event.
// It keeps nothing on an error.
// countRefusal adds the refusal to Phase.Refusals when the end of c asks for it, as the
// SQL adapters do. Only a release or a failed phase takes it.
func countRefusal(next *job.Job, c *job.Change, now time.Time) error {
	if c.End == nil || c.End.Refusal == "" {
		return nil
	}

	if c.Event != job.EventRelease && c.Event != job.EventPhaseFailed || next.Current >= len(next.Phases) {
		return fmt.Errorf("%w: event %s cannot count a refusal", job.ErrInvalid, c.Event)
	}

	p := &next.Phases[next.Current]
	p.Refusals = c.End.Refuse(p.Refusals, now)

	return nil
}

// dispatchNew dispatches the first phase of a new job, with the checks of the
// event of a dispatch.
func (m *memDB) dispatchNew(ctx context.Context, j *job.Job, d *durable.StartRequest, now time.Time) error {
	if err := checkGates(j, job.EventDispatch); err != nil {
		return err
	}

	if err := m.checkDispatch(j, time.Time{}, now); err != nil {
		return err
	}

	op, err := m.startPhaseOp(ctx, j, d)
	if err != nil {
		return err
	}

	j.State = job.StateDispatched
	j.Phases[j.Current].Operation = op

	return nil
}

// checkGates refuses an event that passes gates that are not open, as the real
// store does. The fake reads no setting, so it counts with freshAuthEnabled off.
func checkGates(j *job.Job, ev job.Event) error {
	if ev != job.EventApproved && ev != job.EventDispatch || j.Current >= len(j.Phases) {
		return nil
	}

	p := &j.Phases[j.Current]
	policy := gate.ApproverPolicy{Production: false, IsDev: nil}
	s := job.GatesStatus(p.Gates, p.Approvals, j.StartedBy, policy, false)
	if s != job.GateOpen {
		return fmt.Errorf("%w: the gates are %s", job.ErrTransition, s)
	}

	return nil
}

// change makes the fields of c on next, and checks the rules of its event.
// It keeps nothing on an error.
func (m *memDB) change(ctx context.Context, next *job.Job, c *job.Change, now time.Time) error {
	// The kind of the approver comes from its principal row. A missing row gives
	// the zero kind, which is no kind of a principal, so the check refuses it.
	var kind identity.Kind
	if c.Approval != nil {
		kind = m.principals[c.Approval.Subject]
	}

	err := errors.Join(checkDestroyProof(next, c.Approval, kind, now), checkApprover(next, c.Approval, kind))
	if err != nil {
		return err
	}

	countWait(next, c)

	if err := countRefusal(next, c, now); err != nil {
		return err
	}

	if err := job.RecordNoPush(next, c, now); err != nil {
		return fmt.Errorf("record a push with no commit: %w", err)
	}

	addApproval(next, c)

	if err := checkGates(next, c.Event); err != nil {
		return err
	}

	if c.Event == job.EventDispatch {
		return m.dispatch(ctx, next, c, now)
	}

	if c.Event == job.EventClaim {
		if err := m.checkClaimPhase(next, now); err != nil {
			return err
		}
	}

	if f, ok := changes[c.Event]; ok {
		return f(next, c, now)
	}

	return nil
}

// addApproval appends the approval of c to the current phase of next.
func addApproval(next *job.Job, c *job.Change) {
	if c.Approval != nil && next.Current < len(next.Phases) {
		next.Phases[next.Current].Approvals = append(next.Phases[next.Current].Approvals, c.Approval.Clone())
	}
}

// checkClaimPhase checks the claim of the current phase of next.
func (m *memDB) checkClaimPhase(next *job.Job, now time.Time) error {
	if next.Current >= len(next.Phases) {
		return nil
	}

	return m.checkPhaseClaim(next, now)
}

// checkPhaseClaim checks the manual lock and the freeze for a claim of a phase that
// changes, as the SQL adapters do. It clears the state version of a plan phase.
func (m *memDB) checkPhaseClaim(next *job.Job, now time.Time) error {
	p := &next.Phases[next.Current]
	if p.Kind == job.PhasePlan {
		p.StateVersion = ""
		p.Plan = nil
	}

	if !p.Kind.Changes() || p.Kind == job.PhaseDeliver && next.CurrentPhaseChangeBegan() {
		return nil
	}

	if err := m.checkManualLock(next); err != nil {
		return err
	}

	return m.checkFreeze(next, now)
}

// checkDestroyProof checks the approval of a destroy. kind is the kind of the
// approver, or the zero kind when its principal row is missing.
func checkDestroyProof(j *job.Job, ap *job.Approval, kind identity.Kind, now time.Time) error {
	if err := checkRejection(j, ap, kind); err != nil {
		return err
	}
	if ap == nil || (j.Spec.Operation != job.OperationDestroy && ap.Gate != job.GateConfirmation) ||
		ap.Verdict == job.VerdictReject {
		return nil
	}

	if ap.Agent != "" || kind != identity.KindPerson {
		return job.ErrAuthStale
	}
	if ap.Auth == job.ConfirmAuthNone && ap.Gate != job.GateConfirmation {
		return checkNoneProof(ap, kind)
	}

	// Defense in depth: the handler and service check the verdict too.
	// Keep this check so that a direct store caller cannot skip it.
	return checkSignature(j, ap, now)
}

// checkApprover refuses an approval by a principal that is neither a person in
// a session nor a machine that each named gate accepts, as the real store does.
func checkApprover(j *job.Job, ap *job.Approval, kind identity.Kind) error {
	if ap == nil || ap.Verdict != job.VerdictApprove || ap.Gate == job.GateConfirmation {
		return nil
	}

	machinesOnly := slices.ContainsFunc(j.Phases[j.Current].Gates, func(g job.Gate) bool {
		return g.MachinesOnly() && slices.Contains(ap.For, g.Name)
	})
	if ap.Credential == identity.CredentialSession && ap.MachineID == "" &&
		kind == identity.KindPerson && !machinesOnly {
		return nil
	}

	if machineNamed(j, ap, kind) {
		return nil
	}

	return job.ErrApproverCredential
}

// machineNamed reports whether an access token belongs to a person or
// service other than the starter and each named gate accepts the machine.
func machineNamed(j *job.Job, ap *job.Approval, kind identity.Kind) bool {
	if (kind != identity.KindService && kind != identity.KindPerson) || ap.Agent != "" || ap.Subject == j.StartedBy {
		return false
	}

	if !ap.Machine() || ap.MachineID != "prn-"+ap.Subject || len(ap.For) == 0 {
		return false
	}

	p := &j.Phases[j.Current]

	return !slices.ContainsFunc(ap.For, func(name string) bool {
		return !slices.ContainsFunc(p.Gates, func(g job.Gate) bool {
			return g.Name == name && g.AcceptsMachine(ap.MachineID)
		})
	})
}

func checkRejection(j *job.Job, ap *job.Approval, kind identity.Kind) error {
	if ap != nil && ap.Gate == job.GateConfirmation && ap.Verdict == job.VerdictReject &&
		(kind != identity.KindPerson || ap.Agent != "" || ap.Subject != j.StartedBy || j.StartedByID != "prn-"+ap.Subject) {
		return job.ErrNotRequester
	}
	return nil
}

func checkSignature(j *job.Job, ap *job.Approval, now time.Time) error {
	valid := ap.Auth == job.ConfirmAuthMFA
	if ap.Gate == job.GateConfirmation {
		valid = ap.Auth.Valid() && ap.Subject == j.StartedBy && j.StartedByID == "prn-"+ap.Subject &&
			slices.ContainsFunc(
				j.Phases[j.Current].Gates,
				func(g job.Gate) bool { return g.Type == job.GateConfirmation },
			)
	}
	if ap.Verdict != job.VerdictApprove ||
		!valid || ap.AuthAt.IsZero() ||
		ap.AuthAt.After(ap.At) ||
		ap.At.After(now) ||
		now.Sub(ap.AuthAt) > job.ConfirmFreshness {
		return job.ErrAuthStale
	}

	return nil
}

// checkCreateNoneKind refuses an approval of a destroy with the authentication
// none unless the approver is a person. A subject with no principal row has
// the zero kind, so it is refused too.
//
// Defense in depth: the handler and the service check the kind too. This
// check stays so that a direct caller of Create cannot store the approval.
func (m *memDB) checkCreateNoneKind(j *job.Job) error {
	if j.Spec.Operation != job.OperationDestroy {
		return nil
	}

	for i := range j.Phases {
		for k := range j.Phases[i].Approvals {
			ap := &j.Phases[i].Approvals[k]
			if ap.Auth == job.ConfirmAuthNone && m.principals[ap.Subject] != identity.KindPerson {
				return job.ErrAuthStale
			}
		}
	}

	return nil
}

// checkNoneProof checks an approval of a destroy with the authentication none.
// The setting is off, so the approval carries no proof: only a person may
// give it, and no agent and no proof time may come with it.
//
// This fake models the setting freshAuthEnabled off only: it reads no setting,
// so it accepts the authentication none where the real store refuses it with
// the setting on. The suite runs no case with auth none and the setting on.
// The tests of internal/store/jobstore cover the store with the setting on.
func checkNoneProof(ap *job.Approval, kind identity.Kind) error {
	// Defense in depth: the handler and the service check the kind too; this
	// check stays so that a direct store caller cannot skip it.
	if kind != identity.KindPerson || ap.Verdict != job.VerdictApprove || ap.Agent != "" || !ap.AuthAt.IsZero() {
		return job.ErrAuthStale
	}

	return nil
}

// dispatch checks the rules of a dispatch and starts its operation.
func (m *memDB) dispatch(ctx context.Context, next *job.Job, c *job.Change, now time.Time) error {
	if c.Dispatch == nil {
		return fmt.Errorf("%w: a dispatch needs a start request", job.ErrInvalid)
	}

	if err := m.checkDispatch(next, c.PlanNotBefore, now); err != nil {
		return err
	}

	op, err := m.startPhaseOp(ctx, next, c.Dispatch)
	if err != nil {
		return err
	}

	next.Phases[next.Current].Operation = op

	return nil
}

// afterChange starts or cancels the operations that the change of cur to
// next needs.
func (m *memDB) afterChange(ctx context.Context, cur, next *job.Job, ev job.Event) error {
	if (ev == job.EventCancel || ev == job.EventBlocked) && cur.State.HoldsUnit() && cur.Current < len(cur.Phases) {
		id := durable.ID(cur.Phases[cur.Current].Operation)
		if err := m.durable.Cancel(ctx, id); err != nil && !errors.Is(err, durable.ErrFinished) {
			return fmt.Errorf("cancel %s: %w", id, err)
		}
	}

	if k, ok := followUpOf(next, ev); ok {
		return m.followUp(ctx, next, k)
	}

	return nil
}

// followUpOf returns the kind of the follow-up operation that the event ev
// to next starts, and false when it starts none.
func followUpOf(next *job.Job, ev job.Event) (durable.Kind, bool) {
	switch {
	case ev == job.EventDelivered && next.Delivery != nil &&
		next.Delivery.Delivery == job.DeliveryReviewRequest && next.State == job.StateAwaitingState:
		return job.KindReviewWatch, true
	case next.NeedsAbandon():
		return job.KindAbandon, true
	default:
		return "", false
	}
}

// changes maps an event to the change of the job record that it makes,
// apart from its state. An event with no entry changes only the state.
//
//nolint:gochecknoglobals // A fixed table, read only.
var changes = map[job.Event]func(next *job.Job, c *job.Change, now time.Time) error{
	job.EventClaim:         claimChange,
	job.EventHold:          holdChange,
	job.EventDefer:         deferChange,
	job.EventReplan:        replanChange,
	job.EventPhaseDone:     finishChange,
	job.EventLastPhaseDone: finishChange,
	job.EventDelivered:     finishChange,
	job.EventMerged:        mergeChange,
}

// claimChange records a claim or a takeover of the current phase.
func claimChange(next *job.Job, c *job.Change, now time.Time) error {
	if err := job.CheckPlanDecision(next); err != nil {
		return fmt.Errorf("claim of phase %d: %w", next.Current, err)
	}

	p := &next.Phases[next.Current]
	p.Claims++
	p.Executor = c.Executor

	if p.StartedAt.IsZero() {
		p.StartedAt = now
	}

	return nil
}

// deferChange checks the wait of the current phase for its next try.
func deferChange(next *job.Job, c *job.Change, _ time.Time) error { return c.ValidateDefer(next) }

// holdChange sends the phase that changes back to its dispatch.
func holdChange(next *job.Job, c *job.Change, _ time.Time) error {
	p := &next.Phases[next.Current]
	if !p.Kind.Changes() || c.End == nil || c.End.Kind != job.EndComplete {
		return fmt.Errorf("%w: a hold needs a phase that changes and the end of its claim", job.ErrInvalid)
	}

	p.HeldToken = c.End.Claim.Token
	if !next.CanRunHeldAgain() {
		return fmt.Errorf("%w: a claim of phase %d began a change", job.ErrInvalid, next.Current)
	}

	p.Claims++
	p.Operation, p.Executor, p.StartedAt = "", "", time.Time{}

	return nil
}

// replanChange moves the job back to the plan phase before the current
// phase.
func replanChange(next *job.Job, c *job.Change, now time.Time) error {
	if next.Current == 0 || next.Phases[next.Current-1].Kind != job.PhasePlan {
		return fmt.Errorf("%w: no plan phase before phase %d", job.ErrInvalid, next.Current)
	}

	next.Phases[next.Current].Approvals = nil
	next.Phases[next.Current].Decision = nil
	next.Current--

	p := &next.Phases[next.Current]
	p.Earlier = append(slices.Clone(p.Earlier), p.Attempt(c.Reason, now))

	next.Phases[next.Current].Plan = nil
	next.Phases[next.Current].StateVersion = ""
	next.Phases[next.Current].Operation = ""
	next.Phases[next.Current].Refusals = nil
	next.Phases[next.Current].StartedAt = time.Time{}
	next.Phases[next.Current].FinishedAt = time.Time{}

	return nil
}

// finishChange ends the current phase, and keeps the delivery of a
// deliver phase.
func finishChange(next *job.Job, c *job.Change, now time.Time) error {
	next.Phases[next.Current].FinishedAt = now
	next.Current++

	if c.Delivery != nil {
		d := *c.Delivery
		next.Delivery = &d
	}

	return nil
}

// mergeChange records the merge of the review request.
func mergeChange(next *job.Job, c *job.Change, now time.Time) error {
	if next.Delivery == nil || next.Delivery.Delivery != job.DeliveryReviewRequest {
		return fmt.Errorf("%w: a merge needs a review request", job.ErrInvalid)
	}

	// Defense in depth: the reader of the review request checks the time too. This
	// check stays so that no other caller can store a time that never happened.
	if err := next.Delivery.CheckMergeTime(c.MergedAt, now); err != nil {
		return fmt.Errorf("record the merge: %w", err)
	}

	next.Delivery.MergedAt = c.MergedAt

	return nil
}

// copyJob returns a deep enough copy of j for a caller: the phases and
// their records are new slices.
func copyJob(j *job.Job) job.Job {
	out := *j
	out.Phases = slices.Clone(j.Phases)

	for i := range out.Phases {
		out.Phases[i].Steps = slices.Clone(out.Phases[i].Steps)
		out.Phases[i].Earlier = slices.Clone(out.Phases[i].Earlier)

		for k := range out.Phases[i].Steps {
			if l := out.Phases[i].Steps[k].Log; l != nil {
				c := *l
				out.Phases[i].Steps[k].Log = &c
			}
		}

		out.Phases[i].ProxyLogs = slices.Clone(out.Phases[i].ProxyLogs)

		for k := range out.Phases[i].ProxyLogs {
			if l := out.Phases[i].ProxyLogs[k].Log; l != nil {
				c := *l
				out.Phases[i].ProxyLogs[k].Log = &c
			}
		}

		if p := out.Phases[i].Plan; p != nil {
			c := *p
			c.Parts = slices.Clone(p.Parts)
			out.Phases[i].Plan = &c
		}

		out.Phases[i].Gates = job.CloneGates(out.Phases[i].Gates)
		out.Phases[i].Approvals = slices.Clone(out.Phases[i].Approvals)
		for k := range out.Phases[i].Approvals {
			out.Phases[i].Approvals[k] = out.Phases[i].Approvals[k].Clone()
		}
	}

	return out
}

// holds reports whether j holds its unit for a change.
func holds(j *job.Job) bool {
	return j.State.HoldsUnit() && j.Current < len(j.Phases) && j.Phases[j.Current].Kind.Changes()
}

// checkNamespace returns job.ErrInvalid when ns is not the namespace of fence,
// and audit.ErrInvalidEntry for an entry of another namespace.
func checkNamespace(ns namespace.Name, fence namespace.Fence, e []audit.Entry) error {
	if ns != fence.Namespace {
		return fmt.Errorf("%w: namespace %q, fence %q", job.ErrInvalid, ns, fence.Namespace)
	}

	for i := range e {
		if e[i].Namespace != fence.Namespace {
			return fmt.Errorf("%w: entry names %q, fence names %q", audit.ErrInvalidEntry, e[i].Namespace,
				fence.Namespace)
		}
	}

	return nil
}

// checkClaim returns durable.ErrClaimLost unless c is the live claim of its
// operation.
func (m *memDB) checkClaim(ctx context.Context, c durable.Claim) error {
	op, err := m.durable.Get(ctx, c.Operation)
	if err != nil {
		return durable.ErrClaimLost
	}

	if op.State != durable.StateRunning || op.Claim.Token != c.Token || !op.Claim.ExpiresAt.After(time.Now()) {
		return durable.ErrClaimLost
	}

	return nil
}

// bindClaim binds the event of c.Claim to its claim, with the checks of
// jobstore.bindClaim. It changes nothing.
func (m *memDB) bindClaim(ctx context.Context, cur *job.Job, c *job.Change) error {
	if c.Claim == nil {
		return nil
	}

	if cur.Current >= len(cur.Phases) || cur.Phases[cur.Current].Operation != string(c.Claim.Operation) {
		return fmt.Errorf("%w: %w: job %s is not at the phase of operation %s", job.ErrClaimLost,
			durable.ErrClaimLost, cur.ID, c.Claim.Operation)
	}

	if err := m.checkClaim(ctx, *c.Claim); err != nil {
		return fmt.Errorf("claim of operation %s: %w: %w", c.Claim.Operation, job.ErrClaimLost, err)
	}

	return nil
}

// endOperation ends the durable operation of c.End, in the one step of the
// change of cur. It runs last, after the checks of the event (as the SQL
// adapters run it), so a refused change ends nothing. It checks that the
// job is at the phase of the operation, so the event binds to its claim.
func (m *memDB) endOperation(ctx context.Context, cur *job.Job, c *job.Change) error {
	if c.End == nil {
		return nil
	}

	if cur.Current >= len(cur.Phases) || cur.Phases[cur.Current].Operation != string(c.End.Claim.Operation) {
		return fmt.Errorf("%w: %w: job %s is not at the phase of operation %s", job.ErrClaimLost,
			durable.ErrClaimLost, cur.ID, c.End.Claim.Operation)
	}

	var err error

	switch c.End.Kind {
	case job.EndComplete:
		err = m.durable.Complete(ctx, c.End.Claim)
		if errors.Is(err, durable.ErrCanceled) {
			err = m.durable.Release(ctx, c.End.Claim)
		}
	case job.EndFail:
		err = m.durable.Fail(ctx, c.End.Claim, c.End.Failure)
	case job.EndRelease:
		err = m.releaseOperation(ctx, c.End)
	default:
		err = fmt.Errorf("%w: unknown end %q", job.ErrInvalid, c.End.Kind)
	}

	if errors.Is(err, durable.ErrClaimLost) {
		return fmt.Errorf("end operation %s: %w: %w", c.End.Claim.Operation, job.ErrClaimLost, err)
	}

	if err != nil {
		return fmt.Errorf("end operation %s: %w", c.End.Claim.Operation, err)
	}

	return nil
}

// releaseOperation gives the operation of end back, with its delay or its owners to avoid.
func (m *memDB) releaseOperation(ctx context.Context, end *job.OperationEnd) error {
	switch {
	case end.Avoid != nil:
		return m.durable.ReleaseAvoiding(ctx, end.Claim, *end.Avoid)
	case end.Delay > 0:
		// The port has no release with a delay. A failed attempt that can run
		// again has the same wait.
		return m.durable.Fail(ctx, end.Claim, durable.Failure{Message: "", Final: false, RetryAfter: end.Delay})
	default:
		return m.durable.Release(ctx, end.Claim)
	}
}

// applyIn makes the change c of cur on next, with the rules of its event, then
// ends the operation of the end of c and binds the event to its claim.
func (m *memDB) applyIn(ctx context.Context, cur, next *job.Job, c *job.Change, now time.Time) error {
	to, err := cur.Next(c.Event)
	if err != nil {
		return err
	}

	if err := m.change(ctx, next, c, now); err != nil {
		return err
	}

	settle(next, to, c, cur.Version, now)

	if err := m.endOperation(ctx, cur, c); err != nil {
		return err
	}

	if err := m.bindClaim(ctx, cur, c); err != nil {
		return err
	}

	if err := m.checkStarter(ctx, cur, c); err != nil {
		return err
	}

	if next.State != cur.State || c.Event == job.EventMerged {
		next.StateChangedAt = now
	}

	if err := m.afterChange(ctx, cur, next, c.Event); err != nil {
		return err
	}

	noteMissingState(cur, next, c.End)

	if next.Current == cur.Current && !next.State.Terminal() {
		return nil
	}

	if e := job.EndProxyLogs(next, cur.Current, c.End, now); e != nil {
		m.audit[e.Namespace] = append(m.audit[e.Namespace], *e)
	}

	return nil
}

// checkStarter refuses the first claim of a phase whose starter has a
// classification.
func (m *memDB) checkStarter(ctx context.Context, cur *job.Job, c *job.Change) error {
	if c.Event != job.EventClaim || cur.State != job.StateDispatched {
		return nil
	}

	if classified, err := m.classes.IsClassified(ctx, cur.StartedByID); err != nil || classified {
		return errors.Join(err, job.ErrStarterClassified)
	}

	return nil
}

// noteMissingState mirrors the SQL hold confirmation after endOperation has
// checked the phase and its live claim. The memory adapter has no state writer,
// so a confirmed change always lacks a state write.
func noteMissingState(cur, next *job.Job, end *job.OperationEnd) {
	if end == nil || !end.Reported || end.LeaseLost || !confirmedChange(cur, end.Claim.Token) {
		return
	}

	if next.Reason != "" {
		next.Reason += ": "
	}

	next.Reason += "no state was stored after the apply"
}

// confirmedChange requires at least one changing step and a natural end
// for every such step under the claim that began it.
func confirmedChange(cur *job.Job, token int64) bool {
	began := false
	records := cur.Phases[cur.Current].Steps

	for i := range records {
		record := &records[i]
		if !slices.ContainsFunc(cur.Spec.Steps, func(step job.Step) bool {
			return step.Name == record.Name && step.ChangesResources
		}) {
			continue
		}

		if record.Token != token || record.FinishedAt.IsZero() || !changehold.EndedByItself(record.ExitCode) {
			return false
		}

		began = true
	}

	return began
}

// checkEntries refuses entries of another namespace. It also gives the forced
// append failure before any write, so the job stays as after a rollback.
func (m *memDB) checkEntries(fence namespace.Fence, e []audit.Entry) error {
	if m.failAudit && len(e) > 0 {
		return errAuditAppend
	}

	return checkNamespace(fence.Namespace, fence, e)
}

// appendAudit appends e to the audit log of the namespace of the job stored,
// after the write of the job, and returns a copy of the job. When the fault is
// on, it removes the job and its key, as the rollback of a failed transaction
// does, and returns an error.
func (m *memDB) appendAudit(stored *job.Job, e []audit.Entry, key string) (job.Job, bool, error) {
	if m.failAudit {
		delete(m.jobs, stored.ID)
		m.order = m.order[:len(m.order)-1]
		delete(m.keys, key)

		return job.Job{}, false, errAuditAppend
	}

	ns := stored.Spec.Unit.Namespace()
	m.audit[ns] = append(m.audit[ns], e...)

	return copyJob(stored), true, nil
}

// defaultEntryOf reports whether e describes the approval wait of q.
func defaultEntryOf(q *job.Job, e *audit.Entry) bool {
	return q != nil && e.JobID == string(q.ID) && e.Object == q.Spec.Unit.String() &&
		e.ObjectID == q.Spec.Unit.UnitID() && e.Outcome == audit.OutcomeSuccess && e.Reason != ""
}

// holdEntryOf reports whether e is the denied entry of the recheck of q.
func holdEntryOf(q *job.Job, e *audit.Entry) bool {
	return q != nil && e.JobID == string(q.ID) && e.Object == q.Spec.Unit.String() &&
		e.ObjectID == q.Spec.Unit.UnitID() && e.Outcome == audit.OutcomeDenied && e.Reason != ""
}

// staleQueued reports whether the stored job cur changed since the caller read q.
func staleQueued(cur, q *job.Job) bool {
	return cur.Version != q.Version || cur.StartedBy != q.StartedBy || cur.Current != q.Current ||
		cur.NamespaceID != q.NamespaceID || cur.Spec.Unit != q.Spec.Unit
}

// TestMemClaimNeedsDecision sends an apply phase with no decision directly to the
// claim of the reference adapter, as if the dispatch did not refuse it.
func TestMemClaimNeedsDecision(t *testing.T) {
	t.Parallel()

	var (
		j job.Job
		c job.Change
	)

	j.Current, j.Phases = 1, make([]job.Phase, 2)
	j.Phases[0].Kind, j.Phases[1].Kind = job.PhasePlan, job.PhaseApply

	if err := claimChange(&j, &c, time.Now()); !errors.Is(err, job.ErrPlanUndecided) || j.Phases[1].Claims != 0 {
		t.Fatalf("claim = %v with %d claims, want ErrPlanUndecided and no claim", err, j.Phases[1].Claims)
	}
}
