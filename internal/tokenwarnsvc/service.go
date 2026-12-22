// Package tokenwarnsvc records personal access token expiry warnings.
package tokenwarnsvc

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/accesstoken"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/maintenance"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/notify"
	"opendustpan.org/opendustpan/pkg/principal"
)

// TokenLister reads pages and checks the current row before each append.
type TokenLister interface {
	List(ctx context.Context, req accesstoken.PageRequest) (accesstoken.Page, error)
	Get(ctx context.Context, id string) (accesstoken.Token, error)
}

// OwnerReader returns principal.ErrNotFound for a deleted owner.
type OwnerReader interface {
	GetPrincipal(ctx context.Context, id string) (principal.Principal, error)
}

// Config holds the dependencies of the hourly job. The outbox must also
// implement notify.Fetcher to count only the rows that this run inserted.
// Principal is the housekeeping principal of the job. The job has no default
// principal: Authorizer must allow it Action on the installation.
type Config struct {
	Tokens     TokenLister
	Owners     OwnerReader
	Outbox     notify.Outbox
	Principal  identity.Principal
	Authorizer identity.Authorizer
	Audit      audit.ServerStore
	Now        func() time.Time
	Logger     *slog.Logger
}

// Action is the action that the principal of the job must hold on the
// installation. AuditAction and AuditObject name the audit entry of a denied run.
const (
	Action      = identity.ActionServerManageTokenPolicy
	AuditAction = "token:expiry-warning"
	AuditObject = "token.expiry-warning"
)

// Service writes warnings to the server outbox.
type Service struct {
	cfg     Config
	fetcher notify.Fetcher
}

// Keep dependency errors out of durable operation records. They can contain
// a token ID, the name of its owner or data from a restored row.
var (
	errConfig = errors.New("token warnings: missing dependency")
	errList   = errors.New("token warnings: list failed")
	errGet    = errors.New("token warnings: get failed")
	errOwner  = errors.New("token warnings: owner failed")
	errAppend = errors.New("token warnings: append failed")
	errCount  = errors.New("token warnings: count failed")
)

// ErrAudit reports a denied run whose audit entry was not written. The caller
// can run the job again to write the entry.
var ErrAudit = errors.New("token warnings: audit failed")

// New checks the dependencies before the scheduler starts.
func New(cfg Config) (*Service, error) {
	fetcher, ok := cfg.Outbox.(notify.Fetcher)
	if !ok || cfg.Tokens == nil || cfg.Owners == nil || cfg.Now == nil || cfg.Logger == nil ||
		cfg.Authorizer == nil || cfg.Audit == nil || cfg.Principal.Subject == "" {
		return nil, errConfig
	}

	return &Service{cfg: cfg, fetcher: fetcher}, nil
}

// Run returns the count of confirmed inserts. A retry can repeat any page.
// Before it reads a token, the run asks the authorizer whether its principal
// may do Action on the installation. A denial, or an authorizer that cannot
// decide, reads and writes nothing: the run appends one audit entry with the
// outcome denied and returns an error that wraps identity.ErrDenied. Each run
// that is denied writes its own entry, so a caller must not retry it, unless the
// error wraps ErrAudit too: then the entry was not written.
func (s *Service) Run(ctx context.Context) (int, error) {
	if err := s.authorize(ctx); err != nil {
		return 0, err
	}

	req := accesstoken.PageRequest{
		PrincipalID: "", Cursor: "", Filter: accesstoken.FilterExpiring, Limit: accesstoken.DefaultLimit,
	}
	var count int

	for {
		page, err := s.cfg.Tokens.List(ctx, req)
		if err != nil || (page.NextCursor != "" && page.NextCursor == req.Cursor) {
			return count, errList
		}

		for i := range page.Items {
			added, warnErr := s.warn(ctx, &page.Items[i])
			if warnErr != nil {
				return count, warnErr
			}

			count += added
		}

		if page.NextCursor == "" {
			return count, nil
		}

		req.Cursor = page.NextCursor
	}
}

// Defense in depth: the expiring filter alone cannot establish that the
// token is personal, still active and not in the overlap after a rotation.
func eligible(t *accesstoken.Token, now time.Time) bool {
	return t.Kind == accesstoken.KindPersonal && t.ReplacedBy == "" &&
		accesstoken.ValidID(t.ID) && principal.ValidID(t.PrincipalID) &&
		!strings.Contains(t.ID, accesstoken.SecretPrefix) &&
		!strings.Contains(t.PrincipalID, accesstoken.SecretPrefix) &&
		t.ExpiryWarningAt(now) != accesstoken.WarningNone
}

func (s *Service) warn(ctx context.Context, listed *accesstoken.Token) (int, error) {
	if !eligible(listed, s.cfg.Now()) {
		return 0, nil
	}

	current, err := s.cfg.Tokens.Get(ctx, listed.ID)
	if errors.Is(err, accesstoken.ErrNotFound) {
		return 0, nil
	}

	if err != nil {
		return 0, errGet
	}

	// Defense in depth: neither a stale page nor a different row returned
	// by the lookup may select the recipient.
	if !sameToken(&current, listed) || !eligible(&current, s.cfg.Now()) {
		return 0, nil
	}

	ok, ownerErr := s.enabled(ctx, current.PrincipalID)
	if ownerErr != nil || !ok {
		return 0, ownerErr
	}

	// The token, owner and outbox calls are separate transactions. A token
	// that is revoked, rotated or renamed after these reads can still get one
	// warning row. The row names only the owner that the token row named, and
	// no store write changes the owner of a token. The dedupe key keeps it to
	// one row for each token, level and expiry, and no sender delivers the type.
	now := s.cfg.Now().UTC()
	level := current.ExpiryWarningAt(now)
	if level == accesstoken.WarningNone {
		return 0, nil
	}

	return s.appendWarning(ctx, warning(&current, level, now))
}

func sameToken(current, listed *accesstoken.Token) bool {
	return current.ID == listed.ID && current.PrincipalID == listed.PrincipalID &&
		current.ExpiresAt.Equal(listed.ExpiresAt)
}

func (s *Service) enabled(ctx context.Context, id string) (bool, error) {
	p, err := s.cfg.Owners.GetPrincipal(ctx, id)
	if err != nil && !errors.Is(err, principal.ErrNotFound) {
		return false, errOwner
	}

	if errors.Is(err, principal.ErrNotFound) || p.ID != id || p.Kind != principal.KindPerson || p.Namespace != "" ||
		!p.DisabledAt.IsZero() {
		s.cfg.Logger.InfoContext(ctx, "Skipped a token warning for an unavailable owner.", slog.Int("skipped", 1))

		return false, nil
	}

	return true, nil
}

func (s *Service) appendWarning(ctx context.Context, n notify.Notification) (int, error) {
	// Defense in depth: Run authorizes before the scan too. This check stays
	// at the point of use, so a grant revoked during a long scan stops the
	// next write, and a new caller of appendWarning cannot skip the check.
	if err := s.authorize(ctx); err != nil {
		return 0, err
	}

	var fence namespace.Fence
	if err := s.cfg.Outbox.Append(ctx, fence, []notify.Notification{n}); err != nil {
		if errors.Is(err, maintenance.ErrInMaintenance) {
			return 0, maintenance.ErrInMaintenance
		}

		return 0, errAppend
	}

	// Append skips a duplicate without storing its new notification ID.
	row, err := s.fetcher.Notification(ctx, n.Scope, n.ID)
	if errors.Is(err, notify.ErrNotFound) {
		return 0, nil
	}

	if err != nil || row.ID != n.ID || row.Scope != n.Scope || row.DedupeKey != n.DedupeKey {
		return 0, errCount
	}

	return 1, nil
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
	denied := fmt.Errorf("token warnings: %s: %w", reason, identity.ErrDenied)
	if !errors.Is(err, identity.ErrDenied) {
		reason = "denied: the authorizer could not decide for " + s.cfg.Principal.Subject + " and " + string(Action)
		denied = fmt.Errorf("token warnings: %s: %w", reason, identity.ErrDenied)
	}

	if auditErr := s.recordDenied(ctx, reason); auditErr != nil {
		return errors.Join(denied, auditErr)
	}

	return denied
}

func (s *Service) recordDenied(ctx context.Context, reason string) error {
	if len([]rune(reason)) > audit.MaxReasonLen {
		reason = string([]rune(reason)[:audit.MaxReasonLen])
	}

	entry := audit.Entry{
		At: s.cfg.Now().UTC(), Namespace: audit.ServerScope, Subject: s.cfg.Principal.Subject, IDPSubject: "",
		TokenID: "", Action: AuditAction, Object: AuditObject, Version: "", ValuePath: "",
		ValueCount: nil, Changes: nil, SourceIP: "", UserAgent: "", Channel: audit.ChannelFrom(ctx),
		Kind: audit.KindChange, Outcome: audit.OutcomeDenied, RequestID: "", ObjectID: "", PrevHash: "",
		Hash: "", Sequence: 0, FenceVersion: 0, PrincipalKind: audit.PrincipalKindService, JobID: "",
		Reason: reason, Origin: nil,
	}

	_, err := s.cfg.Audit.AppendServer(ctx, entry)
	if errors.Is(err, maintenance.ErrInMaintenance) {
		return errors.Join(ErrAudit, maintenance.ErrInMaintenance)
	}

	if err != nil {
		return ErrAudit
	}

	return nil
}

func warning(t *accesstoken.Token, level accesstoken.ExpiryWarning, now time.Time) notify.Notification {
	severity := notify.SeverityWarning
	if level == accesstoken.WarningImminent {
		severity = notify.SeverityCritical
	}

	scope := notify.ServerScope()
	n := notify.Notification{
		ID: ident.NewID(notify.IDPrefix), Type: notify.TokenExpiryWarning, Scope: scope,
		Object: notify.NotificationsObject(scope), ObjectID: "", Subject: history.ServerSubject, Agent: "",
		Severity: severity, Summary: "A personal access token expires soon.", Links: nil,
		Attributes: map[string]string{
			"token.id": t.ID, "token.name": displayName(t.Name),
			"token.expires-at": t.ExpiresAt.UTC().Format(time.RFC3339Nano), "level": string(level),
		},
		Recipients: []notify.Recipient{{Principal: t.PrincipalID, Group: "", Admins: false}},
		DedupeKey:  t.ID + ":" + string(level) + ":" + strconv.FormatInt(t.ExpiresAt.UnixMilli(), 10),
		At:         now, Sequence: 0,
	}

	return n.Fit()
}

// Defense in depth: a restored name can bypass validation at creation.
// Fit limits the length but keeps control characters.
func displayName(name string) string {
	if !utf8.ValidString(name) {
		return ""
	}

	clean := strings.Map(func(r rune) rune {
		if ident.IsHiddenRune(r) {
			return -1
		}

		return r
	}, name)
	if strings.Contains(clean, accesstoken.SecretPrefix) {
		return ""
	}

	return clean
}
