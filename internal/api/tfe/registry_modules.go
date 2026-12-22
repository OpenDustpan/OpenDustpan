package tfe

import (
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/registry"
)

// The module registry protocol of OpenTofu lives under this path. The service
// discovery document names it as modules.v1.
const modulesPrefix = "/v1/modules/"

// moduleAddress is the module part of a path: the name, the system and the
// version of a module in a namespace.
type moduleAddress struct {
	ns      namespace.Name
	name    string
	system  string
	version string
}

// moduleOf reads the module part of the path of r.
func moduleOf(r *http.Request, ns namespace.Name) moduleAddress {
	return moduleAddress{
		ns: ns, name: r.PathValue("name"), system: r.PathValue("system"), version: r.PathValue("version"),
	}
}

// address returns the registry address of the module.
func (a moduleAddress) address() registry.Address {
	return registry.Address{Namespace: a.ns, Kind: registry.KindModule, Name: a.name, System: a.system}
}

// moduleRoutes returns the routes of the module registry protocol.
func (h *Handler) moduleRoutes() []Route {
	if h.registry == nil {
		return nil
	}

	base := modulesPrefix + "{namespace}/{name}/{system}"

	return []Route{
		{
			Method: http.MethodGet,
			Path:   base + "/versions",
			// The list of versions needs registry:read on the namespace. A host
			// other than the configured host answers 404.
			Scope:   ScopeRegistry,
			Actions: []identity.Action{identity.ActionRegistryRead},
			Resolve: h.resolveRegistryNamespace,
			Serve:   h.moduleVersions,
		},
		{
			Method: http.MethodGet,
			Path:   base + "/{version}/download",
			// The download answer needs registry:read on the namespace. It holds
			// the signed URL of the archive in X-Terraform-Get.
			Scope:   ScopeRegistry,
			Actions: []identity.Action{identity.ActionRegistryRead},
			Resolve: h.resolveRegistryNamespace,
			Serve:   h.moduleDownload,
		},
		{
			Method: http.MethodGet,
			Path:   base + "/{version}/files/{sha256}",
			// OpenTofu fetches the archive without credentials, so the signature
			// in the query is the credential: the download answer minted it for a
			// caller who held registry:read. It expires, and it names one archive
			// of one release.
			Scope:   ScopeSigned,
			Actions: []identity.Action{identity.ActionRegistryRead},
			Resolve: nil,
			Serve:   h.moduleFile,
		},
	}
}

// moduleVersion is one version in the version list of a module.
type moduleVersion struct {
	Version string `json:"version"`
}

// moduleVersionList is the answer to the version list of a module. The
// protocol wraps the list in a list of modules that has one element.
type moduleVersionList struct {
	Modules []moduleVersions `json:"modules"`
}

type moduleVersions struct {
	Versions []moduleVersion `json:"versions"`
}

// moduleVersions serves GET /v1/modules/{namespace}/{name}/{system}/versions.
func (h *Handler) moduleVersions(w http.ResponseWriter, r *http.Request, p identity.Principal, obj identity.Object) {
	ctx := r.Context()
	addr := moduleOf(r, obj.Namespace())

	releases, err := h.registry.service.IndexedModuleReleases(ctx, addr.address(), addressID(r))
	if err != nil {
		h.registryReadError(w, r, p, err)

		return
	}

	list := moduleVersions{Versions: make([]moduleVersion, 0, len(releases))}
	for i := range releases {
		list.Versions = append(list.Versions, moduleVersion{Version: releases[i].Version})
	}

	h.writeRegistryJSON(ctx, w, moduleVersionList{Modules: []moduleVersions{list}})
}

// moduleDownload serves GET /v1/modules/{namespace}/{name}/{system}/{version}/download.
// It answers 204 with the signed URL of the archive in X-Terraform-Get, as the
// protocol asks.
func (h *Handler) moduleDownload(w http.ResponseWriter, r *http.Request, p identity.Principal, obj identity.Object) {
	ctx := r.Context()
	addr := moduleOf(r, obj.Namespace())

	rel, err := h.registry.service.ModuleRelease(ctx, addr.ns, addr.name, addr.system, addr.version, addressID(r))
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

	// Defense in depth: Validate keeps a module release to one archive. This
	// check stays so that a store that returns another shape serves nothing.
	if len(rel.Archives) != 1 {
		h.registryNotFound(ctx, w)

		return
	}

	signer, err := h.registry.signer(ctx)
	if err != nil {
		h.signingUnavailable(ctx, w, err)

		return
	}

	w.Header().Set("X-Terraform-Get", moduleFileURL(h.baseURL.BaseURL(r), signer, addr, rel.Archives[0]))
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusNoContent)
}

// archiveHint returns the value of the archive query member that tells the
// client how to unpack the file. The file name has the extension of the
// format. The signed URL has no extension of its own.
func archiveHint(fileName string) string {
	switch {
	case strings.HasSuffix(fileName, ".tar.gz"):
		return "tar.gz"
	case strings.HasSuffix(fileName, ".zip"):
		return "zip"
	default:
		return ""
	}
}

// fields returns the fields of the MAC input of the archive sum of a.
func (a moduleAddress) fields(sum string) []string {
	return []string{a.ns.String(), a.name, a.system, a.version, sum}
}

// moduleFileURL returns the signed URL of the archive of a module release. The
// archive member tells the client the format. The signature does not cover it:
// it changes how the client unpacks the file, and nothing else.
func moduleFileURL(base string, u urlSigner, addr moduleAddress, a registry.Archive) string {
	return base + modulesPrefix + url.PathEscape(addr.ns.String()) + "/" + url.PathEscape(addr.name) + "/" +
		url.PathEscape(addr.system) + "/" + url.PathEscape(addr.version) + "/files/" + url.PathEscape(a.SHA256) +
		"?archive=" + archiveHint(a.FileName) + "&" + u.query(signedKindModule, addr.fields(a.SHA256)...)
}

// moduleFile serves GET /v1/modules/{namespace}/{name}/{system}/{version}/files/{sha256}.
func (h *Handler) moduleFile(w http.ResponseWriter, r *http.Request, _ identity.Principal, _ identity.Object) {
	ctx := r.Context()

	ns, err := namespace.ParseName(r.PathValue("namespace"))
	if err != nil {
		h.registryNotFound(ctx, w)

		return
	}

	addr, sum := moduleOf(r, ns), r.PathValue("sha256")

	// The signature is checked before the store is read, so a request without a
	// valid signature learns nothing about what exists.
	if verifyErr := h.registry.verifySigned(ctx, r, signedKindModule, addr.fields(sum)...); verifyErr != nil {
		h.refuseSigned(w, r, ns, verifyErr)

		return
	}

	size, body, err := h.registry.service.OpenModuleFile(ctx, addr.address(), addr.version, sum)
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
