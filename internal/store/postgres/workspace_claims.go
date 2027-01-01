package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"time"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/auditlock"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/manuallock"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
)

var (
	_ workspace.ClaimStore   = (*Store)(nil)
	_ workspace.ClaimDeleted = (*Store)(nil)
)

// WithClaims implements workspace.ClaimStore. The transaction takes the
// namespace row FOR UPDATE (the fence, and the order of the audit appends of
// the namespace) and then the workspace row FOR UPDATE, so two registrations on
// one workspace run one after the other and the second reads the claims that
// the first committed.
//
// The namespace row lock also orders the audit appends: every registration of
// the namespace, on any of its workspaces, waits for the one before it, so each
// entry reads the last entry of the chain that the one before it committed. The
// claims of two workspaces of one namespace therefore run one after the other
// too, and the chain stays valid.
//
// Defense in depth: each of the two locks orders the registrations of one
// workspace alone. The namespace row lock comes from the audited write, and the
// workspace row lock stays so that the claims of one workspace stay ordered if
// the helper of the audited write changes its lock. Neither lock relies on the
// other, and the unique key of the claim sequence refuses a second insert with
// the same number.
func (s *Store) WithClaims(
	ctx context.Context, ws workspace.ID, fence namespace.Fence, fn func(tx workspace.ClaimTx) error,
) error {
	return s.inFencedUpdateTx(ctx, fence, func(locked auditlock.Tx) error {
		q := locked.Queries()

		if err := lockWorkspaceForClaims(ctx, q, ws, fence); err != nil {
			return err
		}

		return fn(&workspaceClaimTx{locked: locked, q: q, ws: ws, fence: fence, pending: ""})
	})
}

// lockWorkspaceForClaims checks that the workspace is a live workspace of the
// namespace of the fence. A workspace of another namespace reads as missing.
func lockWorkspaceForClaims(ctx context.Context, q *db.Queries, ws workspace.ID, fence namespace.Fence) error {
	_, err := q.LockWorkspaceForClaims(ctx, db.LockWorkspaceForClaimsParams{
		ID: ws.String(), Namespace: fence.Namespace.String(),
	})
	if errors.Is(err, sql.ErrNoRows) {
		return workspace.ErrNotFound
	}

	if err != nil {
		return fmt.Errorf("lock workspace for claims: %w", err)
	}

	return nil
}

// workspaceClaimTx is the view of one workspace inside WithClaims.
type workspaceClaimTx struct {
	pending string
	locked  auditlock.Tx
	q       *db.Queries
	ws      workspace.ID
	fence   namespace.Fence
}

// CheckHoldReleaseClaims refuses a new lineage while another holder can
// still upload state. The workspace lock orders this read with new claims
// and renewals. The caller must also check the exact open holds, running
// jobs and state lock, and publish in this same transaction.
func (t *workspaceClaimTx) CheckHoldReleaseClaims(ctx context.Context) error {
	return checkHoldReleaseClaims(ctx, t.q, t.ws)
}

func checkHoldReleaseClaims(ctx context.Context, q *db.Queries, ws workspace.ID) error {
	now, err := storeNow(ctx, q)
	if err != nil {
		return fmt.Errorf("read the time for a change hold: %w", err)
	}

	c, err := q.GetCompetingChangeHoldClaim(ctx, db.GetCompetingChangeHoldClaimParams{
		WorkspaceID: ws.String(), NowMs: now,
	})
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read a competing apply claim: %w", err)
	}

	return &changehold.ClaimInUseError{Claim: c.ID, Job: c.JobID, Principal: c.Principal}
}

// Workspace implements workspace.ClaimTx. It reads the row in the
// transaction, after the claim lock, so a lock that committed before the claim
// lock is in it.
func (t *workspaceClaimTx) Workspace(ctx context.Context) (workspace.Workspace, error) {
	row, err := t.q.ReadWorkspaceByID(ctx, t.ws.String())
	if errors.Is(err, sql.ErrNoRows) {
		return workspace.Workspace{}, workspace.ErrNotFound
	}

	if err != nil {
		return workspace.Workspace{}, fmt.Errorf("select workspace: %w", err)
	}

	w := workspaceFromRow(row.Workspace, row.NamespaceID)
	w.InCollection = row.InCollection

	return w, nil
}

// ManualLocks implements workspace.ClaimTx. It reads the locks through the
// queries of the transaction, never through the lock service. A workspace that
// the inventory does not hold is an error, so the check fails closed.
func (t *workspaceClaimTx) ManualLocks(ctx context.Context) ([]manuallock.Lock, error) {
	locks, err := coveringLocksOfUnitID(ctx, t.q, t.fence.Namespace, t.ws.String())
	if errors.Is(err, manuallock.ErrNotLocked) {
		return nil, nil
	}

	return locks, err
}

// Claims implements workspace.ClaimTx.
func (t *workspaceClaimTx) Claims(ctx context.Context) ([]workspace.Claim, error) {
	return readWorkspaceClaims(ctx, t.q, t.ws)
}

// CurrentVersion implements workspace.ClaimTx. A version that the join does not find
// has the bit ClientEncryptedUnknown.
func (t *workspaceClaimTx) CurrentVersion(
	ctx context.Context,
) (workspace.StateVersionID, workspace.ClientEncrypted, error) {
	row, err := t.q.GetWorkspaceCurrentVersionBit(ctx, t.ws.String())
	if errors.Is(err, sql.ErrNoRows) {
		return "", workspace.ClientEncryptedUnknown, workspace.ErrNotFound
	}

	if err != nil {
		return "", workspace.ClientEncryptedUnknown, fmt.Errorf("select the current state version: %w", err)
	}

	if row.CurrentStateVersionID == "" {
		return "", workspace.ClientEncryptedNo, nil
	}

	return workspace.StateVersionID(row.CurrentStateVersionID),
		codec.ClientEncryptedOf(clientEncryptedBit(row.ClientEncrypted)), nil
}

// Touches implements workspace.ClaimTx.
func (t *workspaceClaimTx) Touches(ctx context.Context) ([]workspace.ClaimTouch, error) {
	rows, err := t.q.ListWorkspaceClaimTouches(ctx, t.ws.String())
	if err != nil {
		return nil, fmt.Errorf("select claim touches: %w", err)
	}

	out := make([]workspace.ClaimTouch, 0, len(rows))

	for i := range rows {
		addresses, parseErr := codec.ParseClaimAddresses(rows[i].Addresses)
		if parseErr != nil {
			return nil, parseErr
		}

		touch := workspace.ClaimTouch{
			Version: workspace.StateVersionID(rows[i].VersionID), FinalizedAt: codec.FromMillis(rows[i].FinalizedAtMs),
			Addresses: addresses,
			All:       rows[i].AllAddresses,
		}

		// A damaged row fails the read, so the touched-base check fails
		// closed and never reads it as no touch.
		if validErr := workspace.ValidateClaimTouch(&touch); validErr != nil {
			return nil, fmt.Errorf("%w: touch of version %s: %w", codec.ErrClaimRow, touch.Version, validErr)
		}

		out = append(out, touch)
	}

	return out, nil
}

// Insert implements workspace.ClaimTx. The claim and its audit entry commit
// together, or neither does.
func (t *workspaceClaimTx) Insert(ctx context.Context, c workspace.Claim, entry audit.Entry) error {
	// Defense in depth: the registry validates the claim and the entry too.
	// These checks stay so that a new caller of the store cannot write a claim
	// that the registry refuses, or a claim with no valid audit entry.
	if err := workspace.ValidateNewClaim(c); err != nil {
		return err
	}

	if c.WorkspaceID != t.ws {
		return fmt.Errorf("%w: claim names workspace %s, transaction holds %s",
			workspace.ErrClaimInvalid, c.WorkspaceID, t.ws)
	}

	if err := workspace.CheckClaimEntry(t.fence, entry); err != nil {
		return err
	}

	if err := t.refuseUnderHold(ctx, c.JobID); err != nil {
		return err
	}

	addresses, err := codec.ClaimAddressesText(c.Addresses)
	if err != nil {
		return err
	}

	err = t.q.InsertWorkspaceClaim(ctx, db.InsertWorkspaceClaimParams{
		ID:             c.ID,
		WorkspaceID:    c.WorkspaceID.String(),
		Base:           c.Base.String(),
		NoState:        c.NoState,
		Addresses:      addresses,
		Principal:      c.Principal,
		JobID:          c.JobID,
		TriggerName:    c.Trigger,
		StartedAtMs:    codec.Millis(c.StartedAt),
		LeaseEndsAtMs:  codec.LeaseMillis(c.LeaseEndsAt),
		State:          string(c.State),
		BlockerID:      c.BlockerID,
		OverlapAddress: c.OverlapAddress,
		StrictCase:     string(c.StrictCase),
		RefusalCase:    string(c.RefusalCase),
		PlanID:         c.PlanID,
	})
	if err != nil {
		return fmt.Errorf("insert claim: %w", err)
	}

	if _, err = appendAuditEntry(ctx, t.locked, entry); err != nil {
		return fmt.Errorf("append audit entry: %w", err)
	}

	t.pending = c.ID
	return nil
}

// EndSuperseded implements workspace.ClaimTx.
func (t *workspaceClaimTx) EndSuperseded(ctx context.Context, claimID, planID string, at time.Time) error {
	claims, err := t.Claims(ctx)
	if err != nil {
		return err
	}

	i := slices.IndexFunc(claims, func(c workspace.Claim) bool {
		return c.ID == claimID && c.JobID != "" && c.State == workspace.ClaimAccepted
	})
	if i < 0 {
		return fmt.Errorf("%w: accepted claim %s", workspace.ErrClaimNotFound, claimID)
	}

	newest, err := newestPlanOfJob(ctx, t.q, t.fence.Namespace, claims[i].JobID)
	if err != nil {
		return err
	}

	if planID == "" || newest != planID {
		return fmt.Errorf("%w: job %s", workspace.ErrClaimPlanChanged, claims[i].JobID)
	}

	return t.endAccepted(ctx, &claims[i], claimEnd{at: at, cause: workspace.SupersededCause(claims[i].PlanID, planID)})
}

// EndExpired implements workspace.ClaimTx.
func (t *workspaceClaimTx) EndExpired(ctx context.Context, claimID string, at time.Time) error {
	claims, err := t.Claims(ctx)
	if err != nil {
		return err
	}

	i := slices.IndexFunc(claims, func(c workspace.Claim) bool { return c.ID == claimID && c.LeaseEnded(at) })
	if i < 0 {
		return fmt.Errorf("%w: claim %s with an ended lease", workspace.ErrClaimNotFound, claimID)
	}

	return t.endAccepted(ctx, &claims[i], claimEnd{at: at, cause: workspace.ClaimEndedByExpiry})
}

// Waits implements workspace.ClaimTx.
func (t *workspaceClaimTx) Waits(ctx context.Context) ([]workspace.ClaimWait, error) {
	rows, err := t.q.ListWorkspaceClaimWaits(ctx, t.ws.String())
	if err != nil {
		return nil, fmt.Errorf("list claim waits: %w", err)
	}
	waits := make([]workspace.ClaimWait, len(rows))
	for i := range rows {
		r := &rows[i]
		waits[i] = workspace.ClaimWait{
			NamespaceID: namespace.ID(r.NamespaceID),
			WorkspaceID: workspace.ID(r.WorkspaceID),
			Seq:         r.Seq,
			JobID:       r.JobID,
			ClaimID:     r.ClaimID,
			PlanID:      r.PlanID,
			HolderID:    r.HolderID,
			Principal:   r.Principal,
			Trigger:     r.TriggerName,
			StrictCase: workspace.StrictCase(
				r.StrictCase,
			),
			HolderCase:  workspace.StrictCase(r.HolderCase),
			SuccessorID: r.SuccessorID,
		}
	}
	if err := workspace.ValidateClaimWaits(ctx, t, waits); err != nil {
		return nil, err
	}
	return waits, nil
}

// InsertWait implements workspace.ClaimTx.
func (t *workspaceClaimTx) InsertWait(ctx context.Context, r workspace.ClaimWait) error {
	if add, err := workspace.CheckWaitAppend(ctx, t, r, t.pending); err != nil || !add {
		return err
	}
	n, err := t.q.InsertWorkspaceClaimWait(ctx, db.InsertWorkspaceClaimWaitParams{
		NamespaceID: r.NamespaceID.String(),
		WorkspaceID: r.WorkspaceID.String(),
		Seq:         r.Seq,
		JobID:       r.JobID,
		ClaimID:     r.ClaimID,
		PlanID:      r.PlanID,
		HolderID:    r.HolderID,
		Principal:   r.Principal,
		TriggerName: r.Trigger,
		StrictCase:  string(r.StrictCase),
		HolderCase:  string(r.HolderCase),
		SuccessorID: r.SuccessorID,
	})
	if err != nil {
		return fmt.Errorf("insert claim wait: %w", err)
	}
	if n != 1 {
		return workspace.ErrInvalidWait
	}

	return nil
}

// endAccepted ends the accepted claim c of the workspace with its audit entry.
func (t *workspaceClaimTx) endAccepted(ctx context.Context, c *workspace.Claim, why claimEnd) error {
	w, err := t.Workspace(ctx)
	if err != nil {
		return err
	}

	n, err := endClaims(ctx, t.locked, t.fence.Namespace,
		[]endingClaim{{ID: c.ID, WorkspaceID: t.ws.String(), JobID: c.JobID, Name: w.Ref.Name.String()}}, why)
	if err != nil {
		return err
	}

	if n != 1 {
		return fmt.Errorf("%w: accepted claim %s", workspace.ErrClaimNotFound, c.ID)
	}

	return nil
}

// refuseUnderHold refuses a new claim of the job on a held workspace. It sits at
// the write of the claim, so no caller of the store registers one without it.
func (t *workspaceClaimTx) refuseUnderHold(ctx context.Context, jobID string) error {
	w, err := t.Workspace(ctx)
	if err != nil {
		return err
	}

	return refuseUnderHold(ctx, t.q, changehold.Write{Job: jobID, NewClaim: true},
		holdUnitOfWorkspace(w.Ref, t.ws.String()), workspace.ErrLocked)
}

// readWorkspaceClaims reads the claims of a workspace in accept order.
func readWorkspaceClaims(ctx context.Context, q *db.Queries, ws workspace.ID) ([]workspace.Claim, error) {
	rows, err := q.ListWorkspaceClaims(ctx, ws.String())
	if err != nil {
		return nil, fmt.Errorf("select claims: %w", err)
	}

	out := make([]workspace.Claim, 0, len(rows))

	for i := range rows {
		claim, convErr := codec.ClaimFromRow(codec.ClaimRow(rows[i]))
		if convErr != nil {
			return nil, convErr
		}

		out = append(out, claim)
	}

	return out, nil
}

// ListClaims implements workspace.ClaimStore.
func (s *Store) ListClaims(ctx context.Context, ws workspace.ID) ([]workspace.Claim, error) {
	return readWorkspaceClaims(ctx, s.queries, ws)
}

// ListClaimJobs implements workspace.ClaimStore.
func (s *Store) ListClaimJobs(
	ctx context.Context, ns namespace.Name, after string, limit int,
) ([]string, error) {
	if limit < 1 {
		return []string{}, nil
	}

	jobs, err := s.queries.ListWorkspaceClaimJobs(ctx, db.ListWorkspaceClaimJobsParams{
		AfterJob: after, Namespace: ns.String(), MaxRows: int64(limit),
	})
	if err != nil {
		return nil, fmt.Errorf("select the jobs of the claims: %w", err)
	}

	if jobs == nil {
		jobs = []string{}
	}

	return jobs, nil
}

// EndClaimsByJob implements workspace.ClaimStore. Each ended claim writes an
// audit entry in the same transaction.
func (s *Store) EndClaimsByJob(
	ctx context.Context, fence namespace.Fence, jobID, cause string, at time.Time,
) (int, error) {
	// Defense in depth: the registry checks the cause before it calls the
	// store, and the audit entry checks it again. This check stays so that a
	// new caller of the store cannot end a claim for a cause that the code
	// did not write, and it does not rely on them.
	if !workspace.ValidClaimEndCause(cause) {
		return 0, fmt.Errorf("%w: unknown cause of the end of the claims of job %s", workspace.ErrClaimInvalid, jobID)
	}

	if jobID == "" {
		return 0, nil
	}

	var n int

	err := s.inFencedUpdateTx(ctx, fence, func(locked auditlock.Tx) error {
		q := locked.Queries()

		// Defense in depth: the claim expiry reads the job and its operation
		// before it calls the store, and ends nothing for a live run. This
		// check stays so that a renewal or a takeover between that read and
		// this end, a server clock that runs ahead of the clock of the store,
		// or a new caller of the store cannot end the claims of a job whose
		// phase holds a live durable claim. It does not rely on that read.
		live, liveErr := jobPhaseClaimLive(ctx, q, fence.Namespace, jobID)
		if liveErr != nil {
			return liveErr
		}

		if live {
			return nil
		}

		var endErr error

		n, endErr = endJobClaims(ctx, locked, fence.Namespace, jobID, claimEnd{at: at, cause: cause})

		return endErr
	})
	if err != nil {
		return 0, fmt.Errorf("end claims of job: %w", err)
	}

	return n, nil
}

// ExpireClaims implements workspace.ClaimStore. Each ended claim writes an
// audit entry in the same transaction.
func (s *Store) ExpireClaims(
	ctx context.Context, fence namespace.Fence, now time.Time, limit int,
) (int, error) {
	if limit < 1 {
		return 0, nil
	}

	var n int

	err := s.inFencedUpdateTx(ctx, fence, func(locked auditlock.Tx) error {
		q := locked.Queries()

		rows, listErr := q.ListExpiredWorkspaceClaims(ctx, db.ListExpiredWorkspaceClaimsParams{
			NowMs: codec.Millis(now), Namespace: fence.Namespace.String(), MaxRows: int64(limit),
		})
		if listErr != nil {
			return fmt.Errorf("select expired claims: %w", listErr)
		}

		ending := make([]endingClaim, len(rows))
		for i := range rows {
			ending[i] = endingClaim(rows[i])
		}

		var endErr error

		n, endErr = endClaims(
			ctx,
			locked,
			fence.Namespace,
			ending,
			claimEnd{at: now, cause: workspace.ClaimEndedByExpiry},
		)

		return endErr
	})
	if err != nil {
		return 0, fmt.Errorf("expire claims: %w", err)
	}

	return n, nil
}

// RenewClaim implements workspace.ClaimStore. It runs under the claim lock of
// the workspace, so a renewal and an expiry of one claim run one after the
// other. The update statement holds the rules itself (the workspace, the
// principal, the state and a lease that did not end) and returns the claim, so
// a claim that the rules refuse is not changed; the check of the rules only
// chooses the error.
func (s *Store) RenewClaim(
	ctx context.Context, fence namespace.Fence, r workspace.ClaimRenewal,
) (workspace.Claim, error) {
	var out workspace.Claim

	err := s.inFencedUpdateTx(ctx, fence, func(locked auditlock.Tx) error {
		q := locked.Queries()

		if lockErr := lockWorkspaceForClaims(ctx, q, r.Workspace, fence); lockErr != nil {
			return lockErr
		}

		claim, updErr := renewClaimRow(ctx, q, r)
		if updErr == nil {
			out = claim

			return nil
		}

		if !errors.Is(updErr, sql.ErrNoRows) {
			return updErr
		}

		return explainRefusedRenewal(ctx, q, r)
	})
	if err != nil {
		return workspace.Claim{}, err
	}

	return out, nil
}

// claimRenewer is the part of the queries that a renewal uses. A test gives
// it a layer that returns a row that the statement would not.
type claimRenewer interface {
	RenewWorkspaceClaim(ctx context.Context, arg db.RenewWorkspaceClaimParams) (db.RenewWorkspaceClaimRow, error)
}

// renewClaimRow runs the renew statement and returns the claim of its row. It
// returns sql.ErrNoRows when the statement changed no row. Defense in depth:
// the statement holds the rules of the renewal in its WHERE clause; this
// function checks the row that came back again, so that a row of another
// principal, a job claim or a claim of another workspace is refused here and
// not relied on from the statement. The error rolls the transaction back.
func renewClaimRow(ctx context.Context, q claimRenewer, r workspace.ClaimRenewal) (workspace.Claim, error) {
	row, err := q.RenewWorkspaceClaim(ctx, db.RenewWorkspaceClaimParams{
		LeaseEndsAtMs: codec.Millis(r.Now.Add(r.Lease)), ID: r.ClaimID, WorkspaceID: r.Workspace.String(),
		Principal: r.Principal, NowMs: codec.Millis(r.Now),
	})
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return workspace.Claim{}, err
		}

		return workspace.Claim{}, fmt.Errorf("renew claim: %w", err)
	}

	claim, err := codec.ClaimFromRow(codec.ClaimRow(row))
	if err != nil {
		return workspace.Claim{}, err
	}

	if checkErr := workspace.CheckRenewed(&claim, r); checkErr != nil {
		return workspace.Claim{}, checkErr
	}

	return claim, nil
}

// explainRefusedRenewal returns the error for a renewal that changed no row:
// the claim is not on the workspace, or the check of the rules names why the
// statement refused it. It fails closed: a claim that the check accepts,
// although the statement did not renew it, is an ended claim.
func explainRefusedRenewal(ctx context.Context, q *db.Queries, r workspace.ClaimRenewal) error {
	claims, err := readWorkspaceClaims(ctx, q, r.Workspace)
	if err != nil {
		return err
	}

	for i := range claims {
		if claims[i].ID != r.ClaimID {
			continue
		}

		if checkErr := workspace.CheckRenewable(&claims[i], r); checkErr != nil {
			return checkErr
		}

		return fmt.Errorf("%w: claim %s", workspace.ErrClaimEnded, r.ClaimID)
	}

	return fmt.Errorf("%w: claim %s", workspace.ErrClaimNotFound, r.ClaimID)
}

// claimEnd is when and why claims end.
type claimEnd struct {
	at    time.Time
	cause string
}

// endingClaim is an accepted claim that an automatic end closes: its ID, its
// workspace, its job and the name of its workspace.
type endingClaim struct {
	ID          string
	WorkspaceID string
	JobID       string
	Name        string
}

// endJobClaims ends each accepted claim of the job in the namespace ns, in
// the transaction locked, with one audit entry for each. It returns the count.
// The store of jobs calls it in the transaction that moves a job to a
// terminal state, so a claim never outlives its job.
func endJobClaims(
	ctx context.Context, locked auditlock.Tx, ns namespace.Name, jobID string, why claimEnd,
) (int, error) {
	// The check runs before the read, so that a write with no lock fails also
	// when the job has no claim.
	if err := locked.Check(ns); err != nil {
		return 0, fmt.Errorf("end claims of job: %w", err)
	}

	rows, err := locked.Queries().ListJobWorkspaceClaims(ctx, db.ListJobWorkspaceClaimsParams{
		JobID: jobID, Namespace: ns.String(),
	})
	if err != nil {
		return 0, fmt.Errorf("select claims of job: %w", err)
	}

	ending := make([]endingClaim, len(rows))
	for i := range rows {
		ending[i] = endingClaim(rows[i])
	}

	return endClaims(ctx, locked, ns, ending, why)
}

// endClaims ends each claim of ending that is still accepted and appends one
// audit entry for each end, in the transaction of q.
func endClaims(
	ctx context.Context, locked auditlock.Tx, ns namespace.Name, ending []endingClaim, why claimEnd,
) (int, error) {
	q := locked.Queries()

	ended := 0

	for i := range ending {
		c := &ending[i]

		n, err := q.EndWorkspaceClaim(ctx, db.EndWorkspaceClaimParams{EndedAtMs: codec.Millis(why.at), ID: c.ID})
		if err != nil {
			return 0, fmt.Errorf("end claim: %w", err)
		}

		if n == 0 {
			continue
		}

		entry, err := workspace.ClaimEndEntry(&workspace.ClaimEnd{
			Namespace: ns, Workspace: workspace.Name(c.Name), ClaimID: c.ID, JobID: c.JobID, Cause: why.cause,
			At: why.at,
		})
		if err != nil {
			return 0, err
		}

		if _, err = appendAuditEntry(ctx, locked, entry); err != nil {
			return 0, fmt.Errorf("append audit entry: %w", err)
		}

		ended++
	}

	return ended, nil
}

// AddClaimTouch implements workspace.ClaimStore.
func (s *Store) AddClaimTouch(
	ctx context.Context, fence namespace.Fence, ws workspace.ID, touch workspace.ClaimTouch,
) error {
	touch.Addresses = workspace.NormalizeClaimAddresses(touch.Addresses)
	if touch.Addresses == nil {
		touch.Addresses = []string{}
	}

	// Defense in depth: the registry builds each touch with a version, the
	// finalize time of that version and its addresses. This check stays so
	// that a new caller of the store cannot record a touch that the read
	// refuses, and the schema checks the version and the time again.
	if err := workspace.ValidateClaimTouch(&touch); err != nil {
		return err
	}

	return s.inFencedTx(ctx, fence, func(q *db.Queries) error {
		if lockErr := lockWorkspaceForClaims(ctx, q, ws, fence); lockErr != nil {
			return lockErr
		}

		return insertClaimTouch(ctx, q, ws.String(), touch)
	})
}

// insertClaimTouch writes a valid touch of the workspace ws in the transaction of
// the caller.
func insertClaimTouch(ctx context.Context, q *db.Queries, ws string, touch workspace.ClaimTouch) error {
	text, err := codec.ClaimAddressesText(touch.Addresses)
	if err != nil {
		return err
	}

	err = q.InsertWorkspaceClaimTouch(ctx, db.InsertWorkspaceClaimTouchParams{
		WorkspaceID: ws, VersionID: touch.Version.String(), Addresses: text,
		FinalizedAtMs: codec.Millis(touch.FinalizedAt),
		AllAddresses:  touch.All,
	})
	if err != nil {
		return fmt.Errorf("record the touched addresses: %w", err)
	}

	return nil
}

// touchOfFinalize records the touch of the version versionID that c committed on
// the workspace ws, in the transaction of the commit. It reads the finalize time
// back, because the store can stamp a later time than the caller holds.
func touchOfFinalize(
	ctx context.Context, q *db.Queries, ws, versionID string, c workspace.ClaimFinalize,
) error {
	at, err := q.LatestWorkspaceStateFinalize(ctx, ws)
	if err != nil {
		return fmt.Errorf("read the finalize time of the version: %w", err)
	}

	touch, changed, err := c.Touch(workspace.StateVersionID(versionID), time.UnixMilli(at))
	if err != nil || !changed {
		return err
	}

	return insertClaimTouch(ctx, q, ws, touch)
}

// DeletedWorkspace implements workspace.ClaimDeleted: it returns the reference
// of the soft-deleted workspace id, with the name that it had when it was
// deleted. A workspace that does not exist, or is not deleted, is not found.
func (s *Store) DeletedWorkspace(ctx context.Context, id workspace.ID) (workspace.Workspace, bool, error) {
	row, err := s.queries.GetDeletedWorkspaceRefByID(ctx, id.String())
	if errors.Is(err, sql.ErrNoRows) {
		var none workspace.Workspace

		return none, false, nil
	}

	if err != nil {
		var none workspace.Workspace

		return none, false, fmt.Errorf("select deleted workspace: %w", err)
	}

	name := row.Name
	if row.DeletedName.Valid {
		name = row.DeletedName.String
	}

	var gone workspace.Workspace

	gone.ID = id
	gone.Ref = workspace.Ref{Namespace: namespace.Name(row.Namespace), Name: workspace.Name(name)}

	return gone, true, nil
}
