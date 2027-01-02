package jobstore

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"time"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/internal/source"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/idempotency"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/setting"
)

// Page sizes of List.
const (
	// DefaultLimit is the page size of a List with Limit 0.
	DefaultLimit = 100
	// MaxLimit is the largest page size of List.
	MaxLimit = 1000
)

// ErrDamaged reports a stored row that this version cannot read: a job body
// that does not decode, or a plan, log or chunk row that disagrees with
// itself. It is job.ErrDamaged.
var ErrDamaged = job.ErrDamaged

// createAttempts is how many times Create runs when two creates with one
// idempotency key race. The second attempt finds the first job.
const createAttempts = 2

// Store serves job.Store and job.FreezeStore from one Runner.
type Store struct {
	run Runner
	// fresh says if the approval of a destroy needs a fresh step, from the
	// stored value of the setting. Nil requires the step (fail closed).
	fresh FreshResolver
	keep  idempotency.Retention
}

var (
	_ job.Store              = (*Store)(nil)
	_ job.FreezeStore        = (*Store)(nil)
	_ job.FinalVersionReader = (*Store)(nil)
)

// FreshResolver says whether the installation requires a fresh step: for the
// approval of a destroy and for a gate with a fresh authentication window.
// It gets the database value of the setting freshAuthEnabled that the write
// transaction read, and nil when no row holds it. It applies the effective
// value of the setting: the static layer, then the database value, then the
// default. An error means that the step is required.
type FreshResolver func(stored *string) (required bool, err error)

// KeyExpiredAction is the action of the audit entry that the store appends
// when it clears the idempotency key of a job that is older than the key
// retention.
const KeyExpiredAction = "job:key-expired"

// New returns the job stores over run. keep is the retention of a job-start
// key: a key names its job for keep from the creation of that job. Its
// resolver is nil, so the store requires each fresh step until SetFreshResolver
// runs.
func New(run Runner, keep idempotency.Retention) *Store {
	return &Store{run: run, fresh: nil, keep: keep}
}

// SetFreshResolver sets the resolver that says if the installation
// requires a fresh step. The server sets it once, before the store serves a
// request. With no resolver, the store requires each fresh step.
func (s *Store) SetFreshResolver(r FreshResolver) {
	s.fresh = r
}

// freshFunc reports whether the installation requires a fresh step, in the
// transaction tx.
type freshFunc func(ctx context.Context, tx Tx) (bool, error)

// alwaysFresh is a freshFunc for a write that reads no setting: the step is
// always required (fail closed).
func alwaysFresh(context.Context, Tx) (bool, error) {
	return true, nil
}

// approvesDestroy reports whether the approval ap approves the destroy job j.
// checkDestroyProof uses the answer of the setting for such an approval.
func approvesDestroy(j *job.Job, ap *job.Approval) bool {
	return ap != nil && ap.Verdict == job.VerdictApprove && j.Spec.Operation == job.OperationDestroy
}

// fillsWindow reports whether ap approves for a gate of the current phase of j
// that has a fresh authentication window.
func fillsWindow(j *job.Job, ap *job.Approval) bool {
	if ap == nil || ap.Verdict != job.VerdictApprove || j.Current < 0 || j.Current >= len(j.Phases) {
		return false
	}

	return slices.ContainsFunc(j.Phases[j.Current].Gates, func(g job.Gate) bool { return namesWindow(&g, ap) })
}

// passesGates reports whether the event ev moves j past the gates of its
// current phase.
func passesGates(j *job.Job, ev job.Event) bool {
	return (ev == job.EventApproved || ev == job.EventDispatch) && j.Current >= 0 && j.Current < len(j.Phases) &&
		len(j.Phases[j.Current].Gates) > 0
}

// namesWindow reports whether g is an approval gate with a window that ap
// names.
func namesWindow(g *job.Gate, ap *job.Approval) bool {
	return g.Type != job.GateConfirmation && g.FreshAuth.Set && slices.Contains(ap.For, g.Name)
}

// rulesFor reads the clock of tx and returns the rules of a write to the job
// j. It calls readFresh only when the approval of c approves the destroy j or
// fills a gate with a fresh authentication window, and when c passes the gates
// of the current phase. For any other change, the rules require the fresh step
// without a read: no rule uses the answer, and true fails closed.
func rulesFor(ctx context.Context, tx Tx, j *job.Job, c *job.Change, readFresh freshFunc) (writeRules, error) {
	now, err := tx.Now(ctx)
	if err != nil {
		return writeRules{}, err
	}

	fresh := true

	if approvesDestroy(j, c.Approval) || fillsWindow(j, c.Approval) || passesGates(j, c.Event) {
		fresh, err = readFresh(ctx, tx)
		if err != nil {
			return writeRules{}, err
		}
	}

	return writeRules{now: now, freshRequired: fresh, approverFound: false, approverKind: ""}, nil
}

// freshRequired reports whether the installation requires a fresh step, in the
// transaction tx. The stored value is read in tx, so the rule uses the
// value that the write commits with. With no resolver, or when the resolver
// fails, the step is required (fail closed). A failed read of the row fails
// the write.
func freshRequired(ctx context.Context, r FreshResolver, tx Tx) (bool, error) {
	value, found, err := tx.SettingValue(ctx, setting.SettingFreshAuthEnabled)
	if err != nil {
		return false, fmt.Errorf("read the fresh authentication setting: %w", err)
	}

	if r == nil {
		return true, nil
	}

	var stored *string
	if found {
		stored = &value
	}

	required, err := r(stored)
	// Fail closed: a resolver that cannot read the setting requires the step.
	if err != nil {
		required = true
	}

	return required, nil
}

// Create implements job.Store.
//
//nolint:gocritic // hugeParam: the signature of job.Store takes the job by value.
func (s *Store) Create(ctx context.Context, j job.Job, d *durable.StartRequest, fence namespace.Fence,
	e []audit.Entry,
) (job.Job, bool, error) {
	return s.createJob(ctx, &createRequest{job: &j, dispatch: d, fetch: nil, fence: fence, entries: e})
}

// checkCreateNoneKind refuses an approval of a destroy with the authentication
// none unless the approver is a person. Create writes the approvals of a job as
// given, so the kind of each approver is read here, in the write transaction,
// before the insert. A principal that is not found, a kind that is not a
// person, and a failed lookup are all refused. The lookup error is not
// returned, so no driver error reaches the caller.
//
// Defense in depth: the handler and the service check the kind too, and Apply
// checks it again for each later approval. This check stays so that a new
// caller of Create cannot store the approval.
//
// Apply refuses the authentication none on a job that is not a destroy
// (checkNoneAuth). Create accepts it on such a job, so that the scenario with
// no step and the setting off stays reachable.
func checkCreateNoneKind(ctx context.Context, tx Tx, j *job.Job) error {
	if j.Spec.Operation != job.OperationDestroy {
		return nil
	}

	for i := range j.Phases {
		for k := range j.Phases[i].Approvals {
			ap := &j.Phases[i].Approvals[k]
			if ap.Auth != job.ConfirmAuthNone {
				continue
			}

			kind, found, err := tx.PrincipalKind(ctx, ap.Subject, "")
			if err != nil || !found || kind != identity.KindPerson {
				return fmt.Errorf("%w: a destroy with the authentication none needs an approval by a person",
					job.ErrAuthStale)
			}
		}
	}

	return nil
}

// Get implements job.Store.
func (s *Store) Get(ctx context.Context, id job.ID) (job.Job, error) {
	var out job.Job

	err := s.run.Read(ctx, func(tx Tx) error {
		r, ok, err := tx.Job(ctx, id)
		if err != nil {
			return err
		}

		if !ok {
			return job.ErrNotFound
		}

		out, err = jobOf(&r)

		return err
	})

	return out, err
}

// JobOfKey implements job.Store.
func (s *Store) JobOfKey(ctx context.Context, ns namespace.Name, key string) (job.Job, bool, error) {
	if key == "" {
		return noJob(), false, nil
	}

	var (
		out   job.Job
		found bool
	)

	err := s.run.Read(ctx, func(tx Tx) error {
		row, ok, err := tx.JobByKey(ctx, ns, key)
		if err != nil || !ok {
			return err
		}

		out, err = jobOf(&row)
		if err != nil {
			return err
		}

		now, err := tx.Now(ctx)
		if err != nil {
			return err
		}

		expired, err := s.keep.Expired(out.CreatedAt, now)
		found = !expired

		return err
	})
	if err != nil || !found {
		return noJob(), false, err
	}

	return out, true, nil
}

// List implements job.Store.
func (s *Store) List(ctx context.Context, f job.Filter) (job.Page, error) {
	limit := f.Limit
	if limit <= 0 {
		limit = DefaultLimit
	}

	limit = min(limit, MaxLimit)

	var out job.Page

	err := s.run.Read(ctx, func(tx Tx) error {
		rows, err := tx.List(ctx, Query{
			Namespace: f.Namespace, UnitID: f.UnitID, States: f.States, Limit: limit, After: f.After,
			StateChangedBeforeMs: millisOrZero(f.StateChangedBefore),
			StateChangedAfterMs:  millisOrZero(f.StateChangedAfter),
		})
		if err != nil {
			return err
		}

		out = pageOf(rows, limit)

		return nil
	})

	return out, err
}

// GetDamaged implements job.Store.
func (s *Store) GetDamaged(ctx context.Context, id job.ID) (job.DamagedRow, namespace.Name, error) {
	var (
		out job.DamagedRow
		ns  namespace.Name
	)

	err := s.run.Read(ctx, func(tx Tx) error {
		r, ok, err := tx.Job(ctx, id)
		if err != nil {
			return err
		}

		if !ok {
			return job.ErrNotFound
		}

		if _, err = jobOf(&r); err == nil {
			return fmt.Errorf("%w: job %s is not damaged", job.ErrInvalid, id)
		}

		out = job.DamagedRow{ID: r.ID, UnitID: r.UnitID, Reason: DamageReason(err), State: r.State, Version: r.Version}
		ns = r.Namespace

		return nil
	})

	return out, ns, err
}

// CancelDamaged implements job.Store.
func (s *Store) CancelDamaged(
	ctx context.Context, id job.ID, fence namespace.Fence, e []audit.Entry,
) (job.DamagedCancel, error) {
	if err := checkEntries(e, fence); err != nil {
		return job.DamagedCancel{}, err
	}

	var stored job.DamagedCancel

	err := s.run.Write(ctx, fence, func(tx Tx) error {
		r, ok, err := tx.Job(ctx, id)
		if err != nil {
			return err
		}

		// A row of another namespace is not the job of this fence: the
		// store answers as it does for an unknown ID.
		if !ok || r.Namespace != fence.Namespace {
			return job.ErrNotFound
		}

		// A cancel through this path does not stop the durable operation of
		// the job, so it is only for a row that no other path can read.
		// Defense in depth: the caller checks that Get gives ErrDamaged;
		// this check stays so that a new caller cannot cancel a readable
		// job here.
		if _, err = jobOf(&r); err == nil {
			return fmt.Errorf("%w: job %s is not damaged", job.ErrInvalid, id)
		}

		if r.State.Terminal() {
			return fmt.Errorf("%w: job %s is %s", job.ErrFinished, id, r.State)
		}

		err = cancelRow(ctx, tx, &r, e)
		stored = job.DamagedCancel{
			Version:   r.Version,
			CreatedAt: time.UnixMilli(r.CreatedMs).UTC(),
			ChangedAt: time.UnixMilli(r.StateChangedMs).UTC(),
		}

		return err
	})
	if err != nil {
		return job.DamagedCancel{}, err
	}

	return stored, nil
}

// cancelRow ends the damaged row r as failed at the version after its own, updates
// it in the transaction tx and appends the audit entries e. The state is not
// canceled: nobody can read the steps of the row, so a change can have begun.
func cancelRow(ctx context.Context, tx Tx, r *Row, e []audit.Entry) error {
	now, err := tx.Now(ctx)
	if err != nil {
		return err
	}

	prev := r.Version
	r.State, r.Wait, r.Version = job.StateFailed, job.WaitNone, prev+1
	r.UpdatedMs, r.StateChangedMs = now.UnixMilli(), now.UnixMilli()

	changed, err := tx.UpdateJob(ctx, *r, prev)
	if err != nil {
		return err
	}

	if !changed {
		return job.ErrConflict
	}

	return tx.AppendAudit(ctx, e)
}

// Orphans implements job.Store.
func (s *Store) Orphans(ctx context.Context, limit int) ([]job.Orphan, []job.DamagedRow, error) {
	if limit <= 0 {
		return nil, nil, nil
	}

	var (
		out     []job.Orphan
		damaged []job.DamagedRow
	)

	err := s.run.Read(ctx, func(tx Tx) error {
		rows, err := tx.Orphans(ctx, min(limit, MaxLimit))
		if err != nil {
			return err
		}

		for i := range rows {
			j, err := jobOf(&rows[i].Row)
			if err != nil {
				if !errors.Is(err, job.ErrDamaged) {
					return err
				}

				damaged = append(damaged, job.DamagedRow{
					ID: rows[i].Row.ID, UnitID: rows[i].Row.UnitID, Reason: DamageReason(err),
					State: rows[i].Row.State, Version: rows[i].Row.Version,
				})

				continue
			}

			out = append(out, job.Orphan{Job: j, Missing: rows[i].Missing})
		}

		return nil
	})

	return out, damaged, err
}

// FinalVersion implements job.FinalVersionReader.
func (s *Store) FinalVersion(ctx context.Context, ns namespace.Name, unitID string) (job.FinalVersion, bool, error) {
	if ns == "" {
		return job.FinalVersion{}, false, fmt.Errorf("%w: the namespace of a final version is empty", job.ErrInvalid)
	}

	if unitID == "" {
		return job.FinalVersion{}, false, fmt.Errorf("%w: the unit of a final version is empty", job.ErrInvalid)
	}

	var (
		out job.FinalVersion
		ok  bool
	)

	err := s.run.Read(ctx, func(tx Tx) error {
		row, found, err := tx.FinalVersion(ctx, ns, unitID)
		if err != nil {
			return err
		}

		if !found {
			return nil
		}

		out = job.FinalVersion{
			UnitID:    row.UnitID,
			VersionID: row.VersionID,
			Commit:    row.Commit,
			Job:       row.Job,
			At:        row.At,
		}
		ok = true

		return nil
	})
	if err != nil {
		return job.FinalVersion{}, false, fmt.Errorf("final version of unit %s: %w", unitID, err)
	}

	return out, ok, nil
}

// CreateFreeze implements job.FreezeStore.
func (s *Store) CreateFreeze(ctx context.Context, f job.Freeze, fence namespace.Fence, e audit.Entry) error {
	if err := f.Validate(); err != nil {
		return err
	}

	if f.Namespace != fence.Namespace {
		return fmt.Errorf("%w: freeze %s names namespace %q, the fence names %q", job.ErrInvalid, f.ID, f.Namespace,
			fence.Namespace)
	}

	if f.ID == "" {
		return fmt.Errorf("%w: a freeze needs an ID", job.ErrInvalid)
	}

	entries := []audit.Entry{e}
	if err := checkEntries(entries, fence); err != nil {
		return err
	}

	return s.run.Write(ctx, fence, func(tx Tx) error {
		now, err := tx.Now(ctx)
		if err != nil {
			return err
		}

		// Defense in depth: the unique index of the open freezes refuses a
		// second open freeze too. This check stays so that the refusal does not
		// depend on the index, and so that it names the active freeze.
		id, active, err := tx.ActiveFreeze(ctx, f.Namespace, now)
		if err != nil {
			return err
		}

		if active {
			return fmt.Errorf("%w: freeze %s is active", job.ErrFreezeActive, id)
		}

		err = tx.InsertFreeze(ctx, FreezeRow{
			ID: f.ID, Namespace: f.Namespace, Reason: f.Reason, StartsMs: f.StartsAt.UnixMilli(),
			EndsMs: millisOrZero(f.EndsAt), CreatedBy: f.CreatedBy, EndedBy: "",
		})
		if err != nil {
			return err
		}

		return tx.AppendAudit(ctx, entries)
	})
}

// DenyStart implements job.StartDenier. It appends the entry of a refused start in
// one fenced transaction and changes nothing else.
func (s *Store) DenyStart(ctx context.Context, fence namespace.Fence, e audit.Entry) error {
	if e.Outcome != audit.OutcomeDenied {
		return fmt.Errorf("%w: the entry of a refused start has the outcome %q", job.ErrInvalid, audit.OutcomeDenied)
	}

	entries := []audit.Entry{e}
	if err := checkEntries(entries, fence); err != nil {
		return fmt.Errorf("%w: %w", job.ErrInvalid, err)
	}

	return s.run.Write(ctx, fence, func(tx Tx) error {
		return tx.AppendAudit(ctx, entries)
	})
}

// EndFreeze implements job.FreezeStore. A freeze that has not started yet
// ends at its start, so that it is never active.
func (s *Store) EndFreeze(ctx context.Context, id, by string, fence namespace.Fence, e audit.Entry) error {
	entries := []audit.Entry{e}
	if err := checkEntries(entries, fence); err != nil {
		return err
	}

	return s.run.Write(ctx, fence, func(tx Tx) error {
		f, ok, err := tx.Freeze(ctx, id)
		if err != nil {
			return err
		}

		if !ok || f.Namespace != fence.Namespace {
			return job.ErrNotFound
		}

		now, err := tx.Now(ctx)
		if err != nil {
			return err
		}

		nowMs := now.UnixMilli()
		if f.EndsMs != 0 && nowMs >= f.EndsMs {
			return job.ErrFinished
		}

		if err := tx.SetFreezeEnd(ctx, id, max(nowMs, f.StartsMs), by); err != nil {
			return err
		}

		return tx.AppendAudit(ctx, entries)
	})
}

// ListFreezes implements job.FreezeStore.
func (s *Store) ListFreezes(
	ctx context.Context, ns namespace.Name, since time.Time, page job.FreezePage,
) ([]job.Freeze, error) {
	// Defense in depth: the adapters bind the limit as a placeholder and the
	// service and the handler check the page size too; this check stays so that
	// a new caller never reads an unbounded or a negative page.
	if err := page.Validate(); err != nil {
		return nil, err
	}

	after := FreezeAfter{StartsMs: math.MinInt64, ID: ""}
	if page.After.ID != "" {
		after = FreezeAfter{StartsMs: page.After.StartsAt.UnixMilli(), ID: page.After.ID}
	}

	var out []job.Freeze

	err := s.run.Read(ctx, func(tx Tx) error {
		rows, err := tx.Freezes(ctx, ns, since.UnixMilli(), after, page.Limit)
		if err != nil {
			return err
		}

		for _, r := range rows {
			// Defense in depth: the route and the freeze gate refuse an empty ID
			// too; this check stays so that a damaged row never reaches a caller
			// as a freeze that no cursor can follow.
			if r.ID == "" {
				return fmt.Errorf("%w: a freeze of namespace %s has an empty ID", job.ErrFreezeDamaged, ns)
			}

			f := job.Freeze{
				ID: r.ID, Namespace: r.Namespace, Reason: r.Reason, StartsAt: time.UnixMilli(r.StartsMs).UTC(),
				EndsAt: time.Time{}, CreatedBy: r.CreatedBy, EndedBy: r.EndedBy,
			}
			if r.EndsMs != 0 {
				f.EndsAt = time.UnixMilli(r.EndsMs).UTC()
			}

			out = append(out, f)
		}

		return nil
	})
	if err != nil {
		return nil, err
	}

	return out, nil
}

// createRequest is what one create stores: the job, its dispatch, the request of
// its source snapshot, the fence of its namespace and its audit entries.
type createRequest struct {
	job      *job.Job
	dispatch *durable.StartRequest
	// fetch is nil for a job with no source snapshot.
	fetch   *source.Request
	fence   namespace.Fence
	entries []audit.Entry
}

// unitReadError keeps the refusal of an ordinary job start. A delivery can
// distinguish a failed read from a missing unit without the driver error.
type unitReadError struct{}

func (unitReadError) Error() string {
	return "the unit of the job could not be checked: " + job.ErrInvalid.Error() + ": " + job.ErrUnitOutsideFence.Error()
}

func (unitReadError) Unwrap() []error { return []error{job.ErrInvalid, job.ErrUnitOutsideFence} }

func (unitReadError) Is(target error) bool { return target == job.ErrCheckUnavailable }

// checkUnitNamespace returns job.ErrInvalid and job.ErrUnitOutsideFence unless the unit ID of j names a
// live unit of the namespace ns. An unknown unit ID and a failed read refuse
// the job (fail closed).
//
// Defense in depth: checkNewJob checks the namespace of the reference, and the
// service and the handler resolve the unit. This read stays so that a caller
// with a forged reference cannot reach a unit of another namespace.
func checkUnitNamespace(ctx context.Context, tx Tx, j *job.Job, ns namespace.Name) error {
	unitNS, found, err := tx.UnitNamespace(ctx, j.Spec.Unit.UnitID())
	if err != nil {
		// Fail closed: a failed read is a refusal, so that the service writes
		// its denial entry. The text is fixed: it holds no driver text, so that
		// no caller can read the cause of the failure from the error.
		return unitReadError{}
	}

	if !found || unitNS != ns {
		// The text is fixed: it names no namespace that owns the unit and no
		// unit ID of another namespace.
		return fmt.Errorf("the unit of the job is not a live unit of the namespace of the fence: %w: %w",
			job.ErrInvalid, job.ErrUnitOutsideFence)
	}

	return nil
}

// createJob checks req and stores its job.
func (s *Store) createJob(ctx context.Context, req *createRequest) (job.Job, bool, error) {
	if err := checkNewJob(req.job, req.dispatch, req.fence); err != nil {
		return job.Job{}, false, err
	}

	if err := checkEntries(req.entries, req.fence); err != nil {
		return job.Job{}, false, err
	}

	for attempt := 1; ; attempt++ {
		stored, created, err := s.createOnce(ctx, req)
		if errors.Is(err, ErrKeyIndex) && attempt < createAttempts {
			continue
		}

		return stored, created, err
	}
}

// readFresh is the freshFunc that reads the setting in tx with the resolver of
// the store.
func (s *Store) readFresh(ctx context.Context, tx Tx) (bool, error) {
	return freshRequired(ctx, s.fresh, tx)
}

// createIn stores the job of req in the transaction tx, or returns the job that
// its idempotency key already names.
func (s *Store) createIn(ctx context.Context, tx Tx, req *createRequest) (job.Job, bool, error) {
	j, d, e := req.job, req.dispatch, req.entries

	now, err := tx.Now(ctx)
	if err != nil {
		return job.Job{}, false, err
	}

	first, ok, err := s.sameKey(ctx, tx, j, now, e)
	if err != nil || ok {
		return first, false, err
	}

	if newErr := checkNew(ctx, tx, j, req.fence.Namespace); newErr != nil {
		return job.Job{}, false, newErr
	}

	if kindErr := checkCreateNoneKind(ctx, tx, j); kindErr != nil {
		return job.Job{}, false, kindErr
	}

	if sourceErr := startSource(ctx, tx, req); sourceErr != nil {
		return job.Job{}, false, sourceErr
	}

	stored := *j
	stored.Phases = clonePhases(j.Phases)
	stored.State, stored.Version, stored.CreatedAt, stored.UpdatedAt = job.StateQueued, 1, now, now
	stored.StateChangedAt = now

	// A job whose first gate needs approval is stored in awaiting-approval,
	// in this transaction, so that no queued job with a closed gate is ever
	// visible to the code that dispatches queued jobs.
	if j.State == job.StateAwaitingApproval {
		stored.State, stored.Wait, stored.WaitsFor = job.StateAwaitingApproval, job.WaitNone, ""
	}

	if d != nil {
		if err := s.dispatchNew(ctx, tx, &stored, d, now); err != nil {
			return job.Job{}, false, err
		}
	}

	if err := insert(ctx, tx, &stored); err != nil {
		return job.Job{}, false, err
	}

	t := transition{from: "", next: &stored, at: now, by: actorOf(e)}
	if err := appendNotice(ctx, tx, t); err != nil {
		return job.Job{}, false, err
	}

	return stored, true, tx.AppendAudit(ctx, e)
}

// checkNew checks the unit and the limits of a new job j of the namespace ns.
func checkNew(ctx context.Context, tx Tx, j *job.Job, ns namespace.Name) error {
	if err := checkUnitNamespace(ctx, tx, j, ns); err != nil {
		return err
	}

	if err := checkProfilesLive(ctx, tx, j, ns); err != nil {
		return err
	}

	return checkLimits(ctx, tx, j.Spec.Unit.Namespace(), j.Spec.Unit.UnitID())
}

// dispatchNew dispatches the first phase of the new job j. It counts the gates
// of the phase, as the event of a dispatch does.
func (s *Store) dispatchNew(ctx context.Context, tx Tx, j *job.Job, d *durable.StartRequest, now time.Time) error {
	rules := writeRules{now: now, freshRequired: true, approverFound: false, approverKind: ""}

	if passesGates(j, job.EventDispatch) {
		fresh, err := s.readFresh(ctx, tx)
		if err != nil {
			return err
		}

		rules.freshRequired = fresh
	}

	if err := checkGates(j, job.EventDispatch, rules); err != nil {
		return err
	}

	if err := startDispatch(ctx, tx, j, d, dispatchTimes{notBefore: time.Time{}, now: now}); err != nil {
		return err
	}

	j.State = job.StateDispatched

	return nil
}

// createOnce stores the job of req in one transaction, or returns the job that
// its idempotency key already names. created is true for a new job.
func (s *Store) createOnce(ctx context.Context, req *createRequest) (job.Job, bool, error) {
	var (
		out     job.Job
		created bool
	)

	err := s.run.Write(ctx, req.fence, func(tx Tx) error {
		var err error

		out, created, err = s.createIn(ctx, tx, req)

		return err
	})
	if err != nil {
		return job.Job{}, false, err
	}

	return out, created, nil
}

func millisOrZero(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}

	return t.UnixMilli()
}

// nextUpdateAt returns the update time of a write to a job whose stored
// update time is stored, at the clock time now. The store keeps Unix
// milliseconds, so the result is at least one millisecond after stored. Two
// writes in one millisecond of the clock still move the update time.
func nextUpdateAt(now, stored time.Time) time.Time {
	if now.UnixMilli() <= stored.UnixMilli() {
		return time.UnixMilli(stored.UnixMilli() + 1).UTC()
	}

	return now
}

// checkNewJob returns job.ErrInvalid for a job that Create cannot store.
//
// Defense in depth: the service checks the same fields before it calls the
// store, and this check stays so that a new caller cannot store a job with
// no unit ID, or a job of another namespace than its fence.
func checkNewJob(j *job.Job, d *durable.StartRequest, fence namespace.Fence) error {
	switch {
	case j.ID == "":
		return fmt.Errorf("%w: a job needs an ID", job.ErrInvalid)
	case !j.Spec.Unit.IsUnit() || j.Spec.Unit.UnitID() == "":
		return fmt.Errorf("%w: the unit of job %s needs a unit reference with a unit ID", job.ErrInvalid, j.ID)
	case j.Spec.Unit.Namespace() != fence.Namespace:
		return fmt.Errorf("%w: job %s names namespace %q, the fence names %q", job.ErrInvalid, j.ID,
			j.Spec.Unit.Namespace(), fence.Namespace)
	case j.State != job.StateQueued && j.State != job.StateAwaitingApproval:
		return fmt.Errorf("%w: job %s starts in state %q, not queued or awaiting-approval", job.ErrInvalid, j.ID,
			j.State)
	case j.State == job.StateAwaitingApproval && d != nil:
		return fmt.Errorf("%w: job %s waits for approval, so it has no dispatch", job.ErrInvalid, j.ID)
	case j.Current < 0 || j.Current > len(j.Phases):
		return fmt.Errorf("%w: job %s has current phase %d of %d", job.ErrInvalid, j.ID, j.Current, len(j.Phases))
	default:
		return nil
	}
}

// checkEntries returns the audit error for an entry that fails validation or
// names another namespace than the fence.
func checkEntries(e []audit.Entry, fence namespace.Fence) error {
	for i := range e {
		if err := e[i].Validate(); err != nil {
			return fmt.Errorf("audit entry: %w", err)
		}

		if e[i].Namespace != fence.Namespace {
			return fmt.Errorf("%w: entry names %q, fence names %q", audit.ErrInvalidEntry, e[i].Namespace,
				fence.Namespace)
		}
	}

	return nil
}

// sameKey returns the job that the idempotency key of j already names, and
// false when j has no key or the key names no job. It returns
// job.ErrKeyConflict when the key names a live job with another spec. A job
// that is older than the retention at now is expired: sameKey clears its key in
// this transaction, appends an audit entry for the clear, and the new job takes
// the key. The entry copies the actor fields of e[0], the entry of the new start.
func (s *Store) sameKey(ctx context.Context, tx Tx, j *job.Job, now time.Time,
	e []audit.Entry,
) (job.Job, bool, error) {
	if j.IdempotencyKey == "" {
		return noJob(), false, nil
	}

	row, ok, err := tx.JobByKey(ctx, j.Spec.Unit.Namespace(), j.IdempotencyKey)
	if err != nil || !ok {
		return noJob(), false, err
	}

	first, err := jobOf(&row)
	if err != nil {
		return noJob(), false, err
	}

	expired, err := s.keep.Expired(first.CreatedAt, now)
	if err != nil {
		return noJob(), false, fmt.Errorf("check the retention of the key of job %s: %w", first.ID, err)
	}

	if expired {
		return noJob(), false, clearExpiredKey(ctx, tx, expiredKey{old: &first, newUnit: j.Spec.Unit}, now, e)
	}

	// The server resolves the base commit and the delivery of a job with edits
	// at each start, so its spec can differ in a retry.
	if job.SameEditStart(&first, j) {
		return first, true, nil
	}

	same, err := sameRequest(&first, j)
	if err != nil {
		return noJob(), false, err
	}

	if !same {
		return noJob(), false, job.ErrKeyConflict
	}

	return first, true, nil
}

// sameRequest reports whether a and b come from one request. The stable ID of
// the starter and the request hash decide. The hash covers what the spec does
// not hold: the reason, and the pool and location as the caller named them. A job
// that has a hash and a retry with another one are two requests under one key.
// Two jobs with the same hash can have other steps and another evidence of them,
// because the source of the execution settings can change between two starts at
// the same time.
func sameRequest(a, b *job.Job) (bool, error) {
	if a.StartedByID != b.StartedByID || a.RequestHash != b.RequestHash {
		return false, nil
	}

	x, y := a.Spec, b.Spec

	if a.RequestHash != "" {
		x, y = x.WithExecution(job.Execution{}), y.WithExecution(job.Execution{})
		x.Steps, y.Steps = nil, nil
	}

	return sameSpec(&x, &y)
}

// expiredKey is the expired job that holds a key and the unit of the new
// start that uses the key.
type expiredKey struct {
	old     *job.Job
	newUnit identity.Object
}

// clearExpiredKey clears the key of the expired job old in the transaction tx
// and appends the audit entry of the clear. The entry names the unit of old
// and newUnit, the unit of the new start. The two units may differ: the key
// belongs to the principal of the start, so the clear needs no check on the
// unit of old. It returns ErrKeyIndex when the
// clear found a newer version of the old row: another start took the key, and
// Create runs again and reads the new job.
func clearExpiredKey(ctx context.Context, tx Tx, c expiredKey, now time.Time, e []audit.Entry) error {
	old, newUnit := c.old, c.newUnit

	// Defense in depth: the caller gives the entries too; this check stays so
	// that a new caller cannot clear a key without a record.
	if len(e) == 0 {
		return fmt.Errorf(
			"%w: %w: the start gives no audit entry for the clear of the key of job %s",
			job.ErrInvalid,
			audit.ErrInvalidEntry,
			old.ID,
		)
	}

	entries, err := keyExpiredEntries(e, old, newUnit, now)
	if err != nil {
		return err
	}

	// Defense in depth: AppendAudit validates the entry too; this check stays
	// so that the key is not cleared when an adapter appends the entry
	// without its own check.
	if err := entries[0].Validate(); err != nil {
		return fmt.Errorf(
			"validate the audit entry of the clear of the key of job %s: %w: %w",
			old.ID,
			job.ErrInvalid,
			err,
		)
	}

	prev := old.Version
	old.IdempotencyKey, old.Version = "", prev+1
	old.UpdatedAt = nextUpdateAt(now, old.UpdatedAt)

	if err := updateClearingKey(ctx, tx, old, prev); err != nil {
		if errors.Is(err, job.ErrConflict) {
			return ErrKeyIndex
		}

		return err
	}

	return tx.AppendAudit(ctx, entries)
}

// keyExpiredEntries returns the audit entry of the clear of the key of the
// expired job old: it has the actor fields of the entry of the new start, the
// unit of old, the ID of old, and the reason for the clear, which names the
// unit of the new start. It returns
// audit.ErrInvalidEntry when the start gives no entry, so that a caller that
// clears a key cannot write no record.
func keyExpiredEntries(e []audit.Entry, old *job.Job, newUnit identity.Object, now time.Time) ([]audit.Entry, error) {
	// Defense in depth: clearExpiredKey refuses a start with no entry too;
	// this check stays so that a new caller cannot clear a key with no
	// record.
	if len(e) == 0 {
		return nil, fmt.Errorf(
			"%w: %w: the start gives no audit entry for the clear of the key of job %s",
			job.ErrInvalid,
			audit.ErrInvalidEntry,
			old.ID,
		)
	}

	start := e[0]
	unit := old.Spec.Unit

	// Defense in depth: the SQL WHERE of JobByKey and jobOf scope the key to
	// one namespace too; this check stays so that an entry can never name a
	// unit of another namespace than the start. It does not rely on them.
	if unit.Namespace() != newUnit.Namespace() || unit.Namespace() != start.Namespace {
		// The wrap of job.ErrInvalid makes the service write a denial entry
		// with a fixed reason. The text names no unit and no namespace.
		return nil, fmt.Errorf(
			"%w: %w: the old unit, the new unit and the start entry of the clear of the key of job %s are not in one namespace",
			job.ErrInvalid,
			audit.ErrInvalidEntry,
			old.ID,
		)
	}

	entry := audit.Entry{
		At:            now.UTC(),
		Namespace:     start.Namespace,
		Subject:       start.Subject,
		IDPSubject:    start.IDPSubject,
		TokenID:       start.TokenID,
		Action:        KeyExpiredAction,
		Object:        unit.String(),
		Version:       "",
		ValuePath:     "",
		ValueCount:    nil,
		Changes:       nil,
		SourceIP:      start.SourceIP,
		UserAgent:     start.UserAgent,
		Channel:       start.Channel,
		Kind:          audit.KindChange,
		Outcome:       audit.OutcomeSuccess,
		RequestID:     "",
		ObjectID:      "",
		PrevHash:      "",
		Hash:          "",
		Sequence:      0,
		FenceVersion:  0,
		PrincipalKind: start.PrincipalKind,
		JobID:         string(old.ID),
		Reason: fmt.Sprintf(
			"the idempotency key of job %s on unit ID %s is older than the key retention; the new start is on unit ID %s",
			old.ID,
			unitIDText(unit),
			unitIDText(newUnit),
		),
		Origin: nil,
	}

	return []audit.Entry{entry}, nil
}

// noUnitID is the text for a unit reference that has no stable ID.
const noUnitID = "(none)"

// invalidUnitID is the text for a unit ID that is not in the stable ID format.
const invalidUnitID = "(invalid)"

// unitIDText returns the stable ID of a unit reference for the reason of an
// audit entry. A label of a unit can be 100 characters long in each part, so
// the reason names the ID, which has a fixed small size. A reference with no
// ID gives noUnitID: the text shows the gap, and the clear still succeeds.
func unitIDText(o identity.Object) string {
	id := o.UnitID()
	if id == "" {
		return noUnitID
	}

	// Defense in depth: decodeUnit checks the unit ID of a stored row too;
	// this check stays so that a unit reference from another source can
	// never put a hidden rune or free text into the reason. It does not
	// rely on the decode or on Entry.Validate.
	if !ident.ValidSlug(id, maxUnitIDLength) {
		return invalidUnitID
	}

	return id
}

// sameSpec reports whether two specs encode to the same JSON. When the server
// resolved the commit of both from their ref, the commit does not count.
// A retry also ignores any change in the pinned profile revisions.
func sameSpec(a, b *job.Spec) (bool, error) {
	if a.RevisionSource().Resolved() && b.RevisionSource().Resolved() {
		first, err := withoutResolved(a)
		if err != nil {
			return false, err
		}

		second, err := withoutResolved(b)
		if err != nil {
			return false, err
		}

		a, b = &first, &second
	}

	first, second := encodeSpec(a), encodeSpec(b)
	first.Profiles, second.Profiles = nil, nil

	x, err := json.Marshal(first)
	if err != nil {
		return false, fmt.Errorf("encode spec: %w", err)
	}

	y, err := json.Marshal(second)
	if err != nil {
		return false, fmt.Errorf("encode spec: %w", err)
	}

	return bytes.Equal(x, y), nil
}

// insert stores j as a new row.
func insert(ctx context.Context, tx Tx, j *job.Job) error {
	r, err := rowOf(j)
	if err != nil {
		return err
	}

	err = tx.InsertJob(ctx, r)
	if errors.Is(err, ErrHolderIndex) {
		return fmt.Errorf("%w: %w", job.ErrUnitBusy, err)
	}

	return err
}

// update replaces the row of version prev with j. It never sets or changes
// the idempotency key of the row. A write that changes the state of the job
// calls updateAndNotify, so that the change has its notification.
func update(ctx context.Context, tx CloseTx, j *job.Job, prev int64) error {
	r, err := rowOf(j)
	if err != nil {
		return err
	}

	return updateRow(ctx, tx, r, prev)
}

// updateClearingKey replaces the row of version prev with j and clears the
// stored idempotency key. Only clearExpiredKey calls it.
func updateClearingKey(ctx context.Context, tx CloseTx, j *job.Job, prev int64) error {
	r, err := rowOf(j)
	if err != nil {
		return err
	}

	r.MarkClearKey()

	return updateRow(ctx, tx, r, prev)
}

// updateRow replaces the row of version prev with r. It clears the stored key
// only for a row that carries the clear signal.
func updateRow(ctx context.Context, tx CloseTx, r Row, prev int64) error {
	ok, err := tx.UpdateJob(ctx, r, prev)
	if errors.Is(err, ErrHolderIndex) {
		return fmt.Errorf("%w: %w", job.ErrUnitBusy, err)
	}

	if err != nil {
		return err
	}

	if !ok {
		return job.ErrConflict
	}

	return nil
}

// rowOf returns the row of j.
func rowOf(j *job.Job) (Row, error) {
	body, err := encodeBody(j)
	if err != nil {
		return Row{}, err
	}

	r := Row{
		ID: j.ID, Namespace: j.Spec.Unit.Namespace(), NamespaceID: j.NamespaceID, UnitID: j.Spec.Unit.UnitID(), Seq: 0,
		State: j.State, Wait: j.Wait, Phase: j.Current, Changes: false, Operation: "", Key: j.IdempotencyKey,
		clearKey: false, Version: j.Version, Body: body, CreatedMs: j.CreatedAt.UnixMilli(),
		UpdatedMs: j.UpdatedAt.UnixMilli(), StateChangedMs: j.StateChangedAt.UnixMilli(),
	}

	if j.Current < len(j.Phases) {
		r.Changes = j.Phases[j.Current].Kind.Changes()
		r.Operation = j.Phases[j.Current].Operation
	}

	return r, nil
}

// jobOf returns the job that a row holds. It returns an error that wraps
// ErrDamaged for a row whose body does not decode, and for a row whose body
// names another namespace or another unit than the row.
func jobOf(r *Row) (job.Job, error) {
	j := job.Job{
		ID:          r.ID,
		NamespaceID: r.NamespaceID,
		Spec:        emptySpec(),
		State:       r.State,
		Wait:        r.Wait,
		WaitsFor:    "",
		Reason:      "",
		Phases:      nil,
		Current:     r.Phase,
		StartedBy:   "",
		Source:      "",
		Agent:       "",
		AgentMode:   "",
		BreakGlass:  nil,
		Trigger:     nil,
		Delivery:    nil,
		Closed:      nil,
		Intent:      nil, NoPush: nil,
		Cleanup:          nil,
		Verification:     job.VerificationNone,
		VerificationNote: nil,
		IdempotencyKey:   r.Key,
		RequestHash:      "",
		Version:          r.Version,
		CreatedAt:        time.UnixMilli(r.CreatedMs).UTC(),
		UpdatedAt:        time.UnixMilli(r.UpdatedMs).UTC(),
		StateChangedAt:   time.UnixMilli(r.StateChangedMs).UTC(),
		StartedByID:      "",
		StartedWith:      "",
		Restored:         nil,
	}

	// A backup left out the body of this job. The reason says so, and the row
	// is a damaged row in every other way.
	if r.Body == backup.LeftOutJobBody {
		return job.Job{}, fmt.Errorf("%w: %w: job %s", ErrDamaged, errBodyLeftOut, r.ID)
	}

	if err := decodeBody(r.Body, &j); err != nil {
		return job.Job{}, fmt.Errorf("%w: %w", ErrDamaged, err)
	}

	// Defense in depth: the namespace and the unit of the row decide the fence
	// and the one-change rule. A body that names another namespace or another
	// unit than its row is damaged, for example by a restored backup, and the
	// store answers with an error and never with the job.
	if j.Spec.Unit.Namespace() != r.Namespace || j.Spec.Unit.UnitID() != r.UnitID {
		return job.Job{}, fmt.Errorf("%w: %w: job %s", ErrDamaged, errRowUnit, r.ID)
	}

	return j, nil
}

// pageOf returns the page of rows: the jobs that decode, the damaged rows
// that do not, and the cursor of the last row of a full page. Every error of
// jobOf is a damage.
func pageOf(rows []Row, limit int) job.Page {
	out := job.Page{Jobs: nil, Damaged: nil, After: ""}

	for i := range rows {
		j, err := jobOf(&rows[i])
		if err != nil {
			out.Damaged = append(out.Damaged, job.DamagedRow{
				ID: rows[i].ID, UnitID: rows[i].UnitID, Reason: DamageReason(err),
				State: rows[i].State, Version: rows[i].Version,
			})

			continue
		}

		out.Jobs = append(out.Jobs, j)
	}

	// A full page may have rows behind it: the cursor of the next page is
	// the last row read, whether it decoded or not.
	if len(rows) == limit {
		out.After = rows[len(rows)-1].ID
	}

	return out
}

// cloneJob returns a copy of j that shares no slice with it.
func cloneJob(j *job.Job) job.Job {
	out := *j
	out.Phases = clonePhases(j.Phases)

	return out
}

func clonePhases(in []job.Phase) []job.Phase {
	out := slices.Clone(in)

	for i := range out {
		out[i].Steps = slices.Clone(out[i].Steps)
		out[i].Earlier = slices.Clone(out[i].Earlier)
		out[i].ProxyLogs = cloneProxyLogs(out[i].ProxyLogs)
		out[i].Gates = job.CloneGates(out[i].Gates)
		out[i].Approvals = slices.Clone(out[i].Approvals)
		for k := range out[i].Approvals {
			out[i].Approvals[k] = out[i].Approvals[k].Clone()
		}
	}

	return out
}

// cloneProxyLogs copies the log versions too, because the end of a phase
// changes them. No write changes an end mark in place.
func cloneProxyLogs(in []job.ProxyLog) []job.ProxyLog {
	out := slices.Clone(in)

	for i := range out {
		if out[i].Log != nil {
			log := *out[i].Log
			out[i].Log = &log
		}
	}

	return out
}

// emptySpec returns the spec that decodeBody fills.
func emptySpec() job.Spec {
	return job.Spec{
		Unit:           identity.Object{},
		Operation:      "",
		Purpose:        "",
		Executor:       "",
		Location:       job.Location{Connection: "", Repository: "", Ref: "", Directory: "", Revision: ""},
		LocationSource: "",
		Steps:          nil,
		Pool:           "",
		Profiles:       nil,
		Edits:          nil,
		Delivery:       "",
		Defaulted:      nil,
		RefProtected:   false,
	}
}

// noJob returns the job that a lookup answers when it finds none.
func noJob() job.Job {
	return job.Job{
		ID:          "",
		NamespaceID: "",
		Spec:        emptySpec(),
		State:       "",
		Wait:        "", WaitsFor: "",
		Reason:     "",
		Phases:     nil,
		Current:    0,
		StartedBy:  "",
		Source:     "",
		Agent:      "",
		AgentMode:  "",
		BreakGlass: nil,
		Trigger:    nil,
		Delivery:   nil,
		Closed:     nil,
		Intent:     nil, NoPush: nil,
		Cleanup:          nil,
		Verification:     job.VerificationNone,
		VerificationNote: nil,
		IdempotencyKey:   "",
		RequestHash:      "",
		Version:          0,
		CreatedAt:        time.Time{},
		UpdatedAt:        time.Time{},
		StateChangedAt:   time.Time{},
		StartedByID:      "",
		StartedWith:      "",
		Restored:         nil,
	}
}

// Decode returns the job that the row r holds. It returns an error that wraps
// job.ErrDamaged for a row that this version cannot read: a body that does not
// decode, and a body that names another namespace or another unit than the
// row. The drift store reads a job with it, so that it never trusts a row that
// the job store would refuse.
func Decode(r *Row) (job.Job, error) {
	return jobOf(r)
}

// CheckBackupRow is the one check of a job row of a backup. The restore calls
// it on each staged row, and backup check calls it on each row of the backup
// tables, so the two never disagree. It returns nil for a row that jobOf
// reads, and for the row of an ended job whose body the backup left out: such
// a job holds no unit and runs nothing. A job that did not end is refused
// without its body, and so is a row whose job ID or unit ID is not valid. It
// returns a *backup.DamagedJobError with the job ID, the unit ID and the reason
// for a row that it does not read.
func CheckBackupRow(r *Row) error {
	if r.Body == backup.LeftOutJobBody && r.State.Terminal() {
		// No body goes through the checks of jobOf here, so this branch checks
		// the IDs itself: the server shows them and writes them to the audit log.
		// An empty unit ID is allowed, as in a body.
		if !job.ValidID(r.ID) || (r.UnitID != "" && !ident.ValidSlug(r.UnitID, maxUnitIDLength)) {
			return backup.NewDamagedJobError(string(r.ID), r.UnitID, backup.ReasonLeftOutRowID)
		}

		return nil
	}

	if _, err := jobOf(r); err != nil {
		return backup.NewDamagedJobError(string(r.ID), r.UnitID, DamageReason(err))
	}

	return nil
}
