package server

// The refusal of the check against login CSRF, for each public sign-in route:
// a sign-in from another site, and a sign-in whose body is not JSON. The
// answer names the cause, because the check reads only the headers of the
// request: it tells nothing about a user, a password, a provider or a code.

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"sync/atomic"
	"time"

	denials "opendustpan.org/opendustpan/internal/api/refusal"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/sessionauth"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/session"
)

// Answers of the check. Neither one names the public URL or repeats a header
// of the request: the caller is not signed in.
var (
	errSignInOtherSite = &codedError{
		status: http.StatusForbidden, code: errcode.SignInOtherSite, args: nil,
		message: "the sign-in request comes from another site. Open the server at its public URL.",
	}
	errSignInMediaType = &codedError{
		status: http.StatusUnsupportedMediaType, code: errcode.RequestContentTypeUnsupported, args: nil,
		message: "the sign-in needs a JSON body: send Content-Type: application/json",
	}
)

// Reasons of the audit entry of the check. The entry of another site also
// names the public URL, so that an administrator sees which address works.
const (
	reasonOtherSite       = "sign-in request of another site: a foreign Origin or cross-site, and the public URL is "
	reasonSignInMediaType = "sign-in request that is not JSON"
	noPublicURL           = "not set"
)

// Causes in the key of the limiter of the audit. Each one is a fixed text, so
// a refusal of one cause does not hide a refusal of another.
const (
	causeOtherSite       = "other-site"
	causeSignInMediaType = "media-type"
	causeProviderBuild   = "provider-build"
	causeReturnPath      = "return-path"
)

// otherSiteLogWindow is the time for which the server writes no second log
// line of a sign-in from another site: a caller with no credential causes the
// line.
const otherSiteLogWindow = time.Minute

// otherSiteLog bounds the log lines of the sign-ins from another site. The
// zero value lets the first line pass.
type otherSiteLog struct {
	// next is the earliest time of the next line, in Unix milliseconds.
	next atomic.Int64
}

// allow reports whether a line may go out at now, and closes the window.
func (l *otherSiteLog) allow(now time.Time) bool {
	next := l.next.Load()

	return now.UnixMilli() >= next && l.next.CompareAndSwap(next, now.Add(otherSiteLogWindow).UnixMilli())
}

// refuseSignInOrigin records the refusal cause of the check against login CSRF
// and returns its answer. The audit entry names the actor of the sign-in route.
func (h *Handler) refuseSignInOrigin(r *http.Request, route signInRoute, cause error) error {
	ctx := r.Context()

	if errors.Is(cause, sessionauth.ErrSignInMediaType) {
		h.recordSignInDenial(ctx, r, route, causeSignInMediaType, reasonSignInMediaType)

		return errSignInMediaType
	}

	h.recordSignInDenial(ctx, r, route, causeOtherSite, reasonOtherSite+h.signIn.publicOrigin())
	h.logOtherSite(ctx, route.actor)

	return errSignInOtherSite
}

// logOtherSite writes the log line of a sign-in from another site, at most one
// for each window. It holds the route and the public URL, and no value of the
// request.
func (h *Handler) logOtherSite(ctx context.Context, actor string) {
	if !h.signIn.otherSite.allow(h.now()) {
		return
	}

	h.logger.WarnContext(ctx, "the server refused a sign-in request of another site: open the server at its public URL",
		slog.String("route", actor), slog.String("public_url", h.signIn.publicOrigin()))
}

// recordSignInDenial writes the audit entry of a sign-in that a sign-in route
// refused before the sign-in service ran. The request has no principal yet, so the entry
// names the actor of the sign-in route. The limiter of the denial recorder bounds
// the entries: under a burst it writes the first refusal of each cause in a
// window and counts the others.
func (h *Handler) recordSignInDenial(ctx context.Context, r *http.Request, route signInRoute, cause, reason string) {
	var p identity.Principal

	p.Subject = route.actor

	// The limiter keys the entry by the client address, the cause and the route kind.
	// The route is fixed or names a provider that exists, and the cause
	// is one of four fixed texts. The actor names no text that only the request
	// holds, so a client writes at most four entries for each route in a window.
	// A refusal does not hide one of another client, another route or another
	// cause.
	h.guard.RecordKeyed(ctx, r, p, denials.Denial{
		Action: identity.Action(session.ActionSignIn), Object: identity.ServerObject(), Reason: reason,
		ReasonWithin: nil, Window: 0,
	}, denials.KeyHint{Code: signInOriginCode(route.limiterCode(), cause), ByClient: true})
}

// signInOriginCode returns the code of the limiter key of a refusal. The cause
// comes first: the recorder cuts a long code, and the ID of a provider can be
// long.
func signInOriginCode(routeCode, cause string) string {
	return cause + ":" + routeCode
}

// publicOrigin returns the origin of the public URL, the first of the allowed
// origins, or a text that says that there is none.
func (s *signInState) publicOrigin() string {
	if len(s.origins) == 0 {
		return noPublicURL
	}

	return s.origins[0]
}
