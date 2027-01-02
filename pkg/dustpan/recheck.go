package dustpan

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"opendustpan.org/opendustpan/internal/api/faultlog"
	"opendustpan.org/opendustpan/internal/api/problem"
	"opendustpan.org/opendustpan/internal/recheck"
	"opendustpan.org/opendustpan/internal/sessionauth"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/accesstoken"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
)

// recheckHooks returns what the watch of a request body does with a refusal. The
// answer has the form of the tool-neutral APIs and of the Pulumi
// Cloud-compatible API. The two APIs for OpenTofu set a function of their own.
func (c requestCaller) recheckHooks(logger *slog.Logger) recheck.Hooks {
	writer := problem.Writer{Logger: logger, KeepDenied: nil, Classify: nil}

	return recheck.Hooks{Answer: writer.Write, Refused: c.late.write}
}

// watchBody returns r with the watch of its body. It starts before the first check of
// the caller, so it can repeat each one after the last byte of the body.
func (c requestCaller) watchBody(r *http.Request, logger *slog.Logger) (*http.Request, *recheck.Watch) {
	watched, watch := recheck.Start(r, c.recheckHooks(logger))
	watch.Forget(access.ForgetRequestCache)

	return watched, watch
}

// lateRefusalAudit writes the one audit entry, in the scope of the server, of each
// caller that a check refused after the body of a request, and of each check that
// failed then. A refused authorization has its entry in the log of its namespace.
type lateRefusalAudit struct {
	store     audit.ServerStore
	logger    *slog.Logger
	now       func() time.Time
	onFailure func()
}

func newLateRefusalAudit(cfg *settings) lateRefusalAudit {
	a := lateRefusalAudit{store: nil, logger: cfg.logger, now: cfg.now, onFailure: nil}

	if store, ok := cfg.namespaceStore.(audit.ServerStore); ok {
		a.store = store
	}

	if cfg.observed != nil {
		a.onFailure = cfg.observed.IncAuditAppendFailure
	}

	return a
}

// write appends the entry of refusal. A failed write is logged and counted: the
// refusal stays.
func (a lateRefusalAudit) write(ctx context.Context, refusal recheck.Refusal) {
	if refusal.Failed {
		faultlog.LogFault(ctx, a.logger, "a check of the caller failed after the request body",
			faultlog.Cause(refusal.Cause), "recheck.failed")
	}

	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), tokenRefusalWriteTimeout)
	defer cancel()

	appendErr := errNoServerScope
	if a.store != nil {
		_, appendErr = a.store.AppendServer(writeCtx, a.entry(ctx, refusal))
	}

	if appendErr == nil {
		return
	}

	a.logger.ErrorContext(ctx, "audit write of a refusal after the request body failed", slog.Any("error", appendErr))

	if a.onFailure != nil {
		a.onFailure()
	}
}

// errNoServerScope reports a store that keeps no entries of the installation.
var errNoServerScope = errors.New("the store keeps no audit entries of the installation")

// errRightsChanged is the refusal of a token whose rights changed during the body.
var errRightsChanged = fmt.Errorf("%w: the rights of the token changed during the request", identity.ErrUnauthenticated)

// anonymousCaller is the caller of a check that names nobody.
func anonymousCaller() identity.Principal {
	var p identity.Principal

	p.Subject = "anonymous"

	return p
}

// knownTokenRefusal returns the refusal of an access token of the store in err, or
// nil. A refusal that names no token says nothing here: the token was good at the
// start.
func knownTokenRefusal(err error) *accesstoken.RefusalError {
	refusal, ok := accesstoken.AsRefusal(err)
	if !ok || refusal == nil || !accesstoken.ValidID(refusal.TokenID) {
		return nil
	}

	return refusal
}

// lateReason returns the reason of the entry of refusal, from a fixed list. It never
// holds the text of the cause.
func lateReason(refusal recheck.Refusal) string {
	revoked := knownTokenRefusal(refusal.Cause)
	_, ended := errors.AsType[*sessionauth.EndedError](refusal.Cause)

	switch {
	case errors.Is(refusal.Cause, recheck.ErrPanicked):
		return "a check panicked after the request body"
	case refusal.Failed:
		return "a check failed after the request body"
	case refusal.Check.Reason != "":
		return refusal.Check.Reason
	case ended:
		return "the session ended before the end of the request body"
	case revoked != nil:
		return refusalReasonOf(revoked.Reason)
	case errors.Is(refusal.Cause, errRightsChanged):
		return "the rights of the token changed before the end of the request body"
	case errors.Is(refusal.Cause, errAddressRefused):
		return "the client address is outside the IP allowlist of the token after the request body"
	default:
		return "the caller lost its access before the end of the request body"
	}
}

func (a lateRefusalAudit) entry(ctx context.Context, refusal recheck.Refusal) audit.Entry {
	req, caller := requestOf(ctx), refusal.Check.Caller

	// A panic before the first check names no caller.
	if caller.Subject == "" {
		caller = anonymousCaller()
	}

	// The entry of a refused access token names the token, as the entry of a refusal
	// at the start of a request does.
	if revoked := knownTokenRefusal(refusal.Cause); revoked != nil {
		token := tokenSubjectOf(revoked.TokenID)
		caller.Subject, caller.TokenID = token.subject, token.id
	}

	channel, outcome := audit.ChannelAPI, audit.OutcomeDenied
	if caller.Credential == identity.CredentialSession {
		channel = audit.ChannelConsole
	}

	if refusal.Failed {
		outcome = audit.OutcomeFailure
	}

	return audit.Entry{
		At:            a.now().UTC(),
		Namespace:     audit.ServerScope,
		Subject:       caller.Subject,
		IDPSubject:    "",
		TokenID:       caller.TokenID,
		Action:        cmp.Or(refusal.Check.Action, accesstoken.ActionAuthenticate),
		Object:        cmp.Or(refusal.Check.Object, audit.ServerScope.String()),
		ObjectID:      "",
		Version:       "",
		ValuePath:     "",
		ValueCount:    nil,
		Changes:       nil,
		SourceIP:      req.SourceIP,
		UserAgent:     "",
		Channel:       channel,
		Kind:          audit.KindChange,
		Outcome:       outcome,
		RequestID:     req.RequestID,
		PrevHash:      "",
		Hash:          "",
		Sequence:      0,
		FenceVersion:  0,
		Reason:        lateReason(refusal),
		PrincipalKind: string(caller.Kind),
		JobID:         caller.JobID,
		Origin:        nil,
	}
}

// sameRights compares the credential and the rights that the request keeps
// from the first lookup. Only the display name may change.
func sameRights(first, now identity.Principal) bool {
	return first.Subject == now.Subject && first.Kind == now.Kind && first.Admin == now.Admin &&
		first.IsBootstrap() == now.IsBootstrap() && first.Credential == now.Credential &&
		first.TokenID == now.TokenID && first.JobID == now.JobID &&
		first.TemporaryAdministrator == now.TemporaryAdministrator &&
		first.TemporaryExpiresAt.Equal(now.TemporaryExpiresAt) && first.TokenExpiresAt.Equal(now.TokenExpiresAt)
}
