package tfe

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"opendustpan.org/opendustpan/internal/api/faultlog"
	"opendustpan.org/opendustpan/internal/api/refusal"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/registry/service"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/registry"
)

// The provider registry protocol of OpenTofu lives under this path. The service
// discovery document names it as providers.v1.
const registryPrefix = "/v1/providers/"

// Names of the registry protocol.
const (
	// registryHostGateSubject is the subject of the audit entry of a request for
	// another host: the gate runs before sign-in, so the request has no subject.
	registryHostGateSubject = "registry-host-gate"
	// keyIDLength is the length of the long key ID: the last 16 hex digits of a
	// fingerprint.
	keyIDLength = 16
)

// RegistryService is what the registry protocol routes need. The registry
// service implements it.
type RegistryService interface {
	// ServableReleases returns the releases of a provider that have a download,
	// from the lowest version to the highest: a release whose signing key the
	// namespace removed is left out. It returns registry.ErrNotFound when none
	// is left.
	//
	// ServableReleases, ServableRelease, IndexedModuleReleases and
	// ModuleRelease take the ID of an address that holds one. They return
	// service.ErrNamespaceMoved when the namespace no longer has this ID. An
	// empty ID is an address with a name.
	ServableReleases(
		ctx context.Context, ns namespace.Name, name string, id namespace.ID,
	) ([]registry.Release, error)
	// ServableRelease returns one release, registry.ErrNotFound, or
	// registry.ErrFileCorrupt for a release with a file that failed its
	// integrity check.
	ServableRelease(
		ctx context.Context, ns namespace.Name, name, version string, id namespace.ID,
	) (registry.Release, error)
	// SigningKey returns the trusted key that signed rel, or
	// registry.ErrKeyNotFound when the namespace no longer trusts it.
	SigningKey(ctx context.Context, rel registry.Release) (registry.TrustedKey, error)
	// OpenFile opens a file of a published release by its SHA-256, or returns
	// registry.ErrNotFound. The caller closes the reader.
	OpenFile(ctx context.Context, ns namespace.Name, name, version, sum string) (size int64, r io.ReadCloser, err error)
	// IndexedModuleReleases returns the published and deprecated releases of a
	// module, from the lowest version to the highest, or registry.ErrNotFound
	// when it has none.
	IndexedModuleReleases(ctx context.Context, addr registry.Address, id namespace.ID) ([]registry.Release, error)
	// ModuleRelease returns one release of a module, or registry.ErrNotFound.
	ModuleRelease(
		ctx context.Context, addr registry.Address, version string, id namespace.ID,
	) (registry.Release, error)
	// OpenModuleFile opens the archive of a published module release by its
	// SHA-256, or returns registry.ErrNotFound. The caller closes the reader.
	OpenModuleFile(
		ctx context.Context, addr registry.Address, version, sum string,
	) (size int64, r io.ReadCloser, err error)
}

// RegistryNamespaces finds the namespace of a registry address that holds a
// namespace ID. profile.NamespaceResolver implements it.
type RegistryNamespaces interface {
	// NamespaceByID returns the namespace with the ID id, or
	// namespace.ErrNotFound.
	NamespaceByID(ctx context.Context, id namespace.ID) (namespace.Namespace, error)
}

// RegistryConfig holds the registry protocol settings of a Handler. A Handler
// with a nil config, or a config with a nil Service, serves no registry route
// and no providers.v1 entry.
type RegistryConfig struct {
	Service RegistryService
	// Namespaces is required: a registry address names a namespace by its name
	// or by its ID.
	Namespaces RegistryNamespaces
	// Grants tells whether a refused caller holds a grant that applies to the
	// namespace, which decides the audit log of the refusal. Nil sends each
	// refusal of a registry route to the installation scope.
	Grants refusal.GrantHolders
	// Host is the host of the server, as the clients write it in a provider
	// address: lowercase, with the port only when it is not the default port of
	// the scheme. The routes answer 404 for every request whose host is another
	// host. An empty Host makes every request fail (fail closed).
	Host string
	// DefaultPort is the port that the scheme of the public URL implies, "443"
	// for https. The request host is compared without it.
	DefaultPort string
	// URLKeys gives the purpose keys that sign and verify the file URLs: the
	// session key ring, which each instance of the installation reads. It is
	// required.
	URLKeys URLKeys
	// Now is the clock. Nil means time.Now.
	Now func() time.Time
}

// registryState is the registry part of a Handler.
type registryState struct {
	// guard records the refusals of the registry routes. NewHandler sets it.
	guard       *refusal.Recorder
	service     RegistryService
	namespaces  RegistryNamespaces
	host        string
	defaultPort string
	keys        URLKeys
	now         func() time.Time
}

// newRegistryState checks cfg. A nil Service gives nil: no registry route.
func newRegistryState(cfg *RegistryConfig) (*registryState, error) {
	if cfg == nil || cfg.Service == nil {
		return nil, nil //nolint:nilnil // No registry routes: the config is optional.
	}

	if cfg.Namespaces == nil {
		return nil, fmt.Errorf("%w: the namespaces of the registry addresses", ErrMissingDependency)
	}

	if cfg.URLKeys == nil {
		return nil, fmt.Errorf("%w: the purpose keys of the registry file URLs", ErrMissingDependency)
	}

	// A signed URL must end before the session key version that signed it
	// retires, so that a normal rotation never ends a valid URL.
	if cfg.URLKeys.SealToRetire() <= RegistryURLValidity+RegistryURLSkew {
		return nil, fmt.Errorf(
			"%w: the session keys retire %s after their last signing, not later than a file URL ends",
			ErrMissingDependency, cfg.URLKeys.SealToRetire(),
		)
	}

	st := &registryState{
		guard:       nil,
		service:     cfg.Service,
		namespaces:  cfg.Namespaces,
		host:        strings.ToLower(cfg.Host),
		defaultPort: cfg.DefaultPort,
		keys:        cfg.URLKeys,
		now:         cfg.Now,
	}

	if st.now == nil {
		st.now = time.Now
	}

	return st, nil
}

// canonicalHost returns the host part of a request in the form that Host uses:
// lowercase, and without the default port of the scheme. A value that is not a
// plain host or host:port (a path, user information, a space) returns "", so it
// never equals the configured host.
func (s *registryState) canonicalHost(raw string) string {
	if raw == "" || strings.ContainsAny(raw, "/\\@?# \t\r\n%") {
		return ""
	}

	host := strings.ToLower(raw)

	name, port, err := net.SplitHostPort(host)
	if err != nil || port != s.defaultPort {
		return host
	}

	if strings.Contains(name, ":") {
		return "[" + name + "]"
	}

	return name
}

// hostAllowed reports whether the request is for the configured host. It
// compares the host of the request with the configuration, exactly, and never
// takes a header such as X-Forwarded-Host. With no configured host it denies.
func (s *registryState) hostAllowed(r *http.Request) bool {
	return s.host != "" && s.canonicalHost(r.Host) == s.host
}

// registryRoutes returns the routes of the provider registry protocol.
func (h *Handler) registryRoutes() []Route {
	if h.registry == nil {
		return nil
	}

	routes := append(h.moduleRoutes(), []Route{
		{
			Method: http.MethodGet,
			Path:   registryPrefix + "{namespace}/{type}/versions",
			// The list of versions needs registry:read on the namespace. The
			// namespace of the address is the name or the ID of a namespace of
			// OpenDustpan. A host
			// other than the configured host answers 404.
			Scope:   ScopeRegistry,
			Actions: []identity.Action{identity.ActionRegistryRead},
			Resolve: h.resolveRegistryNamespace,
			Serve:   h.registryVersions,
		},
		{
			Method: http.MethodGet,
			Path:   registryPrefix + "{namespace}/{type}/{version}/download/{os}/{arch}",
			// The download document needs registry:read on the namespace. It
			// holds the signed URLs of the files and the key that signed the
			// release. A release whose key the namespace removed answers 404.
			Scope:   ScopeRegistry,
			Actions: []identity.Action{identity.ActionRegistryRead},
			Resolve: h.resolveRegistryNamespace,
			Serve:   h.registryDownload,
		},
		{
			Method: http.MethodGet,
			Path:   registryPrefix + "{namespace}/{type}/{version}/files/{sha256}",
			// OpenTofu fetches the files of a release without credentials, so the
			// signature in the query is the credential: the download document
			// minted it for a caller who held registry:read. It expires, and it
			// names one file of one release.
			Scope:   ScopeSigned,
			Actions: []identity.Action{identity.ActionRegistryRead},
			Resolve: nil,
			Serve:   h.registryFile,
		},
	}...)
	return append(routes, h.mirrorRoutes()...)
}

// resolveRegistryNamespace returns the namespace in the path. A value with the
// form of a namespace ID is an ID, and each other value is a name. An ID that
// no namespace has is namespace.ErrNotFound, also when a namespace has that
// value as its name: an ID belongs to one namespace for ever, so an address with
// an ID must never reach another namespace.
func (h *Handler) resolveRegistryNamespace(_ http.ResponseWriter, r *http.Request) (identity.Object, error) {
	value := r.PathValue("namespace")

	if !namespace.HasIDForm(value) {
		ns, err := namespace.ParseName(value)
		if err != nil {
			return identity.Object{}, err
		}

		if !registry.SafeNamespaceName(ns) {
			return identity.Object{}, namespace.ErrInvalidName
		}

		return identity.NamespaceObject(ns), nil
	}

	rec, err := h.registry.namespaces.NamespaceByID(r.Context(), namespace.ID(value))
	if err != nil {
		return identity.Object{}, fmt.Errorf("find the namespace of a registry address: %w", err)
	}

	// Defense in depth: the store reads by the ID. This check stays so that a
	// store that answers with another row never opens another namespace. It does
	// not rely on the store.
	if _, nameErr := namespace.ParseName(rec.Name.String()); nameErr != nil || rec.ID != namespace.ID(value) {
		return identity.Object{}, fmt.Errorf("find the namespace of a registry address: %w", namespace.ErrNotFound)
	}

	return identity.NamespaceObject(rec.Name), nil
}

// addressID returns the namespace ID that the address of r holds, or "" for an
// address with a name.
func addressID(r *http.Request) namespace.ID {
	if value := r.PathValue("namespace"); namespace.HasIDForm(value) {
		return namespace.ID(value)
	}

	return ""
}

// registryMediaType is the media type of every answer of the registry
// protocol, errors included.
const registryMediaType = "application/json"

// registryErrors is the error document of the registry protocol. The protocol
// fixes only errors, a list of strings. Code and Meta hold the code of the
// catalog and its arguments, with the member names of the JSON:API errors of
// the rest of the adapter.
type registryErrors struct {
	Errors []string           `json:"errors"`
	Code   string             `json:"code"`
	Meta   *registryErrorMeta `json:"meta,omitempty"`
}

// registryErrorMeta is the meta member of the registry error document.
type registryErrorMeta struct {
	Args map[string]any `json:"args"`
}

// writeRegistryError answers in the form of the registry protocol, with the
// code of the catalog. A code that the catalog refuses is a bug in this
// adapter: the answer is then 500 with server.internal, and the log names the
// code.
func (h *Handler) writeRegistryError(ctx context.Context, w http.ResponseWriter, status int, text, code string) {
	answer, err := errcode.New(code)
	if err != nil {
		faultlog.LogInternal(ctx, h.logger, "error code failed", faultlog.CauseUnclassified, code)
		h.writeRegistryAnswer(ctx, w, http.StatusInternalServerError, titleInternal, errcode.Internal())

		return
	}

	h.writeRegistryAnswer(ctx, w, status, text, answer)
}

// writeRegistryAnswer writes the error document of the registry protocol with
// text, and the code and the arguments of answer.
func (h *Handler) writeRegistryAnswer(
	ctx context.Context, w http.ResponseWriter, status int, text string, answer errcode.Answer,
) {
	w.Header().Set("Content-Type", registryMediaType)
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)

	body := registryErrors{Errors: []string{text}, Code: answer.Code(), Meta: nil}
	if args := answer.Args(); len(args) > 0 {
		body.Meta = &registryErrorMeta{Args: args}
	}

	if err := json.NewEncoder(w).Encode(body); err != nil {
		h.logger.WarnContext(ctx, "write response failed", slog.String("error", err.Error()))
	}
}

// registryNotFound answers every request that names nothing the caller may
// know: an unknown host, namespace, provider, version or file.
func (h *Handler) registryNotFound(ctx context.Context, w http.ResponseWriter) {
	h.writeRegistryError(ctx, w, http.StatusNotFound, notFoundDetail, errcode.RegistryNotFound)
}

// unverifiedObject returns the object of the audit entry of a check that runs
// before sign-in and reads no store, such as the host check and the check of a
// signed file URL: the namespace that the path names, or the server for an ID and
// for a value that is not a name. An ID is never taken as a name, because a
// namespace can have it as its name.
func unverifiedObject(r *http.Request) identity.Object {
	ns, err := namespace.ParseName(r.PathValue("namespace"))
	if err != nil || addressID(r) != "" {
		return identity.ServerObject()
	}

	return identity.NamespaceObject(ns)
}

// denyHost answers a request for another host: it writes an audit entry for
// obj, within the bound of the limiter, and answers 404 as for a missing
// address.
func (h *Handler) denyHost(w http.ResponseWriter, r *http.Request, obj identity.Object) {
	ctx := r.Context()

	// The gate runs before sign-in, so the entry names the gate as its subject.
	var gate identity.Principal

	gate.Subject = registryHostGateSubject

	// Every client has the one gate subject, so the limiter keys the entry by
	// the client address. One client cannot hide the refusal of another.
	h.registry.guard.RecordKeyed(ctx, r, gate, refusal.Denial{
		Action: identity.ActionRegistryRead, Object: obj, Reason: "request for another host",
		ReasonWithin: nil, Window: 0,
	}, refusal.KeyHint{Code: "", ByClient: true})

	h.registryNotFound(ctx, w)
}

// enforceRegistry serves a route of the registry protocol that needs a
// signed-in principal. The checks run in this order: the host, then the
// credentials, then the namespace, then the action. A request that fails the
// host check reaches nothing else.
func (h *Handler) enforceRegistry(route Route) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()

		if !h.registry.hostAllowed(r) {
			h.denyHost(w, r, unverifiedObject(r))

			return
		}

		p, err := h.authenticate(r)
		if err != nil {
			h.writeRegistryAuthError(ctx, w, err)

			return
		}

		obj, err := route.Resolve(w, r)
		if errors.Is(err, namespace.ErrInvalidName) {
			h.registryNotFound(ctx, w)

			return
		}

		// An ID that no namespace has gets the same check as a namespace, on the
		// installation: a caller without the action gets the denial and its audit
		// entry, and so cannot learn which IDs exist.
		unknown := errors.Is(err, namespace.ErrNotFound)
		if unknown {
			obj = identity.ServerObject()
		} else if err != nil {
			h.registryServiceError(ctx, w, err)

			return
		}

		if authErr := h.registryAuthorize(ctx, r, route, p, obj); authErr != nil {
			h.writeRegistryDenial(ctx, w, authErr)

			return
		}

		if unknown {
			h.registryNotFound(ctx, w)

			return
		}

		route.Serve(w, r, p, obj)
	}
}

// writeRegistryAuthError answers a request whose credentials fail.
func (h *Handler) writeRegistryAuthError(ctx context.Context, w http.ResponseWriter, err error) {
	if errors.Is(err, identity.ErrRateLimited) {
		h.writeRegistryError(
			ctx,
			w,
			http.StatusTooManyRequests,
			"too many failed sign-ins from this address: try again later",
			errcode.AuthRateLimited,
		)

		return
	}

	h.writeRegistryError(ctx, w, http.StatusUnauthorized, "unauthenticated", errcode.AuthUnauthenticated)
}

// registryAuthorize authorizes every declared action of route on obj. It
// returns the first error of the Authorizer.
func (h *Handler) registryAuthorize(
	ctx context.Context, r *http.Request, route Route, p identity.Principal, obj identity.Object,
) error {
	for _, action := range route.Actions {
		if err := h.registry.guard.Authorize(ctx, r, p, action, obj); err != nil {
			return err
		}
	}

	return nil
}

// writeRegistryDenial answers a request that the Authorizer refused or could
// not decide. Any error but a denial is an internal error, so the request
// fails closed.
func (h *Handler) writeRegistryDenial(ctx context.Context, w http.ResponseWriter, err error) {
	if errors.Is(err, identity.ErrDenied) {
		h.writeRegistryError(
			ctx,
			w,
			http.StatusForbidden,
			errcode.ForbiddenText(err, titleForbidden),
			errcode.Forbidden(err),
		)

		return
	}

	faultlog.LogInternal(ctx, h.logger, "registry authorization failed", faultlog.Cause(err), errcode.ServerInternal)
	h.writeRegistryError(ctx, w, http.StatusInternalServerError, titleInternal, errcode.ServerInternal)
}

// enforceSigned serves the file route of the registry protocol. The host check
// runs first, and the handler checks the signature before it reads anything.
func (h *Handler) enforceSigned(route Route) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !h.registry.hostAllowed(r) {
			h.denyHost(w, r, unverifiedObject(r))

			return
		}

		var guest identity.Principal

		var noObject identity.Object

		route.Serve(w, r, guest, noObject)
	}
}

// registryPlatform is a platform in the version list.
type registryPlatform struct {
	OS   string `json:"os"`
	Arch string `json:"arch"`
}

// registryVersion is one version in the version list.
type registryVersion struct {
	Version   string             `json:"version"`
	Protocols []string           `json:"protocols"`
	Platforms []registryPlatform `json:"platforms"`
}

type registryVersions struct {
	Warnings []string          `json:"warnings,omitempty"`
	Versions []registryVersion `json:"versions"`
}

// splitPlatform returns the operating system and the architecture of a
// platform such as "linux_amd64".
func splitPlatform(platform string) [2]string {
	goos, goarch, _ := strings.Cut(platform, "_")

	return [2]string{goos, goarch}
}

// registryVersions serves GET /v1/providers/{namespace}/{type}/versions.
func (h *Handler) registryVersions(w http.ResponseWriter, r *http.Request, p identity.Principal, obj identity.Object) {
	ctx := r.Context()

	releases, err := h.registry.service.ServableReleases(ctx, obj.Namespace(), r.PathValue("type"), addressID(r))
	if err != nil {
		h.registryReadError(w, r, p, err)

		return
	}

	out := registryVersions{Warnings: nil, Versions: make([]registryVersion, 0, len(releases))}

	for i := range releases {
		rel := &releases[i]
		v := registryVersion{
			Version: rel.Version, Protocols: append([]string{}, rel.Protocols...),
			Platforms: make([]registryPlatform, 0, len(rel.Archives)),
		}

		for _, a := range rel.Archives {
			platform := splitPlatform(a.Platform)
			v.Platforms = append(v.Platforms, registryPlatform{OS: platform[0], Arch: platform[1]})
		}

		if rel.State == registry.Deprecated {
			out.Warnings = append(out.Warnings, "Version "+rel.Version+" is deprecated.")
		}
		out.Versions = append(out.Versions, v)
	}

	h.writeRegistryJSON(ctx, w, out)
}

// registryNamespaceMovedCode is the code of the limiter key of a refused read
// under an ID whose name now belongs to another namespace.
const registryNamespaceMovedCode = "namespace-moved"

// registryReadError answers an error of a read of the registry service for p.
// It writes a denied audit entry when the name of the namespace now belongs to
// another namespace than the ID of the address. The entry is in the
// installation scope, because the name does not lead to the namespace of the ID.
func (h *Handler) registryReadError(w http.ResponseWriter, r *http.Request, p identity.Principal, err error) {
	ctx := r.Context()

	if errors.Is(err, service.ErrNamespaceMoved) {
		h.registry.guard.RecordKeyed(ctx, r, p, refusal.Denial{
			Action: identity.ActionRegistryRead, Object: identity.ServerObject(),
			Reason:       "the name of the namespace now belongs to another namespace",
			ReasonWithin: nil, Window: 0,
		}, refusal.KeyHint{Code: registryNamespaceMovedCode, ByClient: false})
	}

	h.registryServiceError(ctx, w, err)
}

// registryServiceError answers an error of the registry service. Everything
// that names a missing or hidden object is 404, so a caller cannot tell the
// causes apart.
func (h *Handler) registryServiceError(ctx context.Context, w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, registry.ErrSpoolsBusy):
		answer, cause := errcode.New(errcode.RegistrySpoolsBusy, errcode.Quantity("retryAfterSeconds", 1))
		if cause != nil {
			h.writeRegistryAnswer(ctx, w, http.StatusInternalServerError, titleInternal, errcode.Internal())
			return
		}
		w.Header().Set("Retry-After", "1")
		h.writeRegistryAnswer(ctx, w, http.StatusServiceUnavailable, titleServiceUnavailable, answer)
	case errors.Is(err, registry.ErrRevoked):
		h.writeRegistryError(ctx, w, http.StatusConflict, err.Error(), errcode.RegistryVersionRevoked)
	case errors.Is(err, registry.ErrNotFound), errors.Is(err, registry.ErrKeyNotFound),
		errors.Is(err, registry.ErrFileCorrupt),
		errors.Is(err, registry.ErrInvalid), errors.Is(err, namespace.ErrNotFound):
		h.registryNotFound(ctx, w)
	default:
		faultlog.LogInternal(ctx, h.logger, "registry request failed", faultlog.Cause(err), "")
		h.writeRegistryError(ctx, w, http.StatusInternalServerError, titleInternal, errcode.ServerInternal)
	}
}

func (h *Handler) writeRegistryJSON(ctx context.Context, w http.ResponseWriter, body any) {
	w.Header().Set("Content-Type", registryMediaType)
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)

	if err := json.NewEncoder(w).Encode(body); err != nil {
		h.logger.WarnContext(ctx, "write response failed", slog.String("error", err.Error()))
	}
}

// registryDownload is the download document of the registry protocol.
//
//nolint:tagliatelle // OpenTofu fixes these field names.
type registryDownload struct {
	Protocols           []string    `json:"protocols"`
	OS                  string      `json:"os"`
	Arch                string      `json:"arch"`
	Filename            string      `json:"filename"`
	DownloadURL         string      `json:"download_url"`
	ShasumsURL          string      `json:"shasums_url"`
	ShasumsSignatureURL string      `json:"shasums_signature_url"`
	Shasum              string      `json:"shasum"`
	SigningKeys         signingKeys `json:"signing_keys"`
}

//nolint:tagliatelle // OpenTofu fixes these field names.
type signingKeys struct {
	GPGPublicKeys []gpgPublicKey `json:"gpg_public_keys"`
}

//nolint:tagliatelle // OpenTofu fixes these field names.
type gpgPublicKey struct {
	KeyID      string `json:"key_id"`
	ASCIIArmor string `json:"ascii_armor"`
}

// registryDownload serves
// GET /v1/providers/{namespace}/{type}/{version}/download/{os}/{arch}.
func (h *Handler) registryDownload(w http.ResponseWriter, r *http.Request, p identity.Principal, obj identity.Object) {
	ctx := r.Context()
	ns, name, version := obj.Namespace(), r.PathValue("type"), r.PathValue("version")

	// Defense in depth: the service refuses every file of a release with a
	// flagged file when the client fetches it (OpenFile), and the version list
	// leaves the release out. This check stays so that no signed URL of such a
	// release is issued to a client with a pinned version or a lock file. It
	// does not rely on the file route or on the version list.
	rel, err := h.registry.service.ServableRelease(ctx, ns, name, version, addressID(r))
	if errors.Is(err, registry.ErrFileCorrupt) {
		h.refuseFlagged(w, r, p, obj, version)

		return
	}
	if err != nil {
		h.registryReadError(w, r, p, err)

		return
	}
	if rel.State == registry.Revoked {
		// Defense in depth: the service refuses every file of a revoked version
		// when the client fetches it (OpenFile, OpenModuleFile). This check stays
		// so that no signed URL of a revoked version is issued, and the client
		// gets the 409 of the spec here. It does not rely on the file route.
		h.refuseRevoked(w, r, p, obj, rel.Version)

		return
	}

	archive, ok := archiveOf(rel, r.PathValue("os")+"_"+r.PathValue("arch"))
	if !ok {
		h.registryNotFound(ctx, w)

		return
	}

	// Fail closed: the release is served only while the namespace trusts the key
	// that signed it. A removed key stops the download.
	key, err := h.registry.service.SigningKey(ctx, rel)
	if err != nil {
		h.registryServiceError(ctx, w, err)

		return
	}

	signer, err := h.registry.signer(ctx)
	if err != nil {
		h.signingUnavailable(ctx, w, err)

		return
	}

	base := h.baseURL.BaseURL(r)
	platform := splitPlatform(archive.Platform)

	h.writeRegistryJSON(ctx, w, registryDownload{
		Protocols: append([]string{}, rel.Protocols...), OS: platform[0], Arch: platform[1], Filename: archive.FileName,
		DownloadURL:         fileURL(base, signer, registryFile{ns, name, version, archive.SHA256}),
		ShasumsURL:          fileURL(base, signer, registryFile{ns, name, version, rel.SumsSHA256}),
		ShasumsSignatureURL: fileURL(base, signer, registryFile{ns, name, version, rel.SignatureSHA256}),
		Shasum:              archive.SHA256,
		SigningKeys: signingKeys{GPGPublicKeys: []gpgPublicKey{
			{KeyID: keyID(key.Fingerprint), ASCIIArmor: string(key.Armored)},
		}},
	})
}

// registryRevokedCode is the code of the limiter key of a refused download of
// a revoked version, so that a flood of these refusals cannot hide another
// cause in the same window.
const registryRevokedCode = "version-revoked"

// refuseRevoked answers 409 with the code registry.version-revoked for a
// download document of the revoked version of obj, and writes a denied audit
// entry for p through the limiter of the guard. The entry names the principal,
// the namespace and the version, so an operator can see who still requests a
// revoked version.
func (h *Handler) refuseRevoked(
	w http.ResponseWriter, r *http.Request, p identity.Principal, obj identity.Object, version string,
) {
	ctx := r.Context()
	text := "version " + version + " is revoked"

	h.registry.guard.RecordKeyed(ctx, r, p, refusal.Denial{
		Action: identity.ActionRegistryRead, Object: obj, Reason: text, ReasonWithin: nil, Window: 0,
	}, refusal.KeyHint{Code: registryRevokedCode, ByClient: false})

	h.writeRegistryError(ctx, w, http.StatusConflict, text, errcode.RegistryVersionRevoked)
}

// registryFlaggedCode is the code of the limiter key of a refused download of
// a version with a flagged file.
const registryFlaggedCode = "version-file-corrupt"

// refuseFlagged answers 404, as for a version that the indexes do not list,
// for a document of a version of obj with a file that failed its integrity
// check. It writes a denied audit entry for p through the limiter of the
// guard, with the reason, so an operator can see who still requests the
// version.
func (h *Handler) refuseFlagged(
	w http.ResponseWriter, r *http.Request, p identity.Principal, obj identity.Object, version string,
) {
	ctx := r.Context()

	h.registry.guard.RecordKeyed(ctx, r, p, refusal.Denial{
		Action: identity.ActionRegistryRead, Object: obj,
		Reason:       "version " + version + " has a file that failed its integrity check",
		ReasonWithin: nil, Window: 0,
	}, refusal.KeyHint{Code: registryFlaggedCode, ByClient: false})

	h.registryNotFound(ctx, w)
}

// archiveOf finds the archive of a platform.
func archiveOf(rel registry.Release, platform string) (registry.Archive, bool) {
	var none registry.Archive

	for _, a := range rel.Archives {
		if a.Platform == platform {
			return a, true
		}
	}

	return none, false
}

// keyID returns the long key ID of a fingerprint: its last 16 hex digits.
func keyID(fingerprint string) string {
	if len(fingerprint) < keyIDLength {
		return fingerprint
	}

	return fingerprint[len(fingerprint)-keyIDLength:]
}

// registryFile names one file of a release for a signed URL.
type registryFile struct {
	ns      namespace.Name
	name    string
	version string
	sum     string
}

// fields returns the fields of the MAC input of f.
func (f registryFile) fields() []string {
	return []string{f.ns.String(), f.name, f.version, f.sum}
}

// fileURL returns the signed URL of one file of a release.
func fileURL(base string, u urlSigner, f registryFile) string {
	return base + registryPrefix + url.PathEscape(f.ns.String()) + "/" + url.PathEscape(f.name) + "/" +
		url.PathEscape(f.version) + "/files/" + url.PathEscape(f.sum) + "?" +
		u.query(signedKindProvider, f.fields()...)
}

// registryFile serves GET /v1/providers/{namespace}/{type}/{version}/files/{sha256}.
func (h *Handler) registryFile(w http.ResponseWriter, r *http.Request, _ identity.Principal, _ identity.Object) {
	ctx := r.Context()

	ns, err := namespace.ParseName(r.PathValue("namespace"))
	if err != nil {
		h.registryNotFound(ctx, w)

		return
	}

	name, version, sum := r.PathValue("type"), r.PathValue("version"), r.PathValue("sha256")

	// The signature is checked before the store is read, so a request without a
	// valid signature learns nothing about what exists.
	file := registryFile{ns, name, version, sum}
	if verifyErr := h.registry.verifySigned(ctx, r, signedKindProvider, file.fields()...); verifyErr != nil {
		h.refuseSigned(w, r, verifyErr)

		return
	}

	size, body, err := h.registry.service.OpenFile(ctx, ns, name, version, sum)
	if err != nil {
		h.registryServiceError(ctx, w, err)

		return
	}

	defer func() {
		if closeErr := body.Close(); closeErr != nil {
			h.logger.WarnContext(ctx, "close registry file failed")
		}
	}()

	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Cache-Control", "no-store")

	if size > 0 {
		w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
	}

	w.WriteHeader(http.StatusOK)

	if _, err := io.Copy(w, body); err != nil {
		h.logger.WarnContext(ctx, "write registry file failed")
	}
}

// setGuard sets the guard of the registry routes: the guard of the handler,
// with the log of each refusal chosen by the grants of the caller. A handler
// with no registry has no state and needs no guard.
func (s *registryState) setGuard(guard *refusal.Recorder, cfg *RegistryConfig) {
	if s != nil && cfg != nil {
		s.guard = guard.WithGrantScope(cfg.Grants)
	}
}
