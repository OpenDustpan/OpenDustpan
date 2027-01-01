package pulumi

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/registry/pluginurl"
	"opendustpan.org/opendustpan/internal/registry/service"
	"opendustpan.org/opendustpan/internal/requestfacts"
	"opendustpan.org/opendustpan/internal/sessionauth"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/registry"
)

// pluginDownloadsPath is the path of the signed plugin download route of the
// tool-neutral API. The signed URL is this path, the token and, from the
// Pulumi CLI, the archive name.
const pluginDownloadsPath = "/api/dustpan/v1/plugin-downloads/"

// registrySourcePrivate is the only source of a package that the server
// serves: a plugin that a namespace published.
const registrySourcePrivate = "private"

// maxVersionBytes bounds the version of a lookup.
const maxVersionBytes = 64

// pluginNameRE is the allowlist of a plugin name: lowercase letters, digits
// and single dashes, at most 64 characters.
var pluginNameRE = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

// RegistryLookup resolves a plugin version and signs the download URL of its
// archives. The registry service implements it.
type RegistryLookup interface {
	// ResolvePluginPackage returns the selected version and its signed URL.
	// It returns registry.ErrNotFound for each request that names nothing the
	// caller may read, service.ErrNoSigner when the server has no session key
	// ring, and an error that wraps pluginurl.ErrUnavailable when the ring
	// cannot sign now.
	ResolvePluginPackage(
		ctx context.Context, c *service.Caller, req service.PluginPackageRequest,
	) (service.PluginPackage, error)
	// ListPluginPackages returns one signed package for each namespace that the
	// caller may read and that holds the plugin. It returns registry.ErrInvalid
	// for a request outside its allowlists, and the errors of
	// ResolvePluginPackage for the signer.
	ListPluginPackages(
		ctx context.Context, c *service.Caller, req service.PluginPackageList,
	) (service.PluginPackagePage, error)
}

// packageList is the answer of the list of packages by the bare name, in the
// shape that the Pulumi CLI reads.
//
// Contract: never remove or rename these fields.
type packageList struct {
	Packages          []packageMetadata `json:"packages"`
	ContinuationToken string            `json:"continuationToken,omitempty"`
}

// packageMetadata is the answer of the registry lookup, in the shape that the
// Pulumi CLI reads.
//
// Contract: never remove or rename these fields.
type packageMetadata struct {
	Name                       string `json:"name"`
	Publisher                  string `json:"publisher"`
	Source                     string `json:"source"`
	Version                    string `json:"version"`
	IsFeatured                 bool   `json:"isFeatured"`
	PackageStatus              string `json:"packageStatus"`
	ReadmeURL                  string `json:"readmeURL"`
	SchemaURL                  string `json:"schemaURL"`
	PluginDownloadURL          string `json:"pluginDownloadURL"`
	PluginDownloadURLExpiresAt string `json:"pluginDownloadURLExpiresAt"`
	CreatedAt                  string `json:"createdAt"`
	Visibility                 string `json:"visibility"`
}

// registryRoutes returns the registry lookup routes of the Pulumi CLI. With no
// registry lookup the server serves no route.
func (h *Handler) registryRoutes() []Route {
	if h.registry == nil {
		return nil
	}

	return []Route{
		{
			Method: http.MethodGet,
			Path:   "/api/registry/packages/{source}/{publisher}/{name}/versions/{version}",
			// Each signed-in principal passes the gate caller:read. The registry
			// service then authorizes registry:read on the namespace of the
			// publisher before it signs a URL, and answers 404 without it.
			Scope:   ScopeAuthorized,
			Actions: []identity.Action{identity.ActionCallerRead},
			Resolve: resolveCurrentUser,
			Serve:   h.registryPackage,
			Lease:   nil,
		},
		{
			Method: http.MethodGet,
			Path:   "/api/registry/packages",
			// The gate is the gate of the lookup. The registry service then
			// authorizes registry:read on each namespace of the answer, and
			// leaves out each namespace without it.
			Scope:   ScopeAuthorized,
			Actions: []identity.Action{identity.ActionCallerRead},
			Resolve: resolveCurrentUser,
			Serve:   h.registryPackages,
			Lease:   nil,
		},
	}
}

// packageListOf checks the query of a list with its allowlists. It reports
// false for a query that does not parse, a name that is missing or outside the
// plugin name rule, a limit outside 1 to service.MaxPluginPackages, a
// continuation token that is not a namespace name, and a repeated parameter.
// It ignores a parameter that it does not know, because a later Pulumi CLI may
// send one.
func packageListOf(r *http.Request) (service.PluginPackageList, bool) {
	req := service.PluginPackageList{Name: "", After: "", Limit: service.MaxPluginPackages}

	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return req, false
	}

	for _, key := range []string{"name", "limit", "continuationToken"} {
		if len(query[key]) > 1 {
			return req, false
		}
	}

	req.Name = query.Get("name")
	if len(req.Name) > maxVersionBytes || !pluginNameRE.MatchString(req.Name) {
		return req, false
	}

	if query.Has("limit") {
		var ok bool

		req.Limit, ok = packageLimitOf(query.Get("limit"))
		if !ok {
			return req, false
		}
	}

	if query.Has("continuationToken") {
		req.After, err = namespace.ParseName(query.Get("continuationToken"))
		if err != nil {
			return req, false
		}
	}

	return req, true
}

// packageLimitOf returns the limit raw of a list. It reports false for a limit
// outside 1 to service.MaxPluginPackages. Atoi accepts a sign and leading
// zeros, and the canonical form is the only form that passes.
func packageLimitOf(raw string) (int, bool) {
	limit, err := strconv.Atoi(raw)

	return limit, err == nil && strconv.Itoa(limit) == raw && limit >= 1 && limit <= service.MaxPluginPackages
}

// registryPackages serves GET /api/registry/packages?name={name}: the packages
// of a plugin that the Pulumi CLI asks for by its bare name.
func (h *Handler) registryPackages(w http.ResponseWriter, r *http.Request, p identity.Principal, _ identity.Object) {
	ctx := r.Context()

	// Defense in depth: the route authenticates the request before the handler
	// runs. This check stays so that a route that lost its check cannot sign a
	// URL for nobody. It does not rely on the route or on the service.
	if p.Subject == "" {
		h.writeFailure(ctx, w, coded(http.StatusUnauthorized, "unauthorized", errcode.AuthUnauthenticated))

		return
	}

	w.Header().Set("Cache-Control", "no-store")

	req, ok := packageListOf(r)
	if !ok {
		// The text holds no value of the request.
		h.writeFailure(ctx, w, invalidPackageList())

		return
	}

	page, err := h.registry.ListPluginPackages(ctx, registryCaller(r, p), req)
	if err != nil {
		h.writeFailure(ctx, w, packageListFailure(err))

		return
	}

	base := h.baseURL.BaseURL(r)
	out := packageList{
		Packages: make([]packageMetadata, 0, len(page.Packages)), ContinuationToken: page.Next.String(),
	}

	for i := range page.Packages {
		out.Packages = append(out.Packages, metadataOf(base, &page.Packages[i]))
	}

	h.writeJSON(ctx, w, http.StatusOK, out)
}

func invalidPackageList() failure {
	return coded(
		http.StatusBadRequest,
		"the plugin list needs one name of a plugin, a limit from 1 to 499 and the continuation token of the page before",
		errcode.RegistryInvalid,
	)
}

// packageListFailure returns the answer of a refused list.
func packageListFailure(err error) failure {
	switch {
	case errors.Is(err, registry.ErrInvalid):
		return invalidPackageList()
	case errors.Is(err, service.ErrNoSigner), errors.Is(err, pluginurl.ErrUnavailable):
		return cannotSign()
	default:
		return coded(http.StatusInternalServerError, "internal error", errcode.ServerInternal)
	}
}

func cannotSign() failure {
	return coded(http.StatusServiceUnavailable,
		"the server cannot sign a plugin download URL now: try again later", errcode.SecretKeyNotConfigured)
}

// metadataOf returns the answer for pkg with its signed URL under the external
// address base of the server.
func metadataOf(base string, pkg *service.PluginPackage) packageMetadata {
	return packageMetadata{
		Name: pkg.Name, Publisher: pkg.Namespace.String(), Source: registrySourcePrivate, Version: pkg.Version,
		IsFeatured: false, PackageStatus: "ga", ReadmeURL: "", SchemaURL: "",
		PluginDownloadURL:          strings.TrimSuffix(base, "/") + pluginDownloadsPath + pkg.URL.Token,
		PluginDownloadURLExpiresAt: pkg.URL.ExpiresAt.UTC().Format(time.RFC3339),
		CreatedAt:                  pkg.PublishedAt.UTC().Format(time.RFC3339),
		Visibility:                 "private",
	}
}

// packageRequestOf checks the path of a registry lookup with its allowlists.
// It reports false for a source other than "private", a publisher that is not
// a namespace name, a plugin name outside its rule and a version that is not
// "latest" or a version with no build part.
func packageRequestOf(r *http.Request) (service.PluginPackageRequest, bool) {
	req := service.PluginPackageRequest{
		Namespace: namespace.Name(r.PathValue("publisher")), Name: r.PathValue("name"),
		Version: r.PathValue("version"),
	}

	if r.PathValue("source") != registrySourcePrivate {
		return req, false
	}

	if _, err := namespace.ParseName(req.Namespace.String()); err != nil {
		return req, false
	}

	// The registry serves an address in its safe subset only: lowercase
	// letters, digits and single dashes in the namespace and in the name.
	addr := registry.Address{Namespace: req.Namespace, Kind: registry.KindPlugin, Name: req.Name, System: ""}
	if addr.Validate() != nil || len(req.Name) > maxVersionBytes || !pluginNameRE.MatchString(req.Name) {
		return req, false
	}

	if len(req.Version) > maxVersionBytes ||
		(req.Version != service.LatestVersion && registry.ValidateVersion(req.Version) != nil) {
		return req, false
	}

	return req, true
}

// registryPackage serves
// GET /api/registry/packages/{source}/{publisher}/{name}/versions/{version}.
func (h *Handler) registryPackage(w http.ResponseWriter, r *http.Request, p identity.Principal, _ identity.Object) {
	ctx := r.Context()

	// Defense in depth: the route authenticates the request before the handler
	// runs. This check stays so that a route that lost its check cannot sign a
	// URL for nobody. It does not rely on the route or on the service.
	if p.Subject == "" {
		h.writeFailure(ctx, w, coded(http.StatusUnauthorized, "unauthorized", errcode.AuthUnauthenticated))

		return
	}

	w.Header().Set("Cache-Control", "no-store")

	req, ok := packageRequestOf(r)
	if !ok {
		// The answer is the answer of an unknown plugin, so it tells nothing
		// about what exists. The text holds no value of the request.
		h.writeFailure(ctx, w, coded(http.StatusNotFound, "plugin not found", errcode.RegistryNotFound))

		return
	}

	pkg, err := h.registry.ResolvePluginPackage(ctx, registryCaller(r, p), req)
	if err != nil {
		h.writeFailure(ctx, w, registryFailure(req, err))

		return
	}

	h.writeJSON(ctx, w, http.StatusOK, metadataOf(h.baseURL.BaseURL(r), &pkg))
}

// registryFailure returns the answer of a refused lookup. The text names only
// values that passed their allowlists.
func registryFailure(req service.PluginPackageRequest, err error) failure {
	switch {
	case errors.Is(err, registry.ErrNotFound):
		return coded(http.StatusNotFound,
			"plugin "+req.Namespace.String()+"/"+req.Name+" version "+req.Version+" not found",
			errcode.RegistryNotFound)
	case errors.Is(err, service.ErrNoSigner), errors.Is(err, pluginurl.ErrUnavailable):
		return cannotSign()
	default:
		return coded(http.StatusInternalServerError, "internal error", errcode.ServerInternal)
	}
}

// registryCaller returns the caller of the registry service: the principal
// and the facts of the request for the audit entries.
func registryCaller(r *http.Request, p identity.Principal) *service.Caller {
	facts := requestfacts.Read(r, sessionauth.AuditChannel(r, channelHeader))

	kind := string(p.Kind)

	switch p.Kind {
	case identity.KindPerson, identity.KindService, identity.KindWorkload, identity.KindAgent:
	default:
		kind = ""
	}

	by := audit.Entry{
		At: time.Time{}, Namespace: "", Subject: "", IDPSubject: "", TokenID: "", Action: "", Object: "",
		Version: "", ValuePath: "", ValueCount: nil, Changes: nil, SourceIP: facts.SourceIP(),
		UserAgent: facts.UserAgent(), Channel: facts.Channel(),
		Kind: audit.KindToolOperation, Outcome: audit.OutcomeSuccess, RequestID: facts.RequestID(),
		ObjectID: "", PrevHash: "", Hash: "", Sequence: 0, FenceVersion: 0, Reason: "", PrincipalKind: kind,
		JobID: p.JobID, Origin: nil,
	}

	return &service.Caller{Principal: p, By: by}
}
