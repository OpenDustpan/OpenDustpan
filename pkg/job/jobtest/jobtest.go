// Package jobtest is the conformance suite for job.Store and
// job.FreezeStore implementations. Every store adapter runs it:
//
//	func TestJobConformance(t *testing.T) {
//		t.Parallel()
//		jobtest.Run(t, func(t *testing.T) jobtest.Harness { return newHarness(t) })
//	}
//
// The cases state the rules of the ports. A reference adapter in memory, in
// the tests of this package, runs them, and so does each SQL adapter. The
// cases of job.Claimer are here too: each adapter builds the claimer over
// its own job store, durable store and namespaces. The cases of job.Recorder
// and job.ArtifactStore come with their first implementation, because they
// need the blob store and the item keys.
package jobtest

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/idempotency"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/jobtoken"
	"opendustpan.org/opendustpan/pkg/manuallock"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/notify"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// Harness is one fresh, empty database for one case. The stores share the
// database, as the store adapters of one installation do.
type Harness struct {
	Jobs    job.Store
	Durable durable.Store
	Freezes job.FreezeStore
	// Claimer is the job.Claimer over Jobs, Durable and the namespaces of
	// the database.
	Claimer job.Claimer
	// Namespaces reads the namespaces of the database, as the claimer does.
	// The cases that put a hook between the reads and the writes of a claimer
	// build their own claimer from it.
	Namespaces job.NamespaceReader
	Domain     Domain
	// WriteState writes the state of a unit through the real store of its
	// tool, as a state write of that tool does, and returns the state version
	// that the write made current. A final write releases the lock of the
	// write, as an apply does; a write of Pulumi ends a mutating update. A
	// harness with no real store of a tool leaves it nil, and the suite runs
	// no case that needs a state version.
	WriteState StateWriter
	// FailAudit makes each later append to the audit log of the database
	// fail inside the transaction of the append, after the write of the job,
	// until the test ends. A harness that cannot make the append fail leaves
	// it nil, and the suite skips the case that needs it.
	FailAudit func(t *testing.T)
	// AgeJob moves the creation time of the stored job id back by by, as an
	// old job row does. A harness that cannot change the stored creation time
	// leaves it nil, and the suite skips the cases of the key retention.
	AgeJob func(t *testing.T, id job.ID, by time.Duration)
	// Claims is the claim store of the same database. A harness whose
	// database keeps no claims leaves it nil, and the cases of the claims of a
	// job do not run.
	Claims workspace.ClaimStore
	// Outbox is the outbox of the same database. A harness whose database keeps
	// no notifications leaves it nil, and the cases of the notifications of a
	// job do not run.
	Outbox notify.Outbox
	// KeyRecords holds the replay records of the Idempotency-Key header of the same
	// database. A harness whose database keeps none leaves it nil, and the cases of
	// a start with a key do not run.
	KeyRecords idempotency.Store
	// Classes reads the classification of a principal. Run needs it and
	// Classify. A harness that does not go to Run leaves both nil.
	Classes starterClasses
	// Classify gives the stored person with the ID a classification.
	Classify func(t *testing.T, principalID string)
	// Tokens is the store of the job tokens. A harness whose database keeps no
	// job tokens leaves it nil, and the case of a classified starter then issues
	// no token.
	Tokens jobtoken.Store
}

// starterClasses reads the classification of a principal, for a claimer.
type starterClasses interface {
	IsClassified(ctx context.Context, principalID string) (bool, error)
}

// StateWriter writes the state of a unit through the store of its tool. The
// suite cannot choose the text of the version: each write makes a new version
// and returns it.
type StateWriter func(
	ctx context.Context, fence namespace.Fence, unit identity.Object, final bool,
) (string, error)

// Domain makes the rows that a job needs and that other ports own, and
// reads the audit entries that the job store appends.
//
//nolint:interfacebloat // One fixture contract: the rows that the cases of the suite need from the other ports.
type Domain interface {
	// PrincipalIDs resolves the starter of a confirmation gate.
	job.PrincipalIDs
	// CreateNamespace creates the namespace name and returns its fence.
	CreateNamespace(ctx context.Context, name namespace.Name) (namespace.Fence, error)
	// CreatePrincipal creates a principal of kind with the subject. The store
	// reads the kind of an approver from this row.
	CreatePrincipal(ctx context.Context, subject string, kind identity.Kind) error
	// DisablePrincipal disables the principal with the subject. The store
	// refuses each verdict of a disabled principal.
	DisablePrincipal(ctx context.Context, subject string) error
	// CreateGroupWithMember creates a local group with one active member.
	CreateGroupWithMember(ctx context.Context, name, subject string) (string, error)
	// RemoveGroupMember removes the member and verifies that the membership ended.
	RemoveGroupMember(ctx context.Context, groupID, subject string) error
	// CreateUnit creates a unit of tool in the namespace of fence and
	// returns its reference, with its stable unit ID set.
	CreateUnit(ctx context.Context, fence namespace.Fence, tool, name string) (identity.Object, error)
	// RenameUnit renames the unit of fence to newName, as the rename of its
	// tool does: the stable unit ID and the locks of the unit stay. It
	// returns the unit under its new name. The suite renames a Pulumi unit
	// only.
	RenameUnit(
		ctx context.Context,
		fence namespace.Fence,
		unit identity.Object,
		newName string,
	) (identity.Object, error)
	// RemoveUnit removes the unit from the inventory, as the delete of its
	// tool does. The suite removes both stacks and workspaces.
	RemoveUnit(ctx context.Context, fence namespace.Fence, unit identity.Object) error
	// BumpFence increments the failover version of the namespace of fence,
	// as a failover does, and returns the new fence.
	BumpFence(ctx context.Context, fence namespace.Fence) (namespace.Fence, error)
	// PutManualLock puts a manual lock on target, as manuallock.Store does:
	// a lock on a unit covers that unit, a lock on a namespace covers each unit
	// of it. The store of jobs reads the lock in the transaction of a
	// dispatch. The suite locks a unit and a namespace only: the coverage by a
	// collection is the one of manuallock.Store.CoveringLock, which the suite
	// of that port proves.
	PutManualLock(ctx context.Context, fence namespace.Fence, target manuallock.Target, holder, reason string) error
	// RemoveManualLock removes the manual lock of target.
	RemoveManualLock(ctx context.Context, fence namespace.Fence, target manuallock.Target) error
	// RecordStepBegin appends r to the step records of the phase of pc, as
	// the recorder of a running phase does when a step begins. It checks the
	// claim like every write of the executor: the fence of pc, the job at
	// the phase and the operation of pc, the live claim in the transaction,
	// and the token of r. It returns job.ErrClaimLost for a claim that is
	// not live and for a phase that the job is not at (the same error for
	// a phase that does not exist), job.ErrInvalid for a record with another
	// token, and namespace.ErrFenced for a stale fence. The suite uses it to
	// show what a takeover does after a begin that an earlier claim
	// recorded.
	RecordStepBegin(ctx context.Context, pc job.PhaseClaim, r job.StepRecord) error
	// CreateProfile writes a live profile with the ID, with revision 1 and with
	// no audit entry.
	CreateProfile(ctx context.Context, ns namespace.Name, id string) error
	// DeleteProfile deletes the profile with the ID, as profile.Store.Delete
	// does, with the entry e.
	DeleteProfile(ctx context.Context, fence namespace.Fence, id string, e audit.Entry) error
	// DamageJobBody replaces the body of the job id with text that this
	// version cannot decode, as a restore or another version of the server
	// wrote it. The SQL adapters run a direct update of the body column; the
	// suite uses it to put a damaged row in the store.
	DamageJobBody(ctx context.Context, id job.ID) error
	// CutJobBody removes the last byte of the body of the job id. The body
	// does not decode, and it still holds the IDs of the profiles.
	CutJobBody(ctx context.Context, id job.ID) error
	// ReplaceInJobBody replaces each old in the body of the job id with text and
	// checks nothing, as another version of the server can leave a row.
	ReplaceInJobBody(ctx context.Context, id job.ID, old, text string) error
	// SetJobUnitID replaces the unit ID of the stored row of the job id with
	// unitID and checks nothing, as a restore or another version of the
	// server can leave a row: a job row names its unit by the unit ID only.
	// The SQL adapters run a direct update of the unit_id column; the suite
	// uses it to put a job row of one namespace on a unit of another.
	SetJobUnitID(ctx context.Context, id job.ID, unitID string) error
	// SetJobStates replaces the state of each stored job of the namespace ns
	// with state and checks nothing. The SQL adapters run a direct update of
	// the state column; the suite uses it to put jobs in each state of
	// job.States with no path of events to that state.
	SetJobStates(ctx context.Context, ns namespace.Name, state job.State) error
	// SetJobOperation replaces the current operation of the stored row of
	// the job id with op and checks nothing, as a restore or another version
	// of the server can leave a row. The SQL adapters run a direct update of
	// the current_operation column.
	SetJobOperation(ctx context.Context, id job.ID, op durable.ID) error
	// SetOperationClaim writes the state, the claim owner and the claim
	// expiry of the stored durable operation op and checks nothing, as a
	// restore or another version of the server can leave a row. The SQL
	// adapters run a direct update of the operation row.
	SetOperationClaim(ctx context.Context, op durable.ID, state, owner string, expires time.Time) error
	// AuditEntries returns the audit entries of the namespace ns, in the
	// order of their append.
	AuditEntries(ctx context.Context, ns namespace.Name) ([]audit.Entry, error)
}

// Factory returns a fresh harness for one case.
type Factory func(t *testing.T) Harness

// createRuleCases returns the cases of the rules of a create for the request
// hash and for the first state.
func createRuleCases() []suiteCase {
	return []suiteCase{
		{"a key with another request hash conflicts", testCreateKeyHashConflict},
		{"a job that waits for approval is stored awaiting-approval", testCreateAwaitingApproval},
		{"a job in another first state is refused", testCreateBadState},
		{"Pulumi preview output", testPreviewOutput},
		{"Create refuses a service principal's none approval of a destroy", testCreateNoneServiceDestroy},
	}
}

// testCreateNoneServiceDestroy proves that Create refuses a destroy whose phase
// holds an approval with the authentication none by a principal that is not a
// person. The store stores no job, so the refused approval cannot be kept.
//
// Defense in depth: the handler and the service check the kind too. This case
// stays so that a direct caller of Create cannot store the approval.
func testCreateNoneServiceDestroy(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	if err := h.Domain.CreatePrincipal(t.Context(), "svc-approver", identity.KindService); err != nil {
		t.Fatalf("create the approver: %v", err)
	}

	j := newJob(f.unit, job.OperationDestroy, "")
	j.State = job.StateAwaitingApproval
	j.Phases[0].Gates = []job.Gate{{
		Type: job.GateApproval, Name: "", Approvals: 1, Groups: nil, GroupIDs: nil, AllowSelf: false, Timeout: 0,
		BindPlan:  false,
		FreshAuth: gate.NoFreshAuth(),
		Users:     nil,
		UserIDs:   nil, MachineIDs: nil, HumansOnly: false,
		UnitOwners: false,
		Scope:      gate.Scope{},
	}}
	j.Phases[0].Approvals = []job.Approval{{
		Gate:    job.GateApproval,
		For:     []string{""},
		Subject: "svc-approver",
		Agent:   "",
		Verdict: job.VerdictApprove,
		Comment: "",
		Plan:    nil,
		At:      time.Now().UTC(),
		Auth:    job.ConfirmAuthNone,
		AuthAt:  time.Time{}, Credential: identity.CredentialSession, MachineID: "",
	}}

	if _, _, err := h.Jobs.Create(t.Context(), *j, nil, f.fence, nil); !errors.Is(err, job.ErrAuthStale) {
		t.Fatalf("Create with a service principal's none approval of a destroy = %v, want ErrAuthStale", err)
	}

	if _, err := h.Jobs.Get(t.Context(), j.ID); !errors.Is(err, job.ErrNotFound) {
		t.Fatalf("Get after a refused Create = %v, want ErrNotFound", err)
	}
}

// namespaceCases returns the cases about the namespace of a job and the unit in it.
func namespaceCases() []suiteCase {
	return []suiteCase{
		{"a fence of another namespace reaches no job", testForeignNamespace},
		{"a job whose unit ID belongs to another namespace is refused", testUnitIDOfOtherNamespace},
		{"parallel creates with one key give one job", testParallelCreatesOneKey},
		{"a dispatch of a renamed unit still obeys the lock of its namespace", testRenamedUnitLocked},
		{"a dispatch of a renamed unit still obeys the lock of the unit", testRenamedUnitOwnLock},
		{"a dispatch of a unit that left the inventory is refused", testUnitGone},
		{"parallel creates in several namespaces, then paging returns every job", testParallelNamespaces},
		{"parallel creates in one namespace, then paging returns every job", testParallelCreatesOneNamespace},
	}
}

// pinCases returns the cases of the profile pins of a new job.
func pinCases() []suiteCase {
	return []suiteCase{
		{"a create with the pin of another unit", testCreateForeignPins},
		{"a repeat of a create with other profile pins gives the first job", testCreateKeyOtherPins},
	}
}

// Run executes the conformance suite against harnesses from newHarness.
func Run(t *testing.T, newHarness Factory) {
	t.Helper()

	cases := slices.Concat(
		profileCases(),
		coreCases(),
		namespaceCases(),
		pinCases(),
		concurrentCases(),
		freezeCases(),
		denyStartCases(),
		activeJobCases(),
		createRuleCases(),
		keyRetentionCases(),
		reconcileCases(),
		holdCases(),
		planDecisionCases(),
		approveCases(),
		damagedCases(),
		claimerCases(),
		missingNamespaceCases(),
		inventoryCases(),
		cancelCases(),
		sourceCases(),
		endClaimCases(),
		claimBoundCases(),
		claimGateCases(),
		claimStarterCases(),
		claimCases(),
		blockedCases(),
		labelsCases(),
		executionSourceCases(),
		destroyResultCases(),
	)

	runCases(t, newHarness, cases)

	// The in-memory job store fakes no state version, so it also implements
	// no reader of one. A harness whose store reads final versions runs the
	// cases of that port.
	if _, ok := newHarness(t).Jobs.(job.FinalVersionReader); ok {
		runCases(t, newHarness, finalVersionCases())
	}

	runNoticeCases(t, newHarness)

	// A state version comes from the store of a tool. A harness without one
	// runs no case that reads a version.
	if newHarness(t).WriteState == nil {
		return
	}

	runCases(t, newHarness, stateVersionCases())
	runCases(t, newHarness, takeCases())
}

// coreCases returns the cases of a job create, its change and its phases.
func coreCases() []suiteCase {
	return []suiteCase{
		{"create stores a queued job and get returns it", testCreateGet},
		{
			"create keeps the trigger reference of a job, and a job with none reads back with none",
			testCreateTrigger,
		},
		{
			"create keeps the list of defaulted values, and a job with none reads back with none",
			testCreateDefaulted,
		},
		{"create keeps the ref protected flag, and an absent flag reads false", testCreateRefProtected},
		{"get of an unknown ID is ErrNotFound", testGetUnknown},
		{"two creates with one key and one spec give one job", testCreateKeyOnce},
		{"a key with another spec conflicts", testCreateKeyConflict},
		{"a key with other required labels conflicts", testCreateKeyOtherLabels},
		{"create with a dispatch starts the durable operation", testCreateDispatch},
		{"dispatch refuses an unexpected assignment version", testUnexpectedAssignmentVersion},
		{"dispatch refuses an older operation for a file set", testDispatchVersionConflict},
		{"create with a dispatch obeys the one-change rule", testCreateUnitBusy},
		{"a create with an invalid entry stores no job and no entry", testCreateInvalidEntryStoresNothing},
		{"a create whose audit append fails rolls the job back", testCreateAuditAppendFailsRollsBack},
		{"after ErrUnitBusy, a create with no dispatch waits with unit-busy", testCreateWaits},
		{"create with a dispatch obeys a freeze", testCreateFrozen},
		{"create with a dispatch obeys a manual lock, and the job waits locked", testCreateLocked},
		{"create above the open jobs of a unit is ErrLimit", testCreateLimit},
		{"a job in an end state does not count for the limit of a unit", testUnitLimitStates},
		{"a job in an end state does not count for the limit of a namespace", testNamespaceLimitStates},
		{"a write on an older version is ErrConflict", testApplyConflict},
		{"an event that the state does not allow changes nothing", testApplyTransition},
		{"a second change dispatch on one unit is ErrUnitBusy", testUnitBusy},
		{"a failed change rolls back its audit entries", testAuditRollback},
		{"the unit is free after its phase ends", testUnitFrees},
		{"a plan dispatch does not hold the unit", testPlanDoesNotHold},
		{"a change dispatch in a freeze is ErrFrozen", testFrozen},
		{"break-glass passes a freeze", testBreakGlass},
		{"break-glass names the active freeze and no other", testBreakGlassNamesActiveFreeze},
		{"a dispatch after the freeze ends", testFreezeEnds},
		{"a cancel in a freeze succeeds", testCancelFrozen},
		{"a dispatch of a unit with a manual lock is ErrLocked, plan phases too", testLocked},
		{"a manual lock of the namespace stops the dispatch of each unit in it", testNamespaceLocked},
		{"break-glass does not pass a manual lock", testBreakGlassNotPastLock},
		{"a queued locked job keeps its queue timeout and dispatches after the unlock", testLockedQueue},
		{"a phase that runs when the lock arrives runs to its end", testLockRunsOn},
		{"a refused dispatch of a locked unit writes no audit entry", testLockedAuditRollback},
		{"a takeover is a new claim on the same operation", testTakeover},
		{"a failure during a cancel ends failed", testFailDuringCancel},
		{"a stale fence changes nothing", testStaleFence},
		{"a cancel in awaiting-state ends canceled and abandons", testCancelAwaitingState},
		{"after a restore, orphans are the jobs whose operation ended", testOrphans},
		{"a canceling job whose claim expires ends canceled at the reconcile", testCancelClaimExpires},
		{"a running job whose operation fails ends failed at the reconcile", testRunningOperationFails},
		{"the confirmation gate and a confirmation are stored", testConfirmationStored},
		{"list filters by unit and state, newest first", testList},
	}
}

// blockedCases returns the cases of a job that a refused claim blocked.
func blockedCases() []suiteCase {
	return []suiteCase{
		{"a blocked job is terminal: cancel and approve are refused, the reconcile skips it", testBlockedTerminal},
	}
}

// testBlockedTerminal proves that the blocked state ends the job: a cancel and
// an approval are refused with ErrFinished, and the reconcile leaves the job
// as it is.
func testBlockedTerminal(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	j := runApplyPhase(t, h, f)
	blocked := apply(t, h, f, change(&j, job.EventBlocked))

	if blocked.State != job.StateBlocked || !blocked.State.Terminal() {
		t.Fatalf("job after the event blocked is %s, want the terminal state blocked", blocked.State)
	}

	for _, ev := range []job.Event{job.EventCancel, job.EventApproved} {
		_, err := h.Jobs.Apply(t.Context(), change(&blocked, ev), f.fence,
			[]audit.Entry{entry(f.unit, job.ActionJobRead)})
		if !errors.Is(err, job.ErrFinished) {
			t.Fatalf("Apply(%s) of a blocked job = %v, want ErrFinished", ev, err)
		}
	}

	runReconcile(t, h, 0)

	after, err := h.Jobs.Get(t.Context(), j.ID)
	if err != nil {
		t.Fatalf("Get after the reconcile = %v", err)
	}

	if after.State != job.StateBlocked || after.Version != blocked.Version {
		t.Fatalf("job after the reconcile = %s at version %d, want blocked at version %d",
			after.State, after.Version, blocked.Version)
	}
}

// stateVersionCases returns the cases that need a state version of a unit.
func stateVersionCases() []suiteCase {
	return []suiteCase{
		{"a plan decision and a hold refuse a plan of an older state version", testPlanWritesOldVersion},
		{"a stale fence on a state version closes nothing", testObserveStaleFence},
		{"only a final state version closes the delivered jobs of its unit", testFinalStateVersionCloses},
		{"a review request closes after its merge, and then verifies", testMergeAndVerify},
		{"a job with no result of its verification holds nothing", testPendingHoldsNothing},
		{"a verification has one result and one audit entry", testSetVerification},
		{"a verification with no audit entry is not stored", testSetVerificationNoAudit},
		{"a lost webhook: a merge that a later poll sees closes on the earlier state version", testLostWebhook},
		{"a merge after the last final state version waits", testMergeBeforeOldVersion},
		{"a late trailer: a commit that a takeover finds closes on the earlier state version", testLateTrailer},
		{"the claim of a plan phase records the state version, and a takeover again", testPlanClaimRecordsVersion},
		{"an apply dispatch with a stale plan is ErrPlanStale, and replan goes back", testPlanStale},
		{"claimer: the claim of a plan phase records the state version", testClaimerPlanVersion},
		{"the reconcile sends a queued job with a stale plan back to its plan phase", testReconcileStalePlan},
		{"the reason of a replan names the state version of the plan and the current one", testReconcileReplanReason},
		{"dispatch clears the replan reason before the next claim", testReplanReasonLifetime},
		{"a damaged row does not stop a state version from closing the good jobs", testDamagedClose},
		{"final version after a final write", testFinalVersionAfterFinal},
		{"an intermediate version is not recorded", testFinalVersionIntermediate},
		{"a newer final version replaces the older", testFinalVersionReplaces},
		{
			"the final version of a write with no token has no origin and the time of the write",
			testFinalVersionRoundTrip,
		},
		{"the answer is per namespace", testFinalVersionPerNamespace},
	}
}

// runCases runs each case against a fresh harness.
func runCases(t *testing.T, newHarness Factory, cases []suiteCase) {
	t.Helper()

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tc.run(t, newHarness(t))
		})
	}
}

// suiteCase is one named case of the suite.
type suiteCase struct {
	name string
	run  func(t *testing.T, h Harness)
}

// mainRef is the ref of the code location that the cases share.
const mainRef = "main"

// fixtureCommit is the full ID of the commit of a job.
const fixtureCommit = "0123456789abcdef0123456789abcdef01234567"

// fixture is a namespace with one OpenTofu unit.
type fixture struct {
	fence namespace.Fence
	unit  identity.Object
}

// createNamespace creates the namespace name with the profiles of testPins.
func createNamespace(t *testing.T, h Harness, name namespace.Name) (namespace.Fence, error) {
	t.Helper()

	fence, err := h.Domain.CreateNamespace(t.Context(), name)
	if err != nil {
		return namespace.Fence{}, fmt.Errorf("create namespace %s: %w", name, err)
	}

	return fence, createProfiles(t.Context(), h.Domain, name)
}

// createProfiles makes the profiles of testPins in the namespace.
func createProfiles(ctx context.Context, d Domain, name namespace.Name) error {
	for _, id := range []string{baseProfile, importedProfile, unitProfile} {
		if err := d.CreateProfile(ctx, name, id); err != nil {
			return fmt.Errorf("create profile %s: %w", id, err)
		}
	}

	return nil
}

// NewPins makes three profiles in the namespace of unit and returns the pins of a
// job that reads them. The suites of other ports use it.
func NewPins(t *testing.T, d Domain, unit identity.Object) []job.ProfilePin {
	t.Helper()

	if err := createProfiles(t.Context(), d, unit.Namespace()); err != nil {
		t.Fatal(err)
	}

	return testPins(unit)
}

// setUp creates the namespace acme with the unit network.
func setUp(t *testing.T, h Harness) fixture {
	t.Helper()

	fence, err := createNamespace(t, h, "acme")
	if err != nil {
		t.Fatalf("CreateNamespace: %v", err)
	}

	unit, err := h.Domain.CreateUnit(t.Context(), fence, "opentofu", "network")
	if err != nil {
		t.Fatalf("CreateUnit: %v", err)
	}

	// The people of the approval cases. The store reads the kind of each
	// approver.
	for _, subject := range []string{"cy", "di", "ed"} {
		if err := h.Domain.CreatePrincipal(t.Context(), subject, identity.KindPerson); err != nil {
			t.Fatalf("CreatePrincipal(%s): %v", subject, err)
		}
	}

	return fixture{fence: fence, unit: unit}
}

// newJob returns a queued runner job of op on unit with the key key.
func newJob(unit identity.Object, op job.Operation, key string) *job.Job {
	phases, err := job.DefaultPhases(job.ExecutorRunner, op)
	if err != nil {
		panic(err)
	}

	j := job.Job{
		ID:          job.ID(ident.NewID(job.IDPrefix)),
		NamespaceID: "",
		Spec:        spec(unit, op),
		State:       job.StateQueued,
		Wait:        job.WaitNone, WaitsFor: "",
		Reason:     "",
		Phases:     make([]job.Phase, len(phases)),
		Current:    0,
		StartedBy:  "al",
		Source:     job.SourceAPI,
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
		IdempotencyKey:   key,
		RequestHash:      "",
		Version:          0,
		CreatedAt:        time.Time{},
		UpdatedAt:        time.Time{},
		StateChangedAt:   time.Time{},
		StartedByID:      "",
		StartedWith:      "",
		Restored:         nil,
	}

	for i, k := range phases {
		j.Phases[i].Kind = k
	}

	return &j
}

// spec returns the spec of a runner job of op on unit.
func spec(unit identity.Object, op job.Operation) job.Spec {
	return job.Spec{
		Unit:      unit,
		Operation: op,
		Purpose:   "",
		Executor:  job.ExecutorRunner,
		Location: job.Location{
			Connection: "github", Repository: "acme/infra", Ref: mainRef, Directory: "network",
			Revision: fixtureCommit,
		},
		LocationSource: job.LocationSourceRequest,
		Steps: []job.Step{{
			Name: "plan", Role: job.RoleTool, Phase: job.PhasePlan, Args: []string{"tofu", "plan"}, Env: nil,
			Dir: "", Timeout: 0, AllowFailure: false, ChangesResources: false, Outputs: nil,
		}},
		Pool:         "rpl-default",
		Profiles:     testPins(unit),
		Edits:        nil,
		Delivery:     "",
		Defaulted:    nil,
		RefProtected: false,
	}
}

// entry returns a valid audit entry for action on unit.
func entry(unit identity.Object, action identity.Action) audit.Entry {
	return audit.Entry{
		At: time.Now().UTC(), Namespace: unit.Namespace(), Subject: "al", IDPSubject: "", TokenID: "",
		Action: string(action), Object: unit.String(), Version: "", ValuePath: "", ValueCount: nil, Changes: nil,
		SourceIP: "", UserAgent: "", Channel: audit.ChannelAPI, Kind: audit.KindChange,
		Outcome: audit.OutcomeSuccess, RequestID: "", ObjectID: "", PrevHash: "", Hash: "", Sequence: 0,
		FenceVersion:  0,
		Reason:        "",
		PrincipalKind: "",
		JobID:         "",
		Origin:        nil,
	}
}

// dispatchOf returns the durable start request of the current phase of j.
func dispatchOf(j *job.Job) *durable.StartRequest {
	kind := job.RunnerKind(j.Spec.Pool)
	if j.Spec.Executor == job.ExecutorWriteBack {
		kind = job.KindWriteBack
	}

	return &durable.StartRequest{Key: job.PhaseKey(j.ID, j.Current), Kind: kind, Version: 1, Input: nil}
}

// create stores j and fails t on an error.
func create(t *testing.T, h Harness, f fixture, j *job.Job, d *durable.StartRequest) job.Job {
	t.Helper()

	stored, created, err := h.Jobs.Create(t.Context(), *j, d, f.fence,
		[]audit.Entry{entry(f.unit, job.ActionUnitRunApply)})
	if err != nil || !created {
		t.Fatalf("Create = created %v, error %v; want a new job", created, err)
	}

	return stored
}

// apply makes the change and fails t on an error.
func apply(t *testing.T, h Harness, f fixture, c job.Change) job.Job {
	t.Helper()

	got, err := h.Jobs.Apply(t.Context(), c, f.fence, []audit.Entry{entry(f.unit, job.ActionJobRead)})
	if err != nil {
		t.Fatalf("Apply(%s) = %v", c.Event, err)
	}

	return got
}

// writeState writes the state of the unit of f through the real store of its
// tool, and returns the version that the write made current.
func writeState(t *testing.T, h Harness, f fixture, final bool) string {
	t.Helper()

	return writeStateOf(t, h, f.fence, f.unit, final)
}

// writeStateOf writes the state of unit through the real store of its tool,
// and returns the version that the write made current.
func writeStateOf(t *testing.T, h Harness, fence namespace.Fence, unit identity.Object, final bool) string {
	t.Helper()

	if h.WriteState == nil {
		t.Fatal("the harness gives no state writer")
	}

	v, err := h.WriteState(t.Context(), fence, unit, final)
	if err != nil {
		t.Fatalf("WriteState(final %t) of %s = %v", final, unit, err)
	}

	return v
}

// finalVersionOf returns the last final state version of the unit, and fails t
// when the store records none.
func finalVersionOf(t *testing.T, h Harness, ns namespace.Name, unitID string) job.FinalVersion {
	t.Helper()

	r, ok := h.Jobs.(job.FinalVersionReader)
	if !ok {
		t.Fatal("the store does not implement job.FinalVersionReader")
	}

	v, found, err := r.FinalVersion(t.Context(), ns, unitID)
	if err != nil || !found {
		t.Fatalf("FinalVersion of unit %s = %+v, %v, found %t; want a version", unitID, v, err, found)
	}

	return v
}

// change returns the change of j by ev.
func change(j *job.Job, ev job.Event) job.Change {
	return job.Change{
		Job: j.ID, Version: j.Version, Event: ev, Wait: job.WaitNone, Reason: "", Dispatch: nil,
		PlanNotBefore: time.Time{}, Executor: "", Claim: nil, Delivery: nil, MergedAt: time.Time{}, Approval: nil,
		End: nil,
	}
}

// dispatch returns the dispatch change of the current phase of j.
func dispatch(j *job.Job) job.Change {
	c := change(j, job.EventDispatch)
	c.Dispatch = dispatchOf(j)

	return c
}

// claimOp claims the operation of kind k in the durable store, as an
// executor does before it applies EventClaim.
func claimOp(t *testing.T, h Harness, owner string, k durable.Kind, lease time.Duration) durable.Operation {
	t.Helper()

	op, err := h.Durable.Claim(t.Context(), durable.ClaimRequest{
		Owner: owner, Kinds: []durable.Kind{k}, MaxVersions: nil, Lease: lease,
		TakeCanceled: false,
	})
	if err != nil {
		t.Fatalf("durable Claim = %v", err)
	}

	return op
}

// shortenOp moves the expiry of the claim c of a durable operation to
// shortLease from now with Extend, after the last write that needs a live
// claim, and fails at once when the expiry does not move earlier. A case
// claims with a long lease, so a slow store cannot end the claim before the
// write: only the wait for the end depends on time.
func shortenOp(t *testing.T, h Harness, c durable.Claim) {
	t.Helper()

	shorter, err := h.Durable.Extend(t.Context(), c, shortLease)
	if err != nil {
		t.Fatalf("durable Extend to a short lease = %v", err)
	}

	if !shorter.ExpiresAt.Before(c.ExpiresAt) {
		t.Fatalf("durable Extend to %v did not move the expiry earlier: %v after %v", shortLease, shorter.ExpiresAt,
			c.ExpiresAt)
	}
}

// claimed applies EventClaim for owner to j.
func claimed(t *testing.T, h Harness, f fixture, j *job.Job, owner string) job.Job {
	t.Helper()

	c := change(j, job.EventClaim)
	c.Executor = owner

	return apply(t, h, f, c)
}

// assertState fails t when the job id is not in state want.
func assertState(t *testing.T, h Harness, id job.ID, want job.State) {
	t.Helper()

	got, err := h.Jobs.Get(t.Context(), id)
	if err != nil || got.State != want {
		t.Fatalf("job %s = %s, %v; want %s", id, got.State, err, want)
	}
}

// ids returns the IDs of jobs, in order.
func ids(jobs []job.Job) []job.ID {
	out := make([]job.ID, 0, len(jobs))
	for i := range jobs {
		out = append(out, jobs[i].ID)
	}

	return out
}

// newFreeze returns an active freeze of the namespace of f, open ended.
func newFreeze(f fixture) job.Freeze {
	return job.Freeze{
		ID: ident.NewID("frz-"), Namespace: f.fence.Namespace, Reason: "release week",
		StartsAt: time.Now().Add(-time.Hour), EndsAt: time.Time{}, CreatedBy: "al", EndedBy: "",
	}
}

// freeze creates an active freeze of the namespace of f and returns it.
func freeze(t *testing.T, h Harness, f fixture) job.Freeze {
	t.Helper()

	fr := newFreeze(f)

	err := h.Freezes.CreateFreeze(t.Context(), fr, f.fence, entry(f.unit, job.ActionNamespaceManageFreezes))
	if err != nil {
		t.Fatalf("CreateFreeze = %v", err)
	}

	return fr
}

// baseProfile is the ID of the profile that the tests attach to the namespace.
const baseProfile = "prf-1"

const (
	// importedProfile is the ID of the profile that baseProfile imports.
	importedProfile = "prf-2"
	// unitProfile is the ID of the profile that the tests attach to the unit.
	unitProfile = "prf-3"
)

// testPins returns the profile pins of a test job: a profile of the namespace
// with one import, and a profile of a unit.
func testPins(unit identity.Object) []job.ProfilePin {
	const imported = 7

	read := job.ProfilePinRead{
		By:        baseProfile,
		Reference: "aws@stable",
		Target:    job.ProfileRevision{ID: importedProfile, Name: "aws", Revision: imported},
	}

	base := mustPin(&job.ProfilePinParams{
		Attachment: "pat-1", Authority: "prn-base", Object: identity.NamespaceObject(unit.Namespace()),
		Root:  job.ProfileRevision{ID: baseProfile, Name: "shared/base", Revision: 1},
		Reads: []job.ProfilePinRead{read},
	})

	// A unit of a fake can have no ID, and then no attachment names it.
	if unit.UnitID() == "" {
		return []job.ProfilePin{base}
	}

	return []job.ProfilePin{base, mustPin(&job.ProfilePinParams{
		Attachment: "pat-2", Authority: "prn-network", Object: unit,
		Root: job.ProfileRevision{ID: unitProfile, Name: "network", Revision: 1}, Reads: nil,
	})}
}

func mustPin(p *job.ProfilePinParams) job.ProfilePin {
	pin, err := job.NewProfilePin(*p)
	if err != nil {
		panic(err)
	}

	return pin
}

func testPreviewOutput(t *testing.T, h Harness) {
	t.Helper()
	f := setUp(t, h)
	unit, err := h.Domain.CreateUnit(t.Context(), f.fence, "pulumi", "web/dev")
	if err != nil {
		t.Fatal(err)
	}
	f.unit = unit
	j := newJob(unit, job.OperationPlan, "")
	step := &j.Spec.Steps[0]
	const preview = "preview"
	step.Name = preview
	step.Args = []string{
		"pulumi",
		preview,
		"--non-interactive",
		"--stack=acme/web/dev",
		"--json",
		"--show-sames",
		"--show-replacement-steps",
	}
	step.Outputs = []job.Output{job.StandardOutput()}
	stored := create(t, h, f, j, nil)
	got, err := h.Jobs.Get(t.Context(), stored.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Spec.Steps) != 1 || len(got.Spec.Steps[0].Outputs) != 1 || !got.Spec.Steps[0].Outputs[0].FromStep() {
		t.Fatal("the job lost the preview output")
	}
}
