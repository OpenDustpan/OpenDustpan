package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/internal/store/sqlite/internal/db"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/jobtoken"
	"opendustpan.org/opendustpan/pkg/namespace"
)

var _ jobtoken.Store = (*JobTokens)(nil)

// JobTokens is the store of job tokens on the database of a Store. It
// implements jobtoken.Store.
type JobTokens struct {
	store *Store
}

// JobTokens returns the store of job tokens on s.
func (s *Store) JobTokens() *JobTokens {
	return &JobTokens{store: s}
}

// Issue implements jobtoken.Store.
func (t *JobTokens) Issue(
	ctx context.Context, tok jobtoken.Token, fence namespace.Fence, e audit.Entry,
) error {
	// Defense in depth: Service.Issue validates the token too; this check
	// stays so that a caller that skips the service cannot write an invalid
	// record.
	if err := tok.Validate(); err != nil {
		return err
	}

	t.store.mu.RLock()
	defer t.store.mu.RUnlock()

	return t.store.inFencedAuditedTx(ctx, fence, &e, func(q *db.Queries) error {
		return t.issueRecord(ctx, q, tok, fence, e)
	})
}

// GetByDigest implements jobtoken.Store. One statement reads the record and
// the live claim.
func (t *JobTokens) GetByDigest(ctx context.Context, d jobtoken.Digest) (jobtoken.Match, error) {
	t.store.mu.RLock()
	defer t.store.mu.RUnlock()

	row, err := t.store.queries.GetJobToken(ctx, d.String())
	if errors.Is(err, sql.ErrNoRows) {
		return jobtoken.Match{}, jobtoken.ErrNotFound
	}

	if err != nil {
		return jobtoken.Match{}, fmt.Errorf("select job token: %w", err)
	}

	// Defense in depth: the service checks the unit ID of the job too.
	// This check stays so that a restored namespace ID cannot redirect a token.
	if row.Namespace != row.UnitNamespace {
		return jobtoken.Match{}, jobtoken.ErrNotFound
	}

	// Defense in depth: the service checks the job unit ID too. This check
	// refuses a restored token that names a job in another namespace.
	if row.Namespace != row.JobNamespace {
		return jobtoken.Match{}, jobtoken.ErrNotFound
	}

	unit, err := unitObject(row.UnitTool, row.UnitNamespace, row.UnitName)
	if err != nil {
		return jobtoken.Match{}, err
	}

	var starter identity.Principal

	starter.Subject = row.StarterSubject
	starter.DisplayName = row.StarterDisplayName
	starter.Kind = identity.Kind(row.StarterKind)

	var m jobtoken.Match

	m.Token = jobtoken.Token{
		Digest:         d,
		StarterID:      row.StarterID,
		JobID:          job.ID(row.JobID),
		Namespace:      namespace.Name(row.UnitNamespace),
		Unit:           unit.WithUnitID(row.UnitID),
		ClaimOperation: durable.ID(row.ClaimOperation),
		ClaimToken:     row.ClaimToken,
		ExpiresAt:      codec.FromMillis(row.ExpiresAtMs),
		CreatedAt:      codec.FromMillis(row.CreatedAtMs),
	}
	m.Claim = jobtoken.Claim{
		OperationState:      durable.State(row.OperationState),
		LeaseEndsAt:         leaseEnd(row.OperationClaimExpiresAtMs),
		JobID:               job.ID(row.JobRecordID),
		JobState:            job.State(row.JobState),
		JobStateChangedAt:   codec.FromMillis(row.JobStateChangedAtMs),
		JobOperation:        durable.ID(row.JobOperation),
		JobUnitID:           row.JobUnitID,
		JobStarterID:        row.JobStarterID,
		Starter:             starter,
		StarterRecordID:     row.StarterRecordID,
		OperationClaimToken: row.OperationClaimToken,
		StarterEnabled:      !row.StarterDisabledAtMs.Valid,
	}

	return m, nil
}

// issueRecord writes tok and its entry in the transaction of q.
func (t *JobTokens) issueRecord(
	ctx context.Context, q *db.Queries, tok jobtoken.Token, fence namespace.Fence, e audit.Entry,
) error {
	if fence.Namespace != tok.Namespace {
		return namespace.ErrFenced
	}

	// Defense in depth: Service.Issue checks the expiry against its clock
	// too; this check stays so that the store refuses a token that expired
	// at the time of its entry.
	if !tok.ExpiresAt.After(e.At) {
		return fmt.Errorf("%w: the expiry is not after the issue time", jobtoken.ErrInvalid)
	}

	// Read the issue world before the insert so that a foreign-key failure
	// cannot hide the port error. Keep these errors until after the insert:
	// a duplicate digest has priority. Every error rolls the transaction back.
	//
	// Defense in depth: loadIssueWorld reads the starter again and checks
	// that it is enabled; this check stays so that a missing starter is
	// refused even without the foreign key.
	starterErr := requireStarter(ctx, q, tok.StarterID)
	world, worldErr := loadIssueWorld(ctx, q, tok)

	insertErr := insertJobToken(ctx, q, tok)
	if errors.Is(insertErr, jobtoken.ErrAlreadyExists) {
		return insertErr
	}

	if worldErr != nil {
		return worldErr
	}

	if starterErr != nil {
		return starterErr
	}

	if insertErr != nil {
		return insertErr
	}

	return checkIssueLive(tok, &world, e.At)
}

// issueWorld is the record that an issue checks against the job and the
// claim. namespaceID is the stable ID of the namespace of the token.
// unitNamespaceID is the stable ID of the namespace of the live unit row
// that its unit ID names.
type issueWorld struct {
	job             db.GetJobRow
	claim           db.DurableOperation
	starter         db.GetPrincipalRow
	jobStarterID    string
	namespaceID     string
	unitNamespaceID string
}

// loadIssueWorld reads the job, the claim and the starters of an issue. It
// returns the first error of the port order.
func loadIssueWorld(ctx context.Context, q *db.Queries, tok jobtoken.Token) (issueWorld, error) {
	var w issueWorld

	jobRow, err := q.GetJob(ctx, string(tok.JobID))
	if errors.Is(err, sql.ErrNoRows) {
		return w, jobtoken.ErrNotFound
	}

	if err != nil {
		return w, fmt.Errorf("select job: %w", err)
	}

	w.job = jobRow

	claim, err := q.GetDurableOperation(ctx, string(tok.ClaimOperation))
	if errors.Is(err, sql.ErrNoRows) {
		return w, jobtoken.ErrNotFound
	}

	if err != nil {
		return w, fmt.Errorf("select durable operation: %w", err)
	}

	w.claim = claim

	starter, err := q.GetPrincipal(ctx, tok.StarterID)
	if errors.Is(err, sql.ErrNoRows) {
		return w, jobtoken.ErrNotLive
	}

	if err != nil {
		return w, fmt.Errorf("select starter principal: %w", err)
	}

	if starter.DisabledAtMs.Valid {
		return w, jobtoken.ErrNotLive
	}

	w.starter = starter

	w.jobStarterID, err = jobStarterOf(ctx, q, tok.JobID, jobRow.Body)
	if err != nil {
		return w, err
	}

	if err := loadIssueNamespaces(ctx, q, tok, &w); err != nil {
		return w, err
	}

	return w, nil
}

// loadIssueNamespaces reads into w the stable namespace ID of the namespace
// of tok and the stable namespace ID of the live unit row that its unit ID
// names, for the namespace checks of checkIssueLive. A name with no namespace
// row refuses the issue with ErrNotLive. A unit ID with no live unit row
// gives an empty ID, which the namespace checks of checkIssueLive refuse.
func loadIssueNamespaces(
	ctx context.Context, q *db.Queries, tok jobtoken.Token, w *issueWorld,
) error {
	nsID, err := q.GetNamespaceID(ctx, tok.Namespace.String())
	if errors.Is(err, sql.ErrNoRows) {
		// Defense in depth: fencedTx refuses a namespace with no row before
		// this read runs, and the namespace checks of checkIssueLive refuse
		// an empty ID too; this check stays so that this read alone refuses
		// the issue.
		return fmt.Errorf("%w: the namespace of the token does not exist", jobtoken.ErrNotLive)
	}

	if err != nil {
		return fmt.Errorf("select namespace ID: %w", err)
	}

	w.namespaceID = nsID

	unitNS, err := q.GetJobTokenUnitNamespace(ctx, db.GetJobTokenUnitNamespaceParams{
		UnitID:   tok.Unit.UnitID(),
		UnitTool: tok.Unit.Tool(),
	})
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("select job token unit namespace: %w", err)
	}

	w.unitNamespaceID = unitNS

	return nil
}

// checkIssueLive refuses an issue whose starter is not the job starter, whose
// claim or job is not live, whose namespace ID is empty, or whose job or
// unit row is not in the namespace of the token.
func checkIssueLive(tok jobtoken.Token, w *issueWorld, at time.Time) error {
	// Defense in depth: Service.Issue checks the starter against the job too;
	// this check stays so that a caller that skips the service cannot issue a
	// token under another principal.
	if w.jobStarterID != tok.StarterID {
		return fmt.Errorf("%w: the starter is not the job starter", jobtoken.ErrInvalid)
	}

	// Defense in depth: the namespace check of GetByDigest refuses a read of
	// such a record; this check stays so that the write layer stops an issue
	// whose unit row is not a live row in the namespace of the fence, with no
	// help from the read path. The refusal of an empty namespace ID has no
	// help from fencedTx or from loadIssueNamespaces, which refuse a
	// namespace with no row: this check alone stops an empty ID, on either
	// side of the comparison.
	if w.namespaceID == "" || w.unitNamespaceID != w.namespaceID {
		return jobtoken.ErrNotLive
	}

	// Defense in depth: the namespace check of GetByDigest refuses a read of
	// such a record; this check stays so that the write layer stops an issue
	// whose job is in another namespace than the fence, with no help from the
	// read path. The refusal of an empty namespace ID has no help from
	// fencedTx or from loadIssueNamespaces, which refuse a namespace with no
	// row, and no help from the jobs table, which keeps a namespace ID on
	// every row: this check alone stops an empty ID, on either side of the
	// comparison.
	if w.namespaceID == "" || w.job.NamespaceID != w.namespaceID {
		return jobtoken.ErrNotLive
	}

	// Defense in depth: Service.Issue checks the claim against the current
	// operation of the job too; this check stays so that a caller that skips
	// the service cannot issue a token for an operation that the job left.
	if !claimLive(tok, &w.claim, at) || !jobtoken.JobStateIssues(job.State(w.job.State)) ||
		w.job.CurrentOperation != string(tok.ClaimOperation) || w.job.UnitID != tok.Unit.UnitID() {
		return jobtoken.ErrNotLive
	}

	return nil
}

// claimLive reports whether claim is the live claim of tok.
func claimLive(tok jobtoken.Token, claim *db.DurableOperation, at time.Time) bool {
	return claim.State == string(durable.StateRunning) && claim.ClaimToken == tok.ClaimToken &&
		claim.ClaimExpiresAtMs.Valid && claim.ClaimExpiresAtMs.Int64 > at.UnixMilli()
}

// requireStarter returns ErrNotLive when no principal has the ID id, so that
// the foreign key of the token row never reports a missing starter.
func requireStarter(ctx context.Context, q *db.Queries, id string) error {
	if _, err := q.GetPrincipal(ctx, id); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return jobtoken.ErrNotLive
		}

		return fmt.Errorf("select starter principal: %w", err)
	}

	return nil
}

// insertJobToken writes the record of tok.
func insertJobToken(ctx context.Context, q *db.Queries, tok jobtoken.Token) error {
	err := q.InsertJobToken(ctx, db.InsertJobTokenParams{
		Digest:         tok.Digest.String(),
		Namespace:      tok.Namespace.String(),
		StarterID:      tok.StarterID,
		JobID:          string(tok.JobID),
		UnitTool:       tok.Unit.Tool(),
		UnitID:         tok.Unit.UnitID(),
		ClaimOperation: string(tok.ClaimOperation),
		ClaimToken:     tok.ClaimToken,
		ExpiresAtMs:    codec.Millis(tok.ExpiresAt),
		CreatedAtMs:    codec.Millis(tok.CreatedAt),
	})
	if isUniqueViolation(err) {
		return jobtoken.ErrAlreadyExists
	}

	if err != nil {
		return fmt.Errorf("insert job token: %w", err)
	}

	return nil
}

// jobStarterOf returns the ID of the live principal record that started the
// job whose body is body. The job names its starter by the stable ID of the
// principal record, so a principal that someone made again with the same
// subject is another principal. A job that stores no ID, or whose starter is
// deleted, has no starter that a token can name: it returns ErrInvalid.
func jobStarterOf(ctx context.Context, q *db.Queries, jobID job.ID, body string) (string, error) {
	startedByID, err := jobStarterRecordID(body)
	if err != nil {
		return "", fmt.Errorf("decode job %s: %w", jobID, err)
	}

	if startedByID == "" {
		return "", fmt.Errorf("%w: the job records no starter ID", jobtoken.ErrInvalid)
	}

	jobStarter, err := q.GetPrincipal(ctx, startedByID)
	if errors.Is(err, sql.ErrNoRows) {
		// Defense in depth: Service.Issue checks the starter against the job
		// too; this check stays so that a caller that skips the service
		// cannot issue a token under another principal.
		return "", fmt.Errorf("%w: the starter is not the job starter", jobtoken.ErrInvalid)
	}

	if err != nil {
		return "", fmt.Errorf("select job starter principal: %w", err)
	}

	return jobStarter.ID, nil
}

// jobStarterRecordID returns the stable ID of the principal record of the
// starter of the job whose body is body, or "" when the body records none.
func jobStarterRecordID(body string) (string, error) {
	var b struct {
		StartedByID string `json:"startedByID"`
	}

	if err := json.Unmarshal([]byte(body), &b); err != nil {
		return "", fmt.Errorf("decode job body: %w", err)
	}

	return b.StartedByID, nil
}

// leaseEnd returns the end of a claim lease, or the zero time for no lease.
func leaseEnd(ms sql.NullInt64) time.Time {
	if !ms.Valid {
		return time.Time{}
	}

	return codec.FromMillis(ms.Int64)
}
