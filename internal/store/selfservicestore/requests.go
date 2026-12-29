package selfservicestore

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/internal/quota"
	"opendustpan.org/opendustpan/internal/selfservice"
	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// ListQuery is a checked filter of ListRequests, as the queries take it. An
// empty field selects every request.
type ListQuery struct {
	Namespace string
	Blueprint string
	UnitID    string
	After     string
	States    []string
	Limit     int64
}

// RequestTx is one transaction on the tables of requests and revisions. Each
// dialect implements it with its own SQL.
type RequestTx interface {
	RequestReader
	ReferenceReader
	RequestWriter
}

// ReferenceReader has the reads of a RequestTx that check what a write refers to.
type ReferenceReader interface {
	// ReservationUsed reports whether a revision of the namespace ns holds the
	// reservation id. A reservation ID is unique in its namespace.
	ReservationUsed(ctx context.Context, ns namespace.Name, id quota.ReservationID) (bool, error)
	// VersionExists reports whether version n of the blueprint ref exists.
	VersionExists(ctx context.Context, ref selfservice.BlueprintRef, n int64) (bool, error)
	// UnitExists reports whether the inventory has the unit u: its namespace,
	// its tool and its unit ID.
	UnitExists(ctx context.Context, u identity.Object) (bool, error)
	// FinalJob returns the job that wrote the last final state of the unit with
	// the ID unitID in ns. It is empty for a unit with no final state and for a
	// write with no job token.
	FinalJob(ctx context.Context, ns namespace.Name, unitID string) (job.ID, error)
}

// RequestReader has the reads of a RequestTx. A read returns false when there
// is no such row.
type RequestReader interface {
	// Now returns the time of the database.
	Now(ctx context.Context) (time.Time, error)
	// Request returns the row of ref.
	Request(ctx context.Context, ref selfservice.RequestRef) (RequestRow, bool, error)
	// RequestByID returns the row of the request id in ns.
	RequestByID(ctx context.Context, ns namespace.Name, id string) (RequestRow, bool, error)
	// RequestOfUnit returns the row of the request that owns the unit u.
	RequestOfUnit(ctx context.Context, u identity.Object) (RequestRow, bool, error)
	// Requests returns the rows that q selects, by ID.
	Requests(ctx context.Context, q *ListQuery) ([]RequestRow, error)
	// Revision returns the row of revision n of the request id.
	Revision(ctx context.Context, id string, n int64) (RevisionRow, bool, error)
	// CountRequests returns the count of requests in ns.
	CountRequests(ctx context.Context, ns namespace.Name) (int64, error)
	// CountInFlight returns the count of revisions in flight in ns.
	CountInFlight(ctx context.Context, ns namespace.Name) (int64, error)
}

// RequestWriter has the writes of a RequestTx.
type RequestWriter interface {
	// InsertRequest writes a new request.
	InsertRequest(ctx context.Context, r *RequestRow) error
	// UpdateRequest writes r at the version before r.Version, and reports
	// whether the row was at it.
	UpdateRequest(ctx context.Context, r *RequestRow) (bool, error)
	// InsertRevision writes a new revision.
	InsertRevision(ctx context.Context, r *RevisionRow) error
	// UpdateRevision writes the fields of r that can change, and reports
	// whether the row was in flight.
	UpdateRevision(ctx context.Context, r *RevisionRow) (bool, error)
	// Quota runs fn with the quota.Tx of this transaction.
	Quota(fn func(q quota.Tx) error) error
	// Provision runs a new selfservice.UnitTx on this transaction.
	Provision(ctx context.Context, p *selfservice.Provision) (identity.Object, error)
	// Start starts a durable operation, and returns the operation with the
	// start key of req: the new one, or the one that the key already has.
	Start(ctx context.Context, req durable.StartRequest) (durable.Operation, error)
	// Append appends the audit entries.
	Append(ctx context.Context, e []audit.Entry) error
}

// RequestRunner opens the transactions of a RequestStore.
type RequestRunner interface {
	// Write runs fn in one write transaction, after a check of the
	// installation state and of fence. The writes of one namespace run one
	// at a time, so a count in fn stays true until the commit.
	Write(ctx context.Context, fence namespace.Fence, fn func(RequestTx) error) error
	// WriteUnit is Write for an fn that can make a unit. It first takes each lock
	// that a create of a unit needs, in the order of the other creates.
	WriteUnit(ctx context.Context, fence namespace.Fence, fn func(RequestTx) error) error
	// Read runs fn in one snapshot.
	Read(ctx context.Context, fn func(RequestTx) error) error
}

// RequestStore is selfservice.Store over a RequestRunner. Both SQL dialects
// use it, so they apply one set of rules.
type RequestStore struct {
	run RequestRunner
}

var _ selfservice.Store = RequestStore{run: nil}

// NewRequestStore returns the store of requests over run.
func NewRequestStore(run RequestRunner) RequestStore {
	return RequestStore{run: run}
}

// writeFor returns the write of a call that makes the unit p, or no unit.
func writeFor(
	run RequestRunner, p *selfservice.Provision,
) func(context.Context, namespace.Fence, func(RequestTx) error) error {
	if p == nil {
		return run.Write
	}

	return run.WriteUnit
}

// submit is one Submit in its transaction. have is the stored request, or nil
// for a new one, and last its last revision.
type submit struct {
	now  time.Time
	tx   RequestTx
	s    *selfservice.Submission
	have *RequestRow
	last *RevisionRow
	req  RequestRow
	rev  RevisionRow
}

// Submit implements selfservice.Store.
func (c RequestStore) Submit(
	ctx context.Context, s *selfservice.Submission, fence namespace.Fence,
) (selfservice.Request, selfservice.Revision, error) {
	var (
		req selfservice.Request
		rev selfservice.Revision
	)

	if err := checkSubmission(s, fence); err != nil {
		return req, rev, err
	}

	err := writeFor(c.run, s.Provision)(ctx, fence, func(tx RequestTx) error {
		var w submit

		w.s, w.tx = s, tx

		err := w.run(ctx)
		if err != nil {
			return err
		}

		if req, err = Request(&w.req); err != nil {
			return err
		}

		rev, err = Revision(&w.rev)

		return err
	})
	if err != nil {
		return selfservice.Request{}, selfservice.Revision{}, err
	}

	return req, rev, nil
}

// run does the steps of a submit in the order that the port documents. An
// error rolls back all of them.
func (w *submit) run(ctx context.Context) error {
	var err error
	if w.now, err = w.tx.Now(ctx); err != nil {
		return err
	}

	for _, step := range []func(context.Context) error{
		w.read, w.checkVersion, w.build, w.supersede, w.checkLimits, w.quota, w.provision, w.write,
	} {
		if err := step(ctx); err != nil {
			return err
		}
	}

	return nil
}

// checkSubmission checks the fields of s that need no stored row.
//
// Defense in depth: the service computes the reference, the commit and the
// audit entries from checked values, and the fence names the namespace of its
// authorization check. This check does not rely on them.
func checkSubmission(s *selfservice.Submission, fence namespace.Fence) error {
	ref, rev := s.Request.Ref, &s.Revision

	if err := checkRequestRef(ref); err != nil {
		return err
	}

	if err := checkScopeOf(ref, fence); err != nil {
		return err
	}

	switch {
	case rev.Document.Ref() != ref:
		return fmt.Errorf(
			"%w: the document names %q, the request is %q",
			selfservice.ErrInvalid,
			rev.Document.Ref(),
			ref,
		)
	case rev.Deadline.IsZero():
		return fmt.Errorf("%w: a revision needs a deadline", selfservice.ErrInvalid)
	case s.Supersedes != 0 && rev.Origin != selfservice.OriginGit:
		return fmt.Errorf("%w: only a revision from git supersedes another one", selfservice.ErrInvalid)
	default:
	}

	if err := checkReservation(s); err != nil {
		return err
	}

	if err := checkProvision(s); err != nil {
		return err
	}

	// A submit applies nothing, so its entries must not say that it did.
	if err := selfservice.CheckAppliedEntry(s.Audit, nil); err != nil {
		return err
	}

	return checkRequired(fence, s.Audit)
}

// checkReservation checks the reservation of s against its revision. An update
// keeps the count of the units, and a destroy lowers it at its end.
func checkReservation(s *selfservice.Submission) error {
	if s.Quota == nil || s.Quota.Reservation == nil {
		return nil
	}

	if s.Revision.Operation != selfservice.OperationCreate {
		return fmt.Errorf("%w: only a create reserves a unit, not the operation %q",
			selfservice.ErrInvalid, s.Revision.Operation)
	}

	if !s.Quota.Reservation.EndsAt.Equal(s.Revision.Deadline) {
		return fmt.Errorf("%w: the reservation does not end at the deadline", selfservice.ErrInvalid)
	}

	return nil
}

// checkRequired is checkEntries for a write that needs an audit entry, so no
// caller changes a request with no record of it.
func checkRequired(fence namespace.Fence, e []audit.Entry) error {
	if len(e) == 0 {
		return fmt.Errorf("%w: a write to a request needs an audit entry", audit.ErrInvalidEntry)
	}

	return checkEntries(fence, e)
}

// checkScopeOf checks that ref is in the namespace of fence, so that a
// caller with the fence of one namespace never writes in another one.
//
// Defense in depth: each caller checks the names of ref first. The quotes keep
// a line break of a name out of the message, and do not rely on that check.
func checkScopeOf(ref selfservice.RequestRef, fence namespace.Fence) error {
	if ref.Namespace != fence.Namespace {
		return fmt.Errorf("%w: request %q, fence names %q", namespace.ErrFenced, ref, fence.Namespace)
	}

	return nil
}

// checkProvision checks that the unit to make is the one of the submit.
func checkProvision(s *selfservice.Submission) error {
	if s.Provision == nil {
		return nil
	}

	return checkProvisionOf(s.Provision, s.Request.Ref, s.Request.UnitName, &s.Revision)
}

// checkProvisionOf checks that p makes the unit with the name of the request ref
// for its create rev.
func checkProvisionOf(
	p *selfservice.Provision, ref selfservice.RequestRef, name string, rev *selfservice.Revision,
) error {
	want := selfservice.BlueprintRef{Namespace: ref.Namespace, Name: ref.Blueprint}

	if p.Ref != ref || p.Blueprint != want || p.Unit != name || p.Version != rev.BlueprintVersion || p.Tool == "" ||
		rev.Operation != selfservice.OperationCreate {
		return fmt.Errorf("%w: the unit to make is not the unit of the create of %s", selfservice.ErrInvalid, ref)
	}

	return nil
}

// read reads the stored request and its last revision, and checks that the
// submit can follow them.
func (w *submit) read(ctx context.Context) error {
	ref := w.s.Request.Ref

	have, found, err := w.tx.Request(ctx, ref)

	switch {
	case err != nil:
		return err
	case !found && w.s.Request.Version != 0:
		return fmt.Errorf("%w: %s does not exist", selfservice.ErrConflict, ref)
	case !found && w.s.Supersedes != 0:
		return fmt.Errorf("%w: %s has no revision %d", selfservice.ErrConflict, ref, w.s.Supersedes)
	case !found:
		return nil
	case have.Version != w.s.Request.Version:
		return fmt.Errorf("%w: %s is at version %d", selfservice.ErrConflict, ref, have.Version)
	default:
	}

	stored, checkErr := Request(&have)
	if checkErr != nil {
		return checkErr
	}

	if fixedErr := checkFixed(&stored, w.s); fixedErr != nil {
		return fixedErr
	}

	row, last, err := revisionIn(ctx, w.tx, &have, have.LastRevision)
	if err != nil {
		return err
	}

	w.have, w.last = &have, &row

	return checkLast(w.s, &last)
}

// checkFixed checks the fields of a request that its first submit sets for
// good, and its quota keys. The store refuses another value and never drops it
// in silence. Only a new reservation changes the keys, and a request with no
// keys takes the keys of the submit.
func checkFixed(stored *selfservice.Request, s *selfservice.Submission) error {
	given := &s.Request

	if stored.Home != given.Home || stored.UnitName != given.UnitName {
		return fmt.Errorf("%w: a submit cannot change the home or the unit name of %s",
			selfservice.ErrInvalid, stored.Ref)
	}

	reserves := s.Quota != nil && s.Quota.Reservation != nil
	if !reserves && len(stored.QuotaKeys) > 0 && !sameKeys(stored.QuotaKeys, given.QuotaKeys) {
		return fmt.Errorf("%w: a submit with no new reservation cannot change the quota keys of %s",
			selfservice.ErrInvalid, stored.Ref)
	}

	return nil
}

// checkVersion checks that the pinned blueprint version exists. A restore
// refuses a backup with a revision of a missing version, so the store never
// writes one.
func (w *submit) checkVersion(ctx context.Context) error {
	ref := selfservice.BlueprintRef{Namespace: w.s.Request.Ref.Namespace, Name: w.s.Request.Ref.Blueprint}

	found, err := w.tx.VersionExists(ctx, ref, int64(w.s.Revision.BlueprintVersion))
	if err != nil {
		return err
	}

	if !found {
		return fmt.Errorf("%w: %s has no version %d", selfservice.ErrInvalid, ref, w.s.Revision.BlueprintVersion)
	}

	return nil
}

// checkLast checks s against last, the last revision of its request.
func checkLast(s *selfservice.Submission, last *selfservice.Revision) error {
	switch {
	case s.Supersedes != 0 && s.Supersedes != last.Number:
		return fmt.Errorf("%w: revision %d is not the last one", selfservice.ErrConflict, s.Supersedes)
	case s.Supersedes != 0:
		err := selfservice.CheckSupersede(last, nil)
		if err != nil && !errors.Is(err, selfservice.ErrConflict) {
			return fmt.Errorf("%w: %w", selfservice.ErrConflict, err)
		}

		return err
	case !last.State.Terminal():
		return fmt.Errorf("%w: revision %d", selfservice.ErrInFlight, last.Number)
	default:
		return nil
	}
}

// build makes the rows of the submit. A stored request keeps its ID, names,
// home and unit.
func (w *submit) build(context.Context) error {
	ref, now := w.s.Request.Ref, codec.Millis(w.now)

	scopes, err := encodeScopes(ref, w.s.Request.QuotaKeys)
	if err != nil {
		return err
	}

	if w.have != nil {
		w.req = *w.have
		if w.req.QuotaScopesJSON == "[]" {
			w.req.QuotaScopesJSON = scopes
		}

		w.req.LastRevision++
		w.req.Version++
		w.req.UpdatedAtMs = now
	} else {
		home, err := encodeJSON("home", w.s.Request.Home, maxHomeBytes)
		if err != nil {
			return err
		}

		w.req = RequestRow{
			Namespace:       ref.Namespace.String(),
			ID:              ident.NewID(selfservice.RequestIDPrefix),
			Blueprint:       ref.Blueprint,
			Name:            ref.Name,
			HomeJSON:        home,
			Ensure:          "",
			UnitName:        w.s.Request.UnitName,
			UnitTool:        "",
			UnitID:          "",
			UnitCurrentName: "",
			UnitRevision:    0,
			QuotaScopesJSON: scopes,
			LastRevision:    1,
			AppliedRevision: 0,
			Version:         1,
			CreatedAtMs:     now,
			UpdatedAtMs:     now,
		}
	}

	return w.buildRevision(ref, now)
}

// buildRevision makes the row of the new revision. A new revision has no job
// and no end. Its reservation comes from the quota write or from the revision
// that it supersedes, never from the caller. The random key ID keeps its start
// keys apart from each key of the time before a restore.
func (w *submit) buildRevision(ref selfservice.RequestRef, now int64) error {
	rev := &w.s.Revision

	if rev.Job != "" || rev.JobVersion != 0 || rev.Reason != "" || rev.Reservation != "" || rev.KeyID != "" ||
		rev.Applied != nil {
		return fmt.Errorf(
			"%w: a new revision has no job, no reason, no reservation, no key ID and no apply",
			selfservice.ErrInvalid,
		)
	}

	doc, err := encodeJSON("document", &rev.Document, selfservice.MaxDocumentBytes)
	if err != nil {
		return err
	}

	record, err := encodeRecord(ref, rev, submitRecordBytes)
	if err != nil {
		return err
	}

	w.rev = RevisionRow{
		Namespace: ref.Namespace.String(), Blueprint: ref.Blueprint, Name: ref.Name, RequestID: w.req.ID,
		Origin: string(rev.Origin), State: string(selfservice.StateAccepted), Operation: string(rev.Operation),
		GitCommit: rev.Commit, JobID: "", SubmittedBy: rev.SubmittedBy, Agent: rev.Agent, Reason: "",
		ReservationID: "", KeyID: ident.NewID(""), DocumentJSON: doc, RecordJSON: record, Number: w.req.LastRevision,
		BlueprintVersion: int64(rev.BlueprintVersion), JobVersion: 0, DeadlineAtMs: codec.Millis(rev.Deadline),
		CreatedAtMs: now, UpdatedAtMs: now,
	}

	return nil
}

// supersede ends the last revision when the submit replaces it. A create gives
// its reservation to a new create. No revision takes over the reservation of a
// create that another operation replaces, so its quota operation starts.
func (w *submit) supersede(ctx context.Context) error {
	if w.s.Supersedes == 0 {
		return nil
	}

	w.last.State, w.last.UpdatedAtMs = string(selfservice.StateSuperseded), codec.Millis(w.now)

	if err := updateRevision(ctx, w.tx, w.last); err != nil {
		return err
	}

	switch {
	case w.last.Operation != string(selfservice.OperationCreate):
		return nil
	case w.rev.Operation != string(selfservice.OperationCreate):
		return start(ctx, w.tx, selfservice.KindQuota, selfservice.QuotaKey(w.last.key()))
	case w.last.ReservationID == "":
		return nil
	default:
		return w.takeOver(ctx)
	}
}

// takeOver moves the reservation of the superseded create to the new create.
func (w *submit) takeOver(ctx context.Context) error {
	if w.s.Quota != nil && w.s.Quota.Reservation != nil {
		return fmt.Errorf("%w: a supersede moves the reservation of revision %d, so the submit holds none",
			selfservice.ErrInvalid, w.last.Number)
	}

	id, end := quota.ReservationID(w.last.ReservationID), codec.FromMillis(w.rev.DeadlineAtMs)

	err := w.tx.Quota(func(tx quota.Tx) error { return tx.SetEnd(ctx, id, end) })
	if err != nil {
		return fmt.Errorf("supersede: %w", err)
	}

	w.rev.ReservationID = w.last.ReservationID

	return nil
}

// checkLimits checks the limits of the namespace. The revision that the submit
// supersedes has ended by now, so it does not count.
func (w *submit) checkLimits(ctx context.Context) error {
	ns := w.s.Request.Ref.Namespace

	if w.have == nil {
		n, err := w.tx.CountRequests(ctx, ns)
		if err != nil {
			return err
		}

		if n >= selfservice.MaxRequests {
			return fmt.Errorf("%w: %s has %d requests, the limit is %d",
				selfservice.ErrLimit, ns, n, selfservice.MaxRequests)
		}
	}

	n, err := w.tx.CountInFlight(ctx, ns)
	if err != nil {
		return err
	}

	if n >= selfservice.MaxInFlight {
		return fmt.Errorf("%w: %s has %d revisions in flight, the limit is %d",
			selfservice.ErrLimit, ns, n, selfservice.MaxInFlight)
	}

	return nil
}

// quota reserves, then records, in the transaction of the submit.
func (w *submit) quota(ctx context.Context) error {
	q := w.s.Quota
	if q == nil {
		return nil
	}

	at := w.now

	if q.Reservation != nil {
		if err := w.reserve(ctx, q); err != nil {
			return err
		}

		at = q.Reservation.At
	}

	err := w.tx.Quota(func(tx quota.Tx) error { return tx.Record(ctx, at, q.Requests) })
	if err != nil {
		return fmt.Errorf("record: %w", err)
	}

	return nil
}

// reserve stores the reservation of q for the new revision. Reserve returns a
// stored reservation with the same ID and keys, with no new count. So a
// reservation that a revision holds, or that ended, would let a create pass
// without a count, and it is refused.
func (w *submit) reserve(ctx context.Context, q *selfservice.QuotaWrite) error {
	ref := w.s.Request.Ref

	used, err := w.tx.ReservationUsed(ctx, ref.Namespace, q.Reservation.ID)
	if err != nil {
		return err
	}

	if used {
		return fmt.Errorf("%w: another revision holds the reservation %q", quota.ErrConflict, q.Reservation.ID)
	}

	var got quota.Reservation

	err = w.tx.Quota(func(tx quota.Tx) error {
		var reserveErr error

		got, reserveErr = tx.Reserve(ctx, *q.Reservation, q.Units)

		return reserveErr
	})
	if err != nil {
		return fmt.Errorf("reserve: %w", err)
	}

	if got.State != quota.ReservationOpen || codec.Millis(got.EndsAt) != w.rev.DeadlineAtMs {
		return fmt.Errorf("%w: the reservation %q is %s and ends at %v",
			quota.ErrConflict, got.ID, got.State, got.EndsAt)
	}

	// The settled count of a key counts the units whose request holds the
	// key. A key that only the reservation has would stop to count at the
	// settle, and a unit would pass the limit.
	if !sameKeys(q.Reservation.Keys, w.s.Request.QuotaKeys) {
		return fmt.Errorf("%w: the quota keys of %s are not the keys of the reservation %q",
			selfservice.ErrInvalid, ref, got.ID)
	}

	w.req.QuotaScopesJSON, err = encodeScopes(ref, w.s.Request.QuotaKeys)
	w.rev.ReservationID = string(got.ID)

	return err
}

// sameKeys reports whether held has each key of reserved and no other key. A
// reservation has each key one time.
func sameKeys(reserved, held []quota.Key) bool {
	for _, k := range reserved {
		if !slices.Contains(held, k) {
			return false
		}
	}

	return len(reserved) == len(held)
}

// provision makes the empty unit of the submit on the same transaction. A new
// request can also name a unit that exists. A stored request keeps its unit, and
// the new revision takes over a unit that still exists.
func (w *submit) provision(ctx context.Context) error {
	switch {
	case w.s.Provision != nil:
		return provisionUnit(ctx, w.tx, &w.req, w.s.Provision)
	case w.have != nil:
		if w.req.UnitCurrentName != "" {
			w.req.UnitRevision = w.req.LastRevision
		}

		return nil
	case w.s.Request.Unit == (identity.Object{}):
		return nil
	default:
		return setUnit(ctx, w.tx, &w.req, w.s.Request.Unit)
	}
}

// provisionUnit makes the empty unit p of r and records it on r. A request that
// has a unit keeps it, under each name that it has now. When someone deleted the
// unit after this revision got it, the create fails, so that a second run of the
// start never makes a second unit. A later create makes a new unit in place of a
// deleted one. Until then r keeps the ID of the deleted unit, because a person can
// restore that unit.
func provisionUnit(ctx context.Context, tx RequestTx, r *RequestRow, asked *selfservice.Provision) error {
	if err := checkUnitLost(r); err != nil {
		return err
	}

	if r.UnitCurrentName != "" {
		if r.UnitTool != asked.Tool {
			return fmt.Errorf("%w: request %s has a unit of the tool %q", selfservice.ErrInvalid, r.ID, r.UnitTool)
		}

		r.UnitRevision = r.LastRevision

		return nil
	}

	p := *asked
	p.Request = selfservice.RequestID(r.ID)

	u, err := tx.Provision(ctx, &p)
	if err != nil {
		return fmt.Errorf("make the unit %q: %w", p.Unit, err)
	}

	if u.Tool() != p.Tool || u.UnitName() != p.Unit {
		return fmt.Errorf("%w: the tool made the unit %q, not %q", selfservice.ErrInvalid, u, p.Unit)
	}

	return setUnit(ctx, tx, r, u)
}

// checkUnitLost refuses another unit for a revision that got a unit which someone
// deleted. UnitCurrentName is empty when the inventory has the unit no more.
func checkUnitLost(r *RequestRow) error {
	if r.UnitID != "" && r.UnitCurrentName == "" && r.UnitRevision == r.LastRevision {
		return fmt.Errorf("%w: request %s, unit %s", selfservice.ErrUnitDeleted, r.ID, r.UnitID)
	}

	return nil
}

// setUnit sets the unit of r to u. The unit must be in the namespace of r,
// have its stable ID and be in the inventory, and no other request can own it.
// A request keeps its unit while the inventory has it, so a change never
// leaves a unit that no request owns.
//
// Defense in depth: the writer of units checks the owner too, and the table
// has a unique index on the unit ID. This check does not rely on them.
func setUnit(ctx context.Context, tx RequestTx, r *RequestRow, u identity.Object) error {
	if !u.IsUnit() || u.UnitID() == "" {
		return fmt.Errorf("%w: the unit %q has no unit ID", selfservice.ErrInvalid, u)
	}

	if u.Namespace().String() != r.Namespace {
		return fmt.Errorf("%w: the unit %q of a request in %q", namespace.ErrFenced, u, r.Namespace)
	}

	exists, err := tx.UnitExists(ctx, u)
	if err != nil {
		return err
	}

	if !exists {
		return fmt.Errorf("%w: the unit %q does not exist", selfservice.ErrInvalid, u)
	}

	owner, found, err := tx.RequestOfUnit(ctx, u)
	if err != nil {
		return err
	}

	if found && owner.ID != r.ID {
		return fmt.Errorf("%w: another request owns the unit %q", selfservice.ErrUnitName, u)
	}

	if r.UnitID != u.UnitID() {
		if lost := checkUnitLost(r); lost != nil {
			return lost
		}

		if r.UnitCurrentName != "" {
			return fmt.Errorf("%w: request %s owns the unit %s", selfservice.ErrInvalid, r.ID, r.UnitCurrentName)
		}
	}

	r.UnitTool, r.UnitID, r.UnitRevision = u.Tool(), u.UnitID(), r.LastRevision

	return nil
}

// write writes the rows of the submit, the start of an API revision and the
// audit entries.
func (w *submit) write(ctx context.Context) error {
	if err := checkRows(&w.req, &w.rev); err != nil {
		return err
	}

	if w.have == nil {
		if err := w.tx.InsertRequest(ctx, &w.req); err != nil {
			return err
		}
	} else if err := updateRequest(ctx, w.tx, &w.req); err != nil {
		return err
	}

	if err := w.tx.InsertRevision(ctx, &w.rev); err != nil {
		return err
	}

	if w.rev.Origin == string(selfservice.OriginAPI) {
		if err := start(ctx, w.tx, selfservice.KindStart, w.rev.key()); err != nil {
			return err
		}
	}

	return w.tx.Append(ctx, w.s.Audit)
}

// checkRows checks the rows of a write as a read checks them, so the store
// never commits a row that it does not serve later.
func checkRows(req *RequestRow, rev *RevisionRow) error {
	if _, err := requestOf(req); err != nil {
		return err
	}

	_, err := revisionOf(rev)

	return err
}

// start starts the operation of kind with the start key key. It refuses a key
// whose operation ended: that operation never runs again, so the write would
// wait for work that nobody does.
//
// Defense in depth: the key ID of a revision and the key of a restored end are
// random, so no earlier operation has the key. A restore keeps the durable
// operations. This check does not rely on the random keys.
func start(ctx context.Context, tx RequestTx, kind durable.Kind, key string) error {
	op, err := tx.Start(ctx, durable.StartRequest{Key: key, Kind: kind, Version: 1, Input: nil})
	if err != nil {
		return err
	}

	if op.State.Terminal() {
		return fmt.Errorf("%w: the operation %s of %s is %s", durable.ErrFinished, op.ID, key, op.State)
	}

	return nil
}

func updateRequest(ctx context.Context, tx RequestTx, r *RequestRow) error {
	ok, err := tx.UpdateRequest(ctx, r)
	if err != nil {
		return err
	}

	if !ok {
		return fmt.Errorf("%w: request %s", selfservice.ErrConflict, r.ID)
	}

	return nil
}

func updateRevision(ctx context.Context, tx RequestTx, r *RevisionRow) error {
	ok, err := tx.UpdateRevision(ctx, r)
	if err != nil {
		return err
	}

	if !ok {
		return fmt.Errorf("%w: revision %d of request %s", selfservice.ErrFinished, r.Number, r.RequestID)
	}

	return nil
}

// revisionIn returns revision n of the request r, as its row and as the
// checked revision, or ErrNotFound.
func revisionIn(
	ctx context.Context, tx RequestTx, r *RequestRow, n int64,
) (RevisionRow, selfservice.Revision, error) {
	row, found, err := tx.Revision(ctx, r.ID, n)
	if err != nil {
		return RevisionRow{}, selfservice.Revision{}, err
	}

	if !found {
		return RevisionRow{}, selfservice.Revision{}, fmt.Errorf("%w: revision %d of request %s",
			selfservice.ErrNotFound, n, r.ID)
	}

	rev, err := Revision(&row)

	return row, rev, err
}

// Get implements selfservice.Store.
func (c RequestStore) Get(ctx context.Context, ref selfservice.RequestRef) (selfservice.Request, error) {
	if err := checkRequestRef(ref); err != nil {
		return selfservice.Request{}, fmt.Errorf("%w: %w", selfservice.ErrNotFound, err)
	}

	var out selfservice.Request

	err := c.run.Read(ctx, func(tx RequestTx) error {
		row, err := requestIn(ctx, tx, ref)
		if err != nil {
			return err
		}

		out, err = Request(&row)

		return err
	})
	if err != nil {
		return selfservice.Request{}, err
	}

	return out, nil
}

// GetByID implements selfservice.Store.
func (c RequestStore) GetByID(
	ctx context.Context, ns namespace.Name, id selfservice.RequestID,
) (selfservice.Request, error) {
	if err := checkRequestID(string(id)); err != nil {
		return selfservice.Request{}, fmt.Errorf("%w: %w", selfservice.ErrNotFound, err)
	}

	var out selfservice.Request

	err := c.run.Read(ctx, func(tx RequestTx) error {
		row, found, err := tx.RequestByID(ctx, ns, string(id))
		if err != nil {
			return err
		}

		if !found {
			return fmt.Errorf("%w: request %s in %s", selfservice.ErrNotFound, id, ns)
		}

		if out, err = Request(&row); err != nil {
			return err
		}

		// Defense in depth: the query has the namespace as a condition. This
		// check does not rely on it, so a row of another namespace never
		// reaches a caller who can read only ns.
		if out.Ref.Namespace != ns || out.ID != id {
			return fmt.Errorf("%w: request %s in %s", selfservice.ErrNotFound, id, ns)
		}

		return nil
	})
	if err != nil {
		return selfservice.Request{}, err
	}

	return out, nil
}

func requestIn(ctx context.Context, tx RequestTx, ref selfservice.RequestRef) (RequestRow, error) {
	row, found, err := tx.Request(ctx, ref)
	if err != nil {
		return RequestRow{}, err
	}

	if !found {
		return RequestRow{}, fmt.Errorf("%w: %s", selfservice.ErrNotFound, ref)
	}

	return row, nil
}

// Revision implements selfservice.Store.
func (c RequestStore) Revision(
	ctx context.Context, id selfservice.RequestID, n int,
) (selfservice.Revision, error) {
	if err := checkRequestID(string(id)); err != nil || n < 1 {
		return selfservice.Revision{}, fmt.Errorf("%w: revision %d of request %q", selfservice.ErrNotFound, n, id)
	}

	var out selfservice.Revision

	err := c.run.Read(ctx, func(tx RequestTx) error {
		row, found, err := tx.Revision(ctx, string(id), int64(n))
		if err != nil {
			return err
		}

		if !found {
			return fmt.Errorf("%w: revision %d of request %s", selfservice.ErrNotFound, n, id)
		}

		out, err = Revision(&row)

		return err
	})
	if err != nil {
		return selfservice.Revision{}, err
	}

	return out, nil
}

// ListRequests implements selfservice.Store. The limit 0 gives
// selfservice.DefaultListLimit requests.
func (c RequestStore) ListRequests(
	ctx context.Context, f selfservice.ListFilter,
) ([]selfservice.Request, error) {
	q, err := listQuery(&f)
	if err != nil {
		return nil, err
	}

	var out []selfservice.Request

	err = c.run.Read(ctx, func(tx RequestTx) error {
		rows, readErr := tx.Requests(ctx, &q)
		if readErr != nil {
			return readErr
		}

		out = make([]selfservice.Request, 0, len(rows))

		for i := range rows {
			req, rowErr := Request(&rows[i])
			if rowErr != nil {
				return rowErr
			}

			out = append(out, req)
		}

		return nil
	})
	if err != nil {
		return nil, err
	}

	return out, nil
}

func listQuery(given *selfservice.ListFilter) (ListQuery, error) {
	f, err := given.Checked()
	if err != nil {
		return ListQuery{}, err
	}

	q := ListQuery{
		Namespace: f.Namespace.String(), Blueprint: f.Blueprint, UnitID: f.UnitID, After: string(f.After),
		States: make([]string, 0, len(f.States)), Limit: int64(f.Limit),
	}

	for _, s := range f.States {
		q.States = append(q.States, string(s))
	}

	for _, v := range []struct{ what, text string }{
		{"namespace", q.Namespace},
		{"blueprint", q.Blueprint},
		{"unit ID", q.UnitID},
		{"request ID", q.After},
	} {
		if err := checkText(v.what, v.text); err != nil {
			return q, err
		}
	}

	return q, nil
}

// change is one write to a stored revision: its rows, and the checked
// revision before the write.
type change struct {
	now time.Time
	// quotaKey is the start key of the operation that a terminal state of a
	// create starts.
	quotaKey string
	// home is the kind of the home of the request.
	home selfservice.HomeKind
	req  RequestRow
	row  RevisionRow
	rev  selfservice.Revision
}

// readChange reads the rows of a write to revision n of ref at version.
func readChange(
	ctx context.Context, tx RequestTx, ref selfservice.RequestRef, n int, version int64,
) (change, error) {
	var (
		c   change
		err error
	)

	if c.now, err = tx.Now(ctx); err != nil {
		return c, err
	}

	if c.req, err = requestIn(ctx, tx, ref); err != nil {
		return c, err
	}

	req, err := Request(&c.req)
	if err != nil {
		return c, err
	}

	c.home = req.Home.Kind

	if c.row, c.rev, err = revisionIn(ctx, tx, &c.req, int64(n)); err != nil {
		return c, err
	}

	if c.req.Version != version {
		return c, fmt.Errorf("%w: %s is at version %d", selfservice.ErrConflict, ref, c.req.Version)
	}

	c.quotaKey = selfservice.QuotaKey(c.rev.Key())

	return c, nil
}

// write writes both rows of c with the next version of the request, and
// returns the revision.
func (c *change) write(ctx context.Context, tx RequestTx) (selfservice.Revision, error) {
	c.req.Version++
	c.req.UpdatedAtMs, c.row.UpdatedAtMs = codec.Millis(c.now), codec.Millis(c.now)

	if err := checkRows(&c.req, &c.row); err != nil {
		return selfservice.Revision{}, err
	}

	if err := updateRevision(ctx, tx, &c.row); err != nil {
		return selfservice.Revision{}, err
	}

	if err := updateRequest(ctx, tx, &c.req); err != nil {
		return selfservice.Revision{}, err
	}

	return Revision(&c.row)
}

// Change implements selfservice.Store. A change of a terminal revision to its
// own state writes only the audit entries. StateSuperseded comes only from
// Submit, which moves the reservation, so a change to it gives ErrTransition.
func (c RequestStore) Change(
	ctx context.Context, d selfservice.RevisionChange, fence namespace.Fence, e []audit.Entry,
) (selfservice.Revision, error) {
	if err := checkChange(d.Ref, fence, e); err != nil {
		return selfservice.Revision{}, err
	}

	var out selfservice.Revision

	err := writeFor(c.run, d.Provision)(ctx, fence, func(tx RequestTx) error {
		w, err := readChange(ctx, tx, d.Ref, d.Number, d.Version)
		if err != nil {
			return err
		}

		if out, err = w.move(ctx, tx, &d, e); err != nil {
			return err
		}

		return tx.Append(ctx, e)
	})
	if err != nil {
		return selfservice.Revision{}, err
	}

	return out, nil
}

// move applies d with its entries e. For a revision that ended, it checks that
// the report repeats the record and changes nothing.
func (c *change) move(
	ctx context.Context, tx RequestTx, d *selfservice.RevisionChange, e []audit.Entry,
) (selfservice.Revision, error) {
	if err := selfservice.CheckTransition(c.rev.State, d.To); err != nil {
		return selfservice.Revision{}, fmt.Errorf("change %s: %w", d.Ref, err)
	}

	if c.rev.State.Terminal() {
		return c.rev, selfservice.CheckRepeatedApply(c.rev.Applied, d.Applied, e)
	}

	if d.To == selfservice.StateSuperseded {
		return selfservice.Revision{}, fmt.Errorf("%w: only a submit from git supersedes a revision",
			selfservice.ErrTransition)
	}

	rev, err := c.apply(ctx, tx, d)
	if err != nil {
		return selfservice.Revision{}, err
	}

	return rev, selfservice.CheckAppliedEntry(e, d.Applied)
}

// checkChange checks the reference and the entries of a write to a stored
// revision.
//
// Defense in depth: the service takes the reference from its authorization
// check, and the update names the namespace too. This check does not rely on
// them.
func checkChange(ref selfservice.RequestRef, fence namespace.Fence, e []audit.Entry) error {
	if err := checkRequestRef(ref); err != nil {
		return fmt.Errorf("%w: %w", selfservice.ErrNotFound, err)
	}

	if err := checkScopeOf(ref, fence); err != nil {
		return err
	}

	return checkRequired(fence, e)
}

// record writes the end of the revision and how it was applied into the row.
//
// Defense in depth: the check of the row before its write refuses an applied
// revision with no facts too. The check here does not rely on it, so no unit
// and no operation changes first.
func (c *change) record(d *selfservice.RevisionChange) error {
	if err := selfservice.CheckApplied(d.To, job.ID(c.row.JobID), d.Applied); err != nil {
		return err
	}

	if err := selfservice.CheckAppliedHome(c.home, job.ID(c.row.JobID), d.Applied); err != nil {
		return err
	}

	ended := d.Reason != "" || d.Failures != nil
	if !ended && d.Applied == nil {
		return nil
	}

	c.rev.Applied = d.Applied
	if ended {
		c.row.Reason, c.rev.Failures = selfservice.ClipReason(d.Reason), selfservice.ClipFailures(d.Failures)
	}

	record, err := encodeRecord(c.ref(), &c.rev, maxRecordBytes)
	if err != nil {
		return err
	}

	c.row.RecordJSON = record

	return nil
}

// checkNoWrite refuses an apply with no state write when the last final state
// of the unit is a write of that job. A later writer replaces the job in that
// row, so the caller must also know from the job that its plan had no change.
// It returns ErrStateWritten.
func (c *change) checkNoWrite(ctx context.Context, tx RequestTx, a *selfservice.Applied) error {
	if a == nil || !a.Facts().NoWrite || c.req.UnitID == "" {
		return nil
	}

	last, err := tx.FinalJob(ctx, namespace.Name(c.req.Namespace), c.req.UnitID)
	if err != nil {
		return err
	}

	if last == a.Facts().Job {
		return fmt.Errorf("%w: the job %q has no apply with no state write", selfservice.ErrStateWritten, last)
	}

	return nil
}

// apply applies d to a revision in flight, and starts the operation of the
// quota when a create ends.
func (c *change) apply(
	ctx context.Context, tx RequestTx, d *selfservice.RevisionChange,
) (selfservice.Revision, error) {
	c.row.State = string(d.To)

	if d.Job != "" {
		c.row.JobID, c.row.JobVersion = string(d.Job), d.JobVersion
	}

	if err := c.record(d); err != nil {
		return selfservice.Revision{}, err
	}

	if err := c.unit(ctx, tx, d); err != nil {
		return selfservice.Revision{}, err
	}

	if err := c.checkNoWrite(ctx, tx, d.Applied); err != nil {
		return selfservice.Revision{}, err
	}

	if d.To == selfservice.StateApplied {
		c.req.AppliedRevision, c.req.Ensure = c.row.Number, string(c.rev.Document.Ensure)
		if c.req.Ensure == "" {
			c.req.Ensure = string(selfservice.EnsurePresent)
		}
	}

	if d.To.Terminal() && c.rev.Operation == selfservice.OperationCreate {
		if err := start(ctx, tx, selfservice.KindQuota, c.quotaKey); err != nil {
			return selfservice.Revision{}, err
		}
	}

	return c.write(ctx, tx)
}

// checkReplacement refuses another unit u in place of a deleted one for a revision
// that is no create. Only a create gets a unit.
func (c *change) checkReplacement(u identity.Object) error {
	if c.rev.Operation != selfservice.OperationCreate &&
		c.req.UnitID != "" && c.req.UnitCurrentName == "" && c.req.UnitID != u.UnitID() {
		return fmt.Errorf("%w: request %s, unit %s", selfservice.ErrUnitDeleted, c.req.ID, c.req.UnitID)
	}

	return nil
}

// unit records the unit of d, or makes it.
func (c *change) unit(ctx context.Context, tx RequestTx, d *selfservice.RevisionChange) error {
	named := d.Unit != (identity.Object{})

	if d.Provision == nil {
		if !named {
			return nil
		}

		if err := c.checkReplacement(d.Unit); err != nil {
			return err
		}

		return setUnit(ctx, tx, &c.req, d.Unit)
	}

	if named || d.To.Terminal() {
		return fmt.Errorf("%w: only a change of a create in flight, with no other unit, makes a unit",
			selfservice.ErrInvalid)
	}

	if err := checkProvisionOf(d.Provision, c.ref(), c.req.UnitName, &c.rev); err != nil {
		return err
	}

	return provisionUnit(ctx, tx, &c.req, d.Provision)
}

func (c *change) ref() selfservice.RequestRef {
	return selfservice.RequestRef{
		Namespace: namespace.Name(c.req.Namespace), Blueprint: c.req.Blueprint, Name: c.req.Name,
	}
}

// Extend implements selfservice.Store.
func (c RequestStore) Extend(
	ctx context.Context, d selfservice.DeadlineChange, fence namespace.Fence, e []audit.Entry,
) (selfservice.Revision, error) {
	if err := checkChange(d.Ref, fence, e); err != nil {
		return selfservice.Revision{}, err
	}

	var out selfservice.Revision

	err := c.run.Write(ctx, fence, func(tx RequestTx) error {
		w, err := readChange(ctx, tx, d.Ref, d.Number, d.Version)
		if err != nil {
			return err
		}

		if entryErr := selfservice.CheckAppliedEntry(e, nil); entryErr != nil {
			return entryErr
		}

		if out, err = w.extend(ctx, tx, d.Deadline); err != nil {
			return err
		}

		return tx.Append(ctx, e)
	})
	if err != nil {
		return selfservice.Revision{}, err
	}

	return out, nil
}

// extend moves the deadline of a revision in flight and the end time of its
// reservation to deadline.
func (c *change) extend(ctx context.Context, tx RequestTx, deadline time.Time) (selfservice.Revision, error) {
	end := codec.Millis(deadline)

	switch {
	case c.rev.State.Terminal():
		return selfservice.Revision{}, fmt.Errorf("%w: the revision is %s", selfservice.ErrFinished, c.rev.State)
	case end <= c.row.DeadlineAtMs:
		return selfservice.Revision{}, fmt.Errorf("%w: the deadline %v is not after %v",
			selfservice.ErrInvalid, deadline, c.rev.Deadline)
	case !c.rev.ExtendDue(c.now):
		return selfservice.Revision{}, fmt.Errorf("%w: the deadline %v can move only from %v before it",
			selfservice.ErrInvalid, c.rev.Deadline, selfservice.ExtendLead)
	default:
	}

	if c.rev.Reservation != "" {
		err := tx.Quota(func(q quota.Tx) error {
			return q.SetEnd(ctx, c.rev.Reservation, codec.FromMillis(end))
		})
		if err != nil {
			return selfservice.Revision{}, fmt.Errorf("extend: %w", err)
		}
	}

	c.row.DeadlineAtMs = end

	return c.write(ctx, tx)
}
