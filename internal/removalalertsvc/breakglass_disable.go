package removalalertsvc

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
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/notify"
	"opendustpan.org/opendustpan/pkg/principal"
)

// ErrInvalidInput reports an invalid input to Notify.
var ErrInvalidInput = errors.New("invalid input")

// DisableNoticeConfig holds the ports of a DisableNotice.
type DisableNoticeConfig struct {
	// Outbox receives the notice notification of the server scope.
	Outbox notify.Outbox
	// Audit appends the notice entry in the server scope.
	Audit audit.ServerStore
	// Logger writes the WARN line of the notice.
	Logger *slog.Logger
	// Now is the clock. The service reads it once for each notice.
	Now func() time.Time
}

// DisableNotice notifies the administrators when an administrator disables a
// break-glass account.
type DisableNotice struct {
	cfg DisableNoticeConfig
}

// NewDisableNotice returns a DisableNotice. It returns ErrMissingDependency
// when cfg lacks a port, a logger or a clock.
func NewDisableNotice(cfg DisableNoticeConfig) (*DisableNotice, error) {
	switch {
	case cfg.Outbox == nil:
		return nil, fmt.Errorf("%w: outbox", ErrMissingDependency)
	case cfg.Audit == nil:
		return nil, fmt.Errorf("%w: audit log", ErrMissingDependency)
	case cfg.Logger == nil:
		return nil, fmt.Errorf("%w: logger", ErrMissingDependency)
	case cfg.Now == nil:
		return nil, fmt.Errorf("%w: clock", ErrMissingDependency)
	default:
		return &DisableNotice{cfg: cfg}, nil
	}
}

// noticeData holds the fields of one disable notice.
type noticeData struct {
	accountID string
	actorKind string
	actorID   string
	remaining int64
	at        time.Time
	attrs     map[string]string
}

// newNoticeData returns the data of one notice with its attributes.
func newNoticeData(accountID, actorKind, actorID string, remaining int64, at time.Time) noticeData {
	return noticeData{
		accountID: accountID, actorKind: actorKind, actorID: actorID, remaining: remaining, at: at,
		attrs: map[string]string{
			"principal.id":      accountID,
			"actor.kind":        actorKind,
			"actor.id":          actorID,
			"enabled.remaining": strconv.FormatInt(remaining, 10),
			"disabled.at":       at.UTC().Format(time.RFC3339Nano),
		},
	}
}

// Notify appends one notice to the outbox of @server and writes one audit
// entry. On an append failure it returns an error that wraps the cause and
// writes an audit entry of outcome failure.
func (n *DisableNotice) Notify(
	ctx context.Context, accountID, actorKind, actorID string, remaining int64,
) error {
	if accountID == "" || actorKind == "" || actorID == "" {
		return ErrInvalidInput
	}

	data := newNoticeData(accountID, actorKind, actorID, remaining, n.cfg.Now())
	note := noticeNotification(data)
	fence := namespace.Fence{Namespace: "", FailoverVersion: 0}

	if err := n.cfg.Outbox.Append(ctx, fence, []notify.Notification{note.Fit()}); err != nil {
		return n.appendFailure(ctx, data, err)
	}

	if _, err := n.cfg.Audit.AppendServer(ctx, noticeEntry(data, audit.OutcomeSuccess)); err != nil {
		return fmt.Errorf("append the break-glass disable notice entry of account %q: %w", accountID, err)
	}

	logNotice(ctx, n.cfg.Logger, data)

	return nil
}

// noticeNotification returns the notice of one disable.
func noticeNotification(data noticeData) notify.Notification {
	summary := "Administrator " + data.actorID + " disabled break-glass account " + data.accountID + ". " +
		strconv.FormatInt(data.remaining, 10) + " enabled break-glass account(s) remain."

	return notify.Notification{
		ID:         ident.NewID(notify.IDPrefix),
		Type:       notify.BreakGlassDisabled,
		Scope:      notify.ServerScope(),
		Object:     notify.NotificationsObject(notify.ServerScope()),
		ObjectID:   "",
		Subject:    history.ServerSubject,
		Agent:      "",
		Severity:   notify.SeverityWarning,
		Summary:    summary,
		Links:      nil,
		Attributes: data.attrs,
		Recipients: []notify.Recipient{{Principal: "", Group: "", Admins: true}},
		DedupeKey:  "",
		At:         data.at,
		Sequence:   0,
	}
}

// appendFailure writes the audit entry of a failed append and returns the
// error that wraps the cause.
func (n *DisableNotice) appendFailure(ctx context.Context, data noticeData, err error) error {
	if _, auditErr := n.cfg.Audit.AppendServer(ctx, noticeEntry(data, audit.OutcomeFailure)); auditErr != nil {
		return fmt.Errorf("append the break-glass disable notice: outbox: %w, audit: %w", err, auditErr)
	}

	return fmt.Errorf("append the break-glass disable notice of account %q: %w", data.accountID, err)
}

// noticeEntry returns the audit entry of one notice with the outcome.
func noticeEntry(data noticeData, outcome audit.Outcome) audit.Entry {
	return audit.Entry{
		At: data.at, Namespace: audit.ServerScope, Subject: data.actorKind + ":" + data.actorID,
		IDPSubject: "", TokenID: "", Action: principal.AuditActionBreakGlassDisableNotice,
		Object: principal.Ref(data.accountID), Version: "", ValuePath: "", ValueCount: nil,
		Changes:  auditChanges(data.attrs),
		SourceIP: "", UserAgent: "", Channel: audit.ChannelAPI,
		Kind: audit.KindChange, Outcome: outcome,
		RequestID: "", ObjectID: "", PrevHash: "", Hash: "", Sequence: 0, FenceVersion: 0,
		PrincipalKind: "", JobID: "", Reason: "",
		Origin: nil,
	}
}

// logNotice writes the WARN line of one stored notice.
func logNotice(ctx context.Context, logger *slog.Logger, data noticeData) {
	logger.LogAttrs(ctx, slog.LevelWarn, "break-glass disable notice: an administrator disabled a break-glass account",
		slog.String("account_id", data.accountID), slog.String("actor_kind", data.actorKind),
		slog.String("actor_id", data.actorID), slog.Int64("enabled_remaining", data.remaining))
}

// auditChanges returns the audit changes of a notice, one for each
// attribute of its notification.
func auditChanges(attrs map[string]string) []audit.Change {
	keys := []string{"principal.id", "actor.kind", "actor.id", "enabled.remaining", "disabled.at"}
	out := make([]audit.Change, 0, len(keys))

	for _, key := range keys {
		out = append(out, audit.Change{Key: key, Old: nil, New: attrs[key], Layer: "", TakesEffect: ""})
	}

	return out
}
