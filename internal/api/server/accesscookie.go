package server

// The access cookie of a console session. At each sign-in, the handler seals
// the fresh fact of that sign-in in the access cookie, next to the session
// cookie. The stored session stays the authority for who the person is; the
// access cookie carries how and when the person last gave a fresh
// authentication. A request never moves the fact: a re-issue near the expiry
// copies the claims with a new expiry only.

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	"opendustpan.org/opendustpan/internal/sessionauth"
	"opendustpan.org/opendustpan/pkg/session"
)

// accessReissueWithin is how near its expiry an access cookie gets a new one
// on a request that the session cookie authenticated.
const accessReissueWithin = time.Minute

// accessCookie returns the access cookie with value: the name of
// session.AccessCookie, Secure, HttpOnly, Path "/", SameSite=Strict, and the
// lifetime session.AccessLifetime.
func accessCookie(value string) *http.Cookie {
	return browserCookie(session.AccessCookie, value, session.AccessLifetime, http.SameSiteStrictMode)
}

// setAccessCookie seals the claims of the stored session sess that a sign-in
// with the method how started, and sets the access cookie. A seal that fails
// sets no access cookie and logs the error: the session works with no fresh
// fact.
func (h *Handler) setAccessCookie(ctx context.Context, w http.ResponseWriter, sess *session.Session,
	how sessionauth.SignInMethod,
) {
	// Defense in depth: newSignInState refuses a sign-in with no sealer. This
	// check stays, so that a handler with no sign-in state never panics, and
	// it does not rely on the start check.
	if h.signIn == nil || h.signIn.sealer == nil {
		return
	}

	now := h.signIn.sessions.Now().UTC().Truncate(time.Millisecond)
	claims := session.AccessClaims{
		Claims: sessionauth.ClaimsOf(*sess, how, now), IssuedAt: now, ExpiresAt: now.Add(session.AccessLifetime),
		KeyID: "",
	}

	h.sealAccessCookie(ctx, w, claims)
}

// sealAccessCookie seals claims and sets the access cookie.
func (h *Handler) sealAccessCookie(ctx context.Context, w http.ResponseWriter, claims session.AccessClaims) {
	value, err := h.signIn.sealer.SealAccess(ctx, claims)
	if err != nil {
		h.logger.WarnContext(ctx, "seal the access cookie", slog.String("error", err.Error()))

		return
	}

	http.SetCookie(w, accessCookie(value))
}

// reissueAccessCookie sets a new access cookie for a request that the stored
// session authenticated, when its access cookie belongs to that session,
// carries a fact, and expires within accessReissueWithin. The new cookie has
// the claims of the old one and a new expiry: it never moves the fact.
func (h *Handler) reissueAccessCookie(ctx context.Context, w http.ResponseWriter, caller *sessionCaller) {
	if caller == nil || caller.Access == nil || h.signIn == nil || h.signIn.sealer == nil || caller.Fresh.IsZero() {
		return
	}

	old := *caller.Access

	// Defense in depth: sessionauth gives claims only for a cookie of the
	// stored session of the request, and BindFact gave its fact. This check
	// stays, so that no claims of another session get a new expiry, and it
	// does not rely on either.
	if old.SignInID != caller.Match.Session.ID || old.PrincipalID != caller.Match.Session.PrincipalID {
		return
	}

	now := h.signIn.sessions.Now().UTC().Truncate(time.Millisecond)
	if old.ExpiresAt.Sub(now) > accessReissueWithin || !now.Before(old.ExpiresAt) {
		return
	}

	next := session.AccessClaims{
		Claims: old.Claims, IssuedAt: now, ExpiresAt: now.Add(session.AccessLifetime), KeyID: "",
	}

	h.sealAccessCookie(ctx, w, next)
}
