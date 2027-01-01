package workspace

import (
	"context"
	"fmt"
	"maps"
	"math"
	"slices"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/manuallock"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// ClaimTouch is one committed version with the addresses it touched. A
// claim whose set shares an address with a touch that came after its base
// is stale. A touch comes after a base when it names another version and its
// version was not finalized before the base (AfterBase).
type ClaimTouch struct {
	// Version is the state version that touched the addresses.
	Version StateVersionID
	// FinalizedAt is the finalize time of Version, as the store stamped it.
	// A store stamps each finalize of a workspace after every earlier
	// finalize of that workspace, so this time orders the commits of the
	// workspace. The serial does not: a forced upload and the restore of an
	// older version commit a lower serial.
	FinalizedAt time.Time
	// Addresses is the normalized set that the version touched.
	Addresses []string
	// All reports a touch of every address. A restore records one for the
	// current version of each workspace, because it brings back no touch:
	// a claim with a base before the restore is then stale.
	All bool
}

// AfterBase reports whether the touch came after base: it names another
// version, and that version was not finalized before base. A touch with the
// finalize time of base counts, so that an order the store cannot prove fails
// closed. A base with no finalize time, as a pending version, is before every
// touch: ValidateClaimTouch refuses a touch with no finalize time.
func (t *ClaimTouch) AfterBase(base *StateVersion) bool {
	return t.Version != base.ID && !t.FinalizedAt.Before(base.FinalizedAt)
}

// Touches reports whether the touch shares an address with set, and returns
// the first shared address. A touch of every address shares the first
// address of set.
func (t *ClaimTouch) Touches(set []string) (string, bool) {
	if t.All && len(set) > 0 {
		return set[0], true
	}

	shared := firstShared(t.Addresses, set)

	return shared, shared != ""
}

// ValidateClaimTouch checks a touch before a store records it: it names a
// version and the finalize time of that version, and it holds addresses or is
// a touch of every address with no address.
func ValidateClaimTouch(t *ClaimTouch) error {
	switch {
	case t.Version == "":
		return fmt.Errorf("%w: a touch names its version", ErrClaimInvalid)
	case t.FinalizedAt.IsZero() || t.FinalizedAt.UnixMilli() <= 0:
		return fmt.Errorf("%w: a touch names the finalize time of its version", ErrClaimInvalid)
	case t.All && len(t.Addresses) > 0:
		return fmt.Errorf("%w: a touch of every address names no address", ErrClaimInvalid)
	case !t.All && len(t.Addresses) == 0:
		return fmt.Errorf("%w: a touch names its addresses", ErrClaimInvalid)
	default:
		return nil
	}
}

// ClaimStore is the port of the claim registry: it persists the apply
// claims of the workspaces. The SQL adapters and MemoryClaimStore run the
// same conformance suite (workspacetest.RunClaimStore).
//
// Every method returns an error that matches namespace.ErrFenced for a stale
// fence and ErrNotFound for a workspace that does not exist in the namespace
// of the fence. An adapter never returns a driver error to a caller.
type ClaimStore interface {
	// WithClaims runs fn in one fenced transaction that holds the claim lock
	// of the workspace ws: two calls for the same workspace run one after the
	// other, so two registrations that race cannot both pass over the same
	// accepted set. The fence is checked in the same transaction, and the
	// workspace must be in the namespace of the fence. An error of fn rolls
	// back every write of the transaction, and WithClaims returns it.
	WithClaims(ctx context.Context, ws ID, fence namespace.Fence, fn func(tx ClaimTx) error) error
	// ListClaims returns the claims of the workspace ws in accept order,
	// oldest first. A workspace with no claims gives an empty list.
	ListClaims(ctx context.Context, ws ID) ([]Claim, error)
	// ListClaimJobs returns the IDs of the jobs that hold an accepted claim
	// in a workspace of the namespace ns, in ascending order, each one time,
	// only the IDs after the ID after, and at most limit of them. An empty
	// after starts at the first ID. A limit below 1 lists none. A claim of
	// the local wrapper has no job and is never listed.
	ListClaimJobs(ctx context.Context, ns namespace.Name, after string, limit int) ([]string, error)
	// EndClaimsByJob marks each accepted claim of the job ended at the time
	// at, in the workspaces of the namespace of the fence, in one fenced
	// transaction, with one audit entry for each that names cause. It
	// returns the count of claims it ended. An empty job ID ends nothing. It
	// returns an error that matches ErrClaimInvalid, and ends nothing, for a
	// cause that ValidClaimEndCause refuses. A SQL adapter ends nothing, and
	// returns 0, while the current phase of the job holds a live durable
	// claim at the clock of the store: it checks the job and the operation of
	// its phase in the same transaction, so that a renewal or a takeover
	// cannot commit between the check and the end (storetest.RunJobClaimEnd).
	// MemoryClaimStore holds no jobs and does not check this.
	EndClaimsByJob(ctx context.Context, fence namespace.Fence, jobID, cause string, at time.Time) (int, error)
	// ExpireClaims marks each accepted claim of the namespace of the fence
	// whose lease ended before now as ended at now, in one fenced transaction,
	// with one audit entry for each. A claim with no lease (a claim of a job)
	// never expires here. It ends at most limit claims, and returns the count; a
	// SQL adapter ends the oldest lease first. A limit below 1 ends none.
	ExpireClaims(ctx context.Context, fence namespace.Fence, now time.Time, limit int) (int, error)
	// RenewClaim extends the lease of one claim in one fenced transaction under
	// the claim lock of its workspace, and returns the claim. It returns
	// ErrClaimNotFound for a claim that is not on the workspace or that another
	// principal registered, ErrClaimEnded for a claim that ended or whose lease
	// ended before r.Now, and ErrClaimInvalid for a claim with no lease.
	RenewClaim(ctx context.Context, fence namespace.Fence, r ClaimRenewal) (Claim, error)
	// AddClaimTouch records the touch of a version that committed on the
	// workspace ws, in one fenced transaction. It returns ErrNotFound for a
	// workspace that is not in the namespace of the fence, and
	// ErrClaimInvalid for a touch that ValidateClaimTouch refuses.
	AddClaimTouch(ctx context.Context, fence namespace.Fence, ws ID, touch ClaimTouch) error
}

// ClaimRenewal asks a store to extend the lease of one claim.
type ClaimRenewal struct {
	// Workspace is the workspace of the claim.
	Workspace ID
	// ClaimID is the ID of the claim.
	ClaimID string
	// Principal is the subject that registered the claim.
	Principal string
	// Now is the time of the renewal on the clock that the leases use.
	Now time.Time
	// Lease is how long the claim lives from Now.
	Lease time.Duration
}

// ClaimFinalize names what the finalize of a merge checks in its transaction:
// the current version that the merge read and the claim that the merge runs
// under.
type ClaimFinalize struct {
	// Expect is the current state version that the merge read, or the empty
	// ID when the workspace had no state.
	Expect StateVersionID
	// ClaimID is the ID of the claim of the merge.
	ClaimID string
	// Now is the time of the merge on the clock that the leases use. A
	// database checks the lease again on its own clock in the transaction.
	Now time.Time
	// Addresses are the resource instances that the merge changed. The store
	// records them as a touch of the version in the transaction of the commit, so
	// no version commits without its touch. It is empty for an upload that holds
	// what the claim already stored: the touch of that version names the addresses.
	Addresses []string
	// AllAddresses records a touch of every address. Addresses is empty then.
	AllAddresses bool
}

// Touch returns the touch of the version id that committed at the time at, and
// whether there is one. It returns ErrClaimInvalid for a touch that
// ValidateClaimTouch refuses.
func (c *ClaimFinalize) Touch(id StateVersionID, at time.Time) (ClaimTouch, bool, error) {
	touch := ClaimTouch{
		Version: id, FinalizedAt: at, Addresses: NormalizeClaimAddresses(c.Addresses), All: c.AllAddresses,
	}

	if len(c.Addresses) == 0 && !c.AllAddresses {
		return touch, false, nil
	}

	if touch.Addresses == nil {
		touch.Addresses = []string{}
	}

	if err := ValidateClaimTouch(&touch); err != nil {
		return touch, false, err
	}

	return touch, true, nil
}

// ClaimWaitTx reads and appends waits under the workspace claim lock.
type ClaimWaitTx interface {
	// Waits returns all positions in workspace FIFO order under the claim lock.
	Waits(ctx context.Context) ([]ClaimWait, error)
	// InsertWait records the latest refusal or replays an identical position.
	InsertWait(ctx context.Context, row ClaimWait) error
}

// ClaimReader reads the workspace and its claims under the same lock.
// A wait reader only needs these two records to check the queue.
type ClaimReader interface {
	// Workspace reads the workspace as the transaction sees it, under the
	// claim lock: its lock columns are the ones that a claim must respect. It
	// returns ErrNotFound for a workspace that is gone.
	Workspace(ctx context.Context) (Workspace, error)
	// Claims returns every claim of the workspace in accept order.
	Claims(ctx context.Context) ([]Claim, error)
}

// ClaimTx is the view of one workspace inside WithClaims.
type ClaimTx interface {
	ClaimWaitTx
	ClaimReader
	// ManualLocks returns every manual lock that covers the workspace, as the
	// transaction reads the locks, and nil when none does. A workspace that the
	// inventory does not hold is an error, so the check fails closed. It does
	// not apply the rule that a phase that started before a lock passes it:
	// the caller does, with manuallock.LockForPhase. An implementation reads
	// the locks in the transaction and calls no service that has a store of
	// its own: such a call under the claim lock can wait for a lock that this
	// transaction holds.
	ManualLocks(ctx context.Context) ([]manuallock.Lock, error)
	// CurrentVersion returns the ID of the current state version of the
	// workspace, or empty for a workspace with none, as the transaction reads it
	// under the claim lock, with the client-encryption bit of that version. No
	// state has the bit ClientEncryptedNo. It returns ErrNotFound for a workspace
	// that is gone.
	CurrentVersion(ctx context.Context) (StateVersionID, ClientEncrypted, error)
	// Touches returns every recorded touch of the workspace, oldest first.
	Touches(ctx context.Context) ([]ClaimTouch, error)
	// Insert stores the accepted claim c and appends the audit entry in the
	// same transaction, so no claim goes without its entry. An entry that
	// fails validation or names another namespace than the fence changes
	// nothing and returns audit.ErrInvalidEntry. It does not check that the job
	// of c has an apply phase: ClaimRegistry.Register is the last layer that
	// does, so each caller stores a claim through the registry.
	Insert(ctx context.Context, c Claim, entry audit.Entry) error
	// EndSuperseded ends the accepted claim claimID of the workspace at the time
	// at, for the cause of SupersededCause, and appends its ClaimEndEntry in the
	// same transaction. planID is the plan that replaces the plan of the claim. A
	// claim that is not an accepted claim of a job on the workspace changes
	// nothing and returns ErrClaimNotFound. It reads the job in the transaction:
	// when planID is not the newest plan of the job of the claim, it changes
	// nothing and returns ErrClaimPlanChanged.
	EndSuperseded(ctx context.Context, claimID, planID string, at time.Time) error
	// EndExpired ends the accepted claim claimID of the workspace, whose lease
	// ended at or before the time at, for the cause ClaimEndedByExpiry. It appends
	// its ClaimEndEntry in the same transaction. Any other claim, also one with no
	// lease, changes nothing and returns ErrClaimNotFound.
	EndExpired(ctx context.Context, claimID string, at time.Time) error
}

// MemoryClaimStore is the ClaimStore that keeps claims in memory. A restart
// forgets them, so a server never uses it: it serves tests and the
// conformance suite. Its zero value is not usable; call NewMemoryClaimStore.
type MemoryClaimStore struct {
	waits   map[ID][]ClaimWait
	mu      sync.Mutex
	claims  map[ID][]Claim
	touches map[ID][]ClaimTouch
	entries []audit.Entry
	// fences holds the failover version first seen for each namespace.
	fences map[namespace.Name]int64
	// manualLocks returns the manual locks that cover a workspace. Nil means
	// that none does.
	manualLocks func(ctx context.Context, ws ID) []manuallock.Lock
	// current returns the current state version of a workspace. Nil means that
	// no workspace has one.
	current func(ctx context.Context, ws ID) StateVersionID
	// newestPlan returns the ID of the newest plan of a job.
	newestPlan func(ns namespace.Name, jobID string) string
	// workspaces resolves the namespace of a workspace, so a fence of
	// another namespace is refused as an adapter with a workspaces table
	// refuses it.
	workspaces ClaimWorkspaces
}

// NewMemoryClaimStore returns an empty MemoryClaimStore that reads the
// namespace of each workspace from workspaces.
func NewMemoryClaimStore(workspaces ClaimWorkspaces) *MemoryClaimStore {
	return &MemoryClaimStore{
		mu:          sync.Mutex{},
		claims:      make(map[ID][]Claim),
		waits:       make(map[ID][]ClaimWait),
		touches:     make(map[ID][]ClaimTouch),
		entries:     nil,
		fences:      make(map[namespace.Name]int64),
		workspaces:  workspaces,
		manualLocks: nil,
		current:     nil,
		newestPlan:  nil,
	}
}

// SetManualLocks sets the function that returns the manual locks that cover a
// workspace, for the tests of the check under the claim lock. Call it before
// the first use.
func (m *MemoryClaimStore) SetManualLocks(covering func(ctx context.Context, ws ID) []manuallock.Lock) {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.manualLocks = covering
}

// SetCurrentVersions sets the function that returns the current state version
// of a workspace, or empty for none. Call it before the first use.
func (m *MemoryClaimStore) SetCurrentVersions(current func(ctx context.Context, ws ID) StateVersionID) {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.current = current
}

// SetNewestPlans sets the function that returns the ID of the newest plan of a
// job of the namespace ns, or empty for none. Without it, EndSuperseded ends no claim. Call it
// before the first use.
func (m *MemoryClaimStore) SetNewestPlans(newest func(ns namespace.Name, jobID string) string) {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.newestPlan = newest
}

// Entries returns a copy of the audit entries that the store appended.
func (m *MemoryClaimStore) Entries() []audit.Entry {
	m.mu.Lock()
	defer m.mu.Unlock()

	return slices.Clone(m.entries)
}

// List returns the audit entries that the store appended in the namespace ns,
// as the audit port of a SQL store reads them. It ignores the page: the
// store holds few entries.
func (m *MemoryClaimStore) List(_ context.Context, ns namespace.Name, _ audit.Page) (audit.Listing, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	var out audit.Listing

	for i := range m.entries {
		if m.entries[i].Namespace == ns {
			out.Entries = append(out.Entries, m.entries[i])
		}
	}

	return out, nil
}

// WithClaims implements ClaimStore.
func (m *MemoryClaimStore) WithClaims(
	ctx context.Context, ws ID, fence namespace.Fence, fn func(tx ClaimTx) error,
) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("claims of %s: %w", ws, err)
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	if err := m.checkFence(fence); err != nil {
		return err
	}

	w, err := m.workspaces.GetWorkspaceByID(ctx, ws)
	if err != nil {
		return err
	}

	if w.Ref.Namespace != fence.Namespace {
		return fmt.Errorf("%w: workspace %s is not in namespace %q", ErrNotFound, ws, fence.Namespace)
	}

	tx := &memoryClaimTx{
		waits:   slices.Clone(m.waits[ws]),
		store:   m,
		ws:      ws,
		fence:   fence,
		pending: nil,
		entry:   nil,
		ended:   map[string]time.Time{},
	}

	if err := fn(tx); err != nil {
		return err
	}

	// The transaction commits only when fn returns nil.
	m.claims[ws] = tx.view()
	m.waits[ws] = tx.waits

	for i := range tx.entry {
		m.entries = append(m.entries, *tx.entry[i])
	}

	return nil
}

// ListClaims implements ClaimStore.
func (m *MemoryClaimStore) ListClaims(_ context.Context, ws ID) ([]Claim, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	return cloneClaims(m.claims[ws]), nil
}

// ListClaimJobs implements ClaimStore.
func (m *MemoryClaimStore) ListClaimJobs(
	ctx context.Context, ns namespace.Name, after string, limit int,
) ([]string, error) {
	if limit < 1 {
		return []string{}, nil
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	seen := map[string]bool{}

	for ws, list := range m.claims {
		w, err := m.workspaces.GetWorkspaceByID(ctx, ws)
		if err != nil || w.Ref.Namespace != ns {
			continue
		}

		for i := range list {
			if list[i].State == ClaimAccepted && list[i].JobID != "" && list[i].JobID > after {
				seen[list[i].JobID] = true
			}
		}
	}

	out := slices.Sorted(maps.Keys(seen))
	if out == nil {
		out = []string{}
	}

	if len(out) > limit {
		out = out[:limit]
	}

	return out, nil
}

// EndClaimsByJob implements ClaimStore.
func (m *MemoryClaimStore) EndClaimsByJob(
	ctx context.Context, fence namespace.Fence, jobID, cause string, at time.Time,
) (int, error) {
	if !ValidClaimEndCause(cause) {
		return 0, fmt.Errorf("%w: unknown cause of the end of the claims of job %s", ErrClaimInvalid, jobID)
	}

	ended := at.UTC().Truncate(time.Millisecond)

	return m.endWhere(ctx, fence, &endSpec{
		at: ended, cause: cause, limit: math.MaxInt,
		match: func(c *Claim) bool { return jobID != "" && c.JobID == jobID && c.State == ClaimAccepted },
	})
}

// ExpireClaims implements ClaimStore.
func (m *MemoryClaimStore) ExpireClaims(
	ctx context.Context, fence namespace.Fence, now time.Time, limit int,
) (int, error) {
	ended := now.UTC().Truncate(time.Millisecond)

	return m.endWhere(ctx, fence, &endSpec{
		at: ended, cause: ClaimEndedByExpiry, limit: limit,
		match: func(c *Claim) bool {
			return c.State == ClaimAccepted && !c.LeaseEndsAt.IsZero() && c.LeaseEndsAt.Before(now)
		},
	})
}

// RenewClaim implements ClaimStore.
func (m *MemoryClaimStore) RenewClaim(
	ctx context.Context, fence namespace.Fence, r ClaimRenewal,
) (Claim, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if err := m.checkFence(fence); err != nil {
		return Claim{}, err
	}

	w, err := m.workspaces.GetWorkspaceByID(ctx, r.Workspace)
	if err != nil {
		return Claim{}, err
	}

	if w.Ref.Namespace != fence.Namespace {
		return Claim{}, fmt.Errorf("%w: workspace %s is not in namespace %q", ErrNotFound, r.Workspace, fence.Namespace)
	}

	list := m.claims[r.Workspace]
	for i := range list {
		if list[i].ID != r.ClaimID {
			continue
		}

		if checkErr := CheckRenewable(&list[i], r); checkErr != nil {
			return Claim{}, checkErr
		}

		list[i].LeaseEndsAt = r.Now.Add(r.Lease).UTC().Truncate(time.Millisecond)
		list[i].RenewedAt = r.Now.UTC().Truncate(time.Millisecond)

		return cloneClaims(list[i : i+1])[0], nil
	}

	return Claim{}, fmt.Errorf("%w: claim %s", ErrClaimNotFound, r.ClaimID)
}

// RecordClientSerial records serial as the last client serial of the accepted
// claim claimID of the workspace ws, as the commit of a merge does in a SQL
// store. It returns ErrClaimEnded, and records nothing, for any other claim.
func (m *MemoryClaimStore) RecordClientSerial(ws ID, claimID string, serial int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	list := m.claims[ws]
	for i := range list {
		if list[i].ID == claimID && list[i].State == ClaimAccepted {
			list[i].LastClientSerial = &serial

			return nil
		}
	}

	return fmt.Errorf("%w: claim %s", ErrClaimEnded, claimID)
}

// CheckRenewed checks a claim that a renewal returned, against the renewal
// that asked for it: it must be the claim of the request, on the workspace of
// the request, of the principal of the request, and it must hold a lease. A
// claim that is not is a claim that the caller may not renew, and the answer
// is ErrClaimNotFound, as for a claim that does not exist. It reads no store.
//
// Defense in depth: the renew statement holds the same rules in its WHERE
// clause, and the store checks the rules before the statement. Each layer
// applies this check to the row that the layer below gave, so a row of another
// principal never leaves a layer that was handed one.
func CheckRenewed(c *Claim, r ClaimRenewal) error {
	if c.ID != r.ClaimID || c.WorkspaceID != r.Workspace || c.Principal != r.Principal || c.LeaseEndsAt.IsZero() {
		return fmt.Errorf("%w: claim %s", ErrClaimNotFound, r.ClaimID)
	}

	return nil
}

// CheckRenewable returns the error of RenewClaim for a claim that cannot be
// renewed as r asks, or nil. The adapters of ClaimStore call it, so each
// refuses the same claims as MemoryClaimStore: a claim of another principal is
// ErrClaimNotFound, a claim that ended or whose lease ended is ErrClaimEnded,
// and a claim with no lease is ErrClaimInvalid.
func CheckRenewable(c *Claim, r ClaimRenewal) error {
	switch {
	case c.Principal != r.Principal:
		return fmt.Errorf("%w: claim %s", ErrClaimNotFound, c.ID)
	case c.State != ClaimAccepted:
		return fmt.Errorf("%w: claim %s", ErrClaimEnded, c.ID)
	case c.LeaseEndsAt.IsZero():
		return fmt.Errorf("%w: claim %s has no lease", ErrClaimInvalid, c.ID)
	case !c.LeaseEndsAt.After(r.Now):
		return fmt.Errorf("%w: the lease of claim %s ended", ErrClaimEnded, c.ID)
	default:
		return nil
	}
}

// AddClaimTouch implements ClaimStore.
func (m *MemoryClaimStore) AddClaimTouch(ctx context.Context, fence namespace.Fence, ws ID, touch ClaimTouch) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if err := m.checkFence(fence); err != nil {
		return err
	}

	w, err := m.workspaces.GetWorkspaceByID(ctx, ws)
	if err != nil {
		return err
	}

	if w.Ref.Namespace != fence.Namespace {
		return fmt.Errorf("%w: workspace %s is not in namespace %q", ErrNotFound, ws, fence.Namespace)
	}

	touch.Addresses = NormalizeClaimAddresses(touch.Addresses)
	if err := ValidateClaimTouch(&touch); err != nil {
		return err
	}

	m.touches[ws] = append(m.touches[ws], touch)

	return nil
}

// endSpec says which claims endWhere ends, when and why.
type endSpec struct {
	at    time.Time
	cause string
	// limit is the most claims that one call ends.
	limit int
	match func(c *Claim) bool
}

// endWhere ends each claim that the match of spec accepts, in the workspaces
// of the namespace of the fence, up to the limit of spec.
func (m *MemoryClaimStore) endWhere(
	ctx context.Context, fence namespace.Fence, spec *endSpec,
) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if err := m.checkFence(fence); err != nil {
		return 0, err
	}

	count := 0

	for ws, list := range m.claims {
		w, err := m.workspaces.GetWorkspaceByID(ctx, ws)
		if err != nil || w.Ref.Namespace != fence.Namespace {
			continue
		}

		for i := range list {
			if count >= spec.limit || !spec.match(&list[i]) {
				continue
			}

			entry, err := ClaimEndEntry(&ClaimEnd{
				Namespace: fence.Namespace, Workspace: w.Ref.Name, ClaimID: list[i].ID, JobID: list[i].JobID,
				Cause: spec.cause, At: spec.at,
			})
			if err != nil {
				return 0, err
			}

			list[i].State = ClaimEnded
			list[i].EndedAt = spec.at
			m.entries = append(m.entries, entry)
			count++
		}
	}

	return count, nil
}

// checkFence refuses a fence whose failover version differs from the one
// first seen for its namespace, as the fenced stores do. The first fence of a
// namespace sets the version.
func (m *MemoryClaimStore) checkFence(fence namespace.Fence) error {
	seen, ok := m.fences[fence.Namespace]
	if !ok {
		m.fences[fence.Namespace] = fence.FailoverVersion

		return nil
	}

	if fence.FailoverVersion != seen {
		return fmt.Errorf(
			"%w: fence carries failover version %d, want %d",
			namespace.ErrFenced,
			fence.FailoverVersion,
			seen,
		)
	}

	return nil
}

// memoryClaimTx is the transaction of a MemoryClaimStore: its writes stay
// pending until fn returns nil.
type memoryClaimTx struct {
	waits   []ClaimWait
	store   *MemoryClaimStore
	ws      ID
	fence   namespace.Fence
	pending []Claim
	entry   []*audit.Entry
	// ended holds the time of each claim that the transaction ends.
	ended map[string]time.Time
}

// Workspace implements ClaimTx.
func (t *memoryClaimTx) Workspace(ctx context.Context) (Workspace, error) {
	return t.store.workspaces.GetWorkspaceByID(ctx, t.ws)
}

// ManualLocks implements ClaimTx.
func (t *memoryClaimTx) ManualLocks(ctx context.Context) ([]manuallock.Lock, error) {
	if t.store.manualLocks == nil {
		return nil, nil
	}

	return t.store.manualLocks(ctx, t.ws), nil
}

// Claims implements ClaimTx.
func (t *memoryClaimTx) Claims(context.Context) ([]Claim, error) {
	return t.view(), nil
}

// CurrentVersion implements ClaimTx. The memory store keeps no state version, so it
// knows of no encrypted one.
func (t *memoryClaimTx) CurrentVersion(ctx context.Context) (StateVersionID, ClientEncrypted, error) {
	if t.store.current == nil {
		return "", ClientEncryptedNo, nil
	}

	return t.store.current(ctx, t.ws), ClientEncryptedNo, nil
}

// Touches implements ClaimTx.
func (t *memoryClaimTx) Touches(context.Context) ([]ClaimTouch, error) {
	list := t.store.touches[t.ws]
	out := make([]ClaimTouch, len(list))

	for i := range list {
		out[i] = list[i]
		out[i].Addresses = slices.Clone(list[i].Addresses)
	}

	return out, nil
}

// Insert implements ClaimTx.
func (t *memoryClaimTx) Insert(_ context.Context, c Claim, entry audit.Entry) error {
	// Defense in depth: the registry validates the claim and the entry too.
	// These checks stay so that a new caller of the store cannot insert a
	// claim that the registry refuses, as the SQL adapters do.
	if err := ValidateNewClaim(c); err != nil {
		return err
	}

	if c.WorkspaceID != t.ws {
		return fmt.Errorf("%w: claim names workspace %s, transaction holds %s", ErrClaimInvalid, c.WorkspaceID, t.ws)
	}

	if err := validateClaimEntry(t.fence, entry); err != nil {
		return err
	}

	c.Addresses = slices.Clone(c.Addresses)
	t.pending = append(t.pending, c)
	t.entry = append(t.entry, &entry)

	return nil
}

// EndSuperseded implements ClaimTx.
func (t *memoryClaimTx) EndSuperseded(ctx context.Context, claimID, planID string, at time.Time) error {
	jobID, oldPlan := "", ""

	list := t.store.claims[t.ws]
	for i := range list {
		if c := &list[i]; c.ID == claimID && c.State == ClaimAccepted {
			jobID, oldPlan = c.JobID, c.PlanID
		}
	}

	if _, done := t.ended[claimID]; jobID == "" || done {
		return fmt.Errorf("%w: accepted claim %s", ErrClaimNotFound, claimID)
	}

	// A store that cannot read the plans of the job ends no claim.
	if t.store.newestPlan == nil || planID == "" ||
		t.store.newestPlan(t.fence.Namespace, jobID) != planID {
		return fmt.Errorf("%w: job %s", ErrClaimPlanChanged, jobID)
	}

	return t.end(ctx, ClaimEnd{
		Namespace: "", Workspace: "", ClaimID: claimID, JobID: jobID, Cause: SupersededCause(oldPlan, planID), At: at,
	})
}

// EndExpired implements ClaimTx.
func (t *memoryClaimTx) EndExpired(ctx context.Context, claimID string, at time.Time) error {
	list := t.view()

	i := slices.IndexFunc(list, func(c Claim) bool { return c.ID == claimID && c.LeaseEnded(at) })
	if i < 0 {
		return fmt.Errorf("%w: claim %s with an ended lease", ErrClaimNotFound, claimID)
	}

	return t.end(ctx, ClaimEnd{
		Namespace: "", Workspace: "", ClaimID: claimID, JobID: list[i].JobID, Cause: ClaimEndedByExpiry, At: at,
	})
}

// end records the end e of a claim of the workspace with its audit entry. It fills
// the namespace and the name of the workspace.
func (t *memoryClaimTx) end(ctx context.Context, e ClaimEnd) error {
	w, err := t.Workspace(ctx)
	if err != nil {
		return err
	}

	e.Namespace, e.Workspace = t.fence.Namespace, w.Ref.Name

	entry, err := ClaimEndEntry(&e)
	if err != nil {
		return err
	}

	t.ended[e.ClaimID] = e.At
	t.entry = append(t.entry, &entry)

	return nil
}

// view returns the claims as the transaction leaves them.
func (t *memoryClaimTx) view() []Claim {
	out := cloneClaims(append(slices.Clone(t.store.claims[t.ws]), t.pending...))

	for i := range out {
		if at, ended := t.ended[out[i].ID]; ended {
			out[i].State, out[i].EndedAt = ClaimEnded, at
		}
	}

	return out
}

// validateClaimEntry returns audit.ErrInvalidEntry when the entry fails
// validation or names another namespace than the fence. The SQL adapters
// check the same.
func validateClaimEntry(fence namespace.Fence, entry audit.Entry) error {
	if err := entry.Validate(); err != nil {
		return fmt.Errorf("audit entry: %w", err)
	}

	if entry.Namespace != fence.Namespace {
		return fmt.Errorf("%w: entry names %q, fence names %q",
			audit.ErrInvalidEntry, entry.Namespace, fence.Namespace)
	}

	return nil
}

// CheckClaimEntry is validateClaimEntry for the adapters of ClaimStore, so that
// each adapter refuses the same entries as MemoryClaimStore.
func CheckClaimEntry(fence namespace.Fence, entry audit.Entry) error {
	return validateClaimEntry(fence, entry)
}

// cloneClaims returns a deep copy of the claims.
func cloneClaims(list []Claim) []Claim {
	out := make([]Claim, len(list))

	for i := range list {
		out[i] = list[i]
		out[i].Addresses = slices.Clone(list[i].Addresses)
	}

	return out
}

// checkClaimBounds returns ErrClaimTooLarge when the set holds more than
// MaxClaimAddresses addresses or an address longer than MaxClaimAddressLength
// bytes.
func checkClaimBounds(addresses []string) error {
	if len(addresses) > MaxClaimAddresses {
		return fmt.Errorf("%w: %d addresses, at most %d", ErrClaimTooLarge, len(addresses), MaxClaimAddresses)
	}

	for _, a := range addresses {
		if len(a) > MaxClaimAddressLength {
			return fmt.Errorf("%w: an address is longer than %d bytes", ErrClaimTooLarge, MaxClaimAddressLength)
		}

		if err := checkClaimAddress(a); err != nil {
			return err
		}
	}

	return nil
}

// checkClaimAddress returns ErrClaimTooLarge for an address of more than
// MaxClaimAddressChars characters, and ErrClaimInvalid for an address that is
// not valid UTF-8 or that holds a character that is not printable: a control,
// format, bidirectional, separator or unassigned character. The error text
// never holds the address.
//
// Defense in depth: the HTTP handler checks the same rule on the raw body. This
// check stays so that a new caller of the registry, and each store, cannot
// keep an address that the audit log or the reason of a job refuses.
func checkClaimAddress(a string) error {
	if !utf8.ValidString(a) {
		return fmt.Errorf("%w: an address is not valid UTF-8", ErrClaimInvalid)
	}

	if utf8.RuneCountInString(a) > MaxClaimAddressChars {
		return fmt.Errorf("%w: an address is longer than %d characters", ErrClaimTooLarge, MaxClaimAddressChars)
	}

	for _, r := range a {
		if !unicode.IsPrint(r) {
			return fmt.Errorf("%w: an address holds a character that is not printable", ErrClaimInvalid)
		}
	}

	return nil
}

// ValidateNewClaim checks a claim that a store is about to insert. It
// returns ErrClaimTooLarge for a set over the bounds, and ErrClaimInvalid
// for an empty ID, workspace, base or principal, a state other than
// accepted or refused, a renewal time, a client serial, an unknown strict
// case, a plan that ValidClaimPlan refuses, a refused claim with no job, no
// blocker or a lease, a refused claim that has not exactly one of an overlap
// address of its set and a refusal case, or an address set that is empty or is
// not normalized (trimmed, sorted and without duplicates). Each store calls it
// before the insert, as the last layer under the registry.
func ValidateNewClaim(c Claim) error {
	switch {
	case c.ID == "" || c.WorkspaceID == "" || c.Principal == "" || !ValidClaimBase(&c):
		return fmt.Errorf("%w: ID, workspace, an explicit base and principal are required", ErrClaimInvalid)
	case (c.State != ClaimAccepted && c.State != ClaimRefused) || !c.EndedAt.IsZero():
		return fmt.Errorf("%w: a new claim is accepted or refused and has no end time", ErrClaimInvalid)
	case !c.RenewedAt.IsZero():
		return fmt.Errorf("%w: a new claim has no renewal time", ErrClaimInvalid)
	}

	if err := validateNewClaimSet(&c); err != nil {
		return err
	}

	return validateNewClaimState(&c)
}

// validateNewClaimSet checks the address set of a new claim. The claim of the whole
// workspace names no address. Every other claim has a normalized set within the
// bounds that is not empty.
func validateNewClaimSet(c *Claim) error {
	switch {
	case c.StrictCase == StrictWholeWorkspace && len(c.Addresses) != 0:
		return fmt.Errorf("%w: a claim of the whole workspace names no address", ErrClaimInvalid)
	case c.StrictCase == StrictWholeWorkspace:
		return nil
	case len(c.Addresses) == 0:
		return ErrClaimEmptySet
	}

	if err := checkClaimBounds(c.Addresses); err != nil {
		return err
	}

	if !slices.Equal(c.Addresses, NormalizeClaimAddresses(c.Addresses)) {
		return fmt.Errorf("%w: the address set is not normalized", ErrClaimInvalid)
	}

	return nil
}

// validateNewClaimState checks the client serial, which a new claim does not
// have, and the fields that depend on the state of the claim. An accepted claim
// has no blocker, and has a lease exactly when it has no job. A refused claim
// has a job, a blocker and an address of its own set, and no lease.
func validateNewClaimState(c *Claim) error {
	if c.LastClientSerial != nil {
		return fmt.Errorf("%w: a new claim has no client serial", ErrClaimInvalid)
	}
	if err := checkNewClaimCase(c); err != nil {
		return err
	}

	if c.State == ClaimRefused {
		return validateNewRefusedClaim(c)
	}

	switch {
	case c.BlockerID != "" || c.OverlapAddress != "" || c.RefusalCase != StrictNone:
		return fmt.Errorf("%w: an accepted claim has no blocker", ErrClaimInvalid)
	case (c.JobID == "") == c.LeaseEndsAt.IsZero():
		return fmt.Errorf("%w: a claim of a job has no lease, and a claim with no job has one", ErrClaimInvalid)
	default:
		return nil
	}
}

// validateNewRefusedClaim checks a new refused claim: it has a job, a blocker
// and no lease, and either an address of its own set or a refusal case.
func validateNewRefusedClaim(c *Claim) error {
	atAddress := slices.Contains(c.Addresses, c.OverlapAddress) && c.RefusalCase == StrictNone
	forCase := c.OverlapAddress == "" && c.RefusalCase != StrictNone

	switch {
	case c.JobID == "" || c.BlockerID == "" || (!atAddress && !forCase):
		return fmt.Errorf("%w: a refused claim has a job, a blocker, and an address of its set or a strict case",
			ErrClaimInvalid)
	case !c.LeaseEndsAt.IsZero():
		return fmt.Errorf("%w: a refused claim has no lease", ErrClaimInvalid)
	default:
		return nil
	}
}
