package registry

import (
	"net/http"

	"opendustpan.org/opendustpan/internal/registry/service"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/registry"
)

type versionDocument struct {
	Kind           string `json:"kind"`
	Name           string `json:"name"`
	System         string `json:"system"`
	Version        string `json:"version"`
	State          string `json:"state"`
	KeyFingerprint string `json:"keyFingerprint"`
	// SignatureVerifiedAtPublish reports that the publish checked the
	// signature with a key that the namespace trusted then. It does not say
	// that the namespace still trusts the key: the protocol serves no download
	// of a release whose key the namespace removed.
	SignatureVerifiedAtPublish bool          `json:"signatureVerifiedAtPublish"`
	Files                      []releaseFile `json:"files"`
}
type versionList struct {
	Releases []versionDocument `json:"releases"`
}

func versionOf(rel registry.Release) versionDocument {
	files := toRelease(rel, false).Files
	if rel.Address.Kind == registry.KindModule {
		files = files[fixedFiles:]
	}
	return versionDocument{
		Kind:                       string(rel.Address.Kind),
		Name:                       rel.Address.Name,
		System:                     rel.Address.System,
		Version:                    rel.Version,
		State:                      rel.State.String(),
		KeyFingerprint:             rel.KeyFingerprint,
		SignatureVerifiedAtPublish: rel.KeyFingerprint != "",
		Files:                      files,
	}
}

func (h *Handler) listVersions(w http.ResponseWriter, r *http.Request, p identity.Principal, obj identity.Object) {
	ctx := r.Context()
	include := queryOf(r).Get("include")
	if include != "" && include != "true" && include != "false" {
		h.writeError(ctx, w, registry.ErrInvalid)
		return
	}
	releases, err := h.service.ListReleases(
		ctx,
		callerOf(r, p),
		obj.Namespace(),
		service.ListOptions{Include: include == "true"},
	)
	if err != nil {
		h.writeError(ctx, w, err)
		return
	}
	out := versionList{Releases: make([]versionDocument, 0, len(releases))}
	for i := range releases {
		out.Releases = append(out.Releases, versionOf(releases[i]))
	}
	h.writeJSON(ctx, w, http.StatusOK, out)
}

func (h *Handler) showVersion(w http.ResponseWriter, r *http.Request, p identity.Principal, obj identity.Object) {
	ctx := r.Context()
	rel, err := h.service.ShowRelease(ctx, callerOf(r, p), versionAddress(r, obj), r.PathValue("version"))
	if err != nil {
		h.writeError(ctx, w, err)
		return
	}
	h.writeJSON(ctx, w, http.StatusOK, versionOf(rel))
}
