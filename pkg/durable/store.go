package durable

import (
	"context"
	"time"
)

// StartSource is an optional extension to Store for local start signals.
// SubscribeStarts signals committed new operations of the requested kinds
// on this handle. Calls can coalesce. The caller must unsubscribe on exit
// and check the store after subscription and after each signal.
type StartSource interface {
	SubscribeStarts(kinds []Kind) (<-chan struct{}, func())
}

// Store is the persistence port for durable operations. Each SQL store
// adapter implements it in its own SQL, and runs the conformance suite in
// package durabletest.
//
// Every decision about time uses the clock of the store, never the clock of
// the caller. So an instance with a wrong clock cannot take or keep a claim
// early or late. Every method that takes a Claim or a StepFence checks the
// token in the transaction of its write.
//
// A store method of another port can also take a StepFence or a
// StartRequest. Such a method checks the fence, or starts the operation, in
// the transaction of its own write, with the rules of RecordStep or Start.
// Then a domain write and its step record, or a domain write and the start of
// an operation, commit together or not at all. Such a method takes the time
// of the expiry check when it checks, not when its transaction starts, so a
// claim that expires during a long transaction cannot write.
//
// A method that returns an error changes nothing, with one exception: Claim
// can end expired operations with a requested cancel before it returns
// ErrNoWork.
//
//nolint:interfacebloat // One contract for one row per operation: every method reads or changes that row.
type Store interface {
	// Start creates a pending operation for req, with req.Version, or
	// returns the operation that req.Key already names. created is true only
	// for a new operation.
	// It returns ErrInvalid for a request that fails Validate, and
	// ErrKeyConflict when the key names an operation of another kind. A
	// second start with the same key and kind returns the first operation,
	// whatever its input, version, required labels and state. The store
	// keeps req.Labels with the operation.
	Start(ctx context.Context, req StartRequest) (op Operation, created bool, err error)

	// Get returns the operation id, or ErrNotFound.
	Get(ctx context.Context, id ID) (Operation, error)

	// List returns the operations that f selects, oldest first. Two
	// operations with one creation time are ordered by ID.
	List(ctx context.Context, f Filter) ([]Operation, error)

	// CountClaimable counts operations that match the claim filters at the
	// time of the read, up to limit. It returns limit when limit or more
	// operations match, so a caller cannot tell a count of limit from a larger
	// one. It reserves no work. An invalid request or a limit below 1 returns
	// ErrInvalid.
	CountClaimable(ctx context.Context, req ClaimRequest, limit int) (int64, error)

	// Claim takes one operation that req.Allows and that can run now, and
	// returns it with its new claim. An operation of a version above the
	// limit of its kind in req.MaxVersions stays for another claimer. An
	// operation whose required labels req does not hold (ClaimRequest.Holds)
	// stays for another claimer too, also for a takeover: the store matches
	// the labels in the transaction of the claim. An operation can run when it is pending and its
	// NotBefore has passed, or when it is running and its claim expired.
	// The claim sets the state to running, increments the token and the
	// attempt, records req.Owner, and sets the expiry to now plus req.Lease.
	// A claim of a running operation whose claim expired also increments
	// Expiries, unless the store holds a heartbeat of the owner of the
	// expired claim with a time after the expiry: that instance lived through
	// a gap and did not crash. Such a claim increments LivingExpiries instead.
	// The store reads the heartbeat in the
	// transaction of the claim. It keeps the owner and the expiry of each
	// claim that it counts, for RecheckExpiries.
	// An operation with an expired claim and a requested cancel ends
	// canceled instead, and Claim looks for another one, unless
	// req.TakeCanceled is true: then the claim takes it like any expired
	// operation, and its CancelRequested stays true. The claim commits before Claim returns, and Claim holds no
	// lock after it returns. Of several concurrent claims of one operation,
	// at most one succeeds. It returns ErrNoWork when no operation can run
	// now, and ErrInvalid for a request that fails Validate.
	Claim(ctx context.Context, req ClaimRequest) (Operation, error)

	// Extend moves the expiry of c to now plus lease, and returns the new
	// claim. It leaves DeadlineReleases as it is: a renewal whose reply came
	// too late shows nothing about the holder, so only an end of a claim by
	// the holder sets the count to 0: Complete, Fail, Release and GiveBack. It
	// returns ErrClaimLost when c is not the live claim, also when
	// c expired and no other claim took the operation. It returns
	// ErrCanceled when a cancel is requested. It returns ErrInvalid for a
	// lease that is not positive. On an error it changes nothing.
	Extend(ctx context.Context, c Claim, lease time.Duration) (Claim, error)

	// RecordStep records the step f.Step with result. It checks in this
	// order, and returns the error of the first check that fails:
	// ErrClaimLost when f does not carry the live claim, ErrCanceled when a
	// cancel is requested, and ErrStepDone when the operation already
	// recorded the step. On an error it changes nothing. So a replaced
	// holder that writes a done step gets ErrClaimLost.
	RecordStep(ctx context.Context, f StepFence, result []byte) error

	// Complete ends the operation of c as succeeded and clears its claim.
	// It returns ErrClaimLost when c is not the live claim, and ErrCanceled
	// when a cancel is requested. On an error it changes nothing: the holder
	// then calls Release, which ends the operation canceled.
	Complete(ctx context.Context, c Claim) error

	// Fail ends the attempt of c, records f.Message as the last error and
	// increments Failures.
	// With f.Final, the operation ends failed. Otherwise it returns to
	// pending with NotBefore at now plus f.RetryAfter. The claim is cleared
	// in both cases. It returns ErrClaimLost when c is not the live claim,
	// and then changes nothing. When a cancel is requested, it ends the
	// operation canceled instead, and returns nil.
	Fail(ctx context.Context, c Claim, f Failure) error

	// Release returns the operation of c to pending without a failure, for
	// a holder that stops before the operation ends. The attempt count
	// stays. It returns ErrClaimLost when c is not the live claim, and then
	// changes nothing. When a cancel is requested, it ends the operation
	// canceled instead, and returns nil.
	Release(ctx context.Context, c Claim) error

	// ReleaseAvoiding releases the operation of c as Release does, and keeps
	// it from the claims of a.Owners until now plus a.For, on the clock of the
	// store. Claim and CountClaimable of such an owner skip the operation
	// until then. The next ReleaseAvoiding replaces the owners and the time, and
	// one with the empty Avoidance clears them. Every other method keeps them.
	// It returns ErrInvalid for an a that fails Validate,
	// and ErrClaimLost when c is not the live claim, and then changes
	// nothing. When a cancel is requested, it ends the operation canceled
	// instead, and returns nil.
	ReleaseAvoiding(ctx context.Context, c Claim, a Avoidance) error

	// ReleaseAtDeadline releases the operation of c as Release does, and adds
	// 1 to DeadlineReleases, unless a cancel is requested: then the operation
	// ends canceled and the count is set to 0, as every other end of a claim
	// sets it. A holder calls it when it stops its
	// work because it could not renew the claim in time. It returns
	// ErrClaimLost when c is not the live claim, and then changes nothing.
	ReleaseAtDeadline(ctx context.Context, c Claim) error

	// GiveBack returns the operation of c to pending without a failure, as
	// Release does, but only while no cancel is requested. It checks in
	// this order, and returns the error of the first check that fails:
	// ErrClaimLost when c is not the live claim, and ErrCanceled when a
	// cancel is requested. On an error it changes nothing. The check and
	// the write are one transaction, so a cancel cannot arrive between
	// them. A holder whose own records must see the end of a canceled
	// operation calls it: after ErrCanceled the operation stays running
	// with its cancel until the claim expires, and a Claim with
	// TakeCanceled then gives it to a holder that ends both.
	GiveBack(ctx context.Context, c Claim) error

	// RecheckExpiries checks again each expiry that Expiries of the operation
	// of c counts, and returns the counts after the check. An expiry does not stay
	// when the store now holds a heartbeat of the owner of the expired claim
	// with a time after the expiry: the owner wrote it after the takeover. The
	// store takes such an expiry from Expiries, so that it never counts again.
	// It adds the expiry to LivingExpiries when the claim expired after the
	// last recorded step.
	// A holder calls it before it ends an operation because of its expiries.
	// It returns ErrClaimLost when c is not the live claim. A requested cancel
	// changes nothing here. On an error it changes nothing.
	RecheckExpiries(ctx context.Context, c Claim) (ExpiryCounts, error)

	// FailStuck ends the operation of c failed because of stuck, as Fail with
	// a final failure does, with the text of stuck as the last error. It
	// appends one audit entry in the scope of the installation, in the same
	// transaction: the entry names the operation, its kind, the step and the
	// count. It returns ErrClaimLost when c is not the live claim, and
	// ErrInvalid for a stuck without a step or a count, and then changes
	// nothing. When a cancel is requested, it ends the operation canceled
	// instead, appends no entry, and returns nil.
	FailStuck(ctx context.Context, c Claim, stuck StuckStepError) error

	// Cancel stops the operation id. A pending operation ends canceled at
	// once. A running operation records the request. Its holder then gets
	// ErrCanceled from Extend, RecordStep, a step write of another port,
	// Complete and GiveBack, which change nothing. Fail, Release, or a claim
	// after the expiry ends the operation canceled. A second cancel changes nothing. It
	// returns ErrNotFound for an unknown ID, and ErrFinished for an
	// operation that succeeded or failed.
	Cancel(ctx context.Context, id ID) error
}

// StepCanceler cancels an operation only while one of its steps is not
// recorded. A kind with a step after which a stop must not happen, for
// example the swap of a restore, cancels through it. Each SQL store adapter
// implements it with its Store, and runs the conformance cases of package
// durabletest.
type StepCanceler interface {
	// CancelBefore stops the operation id with the rules of Cancel, but only
	// while the operation has not recorded the step called step. It checks
	// in this order, and returns the error of the first check that fails:
	// ErrInvalid for an empty step, ErrNotFound for an unknown ID,
	// ErrFinished for an operation that succeeded or failed, and ErrStepDone
	// when the step is recorded. A canceled operation changes nothing and
	// returns nil, as a second Cancel does. On an error it changes nothing.
	// The check and the cancel are one transaction, so a step record cannot
	// commit between them: a RecordStep of the step, or a step write of
	// another port, that runs after it returns ErrCanceled.
	CancelBefore(ctx context.Context, id ID, step string) error
}
