// Package tempadminwarnsvc warns the administrators of an installation before
// a temporary administrator expires as the last site administrator. The expiry
// itself does not wait for the warning and does not change.
package tempadminwarnsvc

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"time"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/notify"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/tempadmin"
)

// Action is the action that the principal of the job must hold on the
// installation. AuditAction names the audit entry of a warning and of a denied
// run. AuditObject is the object of the entry of a denied run.
const (
	Action      = tempadmin.ExpiryAction
	AuditAction = "temp-admin:expiry-warning"
	AuditObject = "temp-admin.expiry-warning"
)

// summary is the text of each warning.
const summary = "A temporary administrator expires soon, and no other site administrator can sign in after that. " +
	"Before the expiry, make a person who can sign in a site administrator."

// Config holds the dependencies of the job. The outbox must also implement
// notify.Fetcher, so that the job counts only a new notification.
// Principal is the housekeeping principal of the job. The job has no default
// principal: Authorizer must allow it Action on the installation.
type Config struct {
	Records    tempadmin.LastAdministratorReader
	Outbox     notify.Outbox
	Principal  identity.Principal
	Authorizer identity.Authorizer
	Audit      audit.ServerStore
	Now        func() time.Time
	Logger     *slog.Logger
}

// Service writes the warnings to the server log, the audit log and the server
// outbox.
type Service struct {
	cfg     Config
	fetcher notify.Fetcher
}

// Keep dependency errors out of durable operation records. They can contain
// the name of a person or data from a restored row.
var (
	errConfig = errors.New("temporary administrator warnings: missing dependency")
	errList   = errors.New("temporary administrator warnings: list failed")
	errRecord = errors.New("temporary administrator warnings: a record is not valid")
	errAppend = errors.New("temporary administrator warnings: append failed")
	errCount  = errors.New("temporary administrator warnings: count failed")
	errAudit  = errors.New("temporary administrator warnings: audit failed")
)

// New checks the dependencies before the scheduler starts.
func New(cfg Config) (*Service, error) {
	fetcher, ok := cfg.Outbox.(notify.Fetcher)
	if !ok || cfg.Records == nil || cfg.Now == nil || cfg.Logger == nil ||
		cfg.Authorizer == nil || cfg.Audit == nil || cfg.Principal.Subject == "" {
		return nil, errConfig
	}

	return &Service{cfg: cfg, fetcher: fetcher}, nil
}

// Run warns about each temporary administrator that expires in
// tempadmin.LastAdministratorWarning or less as the last site administrator.
// Each run writes one line to the server log and one audit entry for it. The
// first run also writes one notification. It returns the count of new
// notifications: a repeated run writes no second one.
// Before it reads a record, the run asks the authorizer whether its principal
// may do Action on the installation. A denial, or an authorizer that cannot
// decide, reads and writes nothing: the run appends one audit entry with the
// outcome denied and returns an error that wraps identity.ErrDenied. A record
// that is not valid, or a warning that cannot be written, does not stop the
// warnings of the others.
func (s *Service) Run(ctx context.Context) (int, error) {
	if err := s.authorize(ctx); err != nil {
		return 0, err
	}

	now := s.cfg.Now().UTC()

	records, err := s.cfg.Records.ListLastSiteAdministratorExpiries(
		ctx,
		now,
		now.Add(tempadmin.LastAdministratorWarning),
	)
	if err != nil {
		return 0, errList
	}

	var (
		count  int
		failed error
	)

	for i := range records {
		if !due(&records[i], now) {
			failed = errors.Join(failed, errRecord)

			continue
		}

		added, warnErr := s.warn(ctx, &records[i], now)
		if errors.Is(warnErr, identity.ErrDenied) {
			return count, errors.Join(failed, warnErr)
		}

		failed = errors.Join(failed, warnErr)
		count += added
	}

	return count, failed
}

// due reports whether r is a running record in the warning period with a valid
// principal ID.
//
// Defense in depth: the store selects the period and the running records too.
// This check stays so that a restored or a wrong row cannot put its text into
// a notification.
func due(r *tempadmin.TempAdmin, now time.Time) bool {
	return principal.ValidID(r.PrincipalID) && r.EndedAt.IsZero() && r.ExpiresAt.After(now) &&
		!r.ExpiresAt.After(now.Add(tempadmin.LastAdministratorWarning))
}

// warn writes the warning of r and returns 1 when its notification is new. The
// log, the audit log and the outbox do not depend on each other: a failure of
// one does not stop the others.
func (s *Service) warn(ctx context.Context, r *tempadmin.TempAdmin, now time.Time) (int, error) {
	// Defense in depth: Run authorizes before the read too. This check stays
	// at the point of use, so a grant revoked during the run stops the next
	// write, and a new caller of warn cannot skip the check.
	if err := s.authorize(ctx); err != nil {
		return 0, err
	}

	s.cfg.Logger.WarnContext(ctx, "a temporary administrator expires soon as the last site administrator",
		slog.String("principal", r.PrincipalID), slog.Time("expires_at", r.ExpiresAt.UTC()))

	var auditErr error

	e := s.entry(ctx, tempadmin.Ref(r.PrincipalID), audit.OutcomeSuccess, summary)
	if _, err := s.cfg.Audit.AppendServer(ctx, e); err != nil {
		auditErr = errAudit
	}

	added, err := s.notify(ctx, warning(r, now))

	return added, errors.Join(auditErr, err)
}

// notify appends n to the outbox and returns 1 when it is new. It does not
// return the error of the store: an operation that fails with
// maintenance.ErrInMaintenance runs again after a short wait, and each run
// writes the log line and the audit entry again. The next run on the schedule
// appends the notification.
func (s *Service) notify(ctx context.Context, n notify.Notification) (int, error) {
	// The server scope has the zero fence: it is not a namespace.
	var fence namespace.Fence
	if err := s.cfg.Outbox.Append(ctx, fence, []notify.Notification{n}); err != nil {
		return 0, errAppend
	}

	// Append skips a duplicate without storing its new notification ID.
	_, err := s.fetcher.Notification(ctx, n.Scope, n.ID)
	if errors.Is(err, notify.ErrNotFound) {
		return 0, nil
	}

	if err != nil {
		return 0, errCount
	}

	return 1, nil
}

// warning returns the notification for r. It names the principal by its ID
// only, so no text that a person chose is in it.
func warning(r *tempadmin.TempAdmin, now time.Time) notify.Notification {
	n := notify.Notification{
		ID: ident.NewID(notify.IDPrefix), Type: notify.LastSiteAdministratorExpiring, Scope: notify.ServerScope(),
		Object: notify.NotificationsObject(notify.ServerScope()), ObjectID: "", Subject: history.ServerSubject,
		Agent: "", Severity: notify.SeverityCritical, Summary: summary, Links: nil,
		Attributes: map[string]string{
			"principal.id": r.PrincipalID, "expires-at": r.ExpiresAt.UTC().Format(time.RFC3339Nano),
		},
		Recipients: []notify.Recipient{{Principal: "", Group: "", Admins: true}},
		DedupeKey: string(notify.LastSiteAdministratorExpiring) + "/" + r.PrincipalID + "/" +
			strconv.FormatInt(r.ExpiresAt.UnixMilli(), 10),
		At: now, Sequence: 0,
	}

	return n.Fit()
}

// authorize returns nil when the authorizer allows the principal of the job.
// It fails closed: a denial and an authorizer error both deny, and the run
// appends one audit entry with the outcome denied.
func (s *Service) authorize(ctx context.Context) error {
	err := s.cfg.Authorizer.Authorize(ctx, s.cfg.Principal, Action, identity.ServerObject())
	if err == nil {
		return nil
	}

	reason := "denied: " + s.cfg.Principal.Subject + " may not " + string(Action)
	if !errors.Is(err, identity.ErrDenied) {
		reason = "denied: the authorizer could not decide for " + s.cfg.Principal.Subject + " and " + string(Action)
	}

	denied := fmt.Errorf("temporary administrator warnings: %s: %w", reason, identity.ErrDenied)

	entry := s.entry(ctx, AuditObject, audit.OutcomeDenied, reason)
	if _, auditErr := s.cfg.Audit.AppendServer(ctx, entry); auditErr != nil {
		return errors.Join(denied, errAudit)
	}

	return denied
}

// entry returns an audit entry of the job in the installation scope.
func (s *Service) entry(ctx context.Context, object string, outcome audit.Outcome, reason string) audit.Entry {
	return audit.Entry{
		At: s.cfg.Now().UTC(), Namespace: audit.ServerScope, Subject: s.cfg.Principal.Subject, IDPSubject: "",
		TokenID: "", Action: AuditAction, Object: object, Version: "", ValuePath: "",
		ValueCount: nil, Changes: nil, SourceIP: "", UserAgent: "", Channel: audit.ChannelFrom(ctx),
		Kind: audit.KindChange, Outcome: outcome, RequestID: "", ObjectID: "", PrevHash: "",
		Hash: "", Sequence: 0, FenceVersion: 0, PrincipalKind: audit.PrincipalKindService, JobID: "",
		Reason: reason, Origin: nil,
	}
}
