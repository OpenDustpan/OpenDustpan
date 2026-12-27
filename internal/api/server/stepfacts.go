package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/mfasvc"
	"opendustpan.org/opendustpan/internal/sessionauth"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/localuser"
	"opendustpan.org/opendustpan/pkg/mfa"
	"opendustpan.org/opendustpan/pkg/session"
)

// errNoFactorStep is the refusal of a step for a person who has no step that
// counts: no factor, no SSO sign-in, and a password that does not count. The
// server does not skip the step.
var errNoFactorStep = &codedError{
	status: http.StatusForbidden, code: errcode.MFAFreshStepRequired, args: nil,
	message: "this change needs a fresh step with a factor, and this person has no factor; " +
		"enroll a passkey with POST " + passkeyBeginPath + ", then do the step",
}

// stepVerdict checks the fresh fact of the session of caller at now under
// window. It reads the factors of the person and the providers of the
// installation only when the fact does not pass without them: those facts
// change only whether a password counts, and which refusal a stale fact gets.
// It also returns the facts that it read. An error of a lookup returns the
// error: the caller refuses the step.
func (h *Handler) stepVerdict(
	r *http.Request, caller *sessionCaller, now time.Time, window time.Duration,
) (sessionauth.StepVerdict, sessionauth.StepFacts, error) {
	ctx := r.Context()

	method, err := h.signIn.methods(ctx, caller.Match.Session.Provider)
	if err != nil {
		return sessionauth.StepRefused, sessionauth.StepFacts{}, err
	}

	facts := sessionauth.StepFacts{
		Owner: caller.Match.Owner.Kind, Method: method, HasFactor: true, SSOProviderExists: true,
		// The installation has no setting for mfa.requireForAll yet, so its
		// effective value is the default of the MFA policy.
		RequireForAll: mfa.DefaultPolicy().RequireForAll,
	}

	// With a factor and an SSO provider, a password never counts. So a fact
	// that passes here passes with each value of the two facts.
	if v := sessionauth.CheckStep(caller.Fresh, facts, now, window); v == sessionauth.StepPassed {
		return v, facts, nil
	}

	// For OIDC, SAML and CAS, the provider gives a step and a password never
	// counts, so the two facts change nothing.
	if method == sessionauth.StepMethodSSO {
		return sessionauth.CheckStep(caller.Fresh, facts, now, window), facts, nil
	}

	if facts.HasFactor, err = h.hasFactor(r, caller); err != nil {
		return sessionauth.StepRefused, facts, err
	}

	// Only a local or directory password reads the providers.
	if method == sessionauth.StepMethodLocal || method == sessionauth.StepMethodDirectory {
		if facts.SSOProviderExists, err = h.ssoProviderExists(ctx); err != nil {
			return sessionauth.StepRefused, facts, err
		}
	}

	return sessionauth.CheckStep(caller.Fresh, facts, now, window), facts, nil
}

// StepMethod returns the group of the sign-in method of the provider id of a
// session. An unknown provider, for example one that was deleted, returns
// sessionauth.StepMethodUnknown, which gives no step.
func (s *SignIn) StepMethod(ctx context.Context, id string) (sessionauth.StepMethod, error) {
	if id == localuser.ProviderID {
		return sessionauth.StepMethodLocal, nil
	}

	for i := range s.PasswordProviders {
		if s.PasswordProviders[i].ID == id {
			return sessionauth.StepMethodDirectory, nil
		}
	}

	if p, ok := providerIDIn(s.Providers, id); ok {
		return sessionauth.StepMethodOf(p.Kind()), nil
	}

	if s.Admin == nil || id == session.DevProviderID {
		return sessionauth.StepMethodUnknown, nil
	}

	p, err := s.Admin.Get(ctx, id)
	if errors.Is(err, session.ErrProviderNotFound) {
		return sessionauth.StepMethodUnknown, nil
	}

	if err != nil {
		return sessionauth.StepMethodUnknown, fmt.Errorf("read the sign-in provider of the session: %w", err)
	}

	if p.Mode == session.ModeOIDC || p.Mode == session.ModeCAS {
		return sessionauth.StepMethodSSO, nil
	}

	// A stored provider in another mode is plain OAuth 2.0 or the trusted
	// header of a proxy, which prove no new authentication. An unknown mode of
	// another version gets the same rule: only a factor counts.
	return sessionauth.StepMethodOwnFactor, nil
}

// hasFactor reports whether the person of caller has enrolled a factor.
// Passkeys are the only factor that the server enrolls now. With no passkey
// service, the person cannot enroll one.
func (h *Handler) hasFactor(r *http.Request, caller *sessionCaller) (bool, error) {
	if h.passkeys == nil {
		return false, nil
	}

	owner := identity.Principal{
		TemporaryAdministrator: false, TemporaryExpiresAt: time.Time{}, Subject: caller.Match.Owner.Subject,
		DisplayName: caller.Match.Owner.DisplayName, Admin: false, TokenID: "", TokenExpiresAt: time.Time{},
		Kind: identity.KindPerson, Credential: identity.CredentialSession, JobID: "",
	}

	// The Actor has no Fresh: this read is part of the fresh check itself.
	keys, err := h.passkeys.Passkeys(r.Context(), mfasvc.Actor{
		Entry: callerEntry(r, owner, identity.ActionCallerRead), PrincipalID: caller.Match.Owner.ID,
		SessionID: caller.Match.Session.ID, Caller: nil, SignedInAt: time.Time{}, Fresh: false,
	})
	if err != nil {
		return false, fmt.Errorf("read the factors of the person: %w", err)
	}

	return len(keys) > 0, nil
}

// ssoProviderExists reports whether the installation has a sign-in provider
// of an identity provider: one of the configuration, or a stored provider that
// can sign a person in. A damaged provider does not count: a person can then sign
// in with the password only, and must be able to repair it.
func (h *Handler) ssoProviderExists(ctx context.Context) (bool, error) {
	if len(h.signIn.providers) > 0 {
		return true, nil
	}

	if h.signIn.admin == nil {
		return false, nil
	}

	list, err := h.signIn.admin.List(ctx)
	if err != nil {
		return false, fmt.Errorf("read the sign-in providers: %w", err)
	}

	for i := range list {
		if list[i].CanSignIn() {
			return true, nil
		}
	}

	return false, nil
}
