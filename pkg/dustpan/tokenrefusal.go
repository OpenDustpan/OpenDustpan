package dustpan

import (
	"context"
	"log/slog"
	"time"

	"opendustpan.org/opendustpan/pkg/accesstoken"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
)

// tokenRefusalWriteTimeout bounds the audit write of one refusal.
const tokenRefusalWriteTimeout = 5 * time.Second

// unlistedReason is the reason of an entry when a refusal holds a reason that
// is not in accesstoken.Reasons.
const unlistedReason = "unlisted"

// tokenRefusalAudit wraps the access token service under the failure gate. It
// writes one audit entry in the scope of the server for each refusal of a
// value of the form of a secret, and never changes the answer.
type tokenRefusalAudit struct {
	next      identity.Authenticator
	store     audit.ServerStore
	logger    *slog.Logger
	now       func() time.Time
	onFailure func()
}

var _ identity.Authenticator = tokenRefusalAudit{
	next: nil, store: nil, logger: nil, now: nil, onFailure: nil,
}

// AuthenticateToken implements identity.Authenticator.
func (a tokenRefusalAudit) AuthenticateToken(ctx context.Context, raw string) (identity.Principal, error) {
	p, err := a.next.AuthenticateToken(ctx, raw)
	if err == nil {
		return p, nil
	}

	// A refusal that a middle layer wraps reaches the audit too. A rate-limit
	// answer, a store error and a value that is not a secret write no entry.
	refusal, ok := accesstoken.AsRefusal(err)
	if !ok || refusal.Reason == accesstoken.ReasonNotSecret {
		return p, err
	}

	a.write(ctx, refusal)

	return p, err
}

// write appends the entry of refusal. A failed write is logged and counted: the
// refusal stays.
func (a tokenRefusalAudit) write(ctx context.Context, refusal *accesstoken.RefusalError) {
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), tokenRefusalWriteTimeout)
	defer cancel()

	if _, err := a.store.AppendServer(writeCtx, a.entry(ctx, refusal)); err != nil {
		a.logger.ErrorContext(ctx, "audit write of a refused access token failed",
			slog.String("reason", string(refusal.Reason)), slog.Any("error", err))

		if a.onFailure != nil {
			a.onFailure()
		}
	}
}

// entry builds the audit entry of refusal. It holds the reason from the closed
// list, the token ID and the request data, and never the raw value.
func (a tokenRefusalAudit) entry(ctx context.Context, refusal *accesstoken.RefusalError) audit.Entry {
	req := requestOf(ctx)

	reason := string(refusal.Reason)
	if !refusal.Reason.Valid() {
		reason = unlistedReason
	}

	// Defense in depth: the token service makes each ID with its own prefix
	// and random letters and digits, and the store keeps only the ID that the
	// service made. This check does not rely on either of them: an ID that is
	// not of the token ID form never reaches the entry, so a store that
	// returns other text cannot forge a field or a line in a log that reads
	// the entry. Both audit fields use the same checked ID.
	tokenID := refusal.TokenID
	if !accesstoken.ValidID(tokenID) {
		tokenID = ""
	}

	subject := "token:unknown"
	if tokenID != "" {
		subject = "token:" + tokenID
	}

	return audit.Entry{
		At:         a.now().UTC(),
		Namespace:  audit.ServerScope,
		Subject:    subject,
		IDPSubject: "",
		TokenID:    tokenID,
		Action:     accesstoken.ActionAuthenticate,
		Object:     audit.ServerScope.String(),
		ObjectID:   "",
		Version:    "",
		ValuePath:  "",
		ValueCount: nil,
		Changes:    nil,
		SourceIP:   req.SourceIP,
		UserAgent:  "",
		Channel:    audit.ChannelAPI,
		Kind:       audit.KindChange,
		Outcome:    audit.OutcomeDenied,
		RequestID:  req.RequestID,
		PrevHash:   "", Hash: "", Sequence: 0, FenceVersion: 0,
		Reason:        reason,
		PrincipalKind: "",
		JobID:         "",
		Origin:        nil,
	}
}
