package workspace

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/collection"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/manuallock"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// Sentinel errors of apply claim registration. Adapters translate driver
// errors into these sentinels and never return driver errors to callers.
var (
	// ErrClaimOverlap reports a claim that shares an address with an
	// accepted claim. The error is an OverlapError that names the blocking
	// claim. The server answers 409. A claim of a job is stored as refused; a
	// claim with no job is not stored.
	ErrClaimOverlap = errors.New("claim overlaps an accepted claim")
	// ErrClaimEmptySet reports a claim with no resource address. The server
	// answers 422 and stores no claim.
	ErrClaimEmptySet = errors.New("claim holds no resource address")
	// ErrClaimTouchedBase reports a claim whose base is stale: a later
	// version touched an address of the claim after its base. The error is
	// a TouchedBaseError that names the touching version. The server
	// answers 422 and stores no claim.
	ErrClaimTouchedBase = errors.New("claim base is touched by a later version")
	// ErrClaimReplace reports a claim that holds a replace action. This
	// change builds no closure test, so a replacement is a conflict. The
	// server answers 409 with the code claim.closure-unproven and stores
	// no claim.
	ErrClaimReplace = errors.New("claim holds a replace action")
	// ErrClaimNotFound reports a claim, workspace or version that does not
	// exist. The server answers 404.
	ErrClaimNotFound = errors.New("claim not found")
	// ErrClaimDeleted reports a claim on a deleted workspace. The server
	// answers 410.
	ErrClaimDeleted = errors.New("workspace is deleted")
	// ErrClaimLocked reports a claim on a locked workspace. The server
	// answers 422.
	ErrClaimLocked = errors.New("workspace is locked")
	// ErrClaimBadBase reports a claim with an unknown base state version.
	// The server answers 422.
	ErrClaimBadBase = errors.New("unknown base state version")
	// ErrClaimTooLarge reports a claim whose address set holds more than
	// MaxClaimAddresses addresses, or an address longer than
	// MaxClaimAddressLength bytes, or an address of more than
	// MaxClaimAddressChars characters. The server answers 422 and stores no
	// claim. Code rule: an address has at most MaxClaimAddressChars printable
	// characters; ErrClaimInvalid covers the other characters.
	ErrClaimTooLarge = errors.New("claim address set is too large")
	// ErrClaimInvalid reports a claim record that a store refuses: an empty
	// ID, base or principal, an address set that is not normalized, or a
	// state other than accepted at insert.
	ErrClaimInvalid = errors.New("claim record is not valid")
	// ErrClaimEnded reports a use of a claim that already ended. The server
	// refuses the request.
	ErrClaimEnded = errors.New("claim already ended")
	// ErrClaimNoApply reports a claim of a job that has no apply phase. A claim
	// reserves the resources of an apply, so such a job would only block the
	// applies of others. It wraps identity.ErrDenied. The server answers 403 and
	// stores no claim. Code rule: only a job with an apply phase registers an
	// apply claim.
	ErrClaimNoApply = fmt.Errorf("%w: the job has no apply phase", identity.ErrDenied)
	// ErrClaimRequired reports an apply of a job that has no accepted claim:
	// its claim ended, or it has none. The server answers 409. Code rule: the
	// apply of an OpenTofu job needs an accepted claim, the apply of a Pulumi
	// stack needs none, and the apply of any other tool is denied.
	ErrClaimRequired = errors.New("job has no accepted claim")
)

// MaxClaimAddresses bounds the address set of one claim. The registry, the
// stores and the HTTP handler each check the bound alone.
const MaxClaimAddresses = 10_000

// MaxClaimAddressLength bounds one address of a claim, in bytes.
const MaxClaimAddressLength = 1_024

// MaxClaimAddressChars bounds one address of a claim, in characters. The
// registry and the stores refuse a longer address with ErrClaimTooLarge.
const MaxClaimAddressChars = 256

// ClaimLease is the lease of a claim that has no job: the claim of the local
// wrapper. The wrapper renews it before it ends; a lease that nobody renews
// ends the claim at the next run of the expiry. A claim of a runner job has no
// lease: it lives as long as its job.
const ClaimLease = 90 * time.Second

// ClaimIDPrefix prefixes the stable ID of each apply claim.
const ClaimIDPrefix = "clm-"

// ClaimState is where an apply claim stands.
type ClaimState string

// Claim states.
const (
	// ClaimAccepted is a live claim: its job may proceed to the apply.
	ClaimAccepted ClaimState = "accepted"
	// ClaimEnded is a claim whose job ended or whose lease expired. It
	// keeps its record, so a later claim can name it as the blocker.
	ClaimEnded ClaimState = "ended"
	// ClaimRefused is a claim of a job that overlapped an accepted claim. It
	// has no lease, it is in no overlap set, and it never ends: the job that
	// registered it stays blocked.
	ClaimRefused ClaimState = "refused"
)

// Claim is the reservation of the resource instances that one saved plan
// changes and reads: an apply claim. Two runner jobs plan from state
// versions of one workspace and register disjoint claims; the server
// records both as accepted, with no apply and no merge.
type Claim struct {
	// ID is the stable ID of the claim ("clm-...").
	ID string
	// WorkspaceID is the stable ID of the workspace.
	WorkspaceID ID
	// Base is the state version that the plan of the claim used.
	Base StateVersionID
	// NoState is set when the plan of the claim found a workspace with no
	// state. Base is then empty. Only a claim of the whole workspace can have it.
	NoState bool
	// Addresses is the normalized address set of the claim: trimmed,
	// sorted and deduplicated. Compare only against accepted claims. It is empty
	// for a claim of the whole workspace, which holds every address.
	Addresses []string
	// Principal is the subject that registered the claim.
	Principal string
	// JobID is the job that registered the claim, or empty for the local
	// wrapper, which acts as the person who signed in.
	JobID string
	// Trigger names what started the job: a schedule, an API trigger or a
	// merge request. It is empty when the caller names none.
	Trigger string
	// State is accepted, ended or refused.
	State ClaimState
	// BlockerID is the ID of the accepted claim that blocked this claim. It is
	// set for a refused claim only.
	BlockerID string
	// OverlapAddress is the first address that this claim shares with the
	// blocker. It is set for a refused claim only, and is empty when the claim
	// has a RefusalCase.
	OverlapAddress string
	// StrictCase is why the claim takes turns with every other claim of the
	// workspace, or empty.
	StrictCase StrictCase
	// RefusalCase is the strict case that refused this claim. It is set only
	// for a refused claim that shares no address with the blocker.
	RefusalCase StrictCase
	// PlanID is the ID of the stored plan that the server read for the claim of
	// a job. The claim holds for that plan only. It is empty for a claim with no
	// job, and for a claim whose plan the server could not read.
	PlanID string
	// StartedAt is when the server accepted the claim.
	StartedAt time.Time
	// EndedAt is when the job of the claim ended or its lease expired.
	// It is zero while the claim is accepted.
	EndedAt time.Time
	// LeaseEndsAt is when the lease of a claim with no job ends. It is zero
	// for the claim of a runner job, which ends with its job.
	LeaseEndsAt time.Time
	// RenewedAt is when the wrapper last renewed the lease. It is zero for a
	// claim that no one renewed.
	RenewedAt time.Time
	// LastClientSerial is the serial that the client declared for the last
	// committed upload under the claim. It is nil before the first commit. The
	// server gives the merged version another serial. A direct write of the job
	// of a strict claim counts too: it raises this serial to its own, and a
	// forced one sets it.
	LastClientSerial *int64
}

// OverlapError is the refusal of a claim that shares an address with an
// accepted claim, or that takes turns with it. Blocker is the ID of the
// accepted claim.
type OverlapError struct {
	// Blocker is the ID of the accepted claim that blocks the request.
	Blocker string
	// Address is the first address that the request shares with the blocker, or
	// empty when the two take turns for Case.
	Address string
	// Case is the strict case for which the two claims take turns, or empty
	// when they share Address.
	Case StrictCase
	// Refused is the refused claim that the registry committed, or the zero
	// claim when it stored none (a request with no job).
	Refused Claim
}

// Error reports the refusal with the blocking claim.
func (e *OverlapError) Error() string {
	if e.Address == "" && e.Case != StrictNone {
		return fmt.Sprintf("claim takes turns with an accepted claim: blocked by %s, case %s", e.Blocker, e.Case)
	}

	if e.Address == "" {
		return fmt.Sprintf("%s: blocked by %s", ErrClaimOverlap, e.Blocker)
	}

	return fmt.Sprintf("%s: blocked by %s at %s", ErrClaimOverlap, e.Blocker, e.Address)
}

// Is reports whether the target is ErrClaimOverlap.
func (e *OverlapError) Is(target error) bool { return target == ErrClaimOverlap }

// TouchedBaseError is the refusal of a claim whose base is stale: Version
// touched an address of the claim after its base.
type TouchedBaseError struct {
	// Version is the state version that touched the claim after its base.
	Version StateVersionID
}

// Error reports the refusal with the touching version.
func (e *TouchedBaseError) Error() string {
	return fmt.Sprintf("%s: touched by version %s", ErrClaimTouchedBase, e.Version)
}

// Is reports whether the target is ErrClaimTouchedBase.
func (e *TouchedBaseError) Is(target error) bool { return target == ErrClaimTouchedBase }

// ClaimWorkspaces is the workspace read side that claim registration
// needs: the workspace by its stable ID.
type ClaimWorkspaces interface {
	// GetWorkspaceByID returns the workspace with id, or ErrNotFound.
	GetWorkspaceByID(ctx context.Context, id ID) (Workspace, error)
}

// ClaimVersions is the state version read side that claim registration
// needs: one version of one workspace, so a read of one workspace cannot
// get the version of another.
type ClaimVersions interface {
	// GetWorkspaceStateVersion returns the state version id of workspace
	// ws in namespace ns, or ErrStateVersionNotFound.
	GetWorkspaceStateVersion(
		ctx context.Context, ns namespace.Name, ws ID, id StateVersionID,
	) (StateVersion, error)
}

// ClaimDeleted reads a soft-deleted workspace by its ID. It is optional: a nil
// ClaimDeleted reads every missing workspace as missing, never as deleted.
type ClaimDeleted interface {
	// DeletedWorkspace returns the soft-deleted workspace with id: its ID, its
	// namespace and its name as they were. The caller needs them to check the
	// right of a caller before it says that the workspace is gone. The bool is
	// false for a workspace that does not exist and for one that is not
	// deleted.
	DeletedWorkspace(ctx context.Context, id ID) (Workspace, bool, error)
}

// RegisterClaimRequest asks the registry to store one apply claim.
type RegisterClaimRequest struct {
	// WorkspaceID is the stable ID of the workspace.
	WorkspaceID ID
	// Base is the state version that the plan used.
	Base StateVersionID
	// Addresses is the address set of the plan. The registry normalizes
	// it once: it trims, sorts and deduplicates it.
	Addresses []string
	// Replace reports that the plan holds a replace action. A replacement
	// is a conflict until the closure test lands.
	Replace bool
	// Principal is the subject that registers the claim.
	Principal string
	// JobID is the job that registers the claim, or empty for the local
	// wrapper. Retries of the same job with the same base and set are
	// idempotent: they return the same claim ID with no second record.
	JobID string
	// Trigger names what started the job, or empty.
	Trigger string
	// ViaJobToken is true when the caller authenticated with a job token.
	// Such a claim names its job, so that the end of the job ends the claim:
	// the registry refuses an empty JobID with ErrClaimInvalid.
	ViaJobToken bool
	// Audit is the audit entry of the accept. The registry sets its time, its
	// object ID and its job ID. The store appends it in the transaction that
	// stores the claim: an invalid entry stores no claim.
	Audit audit.Entry
}

// ClaimRegistryConfig holds the dependencies of a ClaimRegistry. Every
// port but Deleted, Manual, Plans and CheckApplyJob is required.
type ClaimRegistryConfig struct {
	// Workspaces reads the workspace of a claim.
	Workspaces ClaimWorkspaces
	// Versions reads the base version of a claim.
	Versions ClaimVersions
	// Deleted reports soft-deleted workspaces. Nil reads every missing
	// workspace as missing.
	Deleted ClaimDeleted
	// Manual refuses a claim on a workspace that a manual lock covers.
	// Nil turns the check off.
	Manual ManualLocks
	// Plans reads the stored plan of the job of a claim. Nil proves nothing, so
	// each claim of a job is then strict and takes turns.
	Plans claimPlans
	// CheckApplyJob returns nil when the job jobID holds the workspace id and has
	// an apply phase. It returns an error that matches ErrClaimNoApply for a job
	// with no apply phase, and an error that wraps identity.ErrDenied for a job
	// that does not exist, that ended or that holds another unit. Any other error
	// means that the answer is not known, and it refuses the claim too. Nil refuses
	// each claim of a job, because the registry then cannot know if the job applies.
	CheckApplyJob func(ctx context.Context, jobID string, id ID) error
	// Store persists the claims. It is required: the registry has no
	// default store, so a server never holds claims in memory by accident.
	Store ClaimStore
	// Clock reads the clock of the database that keeps the claims. Each start and
	// each end of a lease comes from it, and the store compares a lease with it
	// too, so the clock of an instance that is slow or fast changes no lease. Nil
	// means Now: only a store with no clock of its own, as in a test, leaves it out.
	Clock blob.DatabaseClock
	// Now is the clock without a Clock. A config with neither is an error, so that no
	// caller takes the clock of the instance without a word.
	Now func() time.Time
	// Lease is the lease of a claim with no job. Zero means ClaimLease. Only
	// a test sets another value; no setting of a user reaches it.
	Lease time.Duration
}

// ClaimRegistry checks each registration against the accepted claims of the
// workspace inside one ClaimStore transaction that holds the claim lock of
// the workspace, so two registrations that race cannot both pass over the
// same accepted set. The domain rules live here; the store only persists.
type ClaimRegistry struct {
	clock      blob.DatabaseClock
	now        func() time.Time
	lease      time.Duration
	workspaces ClaimWorkspaces
	versions   ClaimVersions
	deleted    ClaimDeleted
	manual     ManualLocks
	plans      claimPlans
	applyJob   func(ctx context.Context, jobID string, id ID) error
	store      ClaimStore
}

// NewClaimRegistry returns a ClaimRegistry. It returns an error that
// matches ErrMissingDependency when Workspaces, Versions or Store is nil, and when
// both Clock and Now are nil.
func NewClaimRegistry(cfg ClaimRegistryConfig) (*ClaimRegistry, error) {
	switch {
	case cfg.Workspaces == nil:
		return nil, fmt.Errorf("%w: claim workspace store", ErrMissingDependency)
	case cfg.Versions == nil:
		return nil, fmt.Errorf("%w: claim version store", ErrMissingDependency)
	case cfg.Store == nil:
		return nil, fmt.Errorf("%w: claim store", ErrMissingDependency)
	case cfg.Clock == nil && cfg.Now == nil:
		return nil, fmt.Errorf("%w: clock of the claims", ErrMissingDependency)
	}

	lease := cfg.Lease
	if lease <= 0 {
		lease = ClaimLease
	}

	return &ClaimRegistry{
		clock:      cfg.Clock,
		now:        cfg.Now,
		lease:      lease,
		workspaces: cfg.Workspaces,
		versions:   cfg.Versions,
		deleted:    cfg.Deleted,
		manual:     cfg.Manual,
		plans:      cfg.Plans,
		applyJob:   cfg.CheckApplyJob,
		store:      cfg.Store,
	}, nil
}

// NormalizeClaimAddresses normalizes an address set once: it trims each
// address, drops empties, sorts and deduplicates. OpenTofu addresses are
// case-sensitive, so it never folds case.
func NormalizeClaimAddresses(addresses []string) []string {
	out := make([]string, 0, len(addresses))

	for _, a := range addresses {
		if trimmed := strings.TrimSpace(a); trimmed != "" {
			out = append(out, trimmed)
		}
	}

	slices.Sort(out)

	return slices.Compact(out)
}

// Register stores one apply claim and returns it. It is idempotent for one
// job: the same job with the same base and the same normalized set gets
// the same claim ID with no second record. A different set is a new
// claim, checked again for overlap.
//
// It returns an error that matches ErrClaimEmptySet for an empty set,
// ErrClaimReplace for a replace plan, ErrClaimNotFound for a missing
// workspace, ErrClaimDeleted for a deleted workspace, ErrClaimLocked for
// a locked workspace, ErrClaimBadBase for an unknown base, an
// OverlapError for a shared address or a claim that takes turns, a
// TouchedBaseError for a base that a later version touched and for a strict
// claim whose base is not the current state version, or namespace.ErrFenced
// for a stale fence. For the claim of a job it also returns ErrClaimNoApply
// when the job has no apply phase, and identity.ErrDenied when the job cannot
// hold the workspace.
func (r *ClaimRegistry) Register(
	ctx context.Context, req *RegisterClaimRequest, fence namespace.Fence,
) (Claim, error) {
	checked, err := r.checkRequest(ctx, req, fence)
	if err != nil {
		return Claim{}, err
	}

	w := checked.workspace

	// The stored plan is in the blob store: read it here, before the
	// transaction, so that no blob read runs under the claim lock. A plan does
	// not change after its commit, so the answer stays true.
	proof, err := r.proofOf(ctx, w, req.JobID)
	if err != nil {
		return Claim{}, err
	}

	var out Claim

	now, err := r.readClock(ctx)
	if err != nil {
		return Claim{}, err
	}

	// The start of the phase of the job comes from the lock service, which has
	// a store of its own: read it here, before the transaction, so that the
	// check under the claim lock calls no service.
	call := &registerCall{
		req: req, normalized: checked.normalized, base: checked.base, proof: proof,
		phaseStart: r.phaseStart(ctx, w, req.JobID), now: now,
	}

	err = r.store.WithClaims(ctx, w.ID, fence, func(tx ClaimTx) error {
		claim, txErr := r.registerIn(ctx, tx, w, call)
		out = claim

		return txErr
	})
	if errors.Is(err, ErrNotFound) {
		return Claim{}, fmt.Errorf("%w: %s: %w", ErrClaimNotFound, w.ID, err)
	}

	if err != nil {
		return Claim{}, err
	}

	// A refused claim is committed. The refusal is the answer, and it comes
	// after the commit.
	if out.State == ClaimRefused {
		return Claim{}, refusalOf(&out)
	}

	return out, nil
}

// refusalOf returns the OverlapError that a stored refused claim answers.
func refusalOf(refused *Claim) *OverlapError {
	return &OverlapError{
		Blocker: refused.BlockerID,
		Address: refused.OverlapAddress,
		Case:    refused.RefusalCase,
		Refused: *refused,
	}
}

// ApplyClaim checks that the job holds an accepted claim on the workspace for
// the plan planID, which is the newest stored plan of the job, for the start of
// its apply. It returns nil for a job with such a claim. A claim of another plan
// of the job does not count: the job planned again after it registered. It
// returns the OverlapError of the stored refusal for a job whose claim was
// refused, and an error that matches ErrClaimRequired for a job whose claim
// ended or whose lease ended, and for a job with no claim. It fails closed on a store error.
func (r *ClaimRegistry) ApplyClaim(ctx context.Context, workspaceID ID, jobID, planID string) error {
	// Defense in depth: the callers pass the job ID of a job that they read. This
	// check stays so that an empty ID never matches the accepted claim of the
	// local wrapper, which has no job ID, and it does not rely on the callers.
	if jobID == "" {
		return fmt.Errorf("%w: no job", ErrClaimRequired)
	}

	claims, err := r.store.ListClaims(ctx, workspaceID)
	if err != nil {
		return fmt.Errorf("list claims of workspace %s: %w", workspaceID, err)
	}

	var refused *Claim

	now, err := r.readClock(ctx)
	if err != nil {
		return err
	}

	for i := range claims {
		c := &claims[i]
		if c.JobID != jobID {
			continue
		}

		if allowsApply(c, planID, now) {
			return nil
		}

		if c.State == ClaimRefused {
			refused = c
		}
	}

	if refused != nil {
		return refusalOf(refused)
	}

	return fmt.Errorf("%w: job %s on workspace %s", ErrClaimRequired, jobID, workspaceID)
}

// allowsApply reports whether c is an accepted claim of the plan planID at now.
//
// Defense in depth: the claim of a job holds no lease of its own, so this check does not
// see the lease of its runner; the apply gate checks that lease. This check stays so that
// a claim with a lease that ended passes no apply.
func allowsApply(c *Claim, planID string, now time.Time) bool {
	return c.State == ClaimAccepted && c.PlanID == planID && !c.LeaseEnded(now)
}

// Workspace returns the workspace with id, for route resolution. It
// returns an error that matches ErrClaimNotFound for a missing workspace,
// or ErrClaimDeleted for a soft-deleted one. For a soft-deleted workspace it
// also returns the workspace as it was, so that the caller checks the right of
// its own caller before it answers that the workspace is gone.
func (r *ClaimRegistry) Workspace(ctx context.Context, id ID) (Workspace, error) {
	w, err := r.workspaces.GetWorkspaceByID(ctx, id)
	if err != nil {
		return r.missingWorkspace(ctx, id, err)
	}

	return w, nil
}

// List returns the claims of the workspace in accept order, oldest first. A
// workspace without claims reads as an empty list. A store error fails the
// call: a list never answers empty for a store that it could not read.
func (r *ClaimRegistry) List(ctx context.Context, workspace ID) ([]Claim, error) {
	claims, err := r.store.ListClaims(ctx, workspace)
	if err != nil {
		return nil, fmt.Errorf("list claims: %w", err)
	}

	return claims, nil
}

// ClaimJobs returns the IDs of the jobs that hold an accepted claim in the
// namespace ns, in ascending order, after the ID after, at most limit of them.
func (r *ClaimRegistry) ClaimJobs(ctx context.Context, ns namespace.Name, after string, limit int) ([]string, error) {
	jobs, err := r.store.ListClaimJobs(ctx, ns, after, limit)
	if err != nil {
		return nil, fmt.Errorf("list the jobs of the claims: %w", err)
	}

	return jobs, nil
}

// ReleaseByJob marks each accepted claim of the job ended at the time now,
// for the cause cause, with one audit entry for each. It returns the count of
// claims it ended. It returns an error that matches ErrClaimInvalid, and ends
// nothing, for a cause that ValidClaimEndCause refuses.
func (r *ClaimRegistry) ReleaseByJob(
	ctx context.Context, fence namespace.Fence, jobID, cause string, now time.Time,
) (int, error) {
	if !ValidClaimEndCause(cause) {
		return 0, fmt.Errorf("%w: unknown cause of the end of the claims of job %s", ErrClaimInvalid, jobID)
	}

	n, err := r.store.EndClaimsByJob(ctx, fence, jobID, cause, now)
	if err != nil {
		return 0, fmt.Errorf("release claims of job %s: %w", jobID, err)
	}

	return n, nil
}

// ExpireLeases marks each accepted claim whose lease ended on the clock of the
// registry as ended, in the namespace of the fence. It ends at most limit
// claims, oldest lease first, so one run stays bounded; the next run ends the
// rest. It returns the count of claims it ended.
func (r *ClaimRegistry) ExpireLeases(ctx context.Context, fence namespace.Fence, limit int) (int, error) {
	now, err := r.readClock(ctx)
	if err != nil {
		return 0, err
	}

	n, err := r.store.ExpireClaims(ctx, fence, now, limit)
	if err != nil {
		return 0, fmt.Errorf("expire claims: %w", err)
	}

	return n, nil
}

// Renew extends the lease of the claim of the workspace ws to ClaimLease from
// now, for the principal that registered it. It returns the claim. It returns
// an error that matches ErrClaimNotFound for a claim that does not exist on the
// workspace or that another principal registered, ErrClaimEnded for a claim
// that ended or whose lease ended, and ErrClaimInvalid for a claim of a job,
// which has no lease. It returns ErrClaimNotFound for a principal with a mark of
// a job token.
func (r *ClaimRegistry) Renew(
	ctx context.Context, ws ID, claimID string, principal *identity.Principal, fence namespace.Fence,
) (Claim, error) {
	// Defense in depth: the handler refuses a job token too. This check stays
	// because a job token has the subject of the person who started the job, so
	// the store cannot tell the two apart.
	if principal.ClaimsJob() {
		return Claim{}, fmt.Errorf("%w: a job token renews no claim", ErrClaimNotFound)
	}

	now, err := r.readClock(ctx)
	if err != nil {
		return Claim{}, err
	}

	renewal := ClaimRenewal{
		Workspace: ws, ClaimID: claimID, Principal: principal.Subject, Now: now, Lease: r.lease,
	}

	claim, err := r.store.RenewClaim(ctx, fence, renewal)
	if errors.Is(err, ErrNotFound) {
		return Claim{}, fmt.Errorf("%w: claim %s: %w", ErrClaimNotFound, claimID, err)
	}

	if err != nil {
		return Claim{}, fmt.Errorf("renew claim %s: %w", claimID, err)
	}

	// Defense in depth: the store and its statement hold the same rules. This
	// check stays so that a store that hands back the claim of another
	// principal, a job claim or a claim of another workspace never reaches the
	// caller, and it does not rely on them.
	if checkErr := CheckRenewed(&claim, renewal); checkErr != nil {
		return Claim{}, fmt.Errorf("renew claim %s: %w", claimID, checkErr)
	}

	return claim, nil
}

// registerCall is what a register call carries into its transaction: the
// request, its normalized set and the start of the phase of its job.
type registerCall struct {
	req        *RegisterClaimRequest
	normalized []string
	// base is the base state version of the request, as checkBase read it.
	base StateVersion
	// proof is what the stored plan of the job proves for the claim.
	proof claimProof
	// phaseStart is when the phase of the job started, or the zero time.
	phaseStart time.Time
	// now is the time of the call on the clock of the claims.
	now time.Time
}

// phaseStart returns when the phase of the job started on the workspace, for
// the rule that a phase that started before a manual lock passes it. It is the
// zero time, which passes no lock, without a lock service or a job.
func (r *ClaimRegistry) phaseStart(ctx context.Context, w Workspace, jobID string) time.Time {
	if r.manual == nil || jobID == "" {
		return time.Time{}
	}

	return r.manual.PhaseStart(ctx, manuallockUnit(w), jobID)
}

// registerIn runs the claim rules inside the transaction tx: a retry of the
// same job returns its claim, a set that shares an address with an accepted
// claim or a touch is refused, and any other set is stored.
func (r *ClaimRegistry) registerIn(
	ctx context.Context, tx ClaimTx, w Workspace, call *registerCall,
) (Claim, error) {
	if err := r.checkLocksIn(ctx, tx, call.phaseStart); err != nil {
		return Claim{}, err
	}

	claims, err := tx.Claims(ctx)
	if err != nil {
		return Claim{}, fmt.Errorf("read claims: %w", err)
	}

	if holderErr := checkClaimHolders(claims, w.ID); holderErr != nil {
		return Claim{}, holderErr
	}

	waits, err := tx.Waits(ctx)
	if err != nil {
		return Claim{}, fmt.Errorf("read registration waits: %w", err)
	}
	stored, ok := findClaimRetry(claims, call)
	var retry *Claim
	if ok {
		retry = &stored
	}
	if err := checkWaitRetry(waits, retry, call); err != nil {
		return Claim{}, err
	}
	if ok {
		return checkedClaimRetry(stored, w.ID)
	}

	return r.registerFresh(ctx, tx, w, call, registrationQueue{claims: claims, next: int64(len(waits)) + 1})
}

type registrationQueue struct {
	claims []Claim
	next   int64
}

func (r *ClaimRegistry) registerFresh(
	ctx context.Context, tx ClaimTx, w Workspace, call *registerCall, queue registrationQueue,
) (Claim, error) {
	req := call.req
	claims, err := r.endSuperseded(ctx, tx, queue.claims, call)
	if err != nil {
		return Claim{}, err
	}

	touches, err := tx.Touches(ctx)
	if err != nil {
		return Claim{}, fmt.Errorf("read touches: %w", err)
	}

	cause, disjointErr := checkClaimDisjoint(claims, touches, call)
	if overlap, ok := errors.AsType[*OverlapError](disjointErr); ok && req.JobID != "" {
		// The refusal commits: the claim of a job is stored as refused, so that
		// the job stays blocked and a retry gets the same answer. A claim with no
		// job has no row that the schema can hold, so it stores nothing.
		refused, err := r.insertRefused(ctx, tx, w, call, claimConflict{overlap: overlap, cause: cause})
		if err != nil || cause == StrictNone {
			return refused, err
		}
		queue.claims = claims
		return queue.appendRefusalWait(ctx, tx, &w, &refused)
	}

	if disjointErr != nil {
		return Claim{}, disjointErr
	}

	if err := checkStrictBase(ctx, tx, call.proof.strict, call.base.ID); err != nil {
		return Claim{}, err
	}

	return r.insert(ctx, tx, w, call)
}

// endSuperseded ends each live claim that the job of the call holds for an older
// plan, with its audit entry, and returns the other claims. Without it, the old
// claim of a job that planned again would refuse the new one, and the refusal
// would block the job for good. The end and the new claim commit together.
//
// A job that has no newest plan while it holds a claim for one is planning
// again. That is ErrClaimPlanChanged and not a refusal, because a refusal would
// block the job behind its own claim. ErrClaimPlanChanged also follows a call
// that read an older plan than the claim: it must not end the claim of an apply
// that runs.
func (r *ClaimRegistry) endSuperseded(
	ctx context.Context, tx ClaimTx, claims []Claim, call *registerCall,
) ([]Claim, error) {
	now := call.now
	kept := make([]Claim, 0, len(claims))

	for i := range claims {
		if !claims[i].supersededBy(call.req.JobID, call.proof) {
			kept = append(kept, claims[i])

			continue
		}

		// Defense in depth: ClaimTx.EndSuperseded refuses an empty plan too. This
		// check does not rely on the store; it stays so that a store that skips
		// its check cannot end the claim of a job that is planning again.
		if call.proof.planID == "" {
			return nil, fmt.Errorf("%w: job %s has no newest plan", ErrClaimPlanChanged, call.req.JobID)
		}

		if err := tx.EndSuperseded(ctx, claims[i].ID, call.proof.planID, now); err != nil {
			return nil, fmt.Errorf("end the claim %s of the older plan: %w", claims[i].ID, err)
		}
	}

	return kept, nil
}

type claimConflict struct {
	overlap *OverlapError
	cause   StrictCase
}

// insertRefused stores the refused claim of a job that overlapped the accepted
// claim of overlap, with its audit entry, in the transaction tx. The refused
// claim has no lease and no end time.
func (r *ClaimRegistry) insertRefused(
	ctx context.Context, tx ClaimTx, w Workspace, call *registerCall, conflict claimConflict,
) (Claim, error) {
	overlap, cause := conflict.overlap, conflict.cause
	req, normalized := call.req, call.normalized
	now := call.now

	claim := Claim{
		ID:             ident.NewID(ClaimIDPrefix),
		WorkspaceID:    w.ID,
		Base:           req.Base,
		NoState:        false,
		Addresses:      normalized,
		Principal:      req.Principal,
		JobID:          req.JobID,
		Trigger:        req.Trigger,
		State:          ClaimRefused,
		BlockerID:      overlap.Blocker,
		OverlapAddress: overlap.Address,
		StrictCase:     call.proof.strict,
		RefusalCase:    overlap.Case,
		PlanID:         call.proof.planID,
		StartedAt:      now,
		EndedAt:        time.Time{},
		LeaseEndsAt:    time.Time{},
		RenewedAt:      time.Time{},

		LastClientSerial: nil,
	}

	entry, err := ClaimRefusalEntry(w.Ref.Namespace, w.Ref.Name, &claim, now)
	if err != nil {
		return Claim{}, err
	}

	// The address wins in the protocol, but a strict conflict still needs
	// a turn. Keep the decision in the same audit entry on either path.
	if cause != StrictNone {
		entry.Changes = append(entry.Changes, audit.Change{
			Key: "strictConflict", Old: nil, New: string(cause), Layer: "", TakesEffect: "",
		})
	}

	if err := tx.Insert(ctx, claim, entry); err != nil {
		return Claim{}, fmt.Errorf("record the refusal of claim %s: %w", claim.ID, err)
	}

	return claim, nil
}

// checkLocksIn reads the locks again inside the transaction, under the claim
// lock of the workspace: the workspace lock and the manual locks. A lock that
// came after the checks of checkRequest refuses the claim here. Defense in
// depth: checkRequest reads the same locks before the transaction opens, to
// refuse early; this check does not rely on it. A store error fails closed.
func (r *ClaimRegistry) checkLocksIn(ctx context.Context, tx ClaimTx, phaseStart time.Time) error {
	w, err := tx.Workspace(ctx)
	if err != nil {
		return fmt.Errorf("read the workspace: %w", err)
	}

	if w.Lock.Locked() {
		return fmt.Errorf("%w: %s", ErrClaimLocked, w.Lock.Holder)
	}

	if r.manual == nil {
		return nil
	}

	locks, err := tx.ManualLocks(ctx)
	if err != nil {
		return fmt.Errorf("read the manual locks: %w", err)
	}

	// A job whose phase started before every lock passes them, as the rule of
	// the lock service says. The rule is a function of the locks and the start
	// time: this check calls no lock service under the claim lock, because the
	// service reads its own store, and that read can wait for a lock that this
	// transaction holds.
	covering, err := manuallock.LockForPhase(locks, phaseStart)

	switch {
	case err == nil:
		return fmt.Errorf("%w: manual lock of %q covers the workspace", ErrClaimLocked, covering.Holder)
	case !errors.Is(err, manuallock.ErrNotLocked):
		return fmt.Errorf("apply the rule of the phase to the manual locks: %w", err)
	default:
		return nil
	}
}

// checkedRequest is what checkRequest returns: the workspace, the normalized
// set and the base state version of a register call.
type checkedRequest struct {
	workspace  Workspace
	normalized []string
	base       StateVersion
}

// checkRequest checks a register request before the store transaction: the
// set is not empty, holds no replace and stays in bounds, and the workspace
// and the base are valid. It returns the normalized set.
func (r *ClaimRegistry) checkRequest(
	ctx context.Context, req *RegisterClaimRequest, fence namespace.Fence,
) (checkedRequest, error) {
	normalized := NormalizeClaimAddresses(req.Addresses)

	if len(normalized) == 0 {
		return checkedRequest{}, ErrClaimEmptySet
	}

	if req.Replace {
		return checkedRequest{}, ErrClaimReplace
	}

	// Defense in depth: the handler binds a job token to its job too. This
	// check stays so that a new caller cannot store a claim of a job token
	// with no job: nothing would end it, and a retry could take the claim of
	// the person who started the job.
	if req.ViaJobToken && req.JobID == "" {
		return checkedRequest{}, fmt.Errorf("%w: a job token registers a claim for its job", ErrClaimInvalid)
	}

	// Defense in depth: the handler bounds the raw set too. This check stays
	// so that a new caller of the registry cannot store a set that no store
	// accepts, and the stores check the bound again.
	if err := checkClaimBounds(normalized); err != nil {
		return checkedRequest{}, err
	}

	if err := ctx.Err(); err != nil {
		return checkedRequest{}, fmt.Errorf("register claim: %w", err)
	}

	w, err := r.checkRegistration(ctx, req, fence)
	if err != nil {
		return checkedRequest{}, err
	}

	if err := r.checkApplyJob(ctx, req); err != nil {
		return checkedRequest{}, err
	}

	base, baseErr := r.checkBase(ctx, w, req.Base)
	if baseErr != nil {
		return checkedRequest{}, baseErr
	}

	return checkedRequest{workspace: w, normalized: normalized, base: base}, nil
}

// checkApplyJob refuses the claim of a job that has no apply phase. A claim with
// no job, the claim of the local wrapper, passes.
//
// Defense in depth: the handler checks the job too. This check does not rely on
// it, so a new caller of the registry cannot store a claim for a job that never
// applies.
func (r *ClaimRegistry) checkApplyJob(ctx context.Context, req *RegisterClaimRequest) error {
	if r.applyJob == nil {
		if req.ViaJobToken || req.JobID != "" {
			return fmt.Errorf("%w: the registry cannot read the job", identity.ErrDenied)
		}

		return nil
	}

	if req.JobID == "" {
		return nil
	}

	if err := r.applyJob(ctx, req.JobID, req.WorkspaceID); err != nil {
		return fmt.Errorf("claim of job %s: %w", req.JobID, err)
	}

	return nil
}

// checkRegistration checks the workspace of a register call: the fence
// names the namespace of the workspace (the store checks the failover version),
// the workspace exists and is live, and no lock covers it.
func (r *ClaimRegistry) checkRegistration(
	ctx context.Context, req *RegisterClaimRequest, fence namespace.Fence,
) (Workspace, error) {
	w, err := r.workspaces.GetWorkspaceByID(ctx, req.WorkspaceID)
	if err != nil {
		_, missingErr := r.missingWorkspace(ctx, req.WorkspaceID, err)

		return Workspace{}, missingErr
	}

	if fence.Namespace != w.Ref.Namespace {
		return Workspace{}, fmt.Errorf(
			"%w: fence names %q, workspace is in %q",
			namespace.ErrFenced,
			fence.Namespace,
			w.Ref.Namespace,
		)
	}

	if w.Lock.Locked() {
		return Workspace{}, fmt.Errorf("%w: %s", ErrClaimLocked, w.Lock.Holder)
	}

	// The handler does not check manual locks, so this is the first check of
	// them. The transaction checks them again under the claim lock.
	if r.manual != nil {
		if err := r.checkManual(ctx, w, req.JobID); err != nil {
			return Workspace{}, err
		}
	}

	return w, nil
}

// checkManual refuses a workspace that a manual lock covers for the job. A
// store error fails closed. The rule that a phase that started before the
// lock passes it lives in the lock service that CoveringFor calls.
func (r *ClaimRegistry) checkManual(ctx context.Context, w Workspace, jobID string) error {
	covering, err := r.manual.CoveringFor(ctx, manuallockUnit(w), jobID)

	switch {
	case err == nil:
		return fmt.Errorf("%w: manual lock of %q covers the workspace", ErrClaimLocked, covering.Holder)
	case !errors.Is(err, manuallock.ErrNotLocked):
		return err
	default:
		return nil
	}
}

// checkBase refuses an unknown base state version, and returns the base.
func (r *ClaimRegistry) checkBase(ctx context.Context, w Workspace, base StateVersionID) (StateVersion, error) {
	sv, err := r.versions.GetWorkspaceStateVersion(ctx, w.Ref.Namespace, w.ID, base)
	if err != nil {
		return StateVersion{}, fmt.Errorf("%w: %s: %w", ErrClaimBadBase, base, err)
	}

	// Defense in depth: the version store reads the version of the workspace
	// by its ID. This check stays so that a store that returns another
	// version never gives the touched-base check a wrong finalize time.
	if sv.ID != base || sv.Workspace != w.ID {
		return StateVersion{}, fmt.Errorf("%w: %s is not a version of workspace %s", ErrClaimBadBase, base, w.ID)
	}

	return sv, nil
}

// findClaimRetry returns the stored claim when the same job sends the same
// base and the same normalized set again for the same plan: the retry is
// idempotent. A job that planned again sends a new claim. The strict case is no
// part of the match: a plan does not change, so a retry that reads it better or
// worse than the first call still gets the stored claim. The match
// includes the principal, so the local wrapper, which registers with no job
// ID, never gets the claim of another person.
func findClaimRetry(
	claims []Claim, call *registerCall,
) (Claim, bool) {
	req := call.req

	for i := range claims {
		stored := &claims[i]

		// The server made the claim of the whole workspace for this plan when a
		// runner took the phase. It covers each address that the runner can name.
		if stored.HoldsWhole(req.JobID, call.proof.planID) {
			return *stored, true
		}

		// An ended claim is no claim to retry: a claim whose lease ended is
		// registered again as a new claim. A refused claim is a retry: the job
		// gets the same refusal, also after the blocker ended.
		retryable := stored.State == ClaimAccepted || stored.State == ClaimRefused
		if retryable && stored.JobID == req.JobID && stored.Principal == req.Principal &&
			stored.Base == req.Base && stored.PlanID == call.proof.planID &&
			slices.Equal(stored.Addresses, call.normalized) {
			return *stored, true
		}
	}

	var missing Claim

	return missing, false
}

// checkedClaimRetry validates the refusal before returning its blocker.
// Unlike a live claim, a refusal is immutable and cannot have been renewed.
func checkedClaimRetry(stored Claim, ws ID) (Claim, error) {
	if stored.State == ClaimRefused && (stored.WorkspaceID != ws || ValidateNewClaim(stored) != nil) {
		return Claim{}, ErrClaimInvalid
	}

	return stored, nil
}

// checkClaimHolders rejects a corrupt or misplaced holder before a retry,
// replacement or refusal can copy its identity or case into another record.
func checkClaimHolders(claims []Claim, ws ID) error {
	for i := range claims {
		c := &claims[i]
		if c.State != ClaimAccepted {
			continue
		}

		if c.WorkspaceID != ws || !validStoredHolder(*c) {
			return ErrClaimInvalid
		}
	}

	return nil
}

// validStoredHolder checks a stored holder against the rules at registration.
// A job can upload state after registration. A wrapper can renew its lease
// but cannot record a client serial. Check the serial before clearing the
// fields that can change on the copy.
func validStoredHolder(holder Claim) bool {
	if holder.LastClientSerial != nil && (holder.JobID == "" || *holder.LastClientSerial < 0) {
		return false
	}
	holder.LastClientSerial = nil
	holder.RenewedAt = time.Time{}
	return ValidateNewClaim(holder) == nil
}

// checkClaimDisjoint refuses a claim that shares an address with an accepted
// claim, that takes turns with one, or that shares an address with a version
// committed after the base of the call. A strict claim takes turns with every
// accepted claim, whichever of the two came first.
// Return the strict cause separately because the address takes precedence
// in the refusal, even when either claim requires the entire unit.
func checkClaimDisjoint(claims []Claim, touches []ClaimTouch, call *registerCall) (StrictCase, error) {
	normalized := call.normalized

	for i := range claims {
		if claims[i].State != ClaimAccepted {
			continue
		}

		strict := strictConflict(&claims[i], call.proof.strict)
		if shared := firstShared(claims[i].Addresses, normalized); shared != "" {
			return strict, overlapWith(&claims[i], shared, StrictNone)
		}

		if strict != StrictNone {
			return strict, overlapWith(&claims[i], "", strict)
		}
	}

	// A touch at or before the base is in the base already. Only a touch
	// after the base makes the base stale.
	for i := range touches {
		touch := &touches[i]
		if !touch.AfterBase(&call.base) {
			continue
		}

		if _, shared := touch.Touches(normalized); shared {
			return StrictNone, &TouchedBaseError{Version: touch.Version}
		}
	}

	return StrictNone, nil
}

// overlapWith returns the refusal for the accepted claim live, at a shared
// address or for a strict case. No refused claim is stored yet.
func overlapWith(live *Claim, address string, strict StrictCase) *OverlapError {
	var stored Claim

	return &OverlapError{Blocker: live.ID, Address: address, Case: strict, Refused: stored}
}

// insert builds one accepted claim and stores it with its audit entry in the
// transaction tx. A store error, an invalid entry included, stores no claim.
func (r *ClaimRegistry) insert(
	ctx context.Context, tx ClaimTx, w Workspace, call *registerCall,
) (Claim, error) {
	req, normalized := call.req, call.normalized
	now := call.now

	claim := Claim{
		ID:          ident.NewID(ClaimIDPrefix),
		WorkspaceID: w.ID,
		Base:        req.Base,
		NoState:     false,
		Addresses:   normalized,
		Principal:   req.Principal,
		JobID:       req.JobID,
		Trigger:     req.Trigger,
		State:       ClaimAccepted,
		StartedAt:   now,
		EndedAt:     time.Time{},
		LeaseEndsAt: time.Time{},
		RenewedAt:   time.Time{},

		BlockerID:        "",
		OverlapAddress:   "",
		LastClientSerial: nil,
		StrictCase:       call.proof.strict,
		RefusalCase:      StrictNone,
		PlanID:           call.proof.planID,
	}

	if claim.JobID == "" {
		claim.LeaseEndsAt = now.Add(r.lease)
	}

	entry := req.Audit
	entry.At = now
	entry.ObjectID = claim.ID
	entry.JobID = claim.JobID

	if claim.StrictCase != StrictNone {
		entry.Changes = append(slices.Clone(entry.Changes), audit.Change{
			Key: "strictCase", Old: nil, New: string(claim.StrictCase), Layer: "", TakesEffect: "",
		})
	}

	if err := tx.Insert(ctx, claim, entry); err != nil {
		return Claim{}, fmt.Errorf("record the accept of claim %s: %w", claim.ID, err)
	}

	return claim, nil
}

// missingWorkspace maps a workspace lookup failure to 404 or 410: a
// soft-deleted workspace is gone (ErrClaimDeleted), any other missing one is
// ErrClaimNotFound. For a deleted workspace it also returns the workspace as it
// was, so that a caller can check the right of its own caller before it says
// which of the two answers is true.
func (r *ClaimRegistry) missingWorkspace(ctx context.Context, id ID, err error) (Workspace, error) {
	if !errors.Is(err, ErrNotFound) {
		return Workspace{}, err
	}

	if r.deleted == nil {
		return Workspace{}, fmt.Errorf("%w: %s", ErrClaimNotFound, id)
	}

	gone, deleted, delErr := r.deleted.DeletedWorkspace(ctx, id)
	if delErr != nil {
		return Workspace{}, delErr
	}

	if deleted {
		return gone, fmt.Errorf("%w: %s", ErrClaimDeleted, id)
	}

	return Workspace{}, fmt.Errorf("%w: %s", ErrClaimNotFound, id)
}

// manuallockUnit returns the manual lock unit of the workspace.
func manuallockUnit(w Workspace) manuallock.Unit {
	return manuallock.Unit{
		Ref: collection.UnitRef{
			Namespace: w.Ref.Namespace,
			Tool:      "opentofu",
			Name:      w.Ref.Name.String(),
		},
		NamespaceID: w.NamespaceID,
		UnitID:      string(w.ID),
	}
}

func firstShared(set, want []string) string {
	for _, a := range want {
		if slices.Contains(set, a) {
			return a
		}
	}

	return ""
}

// readClock returns the time on the clock that the leases use, to the millisecond that
// the store keeps. It fails when the clock of the database cannot be read, and never
// takes another clock then. Call it before a transaction of the store and not inside it:
// the read takes a connection of its own.
func (r *ClaimRegistry) readClock(ctx context.Context) (time.Time, error) {
	if r.clock == nil {
		return r.now().UTC().Truncate(time.Millisecond), nil
	}

	now, err := r.clock.DatabaseNow(ctx)
	if err != nil {
		return time.Time{}, fmt.Errorf("read the clock of the claims: %w", err)
	}

	return now.UTC().Truncate(time.Millisecond), nil
}
