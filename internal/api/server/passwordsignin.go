package server

// The route of the sign-in with a password at a directory:
//
//   - POST /api/dustpan/v1/sign-in/providers/{provider}/password signs a
//     browser in with a user name and a password that the directory of the
//     provider checks (LDAP).

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"opendustpan.org/opendustpan/internal/api/apidesc"
	"opendustpan.org/opendustpan/internal/api/faultlog"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/sessionauth"
	"opendustpan.org/opendustpan/internal/signinsvc"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/mfa"
	"opendustpan.org/opendustpan/pkg/session"
)

// directorySignInPath is the path of the password sign-in of a provider.
const directorySignInPath = "/api/dustpan/v1/sign-in/providers/{provider}/password"

// tagSignIn is the tag of the sign-in routes in the description.
const tagSignIn = "sign-in"

// directorySignInOperationLabels names the password sign-in of a provider in
// the description.
func directorySignInOperationLabels() map[string]apidesc.Label {
	return map[string]apidesc.Label{
		apidesc.Pattern(http.MethodPost, directorySignInPath): apidesc.Name("signInWithProviderPassword", tagSignIn).
			WithStatus(http.StatusAccepted, http.StatusNoContent).
			WithBodies(apidesc.Typed[passwordSignInRequest]("PasswordSignInRequest"), apidesc.NoBody),
	}
}

// PasswordProvider is a sign-in provider of the configuration of the server
// that checks a user name and a password at a directory: LDAP.
type PasswordProvider struct {
	// Method checks the user name and the password. Its kind is
	// session.MethodLDAP.
	Method session.PasswordMethod
	// LDAP are the effective settings that the list of the providers shows.
	// They never hold a password.
	LDAP LDAPSettings
	// ID is the provider ID.
	ID string
	// DisplayName is the name that the console shows.
	DisplayName string
	// AutoCreate makes a principal at the first sign-in of a person.
	AutoCreate bool
	// SubjectFailureLimit is the limit of the count of the subject from
	// every source. Zero uses the default of the setting.
	SubjectFailureLimit int
	// Stored is what the method uses of a provider that the API keeps, or nil for a
	// provider of the configuration. The sign-in compares it with the stored
	// provider before it reaches the person and when it creates the session.
	Stored *session.ProviderConfig
}

// StoredDirectories finds the LDAP providers that the API keeps.
type StoredDirectories interface {
	// PasswordProvider returns the enabled stored LDAP provider id. It returns
	// false for an ID with no such provider.
	PasswordProvider(ctx context.Context, id string) (PasswordProvider, bool, error)
	// Directory returns the settings of the stored LDAP provider p that the
	// API shows. It returns false for a provider with no valid settings.
	Directory(p *session.ProviderConfig) (LDAPSettings, bool)
}

// LDAPSettings are the settings of an LDAP provider that the list of the
// providers shows. The bind password is not one of them.
type LDAPSettings struct {
	// AllowedRanges are the private-network ranges that a connection to the
	// directory may reach, in addition to public addresses.
	AllowedRanges []string
	// AllowedRangesFlag names the start flag that sets AllowedRanges.
	AllowedRangesFlag string
	// BindPasswordRef names the source of the bind password of a stored
	// provider: "env:NAME" or "file:/path". It is empty for a provider of the
	// configuration, and it never holds the password.
	BindPasswordRef string
	// BindPasswordSet reports that the provider has a bind password: for a stored
	// provider, that the operator listed BindPasswordRef.
	BindPasswordSet        bool
	URL                    string
	BindDN                 string
	BaseDN                 string
	UserFilter             string
	UserNameAttribute      string
	EmailAttribute         string
	NameAttribute          string
	Subject                string
	DisabledAttribute      string
	Groups                 string
	GroupBaseDN            string
	GroupFilter            string
	GroupMemberAttribute   string
	GroupMemberOfAttribute string
	GroupNameAttribute     string
	StartTLS               bool
	// CAFile is the path of the file with the certificate authorities of the
	// directory. Empty means the system roots.
	CAFile string
	// CABundle holds the certificate authorities of the directory of a stored
	// provider in PEM. Empty means the system roots.
	CABundle string
	// DisabledMask is the bit mask of the disabled attribute as an unsigned
	// decimal text. Empty means no mask.
	DisabledMask string
	// DisabledValues are the values of the disabled attribute that mark an
	// account as disabled.
	DisabledValues []string
	// SubjectFailureLimit is the limit of the count of the subject from
	// every source.
	SubjectFailureLimit int
	// SubjectFailureLimitSource is the layer that sets the limit: flag, env,
	// file or default.
	SubjectFailureLimitSource string
}

// providerLDAP is the LDAP settings of a provider on the wire. BindPasswordSet
// is true when the provider has a bind password; no answer holds it.
// AllowedRangesFlag names the start flag that sets AllowedRanges: no request
// sets them. BindPasswordRef and CABundle are set for a stored provider only.
type providerLDAP struct {
	AllowedRanges             []string `json:"allowedRanges"`
	AllowedRangesFlag         string   `json:"allowedRangesFlag"`
	BindPasswordRef           string   `json:"bindPasswordRef"`
	CABundle                  string   `json:"caBundle"`
	URL                       string   `json:"url"`
	BindDN                    string   `json:"bindDn"`
	BaseDN                    string   `json:"baseDn"`
	UserFilter                string   `json:"userFilter"`
	UserNameAttribute         string   `json:"userNameAttribute"`
	EmailAttribute            string   `json:"emailAttribute"`
	NameAttribute             string   `json:"nameAttribute"`
	Subject                   string   `json:"subject"`
	DisabledAttribute         string   `json:"disabledAttribute"`
	Groups                    string   `json:"groups"`
	GroupBaseDN               string   `json:"groupBaseDn"`
	GroupFilter               string   `json:"groupFilter"`
	GroupMemberAttribute      string   `json:"groupMemberAttribute"`
	GroupMemberOfAttribute    string   `json:"groupMemberOfAttribute"`
	GroupNameAttribute        string   `json:"groupNameAttribute"`
	CAFile                    string   `json:"caFile"`
	DisabledMask              string   `json:"disabledMask"`
	DisabledValues            []string `json:"disabledValues"`
	StartTLS                  bool     `json:"startTLS"`
	BindPasswordSet           bool     `json:"bindPasswordSet"`
	SubjectFailureLimit       int      `json:"subjectFailureLimit"`
	SubjectFailureLimitSource string   `json:"subjectFailureLimitSource"`
}

// Answers of the password sign-in of a provider.
var (
	// errPasswordSignInFailed is the one answer of each refused sign-in: a
	// wrong password, an unknown user, a locked name or person, a disabled
	// person and an unknown provider. The audit entry holds the real reason. A
	// body that is not valid answers errLocalUserBody. A request of another
	// site answers errSignInOtherSite, before any of these checks.
	errPasswordSignInFailed = &codedError{
		status: http.StatusUnauthorized, code: errcode.SignInFailed, args: nil,
		message: passwordWrongText,
	}
	// errPasswordSignInUnavailable is the answer when the directory does not
	// answer, when the installation does not allow its connection with no TLS, and when
	// the server cannot read the provider or its settings. The caller is anonymous, so
	// the text does not tell the cause: the audit entry has it.
	errPasswordSignInUnavailable = &codedError{
		status: http.StatusServiceUnavailable, code: errcode.SignInUnavailable, args: nil,
		message: "the sign-in provider is not available now: try again later, or ask an administrator",
	}
)

// Reasons of the audit entry of a sign-in that ends before the server has a provider.
const (
	reasonProviderSettings = "the server cannot read the settings of the sign-in provider"
	reasonProviderRead     = "the server cannot read the sign-in provider from its database"
	reasonProviderUnknown  = "the sign-in provider does not exist or is off"
)

// otherProviderActor is the actor of the audit entry of a sign-in of another
// site whose path names no configured password provider.
const otherProviderActor = "sign-in:password"

// passwordWrongText is the message of each refused password sign-in, on the
// route of a local user and on the route of a provider.
const passwordWrongText = "The user name or the password is wrong."

// errPasswordProvider reports a password provider that the handler cannot
// serve.
var errPasswordProvider = errors.New("password sign-in provider")

// passwordProvidersOf checks the password providers of cfg and returns them
// by ID. A provider needs a valid ID that no other provider has, and a method
// of the kind LDAP.
func passwordProvidersOf(cfg *SignIn) (map[string]PasswordProvider, error) {
	out := make(map[string]PasswordProvider, len(cfg.PasswordProviders))

	for i := range cfg.PasswordProviders {
		p := &cfg.PasswordProviders[i]

		switch {
		case p.Method == nil:
			return nil, fmt.Errorf("%w: method of sign-in provider %q", ErrMissingDependency, p.ID)
		case !session.ValidProviderID(p.ID) || session.ReservedProviderID(p.ID):
			return nil, fmt.Errorf("%w: the provider ID %q is not valid", errPasswordProvider, p.ID)
		case p.Method.Kind() != session.MethodLDAP:
			return nil, fmt.Errorf("%w: the method of %q is not a password method", errPasswordProvider, p.ID)
		}

		_, redirect := providerIDIn(cfg.Providers, p.ID)
		if _, twice := out[p.ID]; twice || redirect {
			return nil, fmt.Errorf("%w: two providers have the ID %q", errPasswordProvider, p.ID)
		}

		out[p.ID] = *p
	}

	return out, nil
}

// providerIDIn reports whether providers has a provider with the ID id.
func providerIDIn(providers []SignInProvider, id string) (SignInProvider, bool) {
	for i := range providers {
		if providers[i].ID == id {
			return providers[i], true
		}
	}

	return SignInProvider{
		Method: nil, Header: nil, ID: "", DisplayName: "", Issuer: "", ClientID: "", Scopes: nil, AutoCreate: false,
		Stored: nil,
	}, false
}

// directorySignInRoutes returns the route of the password sign-in of the
// providers, or none when the handler has no password provider or no password
// budget.
func (h *Handler) directorySignInRoutes() []Route {
	if h.signIn == nil || !h.signIn.hasDirectories() || h.signIn.passwords == nil {
		return nil
	}

	return []Route{{
		Method: http.MethodPost, Path: directorySignInPath, Scope: ScopePublic, Actions: nil, Resolve: nil,
		ActionsFor: nil, OpaqueDenial: false, Serve: h.providerPasswordSignIn,
	}}
}

// hasDirectories reports whether the sign-in can have an LDAP provider: one of
// the configuration, or one that the API keeps.
func (s *signInState) hasDirectories() bool {
	return len(s.passwordProviders) > 0 || s.directories != nil
}

// directory returns the LDAP provider id: a provider of the configuration, else
// an enabled stored provider. It returns false for an unknown ID.
func (s *signInState) directory(ctx context.Context, id string) (PasswordProvider, bool, error) {
	if p, ok := s.passwordProviders[id]; ok {
		return p, true, nil
	}

	var none PasswordProvider

	if _, redirect := s.providers[id]; redirect || s.directories == nil {
		return none, false, nil
	}

	p, ok, err := s.directories.PasswordProvider(ctx, id)
	if err != nil {
		return none, false, fmt.Errorf("find sign-in provider: %w", err)
	}

	return p, ok, nil
}

// providerPasswordSignIn signs a browser in with a user name and a password at
// the directory of the provider of the path. It answers 204 with the session
// cookie, or 202 with the pending cookie when the person needs a second factor.
// Each refusal spends one unit of the password budget of the source address and
// answers 401 with one text, whatever the reason: so the answer
// does not tell that a user or a provider exists, or that a person is locked
// or disabled. A directory that does not answer gets 503.
func (h *Handler) providerPasswordSignIn(
	w http.ResponseWriter, r *http.Request, _ identity.Principal, _ identity.Object,
) {
	ctx := r.Context()

	noReferrer(w)

	// Defense in depth: directorySignInRoutes mounts this route only with a
	// password provider and the password budget. This check stays so that a
	// change to the route table never serves a password check with no limit.
	if h.signIn == nil || !h.signIn.hasDirectories() || h.signIn.service == nil {
		h.writeError(ctx, w, errLocalUsersUnavailable)

		return
	}

	// Login CSRF: refuse a request of another site before the budget and
	// before any store or directory call. It spends nothing. The audit entry
	// names a fixed actor: a configured provider, or one actor for every
	// other path value, so the caller cannot open new keys of the limiter.
	if !h.admitSignInOrigin(w, r) {
		return
	}

	if err := h.admitPassword(r); err != nil {
		h.writeError(ctx, w, err)

		return
	}

	var req passwordSignInRequest
	if err := decodeLocalUserBody(w, r, &req); err != nil {
		h.failPassword(ctx)
		h.writeError(ctx, w, err)

		return
	}

	p, ok, err := h.signIn.directory(ctx, r.PathValue("provider"))
	if err != nil {
		// The person caused nothing, so the budget of the address does not
		// change.
		faultlog.LogFault(ctx, h.logger, "read the sign-in provider", faultlog.CauseUnclassified, "signin.provider")
		h.recordUnreadable(r, err)
		h.writeError(ctx, w, errPasswordSignInUnavailable)

		return
	}

	if !ok {
		h.recordSignInDenial(ctx, r, otherSignInRoute(), "provider-unknown", reasonProviderUnknown)
		h.failPassword(ctx)
		h.writeError(ctx, w, errPasswordSignInFailed)

		return
	}

	// Defense in depth: the method reads the same switch and refuses too. This
	// check stays so that no password reaches the service while the provider is
	// off, and it does not rely on the method. The person caused nothing, so
	// the budget of the address does not change.
	if p.Stored == nil && h.signIn.offReason(p.ID) != ProviderOn {
		h.writeError(ctx, w, errProviderOff)

		return
	}

	res, err := h.signIn.service.CompletePassword(ctx, &signinsvc.PasswordRequest{
		Entry: signInEntry(r, "", session.ActionSignIn),
		Provider: signinsvc.Provider{
			ID: p.ID, Kind: session.MethodLDAP, AutoCreate: p.AutoCreate, Stored: p.Stored,
			AddressSetting: p.LDAP.AllowedRangesFlag,
		},
		Method: p.Method, UserName: req.UserName, Password: session.NewPassword(req.Password),
		SubjectFailureLimit: p.SubjectFailureLimit,
	})
	if err != nil {
		h.answerPasswordError(ctx, w, err)

		return
	}

	h.answerPasswordSignIn(w, r, res)
}

// admitSignInOrigin refuses a request of another site and writes the refusal.
// It returns false when it wrote one.
func (h *Handler) admitSignInOrigin(w http.ResponseWriter, r *http.Request) bool {
	if err := h.signIn.checker.SignInFromBody(r); err != nil {
		route := h.passwordProviderRoute(r.PathValue("provider"))
		h.writeError(r.Context(), w, h.refuseSignInOrigin(r, route, err))

		return false
	}

	return true
}

// answerPasswordSignIn answers CompletePassword with the pending cookie or the
// session cookie.
func (h *Handler) answerPasswordSignIn(w http.ResponseWriter, r *http.Request, res signinsvc.Result) {
	ctx := r.Context()

	if res.Pending.Needed {
		h.answerPending(w, res.Pending)

		return
	}

	http.SetCookie(w, sessionCookie(res.Secret.Reveal(), h.sessionLength(ctx, res.Session)))
	h.setAccessCookie(ctx, w, &res.Session, sessionauth.SignInPassword)
	w.WriteHeader(http.StatusNoContent)
}

// passwordProviderRoute keeps unknown provider names out of the audit limiter keys.
func (h *Handler) passwordProviderRoute(id string) signInRoute {
	if p, ok := h.signIn.passwordProviders[id]; ok {
		return providerSignInRoute(p.ID)
	}

	return otherSignInRoute()
}

// recordUnreadable records the cause when a provider cannot be read.
func (h *Handler) recordUnreadable(r *http.Request, err error) {
	if errors.Is(err, session.ErrInvalidProvider) && session.ValidProviderID(r.PathValue("provider")) {
		h.recordSignInDenial(
			r.Context(),
			r,
			providerSignInRoute(r.PathValue("provider")),
			"provider-settings",
			reasonProviderSettings,
		)

		return
	}

	h.recordSignInDenial(r.Context(), r, otherSignInRoute(), "provider-read", reasonProviderRead)
}

// answerPasswordError answers the error of a password sign-in. A refusal has
// its audit entry already.
func (h *Handler) answerPasswordError(ctx context.Context, w http.ResponseWriter, err error) {
	if errors.Is(err, mfa.ErrUnavailable) {
		// The gate of the second factor could not decide: no session, and the
		// person caused nothing.
		h.writeError(ctx, w, errSecondFactorUnavailable)

		return
	}

	if !signinsvc.IsRefusal(err) {
		h.writeError(ctx, w, err)

		return
	}

	if errors.Is(err, session.ErrMethodUnavailable) {
		// The settings of the provider have no TLS, or the directory did not answer:
		// the person caused nothing, so the budget of the address does not change.
		h.writeError(ctx, w, errPasswordSignInUnavailable)

		return
	}

	h.failPassword(ctx)
	h.writeError(ctx, w, errPasswordSignInFailed)
}

// passwordProviderOf returns the wire form of a password provider of the
// configuration of the server, with its effective LDAP settings and never the
// bind password.
func passwordProviderOf(p *PasswordProvider, off ProviderOffReason) providerResponse {
	return providerResponse{
		CreatedAt:        nil,
		UpdatedAt:        nil,
		ID:               p.ID,
		Source:           providerSourceStatic,
		Issuer:           "",
		DisplayName:      p.DisplayName,
		ClientID:         "",
		Scopes:           []string{},
		Version:          0,
		AutoCreate:       p.AutoCreate,
		Enabled:          off == ProviderOn,
		ClientSecretSet:  false,
		IssuerRefused:    false,
		OffReason:        string(off),
		Unreadable:       []string{},
		Damage:           "",
		SettingsRefused:  false,
		Mode:             string(session.ModeLDAP),
		AuthorizationURL: "",
		TokenURL:         "",
		UserinfoURL:      "",
		Claims:           nil,
		CAS:              nil,
		Header:           nil,
		Warnings:         nil,
		LDAP:             directoryOf(&p.LDAP),
	}
}

// nonNilRanges returns ranges, or an empty list for nil, so the answer shows
// the effective value [] and not null.
func nonNilRanges(ranges []string) []string {
	if ranges == nil {
		return []string{}
	}

	return ranges
}
