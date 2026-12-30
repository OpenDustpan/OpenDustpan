package notify

import (
	"context"
	"fmt"
	"strings"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// The fence of a write. Every write of the ports below carries a fence
// that belongs to the scope of its row: the fence of the namespace, at
// the current failover version, for a row in a namespace, and the zero
// fence for a row in audit.ServerScope. The store checks the fence in the
// transaction of the write. It returns namespace.ErrFenced for a stale
// fence, and namespace.ErrNotFound for a fence of an unknown namespace.
// For a fence that does not belong to the scope of the row (a zero fence
// for a row in a namespace, a fence for a row in the server scope, or the
// fence of another namespace), it returns ErrInvalid for a new row whose
// scope the caller gives, and ErrNotFound for a stored row that the
// caller names by its ID, so a caller learns nothing of the rows of
// another scope. A write that appends an audit entry e returns ErrInvalid
// when e.Namespace is not the scope of the row, and changes nothing, so a
// write never appends to the audit chain of another scope.

// Outbox is the persistence port for notifications. The store of each
// domain appends the notifications of a change in the transaction of the
// change, as it appends the audit entries, through its own write methods.
// Append is for a notification that no domain write carries, for example
// a notice of a schedule.
//
// Each scope has its own sequence, as the audit log of a scope has. A
// dispatcher keeps one cursor for each scope.
type Outbox interface {
	// Append stores notifications in one transaction, each with the next
	// sequence of its scope. All notifications of one call have the scope
	// of fence. A notification with the scope and dedupe key of a stored
	// one, or of an earlier one of the call, is skipped and gets no
	// sequence. It returns ErrInvalid for a notification that fails
	// Validate, for notifications of two scopes, for a notification whose
	// ID a stored notification or an earlier one of the call has (unless
	// the dedupe key skips it first), and for a fence of another scope;
	// and namespace.ErrFenced and namespace.ErrNotFound.
	Append(ctx context.Context, fence namespace.Fence, ns []Notification) error
	// Scopes returns the scopes that hold a notification above the cursor
	// name of that scope, ordered by ID. The ID keys the rows; the name is
	// the label that the read of a row shows.
	Scopes(ctx context.Context, name string) ([]Scope, error)
	// After returns at most limit notifications of the scope with a sequence
	// above seq, in order of sequence. All rows have the ID of scope. A
	// sequence never comes back after a later one of its scope is visible: an
	// adapter that cannot promise this for transactions that commit out of
	// order waits for them, as the audit shipper does.
	After(ctx context.Context, scope Scope, seq int64, limit int) ([]Notification, error)
	// Cursor returns the last sequence of scope that the dispatcher name
	// handled, or 0.
	Cursor(ctx context.Context, name string, scope Scope) (int64, error)
	// MoveCursor moves the cursor m.Name of m.Scope from the sequence
	// m.From to the sequence m.To. It returns ErrConflict when the cursor
	// is not at m.From, so two instances never both route one
	// notification. It returns ErrInvalid for a fence of another scope,
	// and namespace.ErrFenced and namespace.ErrNotFound.
	MoveCursor(ctx context.Context, fence namespace.Fence, m CursorMove) error
}

// CursorMove names a move of the cursor Name of Scope from the sequence
// From to the sequence To.
type CursorMove struct {
	Name     string
	Scope    Scope
	From, To int64
}

// SinkStore is the persistence port for sinks alone. It has the sink methods
// of Subscriptions with the same signatures and the same fence, audit and
// secret rules, and needs neither the outbox nor a subscription. So a
// server can keep and test sinks before it has a dispatcher. A store that
// also keeps subscriptions implements Subscriptions, which adds the steps
// that a replace of a sink does to its subscriptions and deliveries, and
// DeleteSink then returns ErrInUse while a subscription names the sink.
//
// A write is a write in the scope of the sink: it carries the fence of
// that scope and appends the audit entry e in its transaction. When the
// context carries an idempotency completion, the transaction also stores
// the answer of the request, with the sink as its result for PutSink and
// the sink ID for DeleteSink and RecordSinkTest. An adapter that keeps the
// sinks of namespaces only returns ErrInvalid for a sink of
// audit.ServerScope.
type SinkStore interface {
	// PutSink creates s, or replaces it when s.Version is the stored
	// version. The store sets the stored version to one above the version it
	// replaced, and to 1 for a new sink. secrets are the new secret items of
	// the write, sealed with SinkSealer.Seal for s: the store never gets a
	// plaintext value and keeps the sealed value under its ref in the scope
	// of s. Each other ref of s names a secret item that the scope holds for
	// the sink s.ID. A new secret item has a ref that the scope never held,
	// also not after a delete, so a sink whose refs did not change sends to
	// the place that was approved. A replace deletes the values of the refs
	// that s no longer names, and DeleteSink deletes the values of the sink.
	//
	// It returns ErrInvalid for a sink that fails Validate, for secrets that
	// fail s.ValidateSealed, for a new secret item whose ref the scope holds
	// or held, for a ref of s with no new secret item and no stored secret
	// item of the sink, for a replace that changes the kind or the platform
	// of the sink, and for a fence that is not of s.Scope; ErrNotFound when
	// the stored sink s.ID is in another scope; ErrConflict when s.Version is
	// not the stored version, or when s.Version is 0 and the sink exists;
	// namespace.ErrFenced and namespace.ErrNotFound.
	PutSink(ctx context.Context, s Sink, secrets []SealedSecret, fence namespace.Fence, e audit.Entry) error
	// SinkSecrets returns the sealed secret items of the sink id in scope,
	// in the order of its SecretRefs, each as PutSink got it. It never
	// returns a plaintext value. It returns ErrNotFound for an unknown sink
	// or a sink of another scope.
	SinkSecrets(ctx context.Context, scope Scope, id string) ([]SealedSecret, error)
	// DeleteSink deletes the sink id with its secret values. It returns
	// ErrNotFound for an unknown sink or a sink of another scope than fence,
	// namespace.ErrFenced and namespace.ErrNotFound.
	DeleteSink(ctx context.Context, id string, fence namespace.Fence, e audit.Entry) error
	// Sinks returns the sinks of scope, ordered by ID.
	Sinks(ctx context.Context, scope Scope) ([]Sink, error)
	// RecordSinkTest appends the audit entry e of a test of the sink id, and
	// changes nothing else. The service sends the test message first, so e
	// can hold the outcome. It returns ErrNotFound for an unknown sink or a
	// sink of another scope than fence, namespace.ErrFenced and
	// namespace.ErrNotFound. When the context carries an idempotency
	// completion, the transaction also stores the answer, with id as its
	// result.
	RecordSinkTest(ctx context.Context, id string, fence namespace.Fence, e audit.Entry) error
}

// Subscriptions is the persistence port for sinks and subscriptions. A
// sink and a subscription are writes in their scope: each write carries
// the fence of its scope and appends the audit entry e in its
// transaction.
type Subscriptions interface {
	// PutSink creates s, or replaces it when s.Version is the stored
	// version. secrets are the new secret items of the write, sealed: the
	// API seals each value with SinkSealer.Seal for s before the call, so
	// the store never gets a plaintext value, and keeps only the sealed
	// value. Each item has a ref of s.SecretRefs, and the store keeps it
	// under that ref in the scope of s. Each other ref of s names a secret
	// item that the scope holds for the sink s.ID. The API stores each new
	// secret value under a new ref. It never writes a new value under an
	// existing ref. The store enforces this in the transaction of the
	// write, under its fence: it refuses a new secret item whose ref the
	// scope holds or held, also after a delete. So a sink whose refs did
	// not change sends to the place that the creators of its
	// subscriptions approved. A replace deletes the values of the refs
	// that s no longer names, and DeleteSink deletes the values of the
	// sink. The refs that a scope held stay after a delete. A SQL adapter
	// that keeps them in a table adds that table to the table list of
	// backups, and deletes its rows with the namespace.
	//
	// A replace that sends to another place (see Sink.SendsElsewhere: a
	// new target or URL, or a new access token of a chat sink) also does
	// these steps in its transaction, for each active subscription of the
	// sink:
	//   - It sets State to SubscriptionStateSuspended, Reason to
	//     ReasonSinkChanged, and increments the version of the
	//     subscription.
	//   - It appends the notification SinkChangedNotice(sub, v, e) to the
	//     outbox of the scope, where sub is the subscription before the
	//     suspend and v is the version of the sink that the write stores.
	//
	// In the same transaction, it sets each pending delivery to the sink to
	// DeliverySkipped and increments its version. The sink of the delivery
	// decides: its subscription can send to another sink now, or it has none. So
	// a delivery that was pending before the change is never sent to the new
	// place, and a holder of its claim gets ErrConflict at ReadClaim and at
	// Record. A replace that changes only the name, or only the signing
	// keys of a webhook sink, suspends and skips nothing.
	//
	// A replace that adds or deletes a signing key of a webhook sink appends
	// the notification s.SigningKeyNotice in its transaction, also when it
	// sends to another place.
	//
	// It returns ErrInvalid for a sink that fails Validate, for secrets
	// that fail s.ValidateSealed (an item sealed for another sink or
	// scope included), for a new secret item whose ref the scope holds or
	// held, for a ref of s with no new secret item and no stored secret
	// item of the sink, and for a fence that is not of s.Scope;
	// ErrNotFound when the stored sink s.ID is in another scope;
	// ErrConflict; namespace.ErrFenced and namespace.ErrNotFound.
	PutSink(ctx context.Context, s Sink, secrets []SealedSecret, fence namespace.Fence, e audit.Entry) error
	// DeleteSink deletes the sink id. It returns ErrNotFound for an
	// unknown sink or a sink of another scope than fence, ErrInUse while a
	// subscription names it, namespace.ErrFenced and namespace.ErrNotFound.
	DeleteSink(ctx context.Context, id string, fence namespace.Fence, e audit.Entry) error
	// Sinks returns the sinks of scope, ordered by ID.
	Sinks(ctx context.Context, scope Scope) ([]Sink, error)
	// PutSubscription creates s, or replaces it when s.Version is the
	// stored version. It stores the CreatedBy of s, the stable ID of the
	// principal of the write: the caller sets it on each create and each
	// replace, a resume included. It returns ErrInvalid for a subscription that fails
	// Validate or for a fence that is not of s.Scope, ErrNotFound for a
	// sink that is not in the scope of s or when the stored subscription
	// s.ID is in another scope, ErrConflict, namespace.ErrFenced and
	// namespace.ErrNotFound.
	PutSubscription(ctx context.Context, s Subscription, fence namespace.Fence, e audit.Entry) error
	// DeleteSubscription deletes the subscription id and its pending
	// deliveries. It returns ErrNotFound for an unknown subscription or a
	// subscription of another scope than fence, namespace.ErrFenced and
	// namespace.ErrNotFound.
	DeleteSubscription(ctx context.Context, id string, fence namespace.Fence, e audit.Entry) error
	// Subscriptions returns the subscriptions of scope, ordered by ID.
	Subscriptions(ctx context.Context, scope Scope) ([]Subscription, error)
}

// DeliveryState is the state of a delivery.
type DeliveryState string

// States of a delivery.
const (
	DeliveryPending   DeliveryState = "pending"
	DeliveryDone      DeliveryState = "delivered"
	DeliveryAbandoned DeliveryState = "abandoned"
	// DeliverySkipped is a delivery that the dispatcher did not try,
	// because its principal can no longer read the notification, the
	// contact is no longer a contact of the principal, or its subscription
	// no longer sends for the principal to the sink (see BeforeAttempt).
	// PutSink also skips the pending deliveries of a sink whose
	// destination changed.
	DeliverySkipped DeliveryState = "skipped"
)

// DeliveryIDPrefix starts every delivery ID.
const DeliveryIDPrefix = "dlv-"

// ValidDeliveryID reports whether id has the form of a delivery ID: the
// prefix DeliveryIDPrefix. It is the check of Delivery.Validate, for a caller
// that holds an ID from outside the store, such as the cursor of a page
// token.
func ValidDeliveryID(id string) bool {
	return strings.HasPrefix(id, DeliveryIDPrefix)
}

// Delivery is the delivery of one notification to one sink, or to one
// personal contact of a recipient. Contact is empty for a delivery to the
// target of the sink. Principal is the principal whose access decides the
// delivery: the creator of the subscription, or the recipient of a notice.
// The dispatcher checks it again before each attempt (BeforeAttempt).
// Redeliveries is the count of manual redeliveries, and Attempts is the
// count of automatic attempts. LastError holds the Class of the error of the
// last attempt, and nothing else. Owner and LeaseUntil are the claim of the
// delivery: the store sets them in Claim and clears them in Record. CreatedAt
// is the time of the enqueue. Nothing changes it after the enqueue, so it
// orders the history of a subscription while attempts change NextAt.
// Deliveries are not ordered: a receiver orders notifications by their
// scope and sequence.
type Delivery struct {
	ID           string
	Notification string
	Scope        Scope
	Subscription string
	Sink         string
	Contact      string
	Principal    string
	State        DeliveryState
	Attempts     int
	CreatedAt    time.Time
	Redeliveries int
	NextAt       time.Time
	LastError    string
	DeliveredAt  time.Time
	Owner        string
	LeaseUntil   time.Time
	Version      int64
}

// Validate returns ErrInvalid for a delivery with no ID of the prefix
// DeliveryIDPrefix, no notification ID of the prefix IDPrefix, no scope, no
// principal, no creation time, an unknown state, neither a subscription nor a
// contact, a negative count of redeliveries, a stopped state (done, abandoned
// or skipped) with no DeliveredAt, or a LastError that is not empty or a
// Class. A stopped delivery needs DeliveredAt because the wait before a
// manual redelivery starts at that time (RedeliverableAt).
func (d Delivery) Validate() error {
	switch {
	case !ValidDeliveryID(d.ID) || !strings.HasPrefix(d.Notification, IDPrefix):
		return fmt.Errorf("%w: a delivery ID starts with %q and its notification with %q", ErrInvalid,
			DeliveryIDPrefix, IDPrefix)
	case d.Scope.Validate() != nil || d.Principal == "":
		return fmt.Errorf("%w: a delivery needs a scope and a principal", ErrInvalid)
	case d.CreatedAt.IsZero():
		return fmt.Errorf("%w: a delivery needs a creation time", ErrInvalid)
	case d.Subscription == "" && d.Contact == "":
		return fmt.Errorf("%w: a delivery needs a subscription or a contact", ErrInvalid)
	case d.Redeliveries < 0:
		return fmt.Errorf("%w: the redeliveries of a delivery are not negative", ErrInvalid)
	default:
		return d.validateState()
	}
}

// validateState returns ErrInvalid for an unknown state, a stopped state with
// no DeliveredAt, or a LastError that is not empty or a Class.
func (d Delivery) validateState() error {
	switch {
	case !validState(d.State):
		return fmt.Errorf("%w: unknown delivery state %q", ErrInvalid, d.State)
	// Defense in depth: Attempt.Validate and the SQL of Record check this too,
	// and the store checks it again on a read and on a staged restore; this
	// check stays so that a stored or staged row that stopped with no time is
	// refused and a person cannot send it again at once.
	case d.State != DeliveryPending && d.DeliveredAt.IsZero():
		return fmt.Errorf("%w: a stopped delivery needs the time it stopped", ErrInvalid)
	case !validClass(d.LastError):
		return fmt.Errorf("%w: the last error of a delivery is a class", ErrInvalid)
	default:
		return nil
	}
}

func validState(s DeliveryState) bool {
	switch s {
	case DeliveryPending, DeliveryDone, DeliveryAbandoned, DeliverySkipped:
		return true
	default:
		return false
	}
}

// validClass reports whether c is empty or a Class.
func validClass(c string) bool {
	switch c {
	case "", ClassRefused, ClassPermanent, ClassTemporary:
		return true
	default:
		return false
	}
}

// Attempt is the result of an attempt of a delivery, as Record stores it.
// ID, Owner and Version name the claim that returned the delivery. Now is
// the time of the record: an adapter with a database clock uses its
// transaction time instead. The other fields are the only fields that
// Record changes.
type Attempt struct {
	ID          string
	Owner       string
	Version     int64
	Now         time.Time
	State       DeliveryState
	Attempts    int
	NextAt      time.Time
	LastError   string
	DeliveredAt time.Time
}

// Validate returns ErrInvalid for an attempt with no ID, owner or time, an
// unknown state, a negative count of attempts, a stopped state (delivered,
// abandoned or skipped) with no DeliveredAt, or a LastError that is not
// empty or a Class. A stopped delivery needs DeliveredAt because the wait
// before a manual redelivery starts at that time (RedeliverableAt). LastError
// never holds the text of an error, so an address or a credential in that text
// never reaches the store.
func (a Attempt) Validate() error {
	switch {
	case a.ID == "" || a.Owner == "" || a.Now.IsZero():
		return fmt.Errorf("%w: an attempt needs a delivery ID, an owner and a time", ErrInvalid)
	case !validState(a.State) || a.Attempts < 0:
		return fmt.Errorf("%w: an attempt needs a known state and a count of attempts", ErrInvalid)
	// Defense in depth: Delivery.Validate checks the stored row on a read and
	// on a staged restore, and the Redeliver check refuses a stopped delivery
	// with no time; this check stays so that no caller records a stopped
	// delivery that a person can send again at once.
	case a.State != DeliveryPending && a.DeliveredAt.IsZero():
		return fmt.Errorf("%w: an attempt that stops a delivery needs the time it stopped", ErrInvalid)
	case !validClass(a.LastError):
		return fmt.Errorf("%w: the last error of an attempt is a class", ErrInvalid)
	default:
		return nil
	}
}

// Deliveries is the persistence port for deliveries and their history.
type Deliveries interface {
	// Enqueue stores ds as pending, in one transaction. All deliveries of
	// one call have the scope of fence. A delivery for the same scope,
	// notification, subscription and contact as a stored one is skipped,
	// so a dispatcher that routes a notification again makes no second
	// delivery. It returns ErrInvalid for a delivery that fails Validate
	// or is not pending with no attempts, for deliveries of two scopes, for
	// a fence of another scope, and for a delivery whose ID a stored
	// delivery of the scope of fence has; ErrNotFound for a delivery whose
	// ID a stored delivery of another scope has, and for a delivery that
	// names a sink, a subscription or a notification that a stored row of
	// another scope has (the text of that error never names the other
	// scope); namespace.ErrFenced and namespace.ErrNotFound. A reference
	// to a row that the store does not hold is allowed, because old
	// notifications and deleted subscriptions leave their deliveries as
	// history. So an unknown reference succeeds and a reference to a row of
	// another scope fails. Only the dispatcher calls Enqueue, never a route
	// that a caller outside the server can reach, so this difference tells a
	// caller nothing. A refused call changes nothing.
	//
	// routed holds the subscriptions that the route of ds read. It returns
	// ErrConflict when a stored subscription that ds names is not in routed, or
	// has another version there. PutSink and PutSubscription give a new version,
	// so a delivery that was routed before a change of the place is never stored
	// after it. The dispatcher then routes the notification again. An adapter
	// does this check in the transaction of the write, and a write of the
	// subscription waits for that transaction.
	// A delivery with no subscription is not checked, and neither is one whose
	// subscription was deleted: no attempt sends a delivery without its
	// subscription.
	Enqueue(ctx context.Context, fence namespace.Fence, ds []Delivery, routed []Subscription) error
	// DueScopes returns the scopes that hold a delivery that Claim can
	// take at now, ordered by ID.
	DueScopes(ctx context.Context, now time.Time) ([]Scope, error)
	// Claim takes, in one transaction, at most req.Limit pending
	// deliveries of req.Scope whose NextAt is at or before req.Now and
	// that no live claim holds, oldest NextAt first. It sets Owner to
	// req.Owner, LeaseUntil to req.Now plus req.Lease, and a new Version
	// on each, and returns them. A claim whose LeaseUntil passed is not
	// live, so another instance can take the delivery when its holder
	// stopped. Two calls never return one delivery under two live claims.
	// It returns ErrInvalid for a request that fails Validate or a fence
	// of another scope, namespace.ErrFenced and namespace.ErrNotFound.
	Claim(ctx context.Context, fence namespace.Fence, req ClaimRequest) ([]Delivery, error)
	// ReadClaim returns the sink of the claimed delivery d and the sealed secret
	// items of the sink, in the order of its SecretRefs. The dispatcher calls it
	// just before a send, and has no other read of the secret items. d is the
	// delivery as Claim returned it, and now is the time of the read.
	//
	// The claim, the subscription, the sink and the items come from one
	// snapshot. A PutSink that changes the place skips each pending delivery to
	// the sink in its transaction. So a delivery that was pending before the
	// change has no live claim after it, and never gets the new place. A
	// delivery that was routed after the change, or that Redeliver makes pending
	// after it, gets the new place, and only when the creator of its subscription
	// approved it.
	//
	// It returns ErrInvalid for a claim with no owner or no time, ErrNotFound for
	// an unknown delivery or a delivery of another scope, ErrConflict when the
	// owner and the version of d are not the live claim of a pending delivery at
	// now, ErrNoAccess when SendsFor is false for the stored subscription, and
	// ErrPermanent when the sink is gone or the stored sink fails its checks.
	ReadClaim(ctx context.Context, scope Scope, d Delivery, now time.Time) (Sink, []SealedSecret, error)
	// Record stores the result a of an attempt and clears the claim. It
	// changes only State, Attempts, NextAt, LastError and DeliveredAt:
	// never CreatedAt, the scope, the notification, the subscription, the contact or
	// the principal. It needs the live claim that returned the delivery:
	// a.Owner and a.Version are the owner and the version of the stored
	// claim, and its lease has not passed at a.Now. A later claim changes
	// the version, so a holder that lost its claim gets ErrConflict. It
	// returns ErrInvalid for an attempt that fails Validate, ErrNotFound
	// for an unknown delivery or a delivery of another scope than fence,
	// ErrConflict with no live claim, namespace.ErrFenced and
	// namespace.ErrNotFound.
	Record(ctx context.Context, fence namespace.Fence, a Attempt) error
	// History returns the deliveries of the subscription id in scope,
	// newest first, at most limit, after the cursor. A nil cursor starts
	// at the newest delivery. The rows order by CreatedAt, newest first,
	// and then by ID, greatest first. Nothing changes the CreatedAt or the
	// ID of a delivery, so the cursor pair names one row, and a page that
	// starts after it never skips or repeats a row, also while an attempt
	// changes NextAt between two pages. A delivery enqueued between two
	// pages is newer than the cursor, so the later pages do not show it.
	// It returns ErrNotFound when the subscription id is in
	// another scope, so a caller with the read action on one scope sees no
	// delivery of another.
	History(ctx context.Context, scope Scope, id string, after *DeliveryCursor, limit int) ([]Delivery, error)
	// CountBefore returns how many deliveries of the subscription id in
	// scope come at or before the cursor in the history order (CreatedAt,
	// newest first, then ID, greatest first): the deliveries that the
	// pages before a page that starts after the cursor returned. It stops
	// counting at maxCount, so a caller bounds a read without counting a
	// whole history. A nil cursor names the start of the history, so the
	// count is zero. It returns ErrNotFound when the subscription id is in
	// another scope, as History does.
	CountBefore(ctx context.Context, scope Scope, id string, after *DeliveryCursor, maxCount int) (int, error)
	// Redeliver makes the delivery id pending again with no attempts and
	// no claim, and appends e. It adds the change "sink" to e, with the ID of
	// the sink of the stored delivery, so the audit log tells where the
	// delivery goes. It returns ErrInvalid for an e that has this change already. Only a stopped delivery (delivered,
	// abandoned or skipped) can be sent again. now is the time of the
	// call. A delivery of a subscription can be sent again only while the
	// subscription exists, is active, sends to the sink of the delivery,
	// and has the principal of the delivery as its CreatedBy. So a
	// delivery from before a change of the sink or of the subscription
	// never goes to a place that its creator did not approve. It returns ErrRedeliverLimit when the
	// stored delivery has at least MaxAttempts manual redeliveries. The
	// limit check comes before the too-soon check. It then appends no entry
	// and changes no row. It returns ErrTooSoon, as a *TooSoonError with the
	// wait, when now is before RedeliverableAt of the stored delivery; it
	// then appends no entry and changes no row. It returns ErrNotFound for an
	// unknown delivery or a delivery of another scope than fence;
	// ErrConflict for a pending delivery, which a claim can hold, and for a
	// delivery whose subscription fails these conditions;
	// namespace.ErrFenced and namespace.ErrNotFound.
	// The result is the stored delivery, pending and with no attempts, and its sink
	// at the time of the write. Both come from the transaction of the write. A later
	// change of the place skips the pending delivery, so it goes to the place of that
	// sink or to no place. The sink is the zero Sink for a delivery to a contact, and
	// when the sink is gone or fails its checks.
	Redeliver(
		ctx context.Context, id string, now time.Time, fence namespace.Fence, e audit.Entry,
	) (Delivery, Sink, error)
}

// DeliveryCursor names one delivery of the history of a subscription: the
// next page starts after the delivery with this CreatedAt and ID. The history
// orders by CreatedAt, newest first, and then by ID, greatest first, so the
// pair names one row and a page edge never skips or repeats a row that has
// the same CreatedAt.
type DeliveryCursor struct {
	CreatedAt time.Time
	ID        string
}

// ClaimRequest asks Claim for the due deliveries of Scope at Now. Lease is
// the time from the claim to its expiry.
type ClaimRequest struct {
	Scope Scope
	Owner string
	Now   time.Time
	Lease time.Duration
	Limit int
}

// Validate returns ErrInvalid for a request with no scope, no owner, or a
// lease or a limit that is not positive.
func (r ClaimRequest) Validate() error {
	if r.Scope.Validate() != nil || r.Owner == "" || r.Lease <= 0 || r.Limit <= 0 {
		return fmt.Errorf("%w: a claim needs a scope, an owner, a positive lease and a positive limit", ErrInvalid)
	}

	return nil
}

// Message is what a Sender delivers: the notification, the sink, its
// active secrets and the address. Secrets is empty for a sink with no
// secret, and holds one or two signing keys for a webhook. For a chat sink
// that has an access token, it holds the token as its one value. Every value
// is a secret: no log, no error and no audit entry holds it. To is the
// target of the sink, or the personal contact of a recipient. For a chat
// sink, To is the webhook URL from the secret item of the sink, whose host
// is the Target of the sink (see ChatHost).
type Message struct {
	Notification Notification
	Sink         Sink
	Secrets      [][]byte
	To           string
	// Actions are the chat actions that a chat sink offers with the
	// notification, each as a signed URL of the server.
	Actions []ActionLink
}

// ActionLink is a button of a chat message.
type ActionLink struct {
	Title string
	URL   string
}

// Sender delivers messages of one sink kind. The email adapter talks SMTP
// to the relay of the installation. The chat and webhook adapters post
// over https with the client of egresshttp.Client(egress.NoRedirect,
// egress.HTTPSOnly, policy): its dial guard checks the resolved address of each
// connection with egress.CheckAddr, so a private, loopback or link-local
// address fails, also after a DNS answer that changed. The adapters follow
// no redirect, send no user information, and read at most
// egress.MaxBodyBytes of an answer with egresshttp.ReadBody. Sink.Validate
// runs egress.CheckURL when a sink is created or changed, and the test
// route of a sink runs it again before it sends. The chat adapter sends
// only to a URL whose ChatHost is the Target of the sink. A delivery stores only
// the Class of the error of an attempt, never the address, the network
// error, the body of the answer or a secret.
type Sender interface {
	// Kind returns the sink kind that the adapter serves.
	Kind() SinkKind
	// Send delivers m once. It returns an error that matches
	// egress.ErrRefused for an address that the egress rules refuse;
	// ErrPermanent for an answer that will not change, for example an
	// unknown address or a 4xx other than 408 and 429; a RetryAfterError
	// for an answer with a Retry-After header; and ErrTemporary for every
	// other failure.
	Send(ctx context.Context, m Message) error
}

// Contact is a personal address of a person for notices.
type Contact struct {
	Kind    SinkKind
	Address string
}

// Contacts finds the personal contacts of a person: the verified email
// address, and the chat identity that the person linked. The identity
// package implements it, and runs the suite notifytest.RunContacts.
type Contacts interface {
	// ContactsOf returns the contacts of the principal id, in any order,
	// or none for a principal that is disabled, unknown or has none. The
	// dispatcher calls it before each attempt of a delivery to a contact
	// (BeforeAttempt).
	ContactsOf(ctx context.Context, id string) ([]Contact, error)
	// Members returns the principal IDs of the enabled members of the
	// group name, in any order, or none for an unknown group. It returns
	// enabled principals only.
	Members(ctx context.Context, name string) ([]string, error)
	// Admins returns the principal IDs of the administrators of scope, in
	// any order: each enabled principal that holds ActionManage on the
	// namespace scope, or ActionManageServer for audit.ServerScope. It
	// returns enabled principals only. A grant on another scope does not
	// count. A recipient with Admins set goes to
	// them.
	Admins(ctx context.Context, scope namespace.Name) ([]string, error)
}
