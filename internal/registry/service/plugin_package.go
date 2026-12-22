package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"opendustpan.org/opendustpan/internal/registry/pluginurl"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/registry"
	"opendustpan.org/opendustpan/pkg/tempadmin"
)

// LatestVersion is the version of a package request that asks for the highest
// version that the index shows.
const LatestVersion = "latest"

// Reasons of the audit entries of the signed plugin URLs.
const (
	reasonURLIssued      = "plugin download URL issued"
	reasonNoSigner       = "no session key ring signs plugin download URLs"
	reasonKeysStale      = "the session key ring cannot give a key"
	reasonNamespaceMoved = "the namespace of the URL was deleted and made again"
	reasonGrantsRead     = "the grants of the principal cannot be read"
	reasonPrincipalRead  = "the principal record cannot be read"
	reasonPrincipalMoved = "the principal of the URL has no record that is active"
)

// Values of the change registry.readGrants when no stored grant gives the
// read action.
const (
	grantsAdministrator = "administrator"
	grantsNone          = "none"
)

var (
	// ErrNoSigner reports a service with no signer of plugin URLs: the server
	// has no session key ring. The caller answers 503.
	ErrNoSigner = errors.New("the server has no session key ring to sign a plugin download URL")
	// errPrincipalMoved reports a principal that a URL cannot be bound to: its
	// record is gone or disabled, or it never had one. The caller answers it as
	// an unknown release.
	errPrincipalMoved = fmt.Errorf("%w: the principal of the URL has no active record", registry.ErrNotFound)
	// errURLAudit reports an issue whose audit entry could not be written. The
	// service gives out no URL that the audit log does not name.
	errURLAudit = errors.New("the issue of the plugin download URL cannot be recorded in the audit log")
)

// PluginPackageRequest names one version of a plugin for the registry lookup
// of the Pulumi CLI. Version is a version or LatestVersion. Every field comes
// from outside the process.
type PluginPackageRequest struct {
	Namespace namespace.Name
	Name      string
	Version   string
}

// PluginPackage is the answer of the registry lookup: the version that the
// request selected, its publish time, and the signed URL of its archives.
type PluginPackage struct {
	Namespace   namespace.Name
	Name        string
	Version     string
	PublishedAt time.Time
	URL         pluginurl.URL
}

// validPackageRequest reports whether the fields of req are in their
// allowlists: a namespace name, a plugin name of the registry rules, and a
// version or LatestVersion.
func validPackageRequest(req PluginPackageRequest) bool {
	if _, err := namespace.ParseName(req.Namespace.String()); err != nil {
		return false
	}

	addr := registry.Address{Namespace: req.Namespace, Kind: registry.KindPlugin, Name: req.Name, System: ""}

	return addr.Validate() == nil && (req.Version == LatestVersion || registry.ValidateVersion(req.Version) == nil)
}

// ResolvePluginPackage selects the version of req and signs the download URL
// of its archives for c. LatestVersion selects the highest version in the
// index (published or deprecated). An exact version resolves in each state
// but revoked, so a pinned install of a retracted version keeps working.
//
// It returns identity.ErrUnauthenticated for a caller with no subject,
// ErrNoSigner for a service with no signer, registry.ErrNotFound for a request
// outside its allowlists, an unknown namespace, plugin or version, a revoked
// version and a caller without the registry read action, ErrAuthorizeFailed,
// and an error that wraps pluginurl.ErrUnavailable when the session key ring
// cannot sign now. Each refusal writes its audit entry. The issue writes one
// entry with the issuance ID, the key ID and the expiry, and never the token.
func (s *Service) ResolvePluginPackage(
	ctx context.Context, c *Caller, req PluginPackageRequest,
) (PluginPackage, error) {
	var none PluginPackage

	if err := c.check(); err != nil {
		return none, err
	}

	// Defense in depth: the server does not start a registry with no session
	// key ring. This check stays so that a program that builds the service
	// with no signer gets a refusal, not a URL that no one can check. It does
	// not rely on the start check of the server.
	if s.pluginURLs == nil {
		s.denyServerLimited(ctx, c, identity.ActionRegistryRead, reasonNoSigner)

		return none, ErrNoSigner
	}

	// Defense in depth: the route checks the same allowlists before it calls
	// the service. This check stays so that a new caller cannot reach a store
	// with a request outside them. It does not rely on the route.
	if !validPackageRequest(req) {
		s.denyInNamespace(ctx, c, req.Namespace, serverDenial{
			action:  identity.ActionRegistryRead,
			outcome: audit.OutcomeDenied,
			reason:  reasonInvalidRequest,
			changes: nil,
		})

		return none, fmt.Errorf("%w: %w", registry.ErrNotFound, errPluginRequest)
	}

	rec, err := s.namespaces.GetNamespace(ctx, req.Namespace)
	if err != nil {
		return none, s.namespaceReadRefused(ctx, c, err)
	}

	read := PluginRequest{Namespace: rec.Name, Name: req.Name, Version: "", OS: "", Arch: ""}
	if req.Version != LatestVersion {
		read.Version = req.Version
	}

	if authErr := s.authorizePluginRead(ctx, c, rec, &read); authErr != nil {
		return none, authErr
	}

	rel, err := s.selectPluginVersion(ctx, c, rec, read, req.Version)
	if err != nil {
		return none, err
	}

	return s.issuePluginURL(ctx, c, rec, rel)
}

// namespaceReadRefused records the refusal of a namespace read and returns
// the error for the caller.
func (s *Service) namespaceReadRefused(ctx context.Context, c *Caller, err error) error {
	if errors.Is(err, namespace.ErrNotFound) {
		s.denyServerLimited(ctx, c, identity.ActionRegistryRead, reasonNotFound)

		return registry.ErrNotFound
	}

	s.denyServerWith(ctx, c, serverDenial{
		action: identity.ActionRegistryRead, outcome: audit.OutcomeFailure, reason: reasonStoreRead, changes: nil,
	})
	s.logger.ErrorContext(ctx, "read of a namespace failed for a plugin lookup", slog.Any("cause", err))

	return errReleaseRead
}

// selectPluginVersion returns the release that version selects among the
// releases of the plugin of read in rec.
func (s *Service) selectPluginVersion(
	ctx context.Context, c *Caller, rec namespace.Namespace, read PluginRequest, version string,
) (registry.Release, error) {
	addr := registry.Address{Namespace: rec.Name, Kind: registry.KindPlugin, Name: read.Name, System: ""}

	releases, err := s.store.List(ctx, addr)
	if err != nil {
		s.recordPlugin(ctx, c, pluginEvent{rec: rec, req: &read, arch: nil}, audit.OutcomeFailure, reasonStoreRead)
		s.logger.ErrorContext(ctx, "list of the plugin releases failed", slog.Any("cause", err))

		return registry.Release{}, errReleaseRead
	}

	rel, ok := pickPluginVersion(releases, version)
	if !ok {
		s.recordPlugin(ctx, c, pluginEvent{rec: rec, req: &read, arch: nil}, audit.OutcomeDenied, reasonNotFound)

		return registry.Release{}, registry.ErrNotFound
	}

	// Defense in depth: List reads the address of the request. This check
	// stays so that a store that ignores the kind or the namespace cannot sign
	// a URL of a release at another address.
	if rel.Address != addr {
		s.recordPlugin(ctx, c, pluginEvent{rec: rec, req: &read, arch: nil}, audit.OutcomeDenied, reasonNotFound)

		return registry.Release{}, registry.ErrNotFound
	}

	return rel, nil
}

// pickPluginVersion returns the release that version selects: for
// LatestVersion the highest release in the index, else the release of that
// version unless it is revoked. releases go from the lowest version to the
// highest.
func pickPluginVersion(releases []registry.Release, version string) (registry.Release, bool) {
	var (
		best  registry.Release
		found bool
	)

	for i := range releases {
		rel := releases[i]

		if version != LatestVersion {
			if rel.Version == version {
				// Fail closed: a revoked version never resolves.
				return rel, rel.State != registry.Revoked
			}

			continue
		}

		if rel.State.Indexed() && (!found || registry.CompareVersions(rel.Version, best.Version) > 0) {
			best, found = rel, true
		}
	}

	return best, found
}

// issuePluginURL signs the URL of rel for c and writes the entry of the issue.
func (s *Service) issuePluginURL(
	ctx context.Context, c *Caller, rec namespace.Namespace, rel registry.Release,
) (PluginPackage, error) {
	read := PluginRequest{Namespace: rec.Name, Name: rel.Address.Name, Version: rel.Version, OS: "", Arch: ""}

	iss, err := s.issuerOf(ctx, c)
	if err != nil {
		outcome, reason := principalRefusal(err)
		s.recordPlugin(ctx, c, pluginEvent{rec: rec, req: &read, arch: nil}, outcome, reason)

		return PluginPackage{}, err
	}

	claims, err := pluginurl.NewClaims(rec.ID, rec.Name, rel.Address.Name, rel.Version, iss)
	if err != nil {
		s.recordPlugin(ctx, c, pluginEvent{rec: rec, req: &read, arch: nil}, audit.OutcomeDenied, reasonInvalidRequest)

		return PluginPackage{}, fmt.Errorf("%w: %w", registry.ErrNotFound, errPluginRequest)
	}

	grants, err := s.readGrants(ctx, c, rec)
	if err != nil {
		s.recordPlugin(ctx, c, pluginEvent{rec: rec, req: &read, arch: nil}, audit.OutcomeFailure, reasonGrantsRead)

		return PluginPackage{}, err
	}

	u, err := s.pluginURLs.Sign(ctx, claims)
	if err != nil {
		s.recordPlugin(ctx, c, pluginEvent{rec: rec, req: &read, arch: nil}, audit.OutcomeFailure, reasonKeysStale)

		return PluginPackage{}, err
	}

	e := s.entry(c, rec.Name, identity.ActionRegistryRead, rec.Name.String())
	e.Kind = audit.KindToolOperation
	e.Outcome = audit.OutcomeSuccess
	e.Reason = reasonURLIssued
	e.Version = rel.Version
	e.Changes = append(append(requestChanges(read), urlChanges(u.IssuanceID, u.KeyID, u.ExpiresAt)...), grants)

	// Fail closed: a URL that the audit log does not name is not given out.
	if _, appendErr := s.auditor.Append(context.WithoutCancel(ctx), rec.Fence(), e); appendErr != nil {
		s.logger.ErrorContext(ctx, "audit append failed for a plugin URL issue",
			slog.String("namespace", rec.Name.String()), slog.String("cause", "audit store append failed"))
		s.onAudit()

		return PluginPackage{}, errURLAudit
	}

	return PluginPackage{
		Namespace: rec.Name, Name: rel.Address.Name, Version: rel.Version, PublishedAt: rel.PublishedAt, URL: u,
	}, nil
}

// urlChanges returns the changes that name one signed URL: its issuance ID,
// the session key version that signed it and its expiry. They never hold the
// token.
func urlChanges(issuance, keyID string, expires time.Time) []audit.Change {
	return []audit.Change{
		{Key: "registry.urlIssuance", Old: nil, New: issuance, Layer: "", TakesEffect: ""},
		{Key: "registry.urlKeyId", Old: nil, New: keyID, Layer: "", TakesEffect: ""},
		{Key: "registry.urlExpiresAt", Old: nil, New: expires.UTC().Format(time.RFC3339), Layer: "", TakesEffect: ""},
	}
}

// readGrants returns the change that names the grants that give c the registry
// read action in rec now. The authorizer allowed the action before this call:
// the change is the record of why, and it decides nothing. It names
// "administrator" for an administrator and "none" when no stored grant gives
// the action, for example with an authorizer that keeps no grants. An error of
// the read is an error of the call: no URL and no archive goes out without the
// record of its grants.
func (s *Service) readGrants(ctx context.Context, c *Caller, rec namespace.Namespace) (audit.Change, error) {
	out := audit.Change{Key: "registry.readGrants", Old: nil, New: grantsNone, Layer: "", TakesEffect: ""}

	if c.Principal.Admin {
		out.New = grantsAdministrator

		return out, nil
	}

	if s.grantNames == nil {
		return out, nil
	}

	obj := identity.NamespaceObject(rec.Name)

	ids, err := s.grantNames.GrantIDsFor(ctx, c.Principal, identity.ActionRegistryRead, obj)
	if err != nil {
		// The cause goes to the log only: it can hold the name of a store or a
		// host.
		s.logger.ErrorContext(ctx, "read of the grants of a plugin URL failed", slog.Any("cause", err))

		return out, registry.ErrAuthorizeFailed
	}

	if len(ids) > 0 {
		out.New = strings.Join(ids, ",")
	}

	return out, nil
}

// issuerOf returns the issuer of a URL for c, with the ID of its principal
// record. A bootstrap administrator has no record and gets an empty ID. The
// function fails closed with errPrincipalMoved for any other caller with no
// record, for a disabled principal and for a job token: a URL does not carry
// the bound of a job token to one unit.
func (s *Service) issuerOf(ctx context.Context, c *Caller) (pluginurl.Issuer, error) {
	p := c.Principal
	iss := pluginurl.Issuer{PrincipalID: "", Subject: p.Subject, Kind: p.Kind, Admin: p.Admin}

	// Defense in depth: the rule of job tokens refuses the registry read of a
	// job token before this call. This check stays so that an authorizer
	// without that rule cannot turn a job token into a URL.
	if p.JobID != "" || p.Credential == identity.CredentialJobToken {
		return iss, errPrincipalMoved
	}

	rec, err := s.principals.GetPrincipalBySubject(ctx, p.Subject)
	if errors.Is(err, principal.ErrNotFound) && p.Admin {
		return iss, nil
	}

	if refused := s.checkPrincipal(ctx, &rec, err); refused != nil {
		return iss, refused
	}

	iss.PrincipalID = rec.ID

	return iss, nil
}

// currentIssuer returns the principal that a download with a URL of iss
// authorizes: the record that has the ID of the URL now. It returns
// errPrincipalMoved when that record is gone or disabled. A URL with no ID is
// of a bootstrap administrator: the claims refuse no ID for any other issuer. It
// is refused when a record has the subject.
func (s *Service) currentIssuer(ctx context.Context, iss pluginurl.Issuer) (identity.Principal, error) {
	p := identity.Principal{
		Subject: iss.Subject, DisplayName: "", Admin: iss.Admin, TokenID: "", TokenExpiresAt: time.Time{},
		TemporaryAdministrator: false, TemporaryExpiresAt: time.Time{}, Kind: iss.Kind,
		Credential: identity.CredentialAccessToken, JobID: "",
	}

	if iss.PrincipalID == "" {
		_, err := s.principals.GetPrincipalBySubject(ctx, iss.Subject)
		if errors.Is(err, principal.ErrNotFound) {
			return p, nil
		}

		if err == nil {
			return p, errPrincipalMoved
		}

		return p, s.checkPrincipal(ctx, nil, err)
	}

	rec, err := s.principals.GetPrincipal(ctx, iss.PrincipalID)
	if refused := s.checkPrincipal(ctx, &rec, err); refused != nil {
		return p, refused
	}

	// Defense in depth: the store reads the record by its ID. This check stays
	// so that a store that answers another record cannot open the archive.
	if rec.ID != iss.PrincipalID {
		return p, errPrincipalMoved
	}

	p.Subject, p.Kind = rec.Subject, identity.Kind(rec.Kind)

	return p, nil
}

// checkPrincipal returns the refusal for the read of the principal record rec
// that ended with readErr, or nil for a record that can authenticate.
func (s *Service) checkPrincipal(ctx context.Context, rec *principal.Principal, readErr error) error {
	switch {
	case errors.Is(readErr, principal.ErrNotFound):
		return errPrincipalMoved
	case readErr != nil:
		// The cause goes to the log only: it can hold the name of a store or a
		// host.
		s.logger.ErrorContext(ctx, "read of the principal of a plugin URL failed", slog.Any("cause", readErr))

		return registry.ErrAuthorizeFailed
	case rec == nil || !rec.DisabledAt.IsZero():
		return errPrincipalMoved
	default:
		return s.checkTempAdmin(ctx, rec.ID)
	}
}

// checkTempAdmin refuses a temporary administrator after its end.
//
// Defense in depth: the authenticator refuses it at the lookup, and the expiry
// sweep disables its record. This check stays because a download has no
// authenticator, and because the sweep runs at intervals and can fail.
func (s *Service) checkTempAdmin(ctx context.Context, principalID string) error {
	if s.tempAdmins == nil {
		return nil
	}

	rec, err := s.tempAdmins.GetTempAdmin(ctx, principalID)

	switch {
	case errors.Is(err, tempadmin.ErrNotFound):
		return nil
	case err != nil:
		s.logger.ErrorContext(ctx, "read of the temporary administrator of a plugin URL failed", slog.Any("cause", err))

		return registry.ErrAuthorizeFailed
	case !rec.ActiveAt(s.now()):
		return errPrincipalMoved
	default:
		return nil
	}
}

// principalRefusal returns the outcome and the reason of the audit entry for
// the error err of the check of the principal.
func principalRefusal(err error) (audit.Outcome, string) {
	if errors.Is(err, errPrincipalMoved) {
		return audit.OutcomeDenied, reasonPrincipalMoved
	}

	return audit.OutcomeFailure, reasonPrincipalRead
}

// OpenSignedPluginArchive opens the archive that the verified URL v names, for
// the principal that asked for the URL. It reads the record of that principal
// by its ID and authorizes it again. It refuses a principal that is gone or
// disabled, a revoked version, a namespace that was deleted and made again and
// a platform with no archive, and checks the SHA-256 of the blob before the
// first byte, as StreamPluginArchive does. by holds the facts of the request.
// Each entry names the issuance ID, the key ID and the expiry of the URL, and
// each entry after the authorization names the grants that give the read action
// now.
// It returns the errors of ResolvePluginArchive and StreamPluginArchive, and
// ErrNoSigner for a service with no signer.
func (s *Service) OpenSignedPluginArchive(
	ctx context.Context, v pluginurl.Verified, by audit.Entry,
) (*PluginArchive, PluginRequest, error) {
	iss := v.Issuer()
	c := &Caller{
		Principal: identity.Principal{
			Subject: iss.Subject, DisplayName: "", Admin: false, TokenID: "", TokenExpiresAt: time.Time{},
			TemporaryAdministrator: false, TemporaryExpiresAt: time.Time{}, Kind: iss.Kind,
			Credential: identity.CredentialAccessToken, JobID: "",
		},
		By:       by,
		urlFacts: urlChanges(v.IssuanceID(), v.KeyID(), v.ExpiresAt()),
	}

	platform := v.Platform()
	req := PluginRequest{
		Namespace: v.Namespace(), Name: v.Plugin(), Version: v.Version(), OS: platform.OS, Arch: platform.Arch,
	}

	// Defense in depth: the route refuses each request when the server has no
	// signer. This check stays so that a new caller of the service cannot open
	// an archive with a URL that no signer of this service checked.
	if s.pluginURLs == nil {
		s.denyServerLimited(ctx, c, identity.ActionRegistryRead, reasonNoSigner)

		return nil, req, ErrNoSigner
	}

	// The URL names its principal by the stable ID. A new principal with the
	// subject of a deleted one has another ID, so the URL opens nothing for it.
	current, err := s.currentIssuer(ctx, iss)
	if err != nil {
		outcome, reason := principalRefusal(err)
		s.denyServerLimitedWith(ctx, c, serverDenial{
			action: identity.ActionRegistryRead, outcome: outcome, reason: reason, changes: nil,
		})

		return nil, req, err
	}

	c.Principal = current

	ref, err := s.ResolvePluginArchive(ctx, c, req)
	if err != nil {
		return nil, req, err
	}

	// The URL names the namespace by its stable ID. A namespace that was
	// deleted and made again under the same name has another ID, and the URL
	// opens nothing in it.
	if ref.dl == nil || ref.dl.rec.ID != v.NamespaceID() {
		s.denyServerLimited(ctx, c, identity.ActionRegistryRead, reasonNamespaceMoved)

		return nil, req, registry.ErrNotFound
	}

	archive, err := s.StreamPluginArchive(ctx, c, ref)
	if err != nil {
		return nil, req, err
	}

	return archive, req, nil
}

// VerifyPluginURL checks the token of a signed plugin URL and the archive
// name file. It returns ErrNoSigner for a service with no signer, an error
// that wraps pluginurl.ErrSignatureInvalid and a reason sentinel for a URL
// that does not verify, and one that wraps pluginurl.ErrUnavailable when the
// session key ring cannot give a key. The caller audits each refusal.
func (s *Service) VerifyPluginURL(ctx context.Context, token, file string) (pluginurl.Verified, error) {
	if s.pluginURLs == nil {
		return pluginurl.Verified{}, ErrNoSigner
	}

	v, err := s.pluginURLs.Verify(ctx, token, file)
	if err != nil {
		return pluginurl.Verified{}, fmt.Errorf("verify the plugin download URL: %w", err)
	}

	return v, nil
}
