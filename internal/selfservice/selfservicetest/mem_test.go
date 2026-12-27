package selfservicetest_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/internal/policy"
	"opendustpan.org/opendustpan/internal/quota"
	"opendustpan.org/opendustpan/internal/selfservice"
	"opendustpan.org/opendustpan/internal/selfservice/selfservicetest"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/collection"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/stack"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// memDB is the reference adapter. One mutex stands for the transaction of
// a SQL adapter: each write checks the fence, changes the rows and appends
// the audit entries, or does nothing.
type memDB struct {
	mu         sync.Mutex
	fences     map[namespace.Name]int64
	audit      map[namespace.Name][]audit.Entry
	operations map[string]durable.Kind
	// ended holds the start keys of the operations that ended.
	ended     map[string]bool
	requests  map[selfservice.RequestRef]selfservice.Request
	revisions map[string]selfservice.Revision
	drafts    map[selfservice.BlueprintRef]draft
	versions  map[selfservice.BlueprintRef][]selfservice.Version
	units     map[string]ownedUnit
	quota     quotaState
	// collections holds the collections by their ID.
	collections map[string]collection.Ref
	// deleted holds the units that a person deleted, by their unit ID.
	deleted map[string]ownedUnit
	// gotUnit holds the number of the last revision that got the unit of a request.
	gotUnit  map[selfservice.RequestID]int
	nextID   int
	nextUnit int
}

// quotaState is the counter that shares the database of the stores. The
// store writes it through a quota.Tx in the transaction of a submit.
type quotaState struct {
	settled      map[quota.Key]int
	reservations map[quota.ReservationID]quota.Reservation
	requests     map[quota.Key][]time.Time
}

func (q quotaState) clone() quotaState {
	out := quotaState{
		settled: maps.Clone(q.settled), reservations: maps.Clone(q.reservations),
		requests: make(map[quota.Key][]time.Time, len(q.requests)),
	}
	for k, v := range q.requests {
		out.requests[k] = slices.Clone(v)
	}

	return out
}

type draft struct {
	blueprint selfservice.Blueprint
	version   int64
}

func newMemDB() *memDB {
	return &memDB{
		mu:         sync.Mutex{},
		fences:     map[namespace.Name]int64{},
		audit:      map[namespace.Name][]audit.Entry{},
		operations: map[string]durable.Kind{},
		ended:      map[string]bool{},
		requests:   map[selfservice.RequestRef]selfservice.Request{},
		revisions:  map[string]selfservice.Revision{},
		drafts:     map[selfservice.BlueprintRef]draft{},
		versions:   map[selfservice.BlueprintRef][]selfservice.Version{},
		units:      map[string]ownedUnit{},
		quota: quotaState{
			settled: map[quota.Key]int{}, reservations: map[quota.ReservationID]quota.Reservation{},
			requests: map[quota.Key][]time.Time{},
		},
		collections: map[string]collection.Ref{},
		deleted:     map[string]ownedUnit{},
		gotUnit:     map[selfservice.RequestID]int{},
		nextID:      0,
		nextUnit:    0,
	}
}

// ownedUnit is a unit that a request made.
type ownedUnit struct {
	unit       identity.Object
	request    selfservice.RequestID
	collection collection.Name
}

// memUnitTx is the selfservice.UnitTx of the reference wiring, on the copy of
// the units that one write changes. entries are the entries of the new units.
type memUnitTx struct {
	db          *memDB
	units       map[string]ownedUnit
	collections map[string]collection.Ref
	entries     []audit.Entry
}

func newUnitTx(m *memDB, units map[string]ownedUnit) *memUnitTx {
	return &memUnitTx{db: m, units: units, collections: m.collections, entries: nil}
}

// checkProvision checks the fields of p and its collection.
func checkProvision(tx *memUnitTx, p *selfservice.Provision) error {
	if p.Request == "" || p.Unit == "" || p.Ref.Name == "" || p.Blueprint.Name == "" || p.Version < 1 {
		return fmt.Errorf("%w: a provision needs each field", selfservice.ErrInvalid)
	}

	if p.Collection.Namespace != p.Ref.Namespace {
		return fmt.Errorf("provision: %w", namespace.ErrFenced)
	}

	if p.Collection.Name == "" || p.CollectionID == "" {
		return fmt.Errorf("provision: %w", collection.ErrNoCollection)
	}

	if err := p.Entry.Validate(); err != nil {
		return fmt.Errorf("provision: %w", err)
	}

	if p.Entry.Namespace != p.Ref.Namespace {
		return fmt.Errorf("provision: %w", audit.ErrInvalidEntry)
	}

	return checkCollection(tx, p)
}

// checkCollection checks that the collection of p exists with its ID.
func checkCollection(tx *memUnitTx, p *selfservice.Provision) error {
	for id, ref := range tx.collections {
		if ref != p.Collection {
			continue
		}

		if id != p.CollectionID {
			return fmt.Errorf("provision: %w", collection.ErrCollectionChanged)
		}

		return nil
	}

	return fmt.Errorf("provision: %w", collection.ErrNotFound)
}

// unitOf returns the new unit of p.
func unitOf(p *selfservice.Provision) (identity.Object, error) {
	var err error

	switch p.Tool {
	case "opentofu":
		_, err = workspace.ParseName(p.Unit)
	case "pulumi":
		project, name, _ := strings.Cut(p.Unit, "/")
		_, err = stack.ParseRef(p.Ref.Namespace.String(), project, name)
	default:
		return identity.Object{}, fmt.Errorf("%w: tool %q", selfservice.ErrInvalid, p.Tool)
	}

	if err != nil {
		return identity.Object{}, fmt.Errorf("%w: %w", selfservice.ErrUnitName, err)
	}

	o, err := identity.UnitObject(p.Tool, p.Ref.Namespace, p.Unit)
	if err != nil {
		return identity.Object{}, fmt.Errorf("%w: %w", selfservice.ErrUnitName, err)
	}

	return o.WithUnitID("id-" + p.Unit), nil
}

// Provision implements selfservice.UnitTx.
func (tx *memUnitTx) Provision(_ context.Context, p *selfservice.Provision) (identity.Object, error) {
	if err := checkProvision(tx, p); err != nil {
		return identity.Object{}, err
	}

	o, err := unitOf(p)
	if err != nil {
		return identity.Object{}, err
	}

	if err := checkUnitEntry(&p.Entry, o, p.CollectionID); err != nil {
		return identity.Object{}, err
	}

	tx.db.nextUnit++
	o = o.WithUnitID("id-" + strconv.Itoa(tx.db.nextUnit) + "-" + p.Unit)

	key := unitKey(p.Ref.Namespace, p.Tool, p.Unit)
	if _, ok := tx.units[key]; ok {
		return identity.Object{}, fmt.Errorf("%w: %s is in use", selfservice.ErrUnitName, p.Unit)
	}

	tx.units[key] = ownedUnit{unit: o, request: p.Request, collection: p.Collection.Name}
	e := p.Entry
	e.ObjectID, e.At = o.UnitID(), time.Now().UTC()
	tx.entries = append(tx.entries, e)

	return o, nil
}

// checkUnitEntry checks that e says that o was made.
func checkUnitEntry(e *audit.Entry, o identity.Object, collectionID string) error {
	rest, placed := strings.CutPrefix(e.Version+";", "from=none;to="+collectionID+";")

	if e.Action != string(identity.ActionCollectionCreateUnit) || e.Object != o.String() ||
		e.Outcome != audit.OutcomeSuccess || e.Kind != audit.KindChange ||
		!placed || strings.Contains(";"+rest, ";from=") || strings.Contains(";"+rest, ";to=") {
		return fmt.Errorf("provision: %w", audit.ErrInvalidEntry)
	}

	return selfservice.CheckAppliedEntry([]audit.Entry{*e}, nil)
}

// DeleteUnit implements selfservicetest.Domain.
func (m *memDB) DeleteUnit(_ context.Context, _ namespace.Fence, u identity.Object) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	key := unitKey(u.Namespace(), u.Tool(), u.UnitName())
	m.deleted[u.UnitID()] = m.units[key]
	delete(m.units, key)

	return nil
}

// RestoreUnit implements selfservicetest.Domain.
func (m *memDB) RestoreUnit(_ context.Context, _ namespace.Fence, u identity.Object) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.units[unitKey(u.Namespace(), u.Tool(), u.UnitName())] = m.deleted[u.UnitID()]
	delete(m.deleted, u.UnitID())

	return nil
}

// CreateCollection implements selfservicetest.Domain.
func (m *memDB) CreateCollection(
	_ context.Context, fence namespace.Fence, name collection.Name,
) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	id := "col-" + name.String()
	m.collections[id] = collection.Ref{Namespace: fence.Namespace, Name: name}

	return id, nil
}

// CollectionOf implements selfservicetest.UnitTxHarness.
func (m *memDB) CollectionOf(_ context.Context, u identity.Object) (collection.Name, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	return m.units[unitKey(u.Namespace(), u.Tool(), u.UnitName())].collection, nil
}

// InTx implements selfservicetest.UnitTxHarness.
func (m *memDB) InTx(_ context.Context, fn func(tx selfservice.UnitTx) error) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	units := maps.Clone(m.units)
	tx := newUnitTx(m, units)

	if err := fn(tx); err != nil {
		return err
	}

	m.units = units
	keepEntries(m, tx)

	return nil
}

// keepEntries commits the entries of tx. The caller holds the mutex.
func keepEntries(m *memDB, tx *memUnitTx) {
	for i := range tx.entries {
		ns := tx.entries[i].Namespace
		m.audit[ns] = append(m.audit[ns], tx.entries[i])
	}
}

// CreateNamespace implements selfservicetest.Domain.
func (m *memDB) CreateNamespace(_ context.Context, name namespace.Name) (namespace.Fence, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.fences[name] = 1

	return namespace.Fence{Namespace: name, FailoverVersion: 1}, nil
}

// CreateUnit implements selfservicetest.Domain.
func (m *memDB) CreateUnit(_ context.Context, fence namespace.Fence, tool, name string) (identity.Object, error) {
	o, err := identity.UnitObject(tool, fence.Namespace, name)
	if err != nil {
		return identity.Object{}, fmt.Errorf("create unit: %w", err)
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	o = o.WithUnitID("ws-" + strings.ReplaceAll(name, "/", "-"))
	m.units[unitKey(fence.Namespace, tool, name)] = ownedUnit{unit: o, request: "", collection: ""}

	return o, nil
}

// BumpFence implements selfservicetest.Domain.
func (m *memDB) BumpFence(_ context.Context, fence namespace.Fence) (namespace.Fence, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.fences[fence.Namespace]++

	return namespace.Fence{Namespace: fence.Namespace, FailoverVersion: m.fences[fence.Namespace]}, nil
}

// AuditEntries implements selfservicetest.Domain.
func (m *memDB) AuditEntries(_ context.Context, ns namespace.Name) ([]audit.Entry, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	return slices.Clone(m.audit[ns]), nil
}

// Operation implements selfservicetest.Domain.
func (m *memDB) Operation(_ context.Context, key string) (durable.Kind, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	k, ok := m.operations[key]

	return k, ok, nil
}

// EndOperation implements selfservicetest.Domain.
func (m *memDB) EndOperation(_ context.Context, key string, kind durable.Kind) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.operations[key], m.ended[key] = kind, true

	return nil
}

// QuotaUsage implements selfservicetest.Domain.
func (m *memDB) QuotaUsage(_ context.Context, checks []quota.Check, when time.Time) ([]quota.Usage, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	tx := memQuotaTx{state: m.quota}

	return tx.usages(checks, when), nil
}

// Unit implements selfservicetest.Domain.
func (m *memDB) Unit(_ context.Context, ns namespace.Name, tool, name string) (identity.Object, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	u, ok := m.units[unitKey(ns, tool, name)]

	return u.unit, ok, nil
}

func unitKey(ns namespace.Name, tool, name string) string {
	return ns.String() + "/" + tool + "/" + name
}

// Submit implements selfservice.Store.
func (m *memDB) Submit(ctx context.Context, s *selfservice.Submission, fence namespace.Fence) (selfservice.Request,
	selfservice.Revision, error,
) {
	if err := checkNotApplied(fence, s.Audit); err != nil {
		return selfservice.Request{}, selfservice.Revision{}, err
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	if err := m.checkFence(fence); err != nil {
		return selfservice.Request{}, selfservice.Revision{}, err
	}

	rows, err := m.rowsOf(s)
	if err != nil {
		return selfservice.Request{}, selfservice.Revision{}, err
	}

	// The writes below change a copy of the counter, which replaces it only
	// when each one passes: the rollback of a SQL transaction.
	tx := memQuotaTx{state: m.quota.clone()}

	if err := m.supersede(ctx, &tx, s, &rows); err != nil {
		return selfservice.Request{}, selfservice.Revision{}, err
	}

	if err := writeQuota(ctx, &tx, s, &rows); err != nil {
		return selfservice.Request{}, selfservice.Revision{}, err
	}

	units := maps.Clone(m.units)
	unitTx := newUnitTx(m, units)

	if err := m.provision(ctx, s, &rows, unitTx); err != nil {
		return selfservice.Request{}, selfservice.Revision{}, err
	}

	starts := m.startsOf(&rows)
	for key := range starts {
		if err := m.checkStart(key); err != nil {
			return selfservice.Request{}, selfservice.Revision{}, err
		}
	}

	m.commit(&rows, units, tx.state)
	keepEntries(m, unitTx)
	maps.Copy(m.operations, starts)

	m.audit[fence.Namespace] = append(m.audit[fence.Namespace], s.Audit...)

	return rows.req, rows.rev, nil
}

// submitRows are the rows that a submit writes: the request, the new
// revision, and the last revision of a request that exists, or nil, with
// supersedes set when the submit supersedes it.
type submitRows struct {
	last       *selfservice.Revision
	req        selfservice.Request
	rev        selfservice.Revision
	supersedes bool
	// gotUnit is true when the new revision got the unit.
	gotUnit bool
}

// checkSubmission checks the fields of s that need no stored row.
func checkSubmission(s *selfservice.Submission) error {
	switch {
	case s.Revision.Deadline.IsZero():
		return fmt.Errorf("%w: a revision needs a deadline", selfservice.ErrInvalid)
	case s.Revision.Decision.Effect == policy.EffectDeny:
		return fmt.Errorf("%w: the policy denied the revision", selfservice.ErrInvalid)
	case s.Revision.Applied != nil:
		return fmt.Errorf("%w: a new revision was not applied", selfservice.ErrInvalid)
	case s.Quota == nil || s.Quota.Reservation == nil:
		return nil
	case s.Revision.Operation != selfservice.OperationCreate:
		return fmt.Errorf("%w: only a create reserves a unit", selfservice.ErrInvalid)
	case !s.Quota.Reservation.EndsAt.Equal(s.Revision.Deadline):
		return fmt.Errorf("%w: the reservation does not end at the deadline", selfservice.ErrInvalid)
	default:
		return nil
	}
}

// checkLast checks s against last, the last revision of its request.
func checkLast(s *selfservice.Submission, last *selfservice.Revision) error {
	switch {
	case s.Supersedes != 0 && s.Supersedes != last.Number:
		return fmt.Errorf("%w: revision %d is not the last one", selfservice.ErrConflict, s.Supersedes)
	case s.Supersedes != 0:
		return selfservice.CheckSupersede(last, nil)
	case !last.State.Terminal():
		return fmt.Errorf("%w: revision %d", selfservice.ErrInFlight, last.Number)
	default:
		return nil
	}
}

// writeQuota reserves, then records, through tx.
func writeQuota(ctx context.Context, tx *memQuotaTx, s *selfservice.Submission, rows *submitRows) error {
	if s.Quota == nil {
		return nil
	}

	at := time.Now().UTC()

	if r := s.Quota.Reservation; r != nil {
		if _, err := tx.Reserve(ctx, *r, s.Quota.Units); err != nil {
			return fmt.Errorf("reserve: %w", err)
		}

		// The settled count follows the keys of the request, so they are the
		// keys that the create reserved.
		if !sameKeys(r.Keys, s.Request.QuotaKeys) {
			return fmt.Errorf("%w: the request does not have the quota keys of its reservation", selfservice.ErrInvalid)
		}

		rows.req.QuotaKeys = s.Request.QuotaKeys
		rows.rev.Reservation, at = r.ID, r.At
	}

	if err := tx.Record(ctx, at, s.Quota.Requests); err != nil {
		return fmt.Errorf("record: %w", err)
	}

	return nil
}

func sameKeys(a, b []quota.Key) bool {
	x, y := map[quota.Key]bool{}, map[quota.Key]bool{}
	for _, k := range a {
		x[k] = true
	}

	for _, k := range b {
		y[k] = true
	}

	return len(a) == len(b) && maps.Equal(x, y)
}

// memQuotaTx is the quota.Tx of the reference adapter, on the copy of the
// counter that one submit writes.
type memQuotaTx struct {
	state quotaState
}

func (tx *memQuotaTx) Reserve(_ context.Context, r quota.Reservation, checks []quota.Check) (quota.Reservation,
	error,
) {
	if err := r.Validate(); err != nil {
		return quota.Reservation{}, err
	}

	// Each key of the reservation must be the key of one of the checks, so a
	// caller cannot count a key that no limit checked.
	for _, k := range r.Keys {
		if !slices.ContainsFunc(checks, func(c quota.Check) bool { return c.Key == k }) {
			return quota.Reservation{}, fmt.Errorf(
				"%w: no check covers key %s of reservation %s",
				quota.ErrInvalid,
				k,
				r.ID,
			)
		}
	}

	if have, ok := tx.state.reservations[r.ID]; ok {
		return have, nil
	}

	if x := quota.Evaluate(checks, tx.usages(checks, r.At), 1); x != nil {
		return quota.Reservation{}, &quota.ExceededError{Exceeded: x}
	}

	tx.state.reservations[r.ID] = r

	return r, nil
}

func (tx *memQuotaTx) Record(_ context.Context, at time.Time, checks []quota.Check) error {
	if x := quota.Evaluate(checks, tx.usages(checks, at), 1); x != nil {
		return &quota.ExceededError{Exceeded: x}
	}

	for _, key := range quota.KeysOf(checks) {
		tx.state.requests[key] = append(tx.state.requests[key], at)
	}

	return nil
}

func (tx *memQuotaTx) SetEnd(_ context.Context, id quota.ReservationID, endsAt time.Time) error {
	r, ok := tx.state.reservations[id]

	switch {
	case !ok:
		return fmt.Errorf("%w: %s", quota.ErrNotFound, id)
	case r.State != quota.ReservationOpen:
		return fmt.Errorf("%w: %s", quota.ErrEnded, id)
	case !endsAt.After(r.At):
		return fmt.Errorf("%w: %s cannot end before %v", quota.ErrInvalid, id, r.At)
	default:
	}

	r.EndsAt = endsAt
	tx.state.reservations[id] = r

	return nil
}

func (tx *memQuotaTx) usages(checks []quota.Check, at time.Time) []quota.Usage {
	out := make([]quota.Usage, 0, len(checks))

	for _, c := range checks {
		u := quota.Usage{Key: c.Key, Settled: tx.state.settled[c.Key], Reserved: 0, Requests: 0}

		for _, r := range tx.state.reservations {
			if r.State == quota.ReservationOpen && r.EndsAt.After(at) && slices.Contains(r.Keys, c.Key) {
				u.Reserved++
			}
		}

		for _, t := range tx.state.requests[c.Key] {
			if c.Key.Kind == quota.KindRequests && t.After(at.Add(-c.Window)) && !t.After(at) {
				u.Requests++
			}
		}

		out = append(out, u)
	}

	return out
}

// Get implements selfservice.Store.
func (m *memDB) Get(_ context.Context, ref selfservice.RequestRef) (selfservice.Request, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	req, ok := m.requests[ref]
	if !ok {
		return selfservice.Request{}, fmt.Errorf("%w: %s", selfservice.ErrNotFound, ref)
	}

	return req, nil
}

// GetByID implements selfservice.Store.
func (m *memDB) GetByID(
	_ context.Context, ns namespace.Name, id selfservice.RequestID,
) (selfservice.Request, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	for ref := range m.requests {
		if ref.Namespace == ns && m.requests[ref].ID == id {
			return m.requests[ref], nil
		}
	}

	return selfservice.Request{}, fmt.Errorf("%w: %s", selfservice.ErrNotFound, id)
}

// Revision implements selfservice.Store.
func (m *memDB) Revision(_ context.Context, id selfservice.RequestID, n int) (selfservice.Revision, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	rev, ok := m.revisions[selfservice.RevisionKey(id, n)]
	if !ok {
		return selfservice.Revision{}, fmt.Errorf("%w: %s", selfservice.ErrNotFound, selfservice.RevisionKey(id, n))
	}

	return rev, nil
}

// ListRequests implements selfservice.Store.
func (m *memDB) ListRequests(_ context.Context, given selfservice.ListFilter) ([]selfservice.Request, error) {
	f, err := given.Checked()
	if err != nil {
		return nil, err
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	var out []selfservice.Request

	for ref := range m.requests {
		req := m.requests[ref]
		last := m.revisions[selfservice.RevisionKey(req.ID, req.Last)]

		switch {
		case f.Namespace != "" && req.Ref.Namespace != f.Namespace,
			f.Blueprint != "" && req.Ref.Blueprint != f.Blueprint,
			f.UnitID != "" && req.Unit.UnitID() != f.UnitID,
			len(f.States) > 0 && !slices.Contains(f.States, last.State),
			f.After != "" && req.ID <= f.After:
			continue
		default:
			out = append(out, req)
		}
	}

	slices.SortFunc(out, func(a, b selfservice.Request) int {
		return compare(a.ID, b.ID)
	})

	return out[:min(len(out), f.Limit)], nil
}

// Change implements selfservice.Store.
func (m *memDB) Change(ctx context.Context, c selfservice.RevisionChange, fence namespace.Fence,
	e []audit.Entry,
) (selfservice.Revision, error) {
	if err := checkRequired(fence, e); err != nil {
		return selfservice.Revision{}, err
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	if err := m.checkFence(fence); err != nil {
		return selfservice.Revision{}, err
	}

	req, ok := m.requests[c.Ref]
	if !ok {
		return selfservice.Revision{}, fmt.Errorf("%w: %s", selfservice.ErrNotFound, c.Ref)
	}

	key := selfservice.RevisionKey(req.ID, c.Number)

	rev, ok := m.revisions[key]
	if !ok {
		return selfservice.Revision{}, fmt.Errorf("%w: %s", selfservice.ErrNotFound, key)
	}

	if req.Version != c.Version {
		return selfservice.Revision{}, fmt.Errorf("%w: %s at %d", selfservice.ErrConflict, c.Ref, req.Version)
	}

	if err := selfservice.CheckTransition(rev.State, c.To); err != nil {
		return selfservice.Revision{}, err
	}

	if err := checkApplied(&req, &rev, &c, e); err != nil {
		return selfservice.Revision{}, err
	}

	// A terminal revision stays a record: only the entry is new.
	if !rev.State.Terminal() {
		if err := m.apply(ctx, &req, &rev, c); err != nil {
			return selfservice.Revision{}, err
		}
	}

	m.audit[fence.Namespace] = append(m.audit[fence.Namespace], e...)

	return rev, nil
}

// Extend implements selfservice.Store.
func (m *memDB) Extend(ctx context.Context, d selfservice.DeadlineChange, fence namespace.Fence, e []audit.Entry,
) (selfservice.Revision, error) {
	if err := checkNotApplied(fence, e); err != nil {
		return noRevision(), err
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	if err := m.checkFence(fence); err != nil {
		return noRevision(), err
	}

	req, ok := m.requests[d.Ref]
	if !ok {
		return noRevision(), fmt.Errorf("%w: %s", selfservice.ErrNotFound, d.Ref)
	}

	rev, ok := m.revisions[selfservice.RevisionKey(req.ID, d.Number)]

	switch {
	case !ok:
		return noRevision(), fmt.Errorf("%w: revision %d of %s", selfservice.ErrNotFound, d.Number, d.Ref)
	case req.Version != d.Version:
		return noRevision(), fmt.Errorf("%w: %s at %d", selfservice.ErrConflict, d.Ref, req.Version)
	case rev.State.Terminal():
		return noRevision(), fmt.Errorf("%w: the revision is %s", selfservice.ErrFinished, rev.State)
	case !d.Deadline.After(rev.Deadline):
		return noRevision(), fmt.Errorf("%w: the deadline %v is not after %v", selfservice.ErrInvalid, d.Deadline,
			rev.Deadline)
	case !rev.ExtendDue(time.Now().UTC()):
		return noRevision(), fmt.Errorf("%w: the deadline %v is too far to move it", selfservice.ErrInvalid,
			rev.Deadline)
	default:
	}

	tx := memQuotaTx{state: m.quota.clone()}
	if rev.Reservation != "" {
		if err := tx.SetEnd(ctx, rev.Reservation, d.Deadline); err != nil {
			return noRevision(), fmt.Errorf("extend: %w", err)
		}
	}

	now := time.Now().UTC()
	rev.Deadline, rev.UpdatedAt = d.Deadline, now
	req.Version++
	req.UpdatedAt = now
	m.quota = tx.state
	m.requests[req.Ref] = req
	m.revisions[selfservice.RevisionKey(rev.Request, rev.Number)] = rev
	m.audit[fence.Namespace] = append(m.audit[fence.Namespace], e...)

	return rev, nil
}

// PutDraft implements selfservice.BlueprintStore.
func (m *memDB) PutDraft(_ context.Context, b selfservice.Blueprint, version int64, fence namespace.Fence,
	e []audit.Entry,
) (int64, error) {
	if !selfservice.ValidName(b.Name) || version < 0 {
		return 0, fmt.Errorf("%w: draft %q at %d", selfservice.ErrInvalid, b.Name, version)
	}

	if err := checkEntries(fence, e); err != nil {
		return 0, err
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	if err := m.checkFence(fence); err != nil {
		return 0, err
	}

	ref := selfservice.BlueprintRef{Namespace: fence.Namespace, Name: b.Name}

	if _, ok := m.drafts[ref]; !ok && version == 0 && m.blueprintsIn(fence.Namespace) >= selfservice.MaxBlueprints {
		return 0, fmt.Errorf(
			"%w: %s has %d blueprints",
			selfservice.ErrLimit,
			fence.Namespace,
			selfservice.MaxBlueprints,
		)
	}

	if m.drafts[ref].version != version {
		return 0, fmt.Errorf("%w: draft %s at %d", selfservice.ErrConflict, ref, m.drafts[ref].version)
	}

	m.drafts[ref] = draft{blueprint: b, version: version + 1}
	m.audit[fence.Namespace] = append(m.audit[fence.Namespace], e...)

	return version + 1, nil
}

// checkNotApplied is checkRequired for a write that applies nothing, so its
// entries must not say that it did.
func checkNotApplied(fence namespace.Fence, e []audit.Entry) error {
	if err := checkRequired(fence, e); err != nil {
		return err
	}

	return selfservice.CheckAppliedEntry(e, nil)
}

// checkRequired is checkEntries for a write that needs at least one entry.
func checkRequired(fence namespace.Fence, e []audit.Entry) error {
	if len(e) == 0 {
		return fmt.Errorf("%w: the write has no audit entry", audit.ErrInvalidEntry)
	}

	return checkEntries(fence, e)
}

// checkEntries refuses an audit entry that fails its checks or names another
// namespace than the fence.
func checkEntries(fence namespace.Fence, e []audit.Entry) error {
	for i := range e {
		if err := e[i].Validate(); err != nil {
			return fmt.Errorf("audit entry: %w", err)
		}

		if e[i].Namespace != fence.Namespace {
			return fmt.Errorf(
				"%w: entry names %q, fence names %q",
				audit.ErrInvalidEntry,
				e[i].Namespace,
				fence.Namespace,
			)
		}
	}

	return nil
}

// checkRef checks the reference of a write of a version and its entries
// against the fence.
func checkRef(ref selfservice.BlueprintRef, n int, fence namespace.Fence, e []audit.Entry) error {
	if ref.Namespace != fence.Namespace {
		return fmt.Errorf("%w: blueprint %s, fence names %q", namespace.ErrFenced, ref, fence.Namespace)
	}

	if n < 1 {
		return fmt.Errorf("%w: %s version %d", selfservice.ErrNotFound, ref, n)
	}

	return checkEntries(fence, e)
}

// documentHash returns the hash of the document of b without its Expr
// version, the form in which a publish compares a blueprint with its draft.
func documentHash(b selfservice.Blueprint) (string, error) {
	b.ExprVersion = ""

	data, err := json.Marshal(b)
	if err != nil {
		return "", fmt.Errorf("encode blueprint: %w", err)
	}

	sum := sha256.Sum256(data)

	return hex.EncodeToString(sum[:]), nil
}

// validExprVersion reports whether v has the form of an Expr version.
func validExprVersion(v string) bool {
	if v == "" || len(v) > 64 {
		return false
	}

	for _, c := range v {
		if !strings.ContainsRune("abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789.-+_", c) {
			return false
		}
	}

	return true
}

// Draft implements selfservice.BlueprintStore.
func (m *memDB) Draft(_ context.Context, ref selfservice.BlueprintRef) (selfservice.Blueprint, int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	d, ok := m.drafts[ref]
	if !ok {
		return selfservice.Blueprint{}, 0, fmt.Errorf("%w: draft %s", selfservice.ErrNotFound, ref)
	}

	return d.blueprint, d.version, nil
}

// checkPublication runs the checks of a publish that need no stored row.
func checkPublication(p *selfservice.Publication, fence namespace.Fence, e []audit.Entry) error {
	switch {
	case p.Ref.Namespace != fence.Namespace:
		return fmt.Errorf("%w: blueprint %s, fence names %q", namespace.ErrFenced, p.Ref, fence.Namespace)
	case p.Ref.Name != p.Blueprint.Name:
		return fmt.Errorf("%w: reference %s, blueprint %q", selfservice.ErrInvalid, p.Ref, p.Blueprint.Name)
	case p.DraftVersion < 1:
		return fmt.Errorf("%w: draft %s at %d", selfservice.ErrConflict, p.Ref, p.DraftVersion)
	case p.Blueprint.ExprVersion != "" && !validExprVersion(string(p.Blueprint.ExprVersion)):
		return fmt.Errorf("%w: Expr version %q", selfservice.ErrInvalid, p.Blueprint.ExprVersion)
	}

	if err := p.Blueprint.Validate(); err != nil {
		return fmt.Errorf("publish %s: %w", p.Ref, err)
	}

	return checkEntries(fence, e)
}

// Publish implements selfservice.BlueprintStore.
func (m *memDB) Publish(_ context.Context, p selfservice.Publication, fence namespace.Fence,
	e []audit.Entry,
) (selfservice.Version, error) {
	if err := checkPublication(&p, fence, e); err != nil {
		return selfservice.Version{}, err
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	if err := m.checkFence(fence); err != nil {
		return selfservice.Version{}, err
	}

	if err := m.checkDraft(&p); err != nil {
		return selfservice.Version{}, err
	}

	if len(m.versions[p.Ref]) >= selfservice.MaxVersions {
		return selfservice.Version{}, fmt.Errorf(
			"%w: %s has %d versions",
			selfservice.ErrLimit,
			p.Ref,
			selfservice.MaxVersions,
		)
	}

	v := selfservice.Version{
		PublishedAt: p.At, Blueprint: p.Blueprint, Namespace: p.Ref.Namespace, PublishedBy: p.By,
		Number: len(m.versions[p.Ref]) + 1, DraftVersion: p.DraftVersion, Retired: false,
	}
	m.versions[p.Ref] = append(m.versions[p.Ref], v)
	m.audit[fence.Namespace] = append(m.audit[fence.Namespace], e...)

	return v, nil
}

// Version implements selfservice.BlueprintStore.
func (m *memDB) Version(_ context.Context, ref selfservice.BlueprintRef, n int) (selfservice.Version, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	vs := m.versions[ref]
	if n < 1 || n > len(vs) {
		return selfservice.Version{}, fmt.Errorf("%w: %s version %d", selfservice.ErrNotFound, ref, n)
	}

	return vs[n-1], nil
}

// ListBlueprints implements selfservice.BlueprintStore.
func (m *memDB) ListBlueprints(_ context.Context, ns namespace.Name) ([]selfservice.Version, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	var out []selfservice.Version

	for ref, vs := range m.versions {
		if ref.Namespace == ns && len(vs) > 0 {
			out = append(out, vs[len(vs)-1])
		}
	}

	slices.SortFunc(out, func(a, b selfservice.Version) int {
		return compare(a.Blueprint.Name, b.Blueprint.Name)
	})

	return out, nil
}

// Retire implements selfservice.BlueprintStore.
func (m *memDB) Retire(_ context.Context, ref selfservice.BlueprintRef, n int, fence namespace.Fence,
	e []audit.Entry,
) error {
	return m.changeVersion(ref, n, fence, e, func(v *selfservice.Version) { v.Retired = true })
}

// SetExprVersion implements selfservice.BlueprintStore.
func (m *memDB) SetExprVersion(_ context.Context, c selfservice.ExprVersionChange, fence namespace.Fence,
	e []audit.Entry,
) error {
	if !validExprVersion(c.Expr) {
		return fmt.Errorf("%w: Expr version %q", selfservice.ErrInvalid, c.Expr)
	}

	return m.changeVersion(c.Ref, c.Number, fence, e, func(v *selfservice.Version) {
		v.Blueprint.ExprVersion = selfservice.ExprVersionName(c.Expr)
	})
}

// checkDraft checks that p publishes the stored draft, once. The caller holds
// the mutex.
func (m *memDB) checkDraft(p *selfservice.Publication) error {
	d, ok := m.drafts[p.Ref]
	if !ok || d.version != p.DraftVersion {
		return fmt.Errorf("%w: draft %s", selfservice.ErrConflict, p.Ref)
	}

	want, err := documentHash(d.blueprint)
	if err != nil {
		return err
	}

	got, err := documentHash(p.Blueprint)
	if err != nil {
		return err
	}

	if got != want {
		return fmt.Errorf("%w: the document is not the stored draft %s", selfservice.ErrInvalid, p.Ref)
	}

	for i := range m.versions[p.Ref] {
		if v := &m.versions[p.Ref][i]; v.DraftVersion == p.DraftVersion {
			return fmt.Errorf(
				"%w: %s draft %d is version %d",
				selfservice.ErrAlreadyPublished,
				p.Ref,
				p.DraftVersion,
				v.Number,
			)
		}
	}

	return nil
}

// blueprintsIn counts the blueprints of ns. The caller holds the mutex.
func (m *memDB) blueprintsIn(ns namespace.Name) int {
	n := 0

	for ref := range m.drafts {
		if ref.Namespace == ns {
			n++
		}
	}

	return n
}

// checkFixed refuses a submit of another home or another unit name than the
// request have, and other quota keys with no new reservation.
func checkFixed(have *selfservice.Request, s *selfservice.Submission) error {
	given := &s.Request
	if have.Home != given.Home || have.UnitName != given.UnitName {
		return fmt.Errorf("%w: a submit cannot change the home or the unit name", selfservice.ErrInvalid)
	}

	reserves := s.Quota != nil && s.Quota.Reservation != nil
	if !reserves && len(have.QuotaKeys) > 0 && !sameKeys(have.QuotaKeys, given.QuotaKeys) {
		return fmt.Errorf("%w: a submit cannot change the quota keys", selfservice.ErrInvalid)
	}

	return nil
}

// checkVersion checks that the pinned blueprint version exists.
func (m *memDB) checkVersion(s *selfservice.Submission) error {
	ref := selfservice.BlueprintRef{Namespace: s.Request.Ref.Namespace, Name: s.Request.Ref.Blueprint}

	if n := s.Revision.BlueprintVersion; n < 1 || n > len(m.versions[ref]) {
		return fmt.Errorf("%w: %s has no version %d", selfservice.ErrInvalid, ref, n)
	}

	return nil
}

// rowsOf checks s against the stored rows and returns the rows to write.
func (m *memDB) rowsOf(s *selfservice.Submission) (submitRows, error) {
	rows := submitRows{last: nil, req: s.Request, rev: s.Revision, supersedes: s.Supersedes != 0, gotUnit: false}
	rows.rev.KeyID = ident.NewID("")

	if err := checkSubmission(s); err != nil {
		return rows, err
	}

	have, found := m.requests[rows.req.Ref]

	if found && have.Version != rows.req.Version || !found && rows.req.Version != 0 {
		return rows, fmt.Errorf("%w: %s", selfservice.ErrConflict, rows.req.Ref)
	}

	if err := m.checkVersion(s); err != nil {
		return rows, err
	}

	if !found {
		rows.req.ID = ""

		return rows, nil
	}

	if err := checkFixed(&have, s); err != nil {
		return rows, err
	}

	last := m.revisions[selfservice.RevisionKey(have.ID, have.Last)]
	if err := checkLast(s, &last); err != nil {
		return rows, err
	}

	if len(have.QuotaKeys) == 0 {
		have.QuotaKeys = rows.req.QuotaKeys
	}

	rows.req, rows.last = have, &last

	return rows, nil
}

// supersede gives the reservation of a superseded create to the new
// revision, and moves its end time to the new deadline.
func (m *memDB) supersede(ctx context.Context, tx *memQuotaTx, s *selfservice.Submission, rows *submitRows) error {
	last, rev := rows.last, &rows.rev
	if !rows.supersedes || last == nil || last.Operation != selfservice.OperationCreate ||
		rev.Operation != selfservice.OperationCreate || last.Reservation == "" {
		return nil
	}

	if s.Quota != nil && s.Quota.Reservation != nil {
		return fmt.Errorf("%w: a supersede moves the reservation of revision %d, so the submit holds none",
			selfservice.ErrInvalid, last.Number)
	}

	if err := tx.SetEnd(ctx, last.Reservation, rev.Deadline); err != nil {
		return fmt.Errorf("supersede: %w", err)
	}

	rev.Reservation = last.Reservation

	return nil
}

// provision makes the unit of s, or checks the unit that a new request names.
func (m *memDB) provision(ctx context.Context, s *selfservice.Submission, rows *submitRows,
	tx *memUnitTx,
) error {
	if s.Provision == nil {
		if rows.last != nil || !rows.req.Unit.IsUnit() {
			rows.gotUnit = rows.req.Unit.IsUnit() && hasUnit(tx.units, rows.req.Unit)

			return nil
		}

		u := rows.req.Unit
		rows.req.Unit, rows.gotUnit = identity.Object{}, true

		return m.setUnit(&rows.req, u, tx.units)
	}

	kept, err := m.keepsUnit(&rows.req, s.Provision.Tool, rows.req.Last+1, tx.units)
	if err != nil {
		return err
	}

	rows.gotUnit = true

	if kept {
		return nil
	}

	p := *s.Provision
	p.Request = m.requestID(&rows.req)

	u, err := tx.Provision(ctx, &p)
	if err != nil {
		return err
	}

	return m.setUnit(&rows.req, u, tx.units)
}

// keepsUnit reports whether req keeps its unit for the revision number, which
// makes a unit of tool. A revision that got a unit gets no other one.
func (m *memDB) keepsUnit(
	req *selfservice.Request, tool string, number int, units map[string]ownedUnit,
) (bool, error) {
	switch {
	case !req.Unit.IsUnit():
		return false, nil
	case !hasUnit(units, req.Unit):
		return false, m.checkUnitLost(req, number)
	case req.Unit.Tool() != tool:
		return false, fmt.Errorf("%w: a unit of another tool", selfservice.ErrInvalid)
	default:
		return true, nil
	}
}

func (m *memDB) checkUnitLost(req *selfservice.Request, number int) error {
	if m.gotUnit[req.ID] == number {
		return fmt.Errorf("another unit: %w", selfservice.ErrUnitDeleted)
	}

	return nil
}

// hasUnit reports whether o is one of units, by its unit ID.
func hasUnit(units map[string]ownedUnit, o identity.Object) bool {
	for key := range units {
		have := units[key].unit
		if have.Namespace() == o.Namespace() && have.Tool() == o.Tool() && have.UnitID() == o.UnitID() {
			return true
		}
	}

	return false
}

// setUnit sets the unit of req to u, which must be one of units. A request
// keeps its unit while that unit exists.
func (m *memDB) setUnit(req *selfservice.Request, u identity.Object, units map[string]ownedUnit) error {
	if !hasUnit(units, u) {
		return fmt.Errorf("%w: the unit %s does not exist", selfservice.ErrInvalid, u)
	}

	for ref := range m.requests {
		if other := m.requests[ref]; other.Unit.UnitID() == u.UnitID() && other.ID != req.ID {
			return fmt.Errorf("%w: another request owns the unit %s", selfservice.ErrUnitName, u)
		}
	}

	if req.Unit.IsUnit() && req.Unit.UnitID() != u.UnitID() && hasUnit(units, req.Unit) {
		return fmt.Errorf("%w: the request owns the unit %s", selfservice.ErrInvalid, req.Unit)
	}

	req.Unit = u

	return nil
}

// startsOf returns the operations that the submit of rows starts, by key.
func (m *memDB) startsOf(rows *submitRows) map[string]durable.Kind {
	starts := map[string]durable.Kind{}

	if rows.rev.Origin == selfservice.OriginAPI {
		rev := rows.rev
		rev.Request, rev.Number = m.requestID(&rows.req), rows.req.Last+1
		starts[rev.Key()] = selfservice.KindStart
	}

	if rows.supersedes && rows.last != nil && rows.last.Operation == selfservice.OperationCreate &&
		rows.rev.Operation != selfservice.OperationCreate {
		starts[selfservice.QuotaKey(rows.last.Key())] = selfservice.KindQuota
	}

	return starts
}

// checkStart refuses the start key of an operation that ended.
func (m *memDB) checkStart(key string) error {
	if m.ended[key] {
		return fmt.Errorf("start %s: %w", key, durable.ErrFinished)
	}

	return nil
}

// requestID returns the ID of req, or the ID that commit gives a new one.
func (m *memDB) requestID(req *selfservice.Request) selfservice.RequestID {
	if req.ID != "" {
		return req.ID
	}

	return selfservice.RequestID(selfservice.RequestIDPrefix + strconv.Itoa(m.nextID+1))
}

// commit writes the rows of a submit that passed each check, the units and
// the counter q.
func (m *memDB) commit(rows *submitRows, units map[string]ownedUnit, q quotaState) {
	req, rev := &rows.req, &rows.rev

	if req.ID == "" {
		req.ID = m.requestID(req)
		m.nextID++
		req.CreatedAt = time.Now().UTC()
	}

	rev.Request = req.ID
	rev.Number = req.Last + 1
	rev.State = selfservice.StateAccepted
	rev.CreatedAt = time.Now().UTC()
	req.Last = rev.Number
	req.Version++
	req.UpdatedAt = rev.CreatedAt

	if rows.last != nil && rows.supersedes {
		rows.last.State, rows.last.UpdatedAt = selfservice.StateSuperseded, rev.CreatedAt
		m.revisions[selfservice.RevisionKey(rows.last.Request, rows.last.Number)] = *rows.last
	}

	if rows.gotUnit {
		m.gotUnit[req.ID] = rev.Number
	}

	m.units = units
	m.quota = q
	m.requests[req.Ref] = *req
	m.revisions[selfservice.RevisionKey(rev.Request, rev.Number)] = *rev
}

func (m *memDB) changeVersion(ref selfservice.BlueprintRef, n int, fence namespace.Fence, e []audit.Entry,
	f func(v *selfservice.Version),
) error {
	if err := checkRef(ref, n, fence, e); err != nil {
		return err
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	if err := m.checkFence(fence); err != nil {
		return err
	}

	vs := m.versions[ref]
	if n < 1 || n > len(vs) {
		return fmt.Errorf("%w: %s version %d", selfservice.ErrNotFound, ref, n)
	}

	f(&vs[n-1])
	m.audit[fence.Namespace] = append(m.audit[fence.Namespace], e...)

	return nil
}

// checkApplied checks how c says that rev was applied.
func checkApplied(
	req *selfservice.Request, rev *selfservice.Revision, c *selfservice.RevisionChange, e []audit.Entry,
) error {
	if rev.State.Terminal() {
		return selfservice.CheckRepeatedApply(rev.Applied, c.Applied, e)
	}

	id := rev.Job
	if c.Job != "" {
		id = c.Job
	}

	if err := selfservice.CheckApplied(c.To, id, c.Applied); err != nil {
		return err
	}

	if err := selfservice.CheckAppliedHome(req.Home.Kind, id, c.Applied); err != nil {
		return err
	}

	return selfservice.CheckAppliedEntry(e, c.Applied)
}

// apply writes c to req and rev. The caller holds the mutex and checked the
// transition.
func (m *memDB) apply(
	ctx context.Context, req *selfservice.Request, rev *selfservice.Revision, c selfservice.RevisionChange,
) error {
	now := time.Now().UTC()

	if err := m.changeUnit(ctx, req, rev, &c); err != nil {
		return err
	}

	if c.To != rev.State && c.To.Terminal() {
		if err := m.startQuota(rev); err != nil {
			return err
		}
	}

	rev.State = c.To
	rev.Applied = c.Applied
	rev.UpdatedAt = now

	if c.Job != "" {
		rev.Job, rev.JobVersion = c.Job, c.JobVersion
	}

	if c.Reason != "" || c.Failures != nil {
		rev.Reason, rev.Failures = selfservice.ClipReason(c.Reason), selfservice.ClipFailures(c.Failures)
	}

	if c.To == selfservice.StateApplied {
		req.Applied = rev.Number

		req.Ensure = rev.Document.Ensure
		if req.Ensure == "" {
			req.Ensure = selfservice.EnsurePresent
		}
	}

	req.Version++
	req.UpdatedAt = now
	m.requests[req.Ref] = *req
	m.revisions[selfservice.RevisionKey(rev.Request, rev.Number)] = *rev

	return nil
}

// changeUnit records the unit of c on req, or makes it.
func (m *memDB) changeUnit(
	ctx context.Context, req *selfservice.Request, rev *selfservice.Revision, c *selfservice.RevisionChange,
) error {
	switch {
	case c.Provision == nil && c.Unit.IsUnit():
		if rev.Operation != selfservice.OperationCreate && req.Unit.IsUnit() &&
			req.Unit.UnitID() != c.Unit.UnitID() && !hasUnit(m.units, req.Unit) {
			return fmt.Errorf("no create: %w", selfservice.ErrUnitDeleted)
		}

		return m.recordUnit(req, c.Unit, rev.Number)
	case c.Provision == nil:
		return nil
	case c.Unit.IsUnit() || c.To.Terminal():
		return fmt.Errorf("%w: this change makes no unit", selfservice.ErrInvalid)
	}

	return m.provisionUnit(ctx, req, rev, c.Provision)
}

// recordUnit records the unit u that the revision number got.
func (m *memDB) recordUnit(req *selfservice.Request, u identity.Object, number int) error {
	if req.Unit.IsUnit() && req.Unit.UnitID() != u.UnitID() && !hasUnit(m.units, req.Unit) {
		if err := m.checkUnitLost(req, number); err != nil {
			return err
		}
	}

	if err := m.setUnit(req, u, m.units); err != nil {
		return err
	}

	m.gotUnit[req.ID] = number

	return nil
}

// provisionUnit makes the unit asked and records it on req.
func (m *memDB) provisionUnit(
	ctx context.Context, req *selfservice.Request, rev *selfservice.Revision, asked *selfservice.Provision,
) error {
	p := *asked
	want := selfservice.BlueprintRef{Namespace: req.Ref.Namespace, Name: req.Ref.Blueprint}

	if p.Ref != req.Ref || p.Blueprint != want || p.Unit != req.UnitName || p.Version != rev.BlueprintVersion ||
		p.Tool == "" || rev.Operation != selfservice.OperationCreate {
		return fmt.Errorf("%w: not the unit of the create", selfservice.ErrInvalid)
	}

	kept, err := m.keepsUnit(req, p.Tool, rev.Number, m.units)
	if err != nil {
		return err
	}

	if kept {
		m.gotUnit[req.ID] = rev.Number

		return nil
	}

	p.Request = req.ID
	tx := newUnitTx(m, m.units)

	u, err := tx.Provision(ctx, &p)
	if err != nil {
		return err
	}

	keepEntries(m, tx)

	return m.recordUnit(req, u, rev.Number)
}

// startQuota starts the quota operation of rev, a create that ended.
func (m *memDB) startQuota(rev *selfservice.Revision) error {
	if rev.Operation != selfservice.OperationCreate {
		return nil
	}

	key := selfservice.QuotaKey(rev.Key())
	if err := m.checkStart(key); err != nil {
		return err
	}

	m.operations[key] = selfservice.KindQuota

	return nil
}

func (m *memDB) checkFence(fence namespace.Fence) error {
	if m.fences[fence.Namespace] != fence.FailoverVersion {
		return fmt.Errorf("self-service: %w", namespace.ErrFenced)
	}

	return nil
}

func noRevision() selfservice.Revision {
	var r selfservice.Revision

	return r
}

func compare[T ~string](a, b T) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	default:
		return 0
	}
}

func TestMemConformance(t *testing.T) {
	t.Parallel()

	selfservicetest.Run(t, func(_ *testing.T) selfservicetest.Harness {
		db := newMemDB()

		return selfservicetest.Harness{Requests: db, Blueprints: db, Domain: db}
	})
}

func TestMemUnitTxConformance(t *testing.T) {
	t.Parallel()

	selfservicetest.RunUnitTx(t, func(_ *testing.T) selfservicetest.UnitTxHarness { return newMemDB() })
}
