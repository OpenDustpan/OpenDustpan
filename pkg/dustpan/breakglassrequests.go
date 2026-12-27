package dustpan

import (
	"context"
	"fmt"
	"log/slog"
	"strconv"
	"time"

	"opendustpan.org/opendustpan/internal/denylimit"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/session"
)

// suppressedChange is the key of the count of the refused requests that an
// entry stands for.
const suppressedChange = "furtherRefusedRequests"

// refusedRequestTimeout bounds the write of the entry of a refused request. The
// write does not end with the request, so an audit log that does not answer
// would hold the request for ever without it.
const refusedRequestTimeout = 5 * time.Second

// breakGlassRequestAudit records the requests of the break-glass sessions in the
// audit log of the installation. Each request that a break-glass session authenticated
// writes its own entry, with no bound: the session lives a short time. The
// refused requests go through limiter, because the holder of an ended secret
// can repeat them for ever.
type breakGlassRequestAudit struct {
	entries        audit.ServerStore
	limiter        *denylimit.Limiter
	logger         *slog.Logger
	now            func() time.Time
	onAuditFailure func()
}

// wireBreakGlassRequests gives the sessions of the sign-in the recorder of the
// requests of the break-glass sessions. Without the sign-in it sets nothing:
// then no request has a session.
func wireBreakGlassRequests(cfg *settings, deps installationDeps, serverAudit audit.ServerStore) error {
	if deps.signIn == nil {
		return nil
	}

	var onAuditFailure func()
	if deps.observed != nil {
		onAuditFailure = deps.observed.IncAuditAppendFailure
	}

	requests := breakGlassRequestAudit{
		entries: serverAudit, limiter: cfg.breakGlassRequestLimiter, logger: cfg.logger, now: cfg.now,
		onAuditFailure: onAuditFailure,
	}

	err := deps.signIn.Sessions.SetRequestRecorder(requests.record, requests.recordRefused, requests.unnamed)
	if err != nil {
		return fmt.Errorf("wire the audit of the break-glass requests: %w", err)
	}

	return nil
}

// record writes the entry e of a request that a session authenticated.
func (a breakGlassRequestAudit) record(ctx context.Context, e audit.Entry) error {
	return a.append(ctx, e)
}

// unnamed logs a request that the server refused because its entry names no method
// or route. The line holds no value of the request.
func (a breakGlassRequestAudit) unnamed(ctx context.Context) {
	a.logger.ErrorContext(
		ctx,
		"break-glass session: a request was refused because its method or route has no valid name",
	)
}

// recordRefused records the entry e of a refused request. The first refused
// request of an account in a window writes its entry. The limiter counts the
// others, and the next entry of the account carries the count.
func (a breakGlassRequestAudit) recordRefused(ctx context.Context, e audit.Entry) {
	// The record must survive a canceled request: it explains a refusal.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), refusedRequestTimeout)
	defer cancel()

	key := denylimit.Key{
		Principal: e.Subject,
		Action:    session.ActionBreakGlassRequest,
		Kind:      "session",
		Scope:     string(audit.ServerScope),
	}
	decision := a.limiter.Allow(key)

	a.writePendings(ctx, decision.Flush)

	if !decision.Write {
		return
	}

	e.Changes = withSuppressed(e.Changes, decision.Suppressed)

	if a.append(ctx, e) != nil {
		a.limiter.Release(key, decision)
	}
}

// flush writes the counts that the limiter still holds. The server calls it
// once at shutdown.
func (a breakGlassRequestAudit) flush(ctx context.Context) {
	a.writePendings(ctx, a.limiter.Drain())
}

// writePendings writes one entry for each count of pendings. A count that fails
// to append goes back to the limiter.
func (a breakGlassRequestAudit) writePendings(ctx context.Context, pendings []denylimit.Pending) {
	var failed []denylimit.Pending

	for i := range pendings {
		if pendings[i].Suppressed <= 0 {
			continue
		}

		if a.append(ctx, a.pendingEntry(&pendings[i])) != nil {
			failed = append(failed, pendings[i])
		}
	}

	if len(failed) > 0 {
		a.limiter.Hold(failed)
	}
}

// pendingEntry returns the entry of the count p. The aggregate of the accounts
// beyond the bound of the limiter names no account, so its subject is the
// server. Each refused request had a console session, so the channel is the
// console, also in a flush that no request started.
func (a breakGlassRequestAudit) pendingEntry(p *denylimit.Pending) audit.Entry {
	subject := p.Key.Principal
	if p.Overflow || subject == "" {
		subject = history.ServerSubject
	}

	return audit.Entry{
		At: a.now().UTC(), Namespace: audit.ServerScope, Subject: subject, IDPSubject: "", TokenID: "",
		Action: session.ActionBreakGlassRequest, Object: "break-glass-sessions", Version: "", ValuePath: "",
		ValueCount: nil, Changes: withSuppressed(nil, p.Suppressed), SourceIP: "", UserAgent: "",
		Channel: audit.ChannelConsole, Kind: audit.KindChange, Outcome: audit.OutcomeDenied, RequestID: "",
		ObjectID: "", PrevHash: "", Hash: "", Sequence: 0, FenceVersion: 0, PrincipalKind: "", JobID: "",
		Reason: "", Origin: nil,
	}
}

// append writes e. A failed append writes an ERROR line and counts in
// onAuditFailure.
func (a breakGlassRequestAudit) append(ctx context.Context, e audit.Entry) error {
	if _, err := a.entries.AppendServer(ctx, e); err != nil {
		a.logger.ErrorContext(ctx, "break-glass session: the audit entry of a request was not written",
			slog.String("outcome", string(e.Outcome)), slog.String("error", err.Error()))

		if a.onAuditFailure != nil {
			a.onAuditFailure()
		}

		return fmt.Errorf("append the entry of a request of a break-glass session: %w", err)
	}

	return nil
}

// withSuppressed adds the count n of further refused requests to changes. A
// count of 0 adds nothing.
func withSuppressed(changes []audit.Change, n int) []audit.Change {
	if n <= 0 {
		return changes
	}

	return append(changes, audit.Change{
		Key: suppressedChange, Old: nil, New: strconv.Itoa(n), Layer: "", TakesEffect: "",
	})
}
