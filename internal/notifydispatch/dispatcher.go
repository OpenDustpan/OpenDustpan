// Package notifydispatch routes the notification outbox to deliveries and
// sends the due deliveries. It reads the outbox with its cursor, routes each
// notification with notify.Route and enqueues the deliveries. It claims the
// due deliveries, checks access with notify.BeforeAttempt and sends through
// the sender of the sink kind. It records the result with Deliveries.Record,
// retries with notify.RetryAt, abandons, and suspends a subscription that
// failed for notify.SuspendAfter or whose creator lost access to the scope.
package notifydispatch

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/egress"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/notify"
)

// The values of the dispatcher. They are constants, not a setting.
const (
	// PollInterval is the wait between rounds.
	PollInterval = 5 * time.Second
	// RouteBatch is the most notifications of one scope that one route round reads.
	RouteBatch = 100
	// ClaimLimit is the most deliveries of one scope that one deliver round claims.
	ClaimLimit = 10
	// ClaimLease is the lease of a claim.
	ClaimLease = 2 * time.Minute
	// ParallelSinks caps the sink groups that one deliver round sends at once.
	ParallelSinks = 8
	// RecordTimeout bounds the record of a finished send after a cancel.
	RecordTimeout = 5 * time.Second
	// CursorName is the cursor of the dispatcher in the outbox.
	CursorName = "dispatcher"
	// HistoryPage is the size of one page that the suspend rule reads.
	HistoryPage = 200
	// HistoryScan is the most deliveries that the suspend rule reads for one subscription.
	HistoryScan = 1000
)

// Fencer gives the fence of a scope.
type Fencer interface {
	// Fence returns the fence of scope: the zero fence for the server scope,
	// else the fence of the namespace. It returns namespace.ErrNotHome for a
	// scope of another installation and namespace.ErrNotFound for an unknown
	// scope.
	Fence(ctx context.Context, scope notify.Scope) (namespace.Fence, error)
}

// Config holds the ports of a Dispatcher.
type Config struct {
	Outbox        notify.Outbox
	Subscriptions notify.Subscriptions
	Deliveries    notify.Deliveries
	Fetcher       notify.Fetcher
	Reader        notify.Reader
	Objects       notify.FilterObjects
	Fencer        Fencer
	Sealer        notify.SinkSealer
	Senders       map[notify.SinkKind]notify.Sender
	Ports         egress.Ports
	Actor         string
	Now           func() time.Time
	Logger        *slog.Logger
}

// Dispatcher routes the outbox and sends the deliveries.
type Dispatcher struct {
	cfg Config
}

// New returns a Dispatcher. It returns an error that names the missing port
// when any port is nil.
func New(cfg Config) (*Dispatcher, error) {
	for _, c := range []struct {
		name    string
		missing bool
	}{
		{"outbox", cfg.Outbox == nil},
		{"subscriptions", cfg.Subscriptions == nil},
		{"deliveries", cfg.Deliveries == nil},
		{"fetcher", cfg.Fetcher == nil},
		{"reader", cfg.Reader == nil},
		{"filter objects", cfg.Objects == nil},
		{"fencer", cfg.Fencer == nil},
		{"actor", cfg.Actor == ""},
		{"logger", cfg.Logger == nil},
	} {
		if c.missing {
			return nil, errMissing(c.name)
		}
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Senders == nil {
		cfg.Senders = map[notify.SinkKind]notify.Sender{}
	}

	return &Dispatcher{cfg: cfg}, nil
}

// maxScopeErrors is the number of failed scopes that one round names.
const maxScopeErrors = 5

// errMoreScopes reports the number of failed scopes that a round does not name.
var errMoreScopes = errors.New("more scopes failed")

var errDependency = errors.New("missing dependency")

func errMissing(what string) error {
	return fmt.Errorf("notify dispatcher needs %s: %w", what, errDependency)
}

// Run loops route and deliver rounds until ctx ends. It returns after the
// round that was running when ctx ended.
func (d *Dispatcher) Run(ctx context.Context) {
	for {
		if err := d.RunOnce(ctx); err != nil {
			d.cfg.Logger.WarnContext(ctx, "notify dispatcher round failed", slog.String("error", err.Error()))
		}

		select {
		case <-ctx.Done():
			return
		case <-time.After(PollInterval):
		}
	}
}

// RunOnce does one route round and one deliver round. An error of the route
// round does not stop the deliver round: the deliveries that wait are not part
// of it. RunOnce returns the errors of both rounds. A cancel error after the
// end of ctx is a normal stop, so RunOnce leaves it out.
func (d *Dispatcher) RunOnce(ctx context.Context) error {
	return errors.Join(d.routeRound(ctx), d.deliverRound(ctx))
}

// eachScope calls do for each scope. An error of one scope ends the work of
// that scope only, so a failure in one namespace never stops the notifications
// of another one. eachScope returns the errors of the first maxScopeErrors
// failed scopes, each with the name of its scope, and the number of the other
// failed scopes, so one log line stays short. It starts no scope after ctx ends.
func eachScope(ctx context.Context, scopes []notify.Scope, do func(context.Context, notify.Scope) error) error {
	var errs []error

	more := 0

	for _, scope := range scopes {
		if ctx.Err() != nil {
			break
		}

		err := unlessStopped(ctx, do(ctx, scope))

		switch {
		case err == nil || skipScope(err):
		case len(errs) < maxScopeErrors:
			errs = append(errs, fmt.Errorf("scope %s: %w", scope, err))
		default:
			more++
		}
	}

	if more > 0 {
		errs = append(errs, fmt.Errorf("%w: %d", errMoreScopes, more))
	}

	return errors.Join(errs...)
}

// unlessStopped returns err, or nil when err only says that ctx was canceled.
// A cancel error while ctx still runs is a real error. Each call gets the error
// of one scope or of one list, never a joined error of the round: a cancel in
// one scope must not hide the error of another one.
func unlessStopped(ctx context.Context, err error) error {
	if ctx.Err() != nil && errors.Is(err, context.Canceled) {
		return nil
	}

	return err
}

// skipScope reports whether err only means that this installation does not
// serve the scope now, so the round goes on with the next scope.
func skipScope(err error) bool {
	return errors.Is(err, namespace.ErrNotHome) || errors.Is(err, namespace.ErrNotFound)
}

// access wraps the Reader with no contacts. Personal notices are out of
// scope, so nothing in this change can send to a contact.
type access struct {
	notify.Reader
}

func (access) ContactsOf(_ context.Context, _ string) ([]notify.Contact, error) {
	return nil, nil
}

func (access) Members(_ context.Context, _ string) ([]string, error) {
	return nil, nil
}

func (access) Admins(_ context.Context, _ namespace.Name) ([]string, error) {
	return nil, nil
}

// auditEntry builds the audit entry of a suspend.
func (d *Dispatcher) auditEntry(scope notify.Scope, at time.Time) audit.Entry {
	return audit.Entry{
		At: at, Namespace: scope.Name(), Subject: d.cfg.Actor, IDPSubject: "", TokenID: "",
		Action: "subscription:update", Object: "notifications:" + scope.String(), Version: "",
		ValuePath: "", ValueCount: nil, Changes: nil, SourceIP: "", UserAgent: "",
		Channel: audit.ChannelAPI, Kind: audit.KindChange, Outcome: audit.OutcomeSuccess,
		RequestID: "", ObjectID: "", PrevHash: "", Hash: "", Sequence: 0, FenceVersion: 0,
		PrincipalKind: "", JobID: "", Reason: "", Origin: nil,
	}
}

// warn logs a failed step for the object id. It logs the class of err, never
// its text, which may hold an address or a secret.
func (d *Dispatcher) warn(ctx context.Context, step, id string, err error) {
	d.cfg.Logger.WarnContext(ctx, "notify dispatcher step failed",
		slog.String("step", step), slog.String("id", id), slog.String("error", notify.Class(err)))
}
