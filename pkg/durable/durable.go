// Package durable defines durable operations: units of background work that
// survive the stop of the instance that runs them. Several instances share
// one database. They coordinate only through the Store port.
//
// An operation has a start key, a kind, an input and ordered steps. One
// instance at a time holds a claim on a running operation. The claim has an
// owner, a token that grows on each new claim, and an expiry on the clock of
// the store. The holder extends the expiry while it works. When the holder
// stops, the expiry passes and another instance can claim the operation.
//
// A write by a holder carries a StepFence. The store checks the token of the
// fence in the transaction of the write, as it checks a namespace fence. So a
// holder that lost its claim cannot write, extend or complete.
//
// The package is tool-neutral. It never imports a store adapter or a
// transport.
package durable

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"
)

var (
	// ErrInvalid reports a request with an empty or bad field.
	ErrInvalid = errors.New("durable operation request is not valid")
	// ErrNotFound reports an operation ID that the store does not know.
	ErrNotFound = errors.New("durable operation not found")
	// ErrKeyConflict reports a start whose key names an operation of
	// another kind.
	ErrKeyConflict = errors.New("start key names an operation of another kind")
	// ErrNoWork reports that no operation of the requested kinds can be
	// claimed now.
	ErrNoWork = errors.New("no durable operation to claim")
	// ErrClaimLost reports a write by a claim that is no longer the live
	// claim of its operation: another claim replaced it, it expired, or the
	// operation is no longer running.
	ErrClaimLost = errors.New("claim on the durable operation is lost")
	// ErrStepDone reports a step that the operation already recorded.
	ErrStepDone = errors.New("step of the durable operation is already done")
	// ErrCanceled reports a write to an operation that a cancel stopped.
	ErrCanceled = errors.New("durable operation is canceled")
	// ErrFinished reports a cancel of an operation that already ended.
	ErrFinished = errors.New("durable operation already ended")
)

// ID identifies an operation. The store assigns it at start.
type ID string

// Kind names a type of operation. An instance claims only the kinds that it
// can run.
type Kind string

// State is the life-cycle state of an operation.
type State string

// The states of an operation. Succeeded, failed and canceled are terminal.
const (
	StatePending   State = "pending"
	StateRunning   State = "running"
	StateSucceeded State = "succeeded"
	StateFailed    State = "failed"
	StateCanceled  State = "canceled"
)

// Terminal reports whether s is an end state.
func (s State) Terminal() bool {
	return s == StateSucceeded || s == StateFailed || s == StateCanceled
}

// Operation is what any instance can read about an operation.
type Operation struct {
	ID   ID
	Key  string
	Kind Kind
	// Version is the version of the kind that started the operation. A
	// runner refuses an operation of a version that it does not support.
	Version int
	Input   []byte
	State   State
	// Steps are the recorded steps, in the order of their record.
	Steps []StepRecord
	// Attempt is the number of claims so far. The first claim sets 1. A
	// release and a takeover also count, so Attempt is no limit for
	// retries: use Failures.
	Attempt int
	// Failures is the number of failed attempts: the calls of Fail.
	Failures int
	// Expiries is the number of claims that took the operation over after
	// the claim before them expired: the number of holders that stopped
	// without an end write. A release, a retry and a first claim do not
	// count. An expiry whose holder wrote a heartbeat after it does not count
	// either: that holder lived through a gap.
	Expiries int
	// LivingExpiries is the number of expiries since the last recorded step
	// whose holder wrote a heartbeat after the expiry: the process lived, and
	// its step did not end in the claim. Expiries does not count them. A
	// recorded step sets it to 0, and nothing else does. From the record of
	// StepFailed on, it stays. An expiry of a holder that stopped does not
	// change it.
	LivingExpiries int
	// DeadlineReleases is the number of releases in a row that the holder
	// made because it could not renew its claim in time: the store did not
	// answer an Extend before the local deadline of the claim. An end of a
	// claim by the holder (Complete, Fail, Release or GiveBack) sets it to 0.
	// A renewal, a first claim and an expiry do not change it.
	DeadlineReleases int
	// LastError is the message of the last failed attempt, or empty.
	LastError string
	// Claim is the claim of a running operation. It is the zero Claim when
	// no instance holds the operation: before the first claim, and after
	// Complete, Fail, Release or the end of a cancel. A running operation
	// whose claim expired keeps it until the next claim.
	Claim Claim
	// CancelRequested is true after a cancel of a running operation. The
	// holder sees ErrCanceled at its next write.
	CancelRequested bool
	// NotBefore is the earliest time of the next claim of a pending
	// operation, on the clock of the store. A retry sets it.
	NotBefore time.Time
	CreatedAt time.Time
	UpdatedAt time.Time
}

// Step returns the record of the step called name, and false when the
// operation has not recorded it.
func (o Operation) Step(name string) (StepRecord, bool) {
	for _, s := range o.Steps {
		if s.Name == name {
			return s, true
		}
	}

	return StepRecord{Name: "", Result: nil, DoneAt: time.Time{}}, false
}

// StepRecord is the stored outcome of one step.
type StepRecord struct {
	Name   string
	Result []byte
	DoneAt time.Time
}

// Claim is a hold on a running operation. Owner names the instance that
// holds it, for status only. Token grows on each new claim of the operation.
// ExpiresAt is on the clock of the store.
type Claim struct {
	Operation ID
	Owner     string
	Token     int64
	ExpiresAt time.Time
}

// Step returns the fence that a write of the step called name carries.
func (c Claim) Step(name string) StepFence {
	return StepFence{Operation: c.Operation, Token: c.Token, Step: name}
}

// StepFence is the token that a step write carries. A store method that
// takes a StepFence checks, in the transaction of the write, that Token is
// the live claim of Operation, and records the step called Step in the same
// transaction. The write and the record commit together or not at all.
type StepFence struct {
	Operation ID
	Token     int64
	Step      string
}

// StartRequest asks for an operation. Two starts with one Key give one
// operation.
type StartRequest struct {
	Key  string
	Kind Kind
	// Version is the version of the kind, from its registration. It is 0 or
	// more.
	Version int
	Input   []byte
	// labels are the required labels of the operation. WithLabels sets them.
	labels map[string]string
}

// MaxLabels bounds the required labels of an operation and the labels of a
// claim.
const MaxLabels = 32

// WithLabels returns req with the required labels of the operation: a claim
// takes the operation only when the claim holds each label with the same
// value (ClaimRequest.WithLabels). The match is exact, and the claim can
// hold more labels. A nil or empty map requires no label. The store keeps the
// labels of the first start of a key. WithLabels copies labels.
func (req StartRequest) WithLabels(labels map[string]string) StartRequest {
	req.labels = cloneLabels(labels)

	return req
}

// Labels returns a copy of the required labels of req, or nil when req
// requires no label.
func (req StartRequest) Labels() map[string]string {
	return cloneLabels(req.labels)
}

// ClaimRequest asks for one operation to run. Lease is the time from the
// claim to its expiry, on the clock of the store.
type ClaimRequest struct {
	Owner string
	Kinds []Kind
	// MaxVersions limits the version of each kind that the claimer runs. A
	// claim never takes an operation whose version is above the limit of its
	// kind. A kind with no entry has no limit, so a nil map limits nothing.
	MaxVersions map[Kind]int
	Lease       time.Duration
	// TakeCanceled lets the claim take a running operation whose claim
	// expired after a cancel request, as it takes any expired operation: the
	// operation stays running with a new claim, and its CancelRequested is
	// true. The new holder ends it, and Release then ends it canceled.
	// Without it, Claim ends such an operation canceled and the claimer
	// never sees it. A caller whose domain has to react to the end of the
	// operation, so that it does not leave a state behind, sets it.
	TakeCanceled bool
	// labels are the labels that the claimer holds. WithLabels sets them.
	labels map[string]string
}

// WithLabels returns req with the labels that the claimer holds. The claim
// takes an operation only when these labels hold each required label of the
// operation (StartRequest.WithLabels) with the same value. A claim with no
// labels takes only operations that require no label. WithLabels copies
// labels.
func (req ClaimRequest) WithLabels(labels map[string]string) ClaimRequest {
	req.labels = cloneLabels(labels)

	return req
}

// Labels returns a copy of the labels that the claimer of req holds, or nil
// when it holds none.
func (req ClaimRequest) Labels() map[string]string {
	return cloneLabels(req.labels)
}

// The bounds of an Avoidance.
const (
	// MaxAvoidedOwners bounds the owners of one Avoidance.
	MaxAvoidedOwners = 16
	// MaxAvoidTime bounds the time of one Avoidance, so that an operation
	// never waits longer for another owner.
	MaxAvoidTime = time.Hour
)

// Avoidance keeps a released operation from the claims of Owners for the time
// For, so that another owner can take it first. After that time every owner can
// claim the operation again. It is a preference and no access rule. The empty
// Avoidance keeps the operation from no owner.
type Avoidance struct {
	Owners []string
	For    time.Duration
}

// Validate returns nil for the empty Avoidance. It returns ErrInvalid for no owner with a time, more than
// MaxAvoidedOwners owners,
// an empty owner, or a time that is below 1 millisecond or above MaxAvoidTime.
func (a Avoidance) Validate() error {
	if len(a.Owners) == 0 && a.For == 0 {
		return nil
	}

	if len(a.Owners) == 0 || len(a.Owners) > MaxAvoidedOwners || slices.Contains(a.Owners, "") ||
		a.For < time.Millisecond || a.For > MaxAvoidTime {
		return ErrInvalid
	}

	return nil
}

// Holds reports whether the labels of req hold each label of required with
// the same value. Each label must match exactly. The claim can hold more
// labels. Every claim holds an empty or nil required set.
func (req ClaimRequest) Holds(required map[string]string) bool {
	for k, v := range required {
		if got, ok := req.labels[k]; !ok || got != v {
			return false
		}
	}

	return true
}

// validLabels reports whether labels has at most MaxLabels labels and no
// empty key.
func validLabels(labels map[string]string) bool {
	if len(labels) > MaxLabels {
		return false
	}

	_, empty := labels[""]

	return !empty
}

// cloneLabels returns a copy of labels, or nil for an empty map.
func cloneLabels(labels map[string]string) map[string]string {
	if len(labels) == 0 {
		return nil
	}

	return maps.Clone(labels)
}

// StartClaim asks a start for the claim of the operation that it creates, in
// the transaction of the start, so that no other claimer can take the new
// operation before its starter runs it. Owner and Lease are as in
// ClaimRequest. A store method of another port that takes a StartClaim
// claims only an operation that its start created, as Claim does: the state
// becomes running, the attempt 1, the token grows, and the expiry is now plus
// Lease on the clock of the store. After the expiry, any claimer can take the
// operation, as with any claim.
type StartClaim struct {
	Owner string
	Lease time.Duration
}

// Validate returns ErrInvalid when c has no owner or a lease that is not
// positive.
func (c StartClaim) Validate() error {
	if c.Owner == "" || c.Lease <= 0 {
		return ErrInvalid
	}

	return nil
}

// Failure ends one attempt of an operation that failed. When Final is true,
// the operation ends failed. Otherwise it returns to pending, and no instance
// can claim it before RetryAfter passes on the clock of the store.
type Failure struct {
	Message    string
	Final      bool
	RetryAfter time.Duration
}

// ExpiryCounts are the counts of the expired claims of an operation.
type ExpiryCounts struct {
	// Expiries is Operation.Expiries.
	Expiries int
	// Living is Operation.LivingExpiries.
	Living int
}

// StuckStepLimit is the number of claims that can expire after the last recorded
// step while the process of the holder lives. The operation then ends failed
// with a StuckStepError. It stops a step that returns late, after its lease
// ended. It does not stop a step that never returns, because that step holds its
// runner, or a step that hangs while its renewals succeed, because its claim
// never expires. A long database gap gives one such expiry, because no instance
// claims while the database is away.
const StuckStepLimit = 20

// ErrStuckStep reports a step that did not end in StuckStepLimit claims, while
// the process of each holder lived.
var ErrStuckStep = errors.New("durable operation step did not end")

// StuckStepError names the step of ErrStuckStep and the count of the claims.
type StuckStepError struct {
	Step     string
	Expiries int
}

// Error names the step, the count and the limit.
func (e StuckStepError) Error() string {
	return fmt.Sprintf(
		"%v: step %q ran in %d claims that expired while the process lived, with no recorded step between them, "+
			"and the limit is %d",
		ErrStuckStep,
		e.Step,
		e.Expiries,
		StuckStepLimit,
	)
}

// Unwrap returns ErrStuckStep.
func (e StuckStepError) Unwrap() error { return ErrStuckStep }

// Validate returns ErrInvalid when e names no step or no count.
func (e StuckStepError) Validate() error {
	if e.Step == "" || e.Expiries <= 0 {
		return fmt.Errorf("%w: a stuck step needs a name and a count", ErrInvalid)
	}

	return nil
}

// Filter selects operations for List. A zero field matches every operation.
// Limit 0 means no limit.
type Filter struct {
	Kind   Kind
	States []State
	Limit  int
}

// Validate returns ErrInvalid when req has an empty key or kind, a negative
// version, more than MaxLabels labels or a label with an empty key.
func (req StartRequest) Validate() error {
	if req.Key == "" || req.Kind == "" || req.Version < 0 || !validLabels(req.labels) {
		return ErrInvalid
	}

	return nil
}

// Validate returns ErrInvalid when req has no owner, no kind, an empty kind,
// a negative version limit, a lease that is not positive, more than MaxLabels
// labels or a label with an empty key.
func (req ClaimRequest) Validate() error {
	if req.Owner == "" || len(req.Kinds) == 0 || req.Lease <= 0 || slices.Contains(req.Kinds, "") ||
		!validLabels(req.labels) {
		return ErrInvalid
	}

	for _, v := range req.MaxVersions {
		if v < 0 {
			return ErrInvalid
		}
	}

	return nil
}

// Allows reports whether req lets a claim take an operation of kind at
// version: kind is in Kinds, and version is not above its limit.
func (req ClaimRequest) Allows(kind Kind, version int) bool {
	if !slices.Contains(req.Kinds, kind) {
		return false
	}

	limit, ok := req.MaxVersions[kind]

	return !ok || version <= limit
}
