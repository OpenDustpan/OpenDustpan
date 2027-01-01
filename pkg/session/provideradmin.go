package session

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/egress"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/setting"
)

// ErrProviderStatic reports a change of a provider ID that the flags, the
// environment or the configuration file of the server set: the API never
// changes or shadows such a provider.
var ErrProviderStatic = errors.New("sign-in provider comes from the configuration of the server")

// ProviderRefPrefix starts the audit object of a sign-in provider.
const ProviderRefPrefix = "sign-in-provider:"

// ProviderRef returns the audit object of the sign-in provider id.
func ProviderRef(id string) string {
	return ProviderRefPrefix + id
}

// secretScopePrefix starts the installation scope of the client secret of
// a provider.
const secretScopePrefix = "sign-in-"

// SecretScope returns the installation scope of the client secret of the
// provider id.
func SecretScope(id string) string {
	return secretScopePrefix + id
}

// SecretSealer seals and opens values of installation scopes.
// *secret.InstallationSecrets meets it. Open returns an error for a value
// that does not open.
type SecretSealer interface {
	Seal(ctx context.Context, id string, plaintext []byte) ([]byte, error)
	Open(ctx context.Context, id string, ciphertext []byte) ([]byte, error)
}

// ProviderInput is a new sign-in provider. ClientSecret is the secret
// itself: the service seals it and never stores or records it. An empty
// Mode is ModeOIDC. For ModeOAuth, an empty claim name of OAuth takes its
// default (see OAuthSettings.WithDefaultClaims). For ModeCAS, the CAS
// fields hold the settings, and ClientID, ClientSecret and Scopes are empty.
// For ModeHeader, the Header fields hold them, in the same way.
// In ModeLDAP only Directory, DisplayName and the two switches are set.
type ProviderInput struct {
	ID           string
	Mode         ProviderMode
	Issuer       string
	DisplayName  string
	ClientID     string
	ClientSecret string
	Scopes       []string
	OAuth        OAuthSettings
	// CASServerURL and CASSubjectAttribute are the settings of ModeCAS, and
	// empty for each other mode. See ProviderConfig.
	CASServerURL        string
	CASSubjectAttribute string
	// The Header fields are the settings of ModeHeader, and empty for each
	// other mode. An empty field that the preset defines takes its value. An
	// empty HeaderPreset is HeaderPresetCustom. See ProviderConfig.
	HeaderPreset         string
	HeaderName           string
	HeaderIssuer         string
	HeaderAudience       string
	HeaderKeyURL         string
	HeaderSignerARN      string
	HeaderClientID       string
	HeaderTrustedProxies []netip.Prefix
	AutoCreate           bool
	Enabled              bool
	Directory            json.RawMessage
}

// ProviderChange is a change of a sign-in provider. A nil field keeps its
// value. Version is the version that the change read. Mode cannot change:
// a Mode that differs from the stored one is refused. Directory changes a
// provider in ModeLDAP only; nil changes no setting of the directory.
type ProviderChange struct {
	Mode                 *ProviderMode
	Issuer               *string
	DisplayName          *string
	ClientID             *string
	ClientSecret         *string
	Scopes               *[]string
	OAuth                OAuthChange
	CASServerURL         *string
	CASSubjectAttribute  *string
	HeaderPreset         *string
	HeaderName           *string
	HeaderIssuer         *string
	HeaderAudience       *string
	HeaderKeyURL         *string
	HeaderSignerARN      *string
	HeaderClientID       *string
	HeaderTrustedProxies *[]netip.Prefix
	AutoCreate           *bool
	Enabled              *bool
	Version              int64
	Directory            json.RawMessage
}

// OAuthChange is a change of the OAuth settings of a provider in
// ModeOAuth. A nil field keeps its value.
type OAuthChange struct {
	AuthorizationURL *string
	TokenURL         *string
	UserinfoURL      *string
	NameClaim        *string
	UsernameClaim    *string
	EmailClaim       *string
}

// apply returns s with the fields of c that are set.
func (c OAuthChange) apply(s OAuthSettings) OAuthSettings {
	for _, f := range []struct {
		to   *string
		from *string
	}{
		{&s.AuthorizationURL, c.AuthorizationURL},
		{&s.TokenURL, c.TokenURL},
		{&s.UserinfoURL, c.UserinfoURL},
		{&s.NameClaim, c.NameClaim},
		{&s.UsernameClaim, c.UsernameClaim},
		{&s.EmailClaim, c.EmailClaim},
	} {
		if f.from != nil {
			*f.to = *f.from
		}
	}

	return s
}

// ProviderAdminConfig holds the dependencies of ProviderAdmin. Static
// lists the provider IDs that the configuration of the server sets.
// Guard is the rule of the settings that each update, disable and delete
// applies in its transaction, for example that a sign-in path remains; nil
// makes the store apply its strictest rule. Logger gets the alert of each
// change of a stored provider. Egress holds the address rules that a create and
// a change apply to the server URL of a CAS provider and to the key URL of a
// trusted header, the same rules as the requests to them. The zero value lets only
// a public address pass. CASAllowed lists the private-network ranges that a CAS
// server can be in, in addition; they never apply to a key URL. HeaderAllowed
// lists the private-network ranges that the key URL of a trusted header can be
// in, in addition; they never apply to a CAS server. PublicURL is the public
// URL of the server. A CAS provider needs one with https, so an empty PublicURL
// refuses each of them. Directory checks providers in ModeLDAP. A nil check
// refuses this mode.
type ProviderAdminConfig struct {
	Store   ProviderConfigStore
	Secrets SecretSealer
	Now     func() time.Time
	Guard   setting.Guard
	Logger  *slog.Logger
	Static  []string
	// PublicURL and CASAllowed are for a CAS provider only. HeaderAllowed is
	// for the key URL of a trusted-header provider only.
	PublicURL     string
	CASAllowed    []netip.Prefix
	HeaderAllowed []netip.Prefix
	Egress        egress.Rules
	// Directory checks a provider in ModeLDAP against the rules of the
	// installation: the syntax of each DN, filter and attribute, the addresses
	// that the operator allows and the list of the password references. It
	// returns ErrDirectoryInUse for a URL in use or an error that matches
	// ErrInvalidProvider for another refusal.
	Directory func(ctx context.Context, p ProviderConfig) error
}

// ProviderAdmin manages the sign-in providers that the API keeps. The store
// binds each provider ID to its issuer with the provider, as a start of the
// server does for a provider of the configuration. ProviderAdmin stores the
// issuer as given, because the sign-in client compares it with the issuer
// of the discovery document, and compares issuers in the form of
// NormalizeIssuer.
type ProviderAdmin struct {
	store   ProviderConfigStore
	secrets SecretSealer
	now     func() time.Time
	static  []string
	guard   setting.Guard
	logger  *slog.Logger
	// casEgress holds the address rules of the server URL of a CAS provider.
	casEgress egress.Rules
	// egress holds the address rules of the key URL of a trusted header. The
	// allowed ranges of the CAS servers are not in it.
	egress    egress.Rules
	publicURL string
	// directory is the check of the providers in ModeLDAP, or nil.
	directory func(ctx context.Context, p ProviderConfig) error
}

// NewProviderAdmin returns a ProviderAdmin. Store, Secrets and Logger
// are required.
func NewProviderAdmin(cfg ProviderAdminConfig) (*ProviderAdmin, error) {
	switch {
	case cfg.Store == nil:
		return nil, fmt.Errorf("%w: sign-in provider store", ErrMissingDependency)
	case cfg.Secrets == nil:
		return nil, fmt.Errorf("%w: installation secrets", ErrMissingDependency)
	case cfg.Logger == nil:
		// A provider admin with no logger would change a provider with no alert.
		return nil, fmt.Errorf("%w: logger of the sign-in provider alerts", ErrMissingDependency)
	}

	now := cfg.Now
	if now == nil {
		now = time.Now
	}

	casEgress := cfg.Egress
	casEgress.Allow = slices.Concat(cfg.Egress.Allow, cfg.CASAllowed)

	headerEgress := cfg.Egress
	headerEgress.Allow = slices.Concat(cfg.Egress.Allow, cfg.HeaderAllowed)

	return &ProviderAdmin{
		store: cfg.Store, secrets: cfg.Secrets, now: now, static: slices.Clone(cfg.Static),
		guard: cfg.Guard, logger: cfg.Logger, casEgress: casEgress, egress: headerEgress,
		publicURL: cfg.PublicURL,
		directory: cfg.Directory,
	}, nil
}

// Static reports whether the configuration of the server sets the
// provider id.
func (a *ProviderAdmin) Static(id string) bool {
	return slices.Contains(a.static, id)
}

// List returns the stored providers, ordered by ID.
func (a *ProviderAdmin) List(ctx context.Context) ([]ProviderConfig, error) {
	list, err := a.store.ListProviderConfigs(ctx)
	if err != nil {
		return nil, fmt.Errorf("list sign-in providers: %w", err)
	}

	return list, nil
}

// Get returns the stored provider id, or ErrProviderNotFound.
func (a *ProviderAdmin) Get(ctx context.Context, id string) (ProviderConfig, error) {
	p, err := a.store.GetProviderConfig(ctx, id)
	if err != nil {
		return ProviderConfig{}, fmt.Errorf("get sign-in provider: %w", err)
	}

	return p, nil
}

// ClientSecret opens the client secret of p.
func (a *ProviderAdmin) ClientSecret(ctx context.Context, p ProviderConfig) (string, error) {
	plain, err := a.secrets.Open(ctx, SecretScope(p.ID), p.SealedSecret)
	if err != nil {
		return "", fmt.Errorf("open the client secret of sign-in provider %s: %w", p.ID, err)
	}

	return string(plain), nil
}

// Create stores the provider of in. It returns ErrProviderStatic for an ID
// of the configuration, ErrIssuerChanged for an ID that another issuer
// used, ErrProviderExists, and ErrInvalidProvider. e is the entry of the
// caller; Create completes it and keeps its changes. The store runs reach in the
// transaction of the create and returns its error. It refuses a nil reach.
func (a *ProviderAdmin) Create(
	ctx context.Context, e audit.Entry, in ProviderInput,
	reach func(ctx context.Context, r principal.GroupReads, principals, groups []string) error,
) (ProviderConfig, error) {
	if a.Static(in.ID) {
		return ProviderConfig{}, staticError(in.ID)
	}

	mode := cmp.Or(in.Mode, ModeOIDC)
	if err := checkClientSecret(mode, in.ClientSecret); err != nil {
		return ProviderConfig{}, err
	}

	directory, err := normalizedDirectory(in.Directory)
	if err != nil {
		return ProviderConfig{}, err
	}

	at := a.now().UTC()
	in.Directory = directory
	p := initialProviderConfig(&in, mode, at)
	if err := a.validate(p); err != nil {
		return ProviderConfig{}, err
	}

	if mode.hasClient() || mode == ModeLDAP {
		if err := a.prepare(ctx, &p, in.ClientSecret); err != nil {
			return ProviderConfig{}, err
		}
	}

	changes := createdChanges(p)
	if err := a.store.CreateProviderConfig(ctx, p, providerEntry(e, at, p.ID, changes), reach); err != nil {
		return ProviderConfig{}, writeError("create", err)
	}

	a.alert(ctx, p.ID, alertCreate, changes)

	return p, nil
}

// initialProviderConfig applies the defaults before validation and sealing.
func initialProviderConfig(in *ProviderInput, mode ProviderMode, at time.Time) ProviderConfig {
	p := ProviderConfig{
		CreatedAt:            at,
		UpdatedAt:            at,
		ID:                   in.ID,
		Mode:                 mode,
		Issuer:               in.Issuer,
		DisplayName:          in.DisplayName,
		ClientID:             in.ClientID,
		SealedSecret:         nil,
		Scopes:               cleanScopes(in.Scopes),
		OAuth:                in.OAuth,
		CASServerURL:         in.CASServerURL,
		CASSubjectAttribute:  in.CASSubjectAttribute,
		HeaderPreset:         in.HeaderPreset,
		HeaderName:           in.HeaderName,
		HeaderIssuer:         in.HeaderIssuer,
		HeaderAudience:       in.HeaderAudience,
		HeaderKeyURL:         in.HeaderKeyURL,
		HeaderSignerARN:      in.HeaderSignerARN,
		HeaderClientID:       in.HeaderClientID,
		HeaderTrustedProxies: slices.Clone(in.HeaderTrustedProxies),
		Unreadable:           nil,
		Version:              1,
		AutoCreate:           in.AutoCreate,
		Enabled:              in.Enabled,
		Directory:            in.Directory,
	}

	if p.Mode == ModeOAuth {
		p.OAuth = p.OAuth.WithDefaultClaims()
	}

	if p.Mode == ModeLDAP {
		p.SealedSecret = []byte{}
	}

	if p.Mode == ModeHeader {
		p = p.withHeaderDefaults()
	}

	// The placeholder secret passes the length check. A mode with no client has no
	// secret, so nothing is sealed for it.
	if mode.hasClient() {
		p.SealedSecret = []byte{0}
	}

	return p
}

// checkClientSecret refuses an empty client secret for a mode with a client,
// and any client secret for a mode with none.
func checkClientSecret(mode ProviderMode, clientSecret string) error {
	switch {
	case mode.hasClient() && clientSecret == "":
		return fmt.Errorf("%w: the client secret is required", ErrInvalidProvider)
	case !mode.hasClient() && clientSecret != "":
		return fmt.Errorf("%w: a provider in the mode %q has no client secret", ErrInvalidProvider, mode)
	default:
		return nil
	}
}

// CheckDirectoryURL asks the check of the installation for the stored provider id
// with another directory URL, before a rebind. It checks nothing for an ID with
// no stored provider in ModeLDAP: the start checks a provider of the
// configuration. A URL in use returns ErrDirectoryInUse. A stored password
// reference for another directory returns ErrDirectoryPassword alone.
// Other URL refusals match ErrInvalidProvider.
func (a *ProviderAdmin) CheckDirectoryURL(ctx context.Context, id, url string) error {
	if !ValidProviderID(id) || a.Static(id) {
		return nil
	}

	p, err := a.Get(ctx, id)
	if errors.Is(err, ErrProviderNotFound) {
		return nil
	}

	if err != nil {
		return err
	}

	if p.Mode != ModeLDAP {
		return nil
	}

	if p.Directory, err = directoryAt(p.Directory, url); err != nil {
		return err
	}

	invalid := p.Validate()
	if invalid != nil {
		return invalid
	}

	err = a.checkDirectory(ctx, p)
	if errors.Is(err, ErrDirectoryPassword) {
		return directoryPasswordError{id: id}
	}

	return err
}

// directoryPasswordError is the refusal of a rebind to a directory that the
// operator did not list with the password reference of the provider.
type directoryPasswordError struct{ id string }

func (e directoryPasswordError) Error() string {
	return fmt.Sprintf("%s: sign-in provider %q keeps its directory, so ask the operator to add the entry "+
		"<new directory URL>=<reference> to --stored-ldap-password-refs and to restart the server", ErrDirectoryPassword, e.id)
}

// Unwrap returns ErrDirectoryPassword.
func (directoryPasswordError) Unwrap() error { return ErrDirectoryPassword }

// Update applies c to the provider id. It returns ErrProviderStatic,
// ErrProviderNotFound, ErrProviderChanged when the provider has another
// version than c.Version, ErrIssuerChanged for an issuer that the ID did
// not have, and ErrInvalidProvider. A change to a directory can also return
// ErrDirectoryURLFixed, ErrDirectorySubjectFixed, ErrDirectoryInUse or
// ErrDirectoryPassword. The store runs reach for a change that needs it
// (see ProviderConfig.NeedsReach) and returns its error.
// The second result is true when the change
// disabled the provider for a temporary administrator, and no site
// administrator whose role has no end can sign in now.
func (a *ProviderAdmin) Update(
	ctx context.Context,
	e audit.Entry,
	id string,
	c ProviderChange,
	reach func(ctx context.Context, r principal.GroupReads, principals, groups []string) error,
) (ProviderConfig, bool, error) {
	if a.Static(id) {
		return ProviderConfig{}, false, staticError(id)
	}

	old, err := a.store.GetProviderConfig(ctx, id)
	if err != nil {
		return ProviderConfig{}, false, fmt.Errorf("get sign-in provider: %w", err)
	}

	err = checkChange(old, c)
	if err != nil {
		return ProviderConfig{}, false, err
	}

	at := a.now().UTC()

	p, err := applyChange(old, c)
	if err != nil {
		return ProviderConfig{}, false, err
	}

	p.UpdatedAt, p.Version = maxTime(at, old.UpdatedAt), old.Version+1

	// A change that only disables the provider sets no field, so it checks
	// no field. A stored row that the current rules refuse, from an older
	// version or a restored backup, must still be possible to disable.
	// Any other change validates the whole merged row.
	disable, err := a.checkMerged(old, p, c)
	if err != nil {
		return ProviderConfig{}, false, err
	}

	// A disable of a provider that is already disabled changes nothing, so
	// it writes no row, no audit entry and no new version.
	if disable && !old.Enabled {
		return old, false, nil
	}

	// A disable must also work for a directory that the installation refuses now.
	if !disable {
		if err := a.checkDirectory(ctx, p); err != nil {
			return ProviderConfig{}, false, err
		}
	}

	return a.write(ctx, e, &writeInput{old: old, p: p, c: c, at: at, disable: disable, reach: reach})
}

// disablesOnly reports whether the change from old to p, made by c, sets the
// provider to disabled and nothing else: p equals old except for the flag,
// the update time and the version, and the change holds no new client secret.
// It compares the whole record, so a field that a later version adds counts
// as a change and the general write stays in charge of it.
func disablesOnly(old, p ProviderConfig, c ProviderChange) bool {
	if p.Enabled || c.ClientSecret != nil {
		return false
	}

	same := p
	same.Enabled = old.Enabled
	same.UpdatedAt = old.UpdatedAt
	same.Version = old.Version

	return reflect.DeepEqual(same, old)
}

// checkChange refuses c when old has another version than the change
// read, or when c changes the mode.
func checkChange(old ProviderConfig, c ProviderChange) error {
	if old.Version != c.Version {
		return fmt.Errorf("%w: %s has version %d, the change read version %d",
			ErrProviderChanged, old.ID, old.Version, c.Version)
	}

	if c.Mode != nil && *c.Mode != old.Mode {
		return fmt.Errorf("%w: sign-in provider %q has the mode %q, and a mode cannot change, "+
			"so make a new provider with a new ID", ErrInvalidProvider, old.ID, old.Mode)
	}

	return checkDirectoryChange(old, c)
}

// checkDirectoryChange refuses a change of a setting that the mode of old does
// not have, and a change of the URL or of the subject attribute of a directory.
func checkDirectoryChange(old ProviderConfig, c ProviderChange) error {
	switch {
	case old.Mode != ModeLDAP && c.Directory != nil:
		return fmt.Errorf(
			"%w: only a provider in the mode %q has the settings of a directory",
			ErrInvalidProvider,
			ModeLDAP,
		)
	case old.Mode == ModeLDAP && c.ClientSecret != nil:
		return fmt.Errorf("%w: a provider in the mode %q has no client secret", ErrInvalidProvider, ModeLDAP)
	case c.Directory == nil:
		return nil
	default:
		return checkFixedDirectory(old.ID, old.Directory, c.Directory)
	}
}

// Delete deletes the provider id. It returns ErrProviderStatic,
// ErrProviderNotFound, and ErrProviderInUse while a principal has a
// subject of the provider.
func (a *ProviderAdmin) Delete(ctx context.Context, e audit.Entry, id string) error {
	if a.Static(id) {
		return staticError(id)
	}

	at := a.now().UTC()
	if err := a.store.DeleteProviderConfig(ctx, id, providerEntry(e, at, id, nil), a.guard); err != nil {
		// The text of this refusal goes to the caller as it is.
		if inUse, ok := errors.AsType[inUseError](err); ok {
			return inUse
		}

		return fmt.Errorf("delete sign-in provider: %w", err)
	}

	a.alert(ctx, id, alertDelete, nil)

	return nil
}

// validate returns ErrInvalidProvider when p is not valid, or when the egress
// rules of a refuse the URL that the server calls for p, for example a private or
// a loopback address, or when a CAS provider has no public URL with https. No
// sign-in through such a provider can work.
//
// Defense in depth: the client of the method checks the URL and the address again
// at each request. This check does not see the address of a host name and does not
// replace them. It stays so that the API never stores a URL that the server must
// not call.
func (a *ProviderAdmin) validate(p ProviderConfig) error {
	if err := p.Validate(); err != nil {
		return err
	}

	if p.Mode == ModeCAS {
		return a.validateCASURLs(p)
	}

	if p.Mode == ModeHeader {
		if err := a.egress.CheckURL(p.HeaderKeyURL, egress.HTTPSOnly); err != nil {
			return fmt.Errorf("%w: the key URL: %w (--header-allowed-ranges can open a private-network range)",
				ErrInvalidProvider, err)
		}
	}

	return nil
}

// validateCASURLs returns ErrInvalidProvider when the server has no public URL with
// https, or when the egress rules of a CAS server refuse the server URL of p.
func (a *ProviderAdmin) validateCASURLs(p ProviderConfig) error {
	if !strings.HasPrefix(a.publicURL, schemeHTTPS+"://") {
		return fmt.Errorf("%w: a CAS provider needs a public URL with https: set --public-url "+
			"(DUSTPAN_PUBLIC_URL) and start the server again", ErrInvalidProvider)
	}

	if err := a.casEgress.CheckURL(p.CASServerURL, egress.HTTPSOnly); err != nil {
		return fmt.Errorf("%w: the CAS server URL: %w (--cas-allowed-ranges can open a private-network range)",
			ErrInvalidProvider, err)
	}

	return nil
}

// checkMerged reports whether c only disables the provider, and validates the
// merged row p when it does not. A change that only disables the provider
// sets no field, so it checks no field.
func (a *ProviderAdmin) checkMerged(old, p ProviderConfig, c ProviderChange) (bool, error) {
	if disablesOnly(old, p, c) {
		return true, nil
	}

	return false, a.validate(p)
}

// prepare seals clientSecret into the new provider p. A provider in ModeLDAP has
// no client secret: prepare checks its settings and that no other stored provider
// has its directory.
func (a *ProviderAdmin) prepare(ctx context.Context, p *ProviderConfig, clientSecret string) error {
	if p.Mode == ModeLDAP {
		if clientSecret != "" {
			return fmt.Errorf("%w: a provider in the mode %q has no client secret", ErrInvalidProvider, ModeLDAP)
		}

		if err := a.checkDirectory(ctx, *p); err != nil {
			return err
		}

		return a.checkDirectoryFree(ctx, p)
	}

	sealed, err := a.secrets.Seal(ctx, SecretScope(p.ID), []byte(clientSecret))
	if err != nil {
		return fmt.Errorf("seal the client secret of sign-in provider %s: %w", p.ID, err)
	}

	p.SealedSecret = sealed

	return nil
}

// checkDirectory asks the check of the installation for a provider in ModeLDAP.
// It refuses the mode when the server has no check.
func (a *ProviderAdmin) checkDirectory(ctx context.Context, p ProviderConfig) error {
	if p.Mode != ModeLDAP {
		return nil
	}

	if a.directory == nil {
		return fmt.Errorf("%w: this server has no sign-in method for the mode %q", ErrInvalidProvider, ModeLDAP)
	}

	if err := a.directory(ctx, p); err != nil {
		return fmt.Errorf("check the directory of sign-in provider %s: %w", p.ID, err)
	}

	return nil
}

// checkDirectoryFree refuses the new provider p when another stored provider has
// its directory URL, before the ID gets a record. The unique index of the store
// refuses the second of two creates that run at the same time.
func (a *ProviderAdmin) checkDirectoryFree(ctx context.Context, p *ProviderConfig) error {
	list, err := a.List(ctx)
	if err != nil {
		return err
	}

	url := p.Binding().DirectoryURL

	for i := range list {
		if list[i].Mode == ModeLDAP && list[i].Binding().DirectoryURL == url && list[i].ID != p.ID {
			return DirectoryInUse(p.ID, list[i].ID)
		}
	}

	return nil
}

// writeInput is a change that passed its checks: p is old with c applied, at
// is the time of the change, and disable is true when c only disables the
// provider. reach is the check of the caller for the store.
type writeInput struct {
	reach   func(ctx context.Context, r principal.GroupReads, principals, groups []string) error
	at      time.Time
	old, p  ProviderConfig
	c       ProviderChange
	disable bool
}

// write seals the new client secret of c and writes p with an audit entry. The
// store binds the issuer of p in the same transaction.
func (a *ProviderAdmin) write(ctx context.Context, e audit.Entry, in *writeInput) (ProviderConfig, bool, error) {
	old, p, c, at, disable, id := in.old, in.p, in.c, in.at, in.disable, in.p.ID

	if err := a.sealChange(ctx, &p, c); err != nil {
		return ProviderConfig{}, false, err
	}

	changes := changedChanges(old, p)
	if c.ClientSecret != nil {
		changes = append(changes, secretChanged())
	}

	entry := providerEntry(e, at, id, changes)

	// A change that only disables the provider takes the narrowing write,
	// which works in maintenance mode. Any other change, also one that
	// disables and changes a setting, takes the general write.
	var (
		storeErr error
		noneLeft bool
	)

	if disable {
		noneLeft, storeErr = a.store.DisableProviderConfig(ctx, p, entry, a.guard)
	} else {
		storeErr = a.store.UpdateProviderConfig(ctx, p, entry, a.guard, in.reach)
	}

	if storeErr != nil {
		return ProviderConfig{}, false, writeError("update", storeErr)
	}

	a.alert(ctx, id, alertChange, changes)

	return p, noneLeft, nil
}

// Kinds of a change of a provider in its alert.
const (
	alertCreate = "create"
	alertChange = "change"
	alertDelete = "delete"
)

// alert writes the WARN line of a change of the provider id that the store
// committed with its audit entry. A provider decides who can sign in, so each
// change of one is an alert. The line holds the names of the changed settings
// and never a value: the audit entry holds the values that are not secret.
func (a *ProviderAdmin) alert(ctx context.Context, id, kind string, changes []audit.Change) {
	keys := make([]string, 0, len(changes))
	for _, c := range changes {
		keys = append(keys, c.Key)
	}

	a.logger.WarnContext(ctx, "sign-in provider changed", slog.String("provider", id), slog.String("change", kind),
		slog.Any("keys", keys))
}

// sealChange seals the new client secret of c into p, when c has one.
func (a *ProviderAdmin) sealChange(ctx context.Context, p *ProviderConfig, c ProviderChange) error {
	if c.ClientSecret == nil {
		return nil
	}

	if err := checkClientSecret(p.Mode, *c.ClientSecret); err != nil {
		return err
	}

	sealed, err := a.secrets.Seal(ctx, SecretScope(p.ID), []byte(*c.ClientSecret))
	if err != nil {
		return fmt.Errorf("seal the client secret of sign-in provider %s: %w", p.ID, err)
	}

	p.SealedSecret = sealed

	return nil
}

// writeError returns the error of a store write. The refusal of another issuer
// is one sentence for the administrator, so it keeps its text.
func writeError(verb string, err error) error {
	if errors.Is(err, ErrIssuerChanged) {
		return err
	}

	return fmt.Errorf("%s sign-in provider: %w", verb, err)
}

// staticError is the refusal of a change of a provider of the
// configuration. Its text is one sentence that says where to change it.
func staticError(id string) error {
	return fmt.Errorf("%w: sign-in provider %q comes from the flags, the environment or the configuration file of "+
		"the server, so change it there", ErrProviderStatic, id)
}

// inUseError is the refusal of a delete of a provider with principals. Its
// text is one sentence that names their number and says to disable the
// provider instead.
type inUseError struct {
	id         string
	principals int64
}

// InUse returns the refusal of a delete of the provider id, which has the
// number principals of principals. It matches ErrProviderInUse. A store
// returns it from the transaction that counted them.
func InUse(id string, principals int64) error {
	return inUseError{id: id, principals: principals}
}

func (e inUseError) Error() string {
	noun := "principals"
	if e.principals == 1 {
		noun = "principal"
	}

	return fmt.Sprintf("sign-in provider %q has %d %s, so disable it with PATCH and \"enabled\": false "+
		"instead of a delete", e.id, e.principals, noun)
}

// Unwrap returns ErrProviderInUse.
func (inUseError) Unwrap() error { return ErrProviderInUse }

// applyChange returns old with the fields of c that are set.
func applyChange(old ProviderConfig, c ProviderChange) (ProviderConfig, error) {
	directory, err := changedDirectory(old.Directory, c.Directory)
	if err != nil {
		return ProviderConfig{}, err
	}

	p := old
	p.Scopes = slices.Clone(old.Scopes)

	if c.Issuer != nil {
		p.Issuer = *c.Issuer
	}

	if c.DisplayName != nil {
		p.DisplayName = *c.DisplayName
	}

	if c.ClientID != nil {
		p.ClientID = *c.ClientID
	}

	if c.Scopes != nil {
		p.Scopes = cleanScopes(*c.Scopes)
		p.Unreadable = without(p.Unreadable, SettingScopes)
	}

	if c.AutoCreate != nil {
		p.AutoCreate = *c.AutoCreate
	}

	if c.Enabled != nil {
		p.Enabled = *c.Enabled
	}

	p.OAuth = c.OAuth.apply(old.OAuth)
	p.Directory = directory

	if c.CASServerURL != nil {
		p.CASServerURL = *c.CASServerURL
	}

	if c.CASSubjectAttribute != nil {
		p.CASSubjectAttribute = *c.CASSubjectAttribute
	}

	return c.applyHeader(p), nil
}

// without returns a copy of names with no name, or nil when none is left.
func without(names []string, name string) []string {
	var out []string

	for _, n := range names {
		if n != name {
			out = append(out, n)
		}
	}

	return out
}

// applyHeader returns p with the header settings of c that are set.
func (c ProviderChange) applyHeader(p ProviderConfig) ProviderConfig {
	for _, f := range []struct {
		from *string
		to   *string
	}{
		{c.HeaderPreset, &p.HeaderPreset},
		{c.HeaderName, &p.HeaderName},
		{c.HeaderIssuer, &p.HeaderIssuer},
		{c.HeaderAudience, &p.HeaderAudience},
		{c.HeaderKeyURL, &p.HeaderKeyURL},
		{c.HeaderSignerARN, &p.HeaderSignerARN},
		{c.HeaderClientID, &p.HeaderClientID},
	} {
		if f.from != nil {
			*f.to = *f.from
		}
	}

	p.HeaderTrustedProxies = slices.Clone(p.HeaderTrustedProxies)
	if c.HeaderTrustedProxies != nil {
		p.HeaderTrustedProxies = slices.Clone(*c.HeaderTrustedProxies)
		p.Unreadable = without(p.Unreadable, SettingTrustedProxies)
	}

	return p
}

// cleanScopes returns scopes with no duplicate, in their order, and never
// nil.
func cleanScopes(scopes []string) []string {
	out := make([]string, 0, len(scopes))

	for _, s := range scopes {
		if !slices.Contains(out, s) {
			out = append(out, s)
		}
	}

	return out
}

func maxTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return b
	}

	return a
}

// providerEntry completes the entry e of the caller for a change of the
// provider id at the time at. It keeps the changes of the caller and adds
// changes.
func providerEntry(e audit.Entry, at time.Time, id string, changes []audit.Change) audit.Entry {
	e.At = at
	e.Namespace = audit.ServerScope
	e.Kind = audit.KindChange
	e.Outcome = audit.OutcomeSuccess
	e.Object = ProviderRef(id)
	e.Changes = append(slices.Clone(e.Changes), changes...)

	return e
}

// secretSet is the recorded value of a client secret: never the secret.
const secretSet = "set"

// createdChanges records the values of a new provider, with no old value.
// The client secret is only "set", and a provider with none has no such value.
func createdChanges(p ProviderConfig) []audit.Change {
	fields := providerFields()
	out := make([]audit.Change, 0, len(fields)+1)

	for _, f := range fields {
		if (f.optional || p.Mode == ModeLDAP) && f.value(p) == "" {
			continue
		}

		out = append(out, audit.Change{Key: f.key, Old: nil, New: f.value(p), Layer: "", TakesEffect: ""})
	}

	if len(p.SealedSecret) == 0 {
		return out
	}

	return append(out, audit.Change{Key: "clientSecret", Old: nil, New: secretSet, Layer: "", TakesEffect: ""})
}

// changedChanges records the fields that differ between old and p, with
// both values.
func changedChanges(old, p ProviderConfig) []audit.Change {
	var out []audit.Change

	for _, f := range providerFields() {
		before, after := f.value(old), f.value(p)
		if before != after {
			out = append(out, audit.Change{Key: f.key, Old: &before, New: after, Layer: "", TakesEffect: ""})
		}
	}

	return out
}

// secretChanged records a new client secret: "set" before and after,
// never the secret.
func secretChanged() audit.Change {
	before := secretSet

	return audit.Change{Key: "clientSecret", Old: &before, New: secretSet, Layer: "", TakesEffect: ""}
}

// providerField is one recorded field of a provider, by its name in the
// API. A create does not record an optional field with no value.
type providerField struct {
	value    func(ProviderConfig) string
	key      string
	optional bool
}

// providerFields returns the recorded fields of a provider.
func providerFields() []providerField {
	return append([]providerField{
		{key: "mode", value: func(p ProviderConfig) string { return string(p.Mode) }, optional: false},
		{key: "issuer", value: func(p ProviderConfig) string { return p.Issuer }, optional: true},
		{key: "displayName", value: func(p ProviderConfig) string { return p.DisplayName }, optional: false},
		{key: "clientID", value: func(p ProviderConfig) string { return p.ClientID }, optional: true},
		{key: "scopes", value: func(p ProviderConfig) string { return strings.Join(p.Scopes, " ") }, optional: false},
		{
			key:      "autoCreate",
			value:    func(p ProviderConfig) string { return strconv.FormatBool(p.AutoCreate) },
			optional: false,
		},
		{
			key:      "enabled",
			value:    func(p ProviderConfig) string { return strconv.FormatBool(p.Enabled) },
			optional: false,
		},
		{
			key:      "authorizationURL",
			value:    func(p ProviderConfig) string { return p.OAuth.AuthorizationURL },
			optional: true,
		},
		{key: "tokenURL", value: func(p ProviderConfig) string { return p.OAuth.TokenURL }, optional: true},
		{key: "userinfoURL", value: func(p ProviderConfig) string { return p.OAuth.UserinfoURL }, optional: true},
		{key: "claims.name", value: func(p ProviderConfig) string { return p.OAuth.NameClaim }, optional: true},
		{key: "claims.username", value: func(p ProviderConfig) string { return p.OAuth.UsernameClaim }, optional: true},
		{key: "claims.email", value: func(p ProviderConfig) string { return p.OAuth.EmailClaim }, optional: true},
		{key: "cas.serverURL", value: func(p ProviderConfig) string { return p.CASServerURL }, optional: true},
		{
			key:      "cas.subjectAttribute",
			value:    func(p ProviderConfig) string { return p.CASSubjectAttribute },
			optional: true,
		},
		{key: "header.preset", value: func(p ProviderConfig) string { return p.HeaderPreset }, optional: true},
		{key: "header.name", value: func(p ProviderConfig) string { return p.HeaderName }, optional: true},
		{key: "header.issuer", value: func(p ProviderConfig) string { return p.HeaderIssuer }, optional: true},
		{key: "header.audience", value: func(p ProviderConfig) string { return p.HeaderAudience }, optional: true},
		{key: "header.keyURL", value: func(p ProviderConfig) string { return p.HeaderKeyURL }, optional: true},
		{key: "header.signerArn", value: func(p ProviderConfig) string { return p.HeaderSignerARN }, optional: true},
		{key: "header.clientID", value: func(p ProviderConfig) string { return p.HeaderClientID }, optional: true},
		{key: "header.trustedProxies", value: headerProxiesText, optional: true},
	}, directoryFields()...)
}

// headerProxiesText returns the proxy list of p as the audit entry shows it.
func headerProxiesText(p ProviderConfig) string {
	list := make([]string, 0, len(p.HeaderTrustedProxies))
	for _, proxy := range p.HeaderTrustedProxies {
		list = append(list, proxy.String())
	}

	return strings.Join(list, " ")
}
