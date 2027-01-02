package changeordersvc

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/changeorder"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

const (
	// ReconcileName is the durable schedule and kind that expires idle change orders.
	ReconcileName = "changeorder.reconcile"
	// ReconcileVersion is the version of the reconcile kind.
	ReconcileVersion = 1
	// ReconcileInterval is the time between reconcile runs.
	ReconcileInterval = time.Hour

	hoursPerDay = 24
)

var errExpiryPageBound = errors.New("change order expiry: page bound reached")

const maxPagesPerNamespace = changeorder.MaxOpenPerNamespace/changeorder.MaxPageSize + 1

const keyIdleDays = "idleDays"

// ExpiryNamespaces lists the namespaces whose change orders the expirer reads.
type ExpiryNamespaces interface {
	List(ctx context.Context) ([]namespace.Namespace, error)
}

// ExpiryDenialLog appends an authorization refusal outside the expiry transaction.
type ExpiryDenialLog interface {
	Append(ctx context.Context, fence namespace.Fence, e audit.Entry) (audit.Entry, error)
}

// ExpirerConfig holds the dependencies of an Expirer.
type ExpirerConfig struct {
	Store        changeorder.Store
	Namespaces   ExpiryNamespaces
	Entries      ExpiryDenialLog
	Housekeeping identity.Principal
	Authorizer   identity.Authorizer
	Now          func() time.Time
	Logger       *slog.Logger
}

// Expirer expires idle change orders through their stored namespace grants.
type Expirer struct {
	store        changeorder.Store
	namespaces   ExpiryNamespaces
	entries      ExpiryDenialLog
	housekeeping identity.Principal
	authorizer   identity.Authorizer
	now          func() time.Time
	logger       *slog.Logger
}

// ExpireResult counts the outcomes of one reconcile run.
type ExpireResult struct {
	Expired int `json:"expired"`
	Kept    int `json:"kept"`
	Denied  int `json:"denied"`
	Failed  int `json:"failed"`
}

// NewExpirer builds an expirer and refuses missing or confused dependencies.
func NewExpirer(cfg ExpirerConfig) (*Expirer, error) {
	if err := validateExpirerDependencies(cfg); err != nil {
		return nil, err
	}
	if err := validateExpiryHousekeeping(cfg.Housekeeping); err != nil {
		return nil, err
	}

	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	logger := cfg.Logger
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}

	return &Expirer{
		store: cfg.Store, namespaces: cfg.Namespaces, entries: cfg.Entries,
		housekeeping: cfg.Housekeeping, authorizer: cfg.Authorizer, now: now, logger: logger,
	}, nil
}

func validateExpirerDependencies(cfg ExpirerConfig) error {
	switch {
	case cfg.Store == nil:
		return fmt.Errorf("%w: change order store", ErrMissingDependency)
	case cfg.Namespaces == nil:
		return fmt.Errorf("%w: namespaces", ErrMissingDependency)
	case cfg.Entries == nil:
		return fmt.Errorf("%w: denial log", ErrMissingDependency)
	case cfg.Authorizer == nil:
		return fmt.Errorf("%w: authorizer", ErrMissingDependency)
	}

	return nil
}

func validateExpiryHousekeeping(who identity.Principal) error {
	switch {
	case who.Subject == "" || strings.HasPrefix(who.Subject, "@"):
		return fmt.Errorf("%w: housekeeping subject", ErrMissingDependency)
	case who.Kind != identity.KindService:
		return fmt.Errorf("%w: housekeeping kind", ErrMissingDependency)
	case who.Credential != identity.CredentialServer:
		return fmt.Errorf("%w: housekeeping credential", ErrMissingDependency)
	case who.TokenID != "" || who.JobID != "":
		return fmt.Errorf("%w: housekeeping token or job", ErrMissingDependency)
	}

	return nil
}

func openStates() []changeorder.State {
	states := changeorder.States()
	out := make([]changeorder.State, 0, len(states))
	for _, state := range states {
		if !state.Terminal() {
			out = append(out, state)
		}
	}

	return out
}

// ExpireIdle expires each eligible order, continuing after a namespace failure.
func (s *Expirer) ExpireIdle(ctx context.Context, now time.Time) (ExpireResult, error) {
	res := ExpireResult{Expired: 0, Kept: 0, Denied: 0, Failed: 0}
	if now.IsZero() {
		now = s.now()
	}
	if err := ctx.Err(); err != nil {
		return res, fmt.Errorf("change order expiry: %w", err)
	}

	all, err := s.namespaces.List(ctx)
	if err != nil {
		return res, fmt.Errorf("list namespaces: %w", err)
	}

	for i := range all {
		if err := ctx.Err(); err != nil {
			return res, fmt.Errorf("change order expiry: %w", err)
		}

		denied, expireErr := s.expireNamespace(ctx, all[i], now, &res)
		if denied {
			res.Denied++
		}
		if expireErr != nil {
			if ctx.Err() != nil {
				return res, fmt.Errorf("change order expiry: %w", ctx.Err())
			}
			res.Failed++
			s.logger.WarnContext(ctx, "change order expiry: the namespace failed",
				slog.String("namespace", all[i].Name.String()), slog.String("error", expireErr.Error()))
		}
	}

	return res, nil
}

func (s *Expirer) expireNamespace(
	ctx context.Context, ns namespace.Namespace, now time.Time, res *ExpireResult,
) (bool, error) {
	q := changeorder.Filter{
		Namespace: ns.Name, States: openStates(), Unit: "", Author: "",
		PageSize: changeorder.MaxPageSize, PageToken: "",
	}

	for range maxPagesPerNamespace {
		if err := ctx.Err(); err != nil {
			return false, fmt.Errorf("change order expiry: %w", err)
		}

		page, err := s.store.ListChangeOrders(ctx, q)
		if err != nil {
			return false, fmt.Errorf("list change orders in %s: %w", ns.Name, err)
		}

		for i := range page.Orders {
			denied, expireErr := s.expireOne(ctx, ns, page.Orders[i], now, res)
			if expireErr != nil || denied {
				return denied, expireErr
			}
		}

		if page.NextPageToken == "" {
			return false, nil
		}
		q.PageToken = page.NextPageToken
	}

	return false, fmt.Errorf("%w: limit %d in namespace %s", errExpiryPageBound, maxPagesPerNamespace, ns.Name)
}

func (s *Expirer) expireOne(
	ctx context.Context, ns namespace.Namespace, o changeorder.Order, now time.Time, res *ExpireResult,
) (bool, error) {
	if o.Namespace() != ns.Name {
		res.Failed++
		s.logger.WarnContext(ctx, "change order expiry: the store listed a change order of another namespace",
			slog.String("namespace", ns.Name.String()), slog.String("change_order", o.ID().String()))

		return false, nil
	}

	if _, err := o.Expire(now); err != nil {
		if errors.Is(err, changeorder.ErrTransition) {
			res.Kept++
			return false, nil
		}
		res.Failed++
		s.logger.WarnContext(ctx, "change order expiry: the change order cannot expire",
			slog.String("namespace", ns.Name.String()), slog.String("change_order", o.ID().String()),
			slog.String("error", err.Error()))

		return false, nil
	}

	obj := identity.NamespaceObject(ns.Name)
	authErr := s.authorizer.Authorize(ctx, s.housekeeping, identity.ActionChangeOrderExpire, obj)
	if authErr != nil {
		entry := s.entry(o, now)
		entry.Outcome = audit.OutcomeDenied
		entry.Reason = s.denialReason(authErr)
		_, appendErr := s.entries.Append(ctx, ns.Fence(), entry)
		if appendErr != nil {
			return true, errors.Join(
				fmt.Errorf("authorize change order expiry in %s: %w", ns.Name, authErr),
				fmt.Errorf("append the denial entry in %s: %w", ns.Name, appendErr),
			)
		}
		s.logger.WarnContext(ctx, "change order expiry: authorization refused",
			slog.String("namespace", ns.Name.String()), slog.String("change_order", o.ID().String()),
			slog.Bool("undecided", !errors.Is(authErr, identity.ErrDenied)))

		return true, nil
	}

	entry := s.entry(o, now)
	entry.Changes = []audit.Change{
		change(keyChangeOrder, o.ID().String()),
		change(keyRevision, strconv.Itoa(o.Current().Number())),
		change(keyIdleDays, strconv.Itoa(int(now.Sub(o.UpdatedAt())/(hoursPerDay*time.Hour)))),
	}
	entry.Reason = "idle timeout ended"

	_, err := s.store.ExpireChangeOrder(ctx, o.ID(), now, changeorder.Fenced{
		Fence: ns.Fence(), Entries: []audit.Entry{entry},
	})
	switch {
	case err == nil:
		res.Expired++
	case errors.Is(err, changeorder.ErrTransition), errors.Is(err, changeorder.ErrFinished):
		res.Kept++
	case ctx.Err() != nil:
		return false, fmt.Errorf("change order expiry: %w", ctx.Err())
	default:
		res.Failed++
		s.logger.WarnContext(ctx, "change order expiry failed",
			slog.String("namespace", ns.Name.String()), slog.String("change_order", o.ID().String()),
			slog.String("error", err.Error()))
	}

	return false, nil
}

func (s *Expirer) denialReason(err error) string {
	if errors.Is(err, identity.ErrDenied) {
		return fmt.Sprintf("denied: %s may not %s", s.housekeeping.Subject, identity.ActionChangeOrderExpire)
	}

	return fmt.Sprintf("denied: the server could not decide whether %s may %s",
		s.housekeeping.Subject, identity.ActionChangeOrderExpire)
}

func (s *Expirer) entry(o changeorder.Order, now time.Time) audit.Entry {
	return audit.Entry{
		At: now.UTC().Truncate(time.Millisecond), Namespace: o.Namespace(), Subject: s.housekeeping.Subject,
		IDPSubject: "", TokenID: "", Action: string(identity.ActionChangeOrderExpire),
		Object: identity.NamespaceObject(o.Namespace()).String(), Version: "", ValuePath: "", ValueCount: nil,
		Changes: nil, SourceIP: "", UserAgent: "", Channel: audit.ChannelAPI, Kind: audit.KindChange,
		Outcome: audit.OutcomeSuccess, RequestID: "", ObjectID: o.ID().String(), PrevHash: "", Hash: "",
		Sequence: 0, FenceVersion: 0, PrincipalKind: audit.PrincipalKindService, JobID: "", Reason: "", Origin: nil,
	}
}
