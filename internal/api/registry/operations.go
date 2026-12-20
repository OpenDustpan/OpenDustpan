package registry

import (
	"net/http"

	"opendustpan.org/opendustpan/internal/api/apidesc"
	"opendustpan.org/opendustpan/internal/api/route"
)

// tagRegistry is the tag of every operation of this adapter.
const tagRegistry = "registry"

// operationLabels names the routes of this adapter. The key is the pattern of
// the route. The Idempotency-Key flag comes from Route.IdempotencyKey, whose
// comment says what the wrapper does with the header, so no label sets it. No
// route takes If-Match, and no answer holds an ETag.
//
//nolint:gochecknoglobals // A fixed table; Go has no constant maps.
var operationLabels = map[string]apidesc.Label{
	// The body of an upload is the raw bytes of one file, with the media type
	// application/octet-stream. The description holds JSON bodies only, so it
	// does not show this body.
	apidesc.Pattern(http.MethodPost, uploadsPath): apidesc.Name("stageRegistryUpload", tagRegistry).
		WithStatus(http.StatusCreated).
		On(apidesc.KindNamespace).
		WithBodies(apidesc.NoBody, apidesc.Typed[stagedDocument]("StagedUpload")),
	apidesc.Pattern(http.MethodPut, versionPath): apidesc.Name("publishProviderRelease", tagRegistry).
		On(apidesc.KindNamespace).
		WithBodies(apidesc.Typed[publishBody]("PublishProviderReleaseRequest", apidesc.Named[publishFile]("PublishFile")),
			releaseBody),
	apidesc.Pattern(http.MethodGet, limitsPath): apidesc.Name("getRegistryLimits", tagRegistry).
		On(apidesc.KindNamespace).
		WithBodies(apidesc.NoBody, apidesc.Typed[limitsDocument]("RegistryLimits", apidesc.Named[limitDocument]("RegistryLimit"))),
	apidesc.Pattern(http.MethodGet, providersPath): apidesc.Name("listRegistryProviders", tagRegistry).
		On(apidesc.KindNamespace).
		WithQuery(
			apidesc.IntegerParam("pageSize", "The largest number of providers on the page."),
			apidesc.StringParam("pageToken", "The nextPageToken of the page before."),
		).
		WithBodies(apidesc.NoBody, apidesc.Typed[listProvidersResponse](
			"ListRegistryProvidersResponse", apidesc.Named[providerDocument]("RegistryProvider"),
		)),
	apidesc.Pattern(http.MethodGet, versionsPath): apidesc.Name("listProviderReleases", tagRegistry).
		On(apidesc.KindNamespace).
		WithBodies(apidesc.NoBody, apidesc.Typed[listReleasesResponse](
			"ListProviderReleasesResponse", releaseNames...,
		)),
	apidesc.Pattern(http.MethodGet, versionPath): apidesc.Name("getProviderRelease", tagRegistry).
		On(apidesc.KindNamespace).
		WithBodies(apidesc.NoBody, releaseBody),
	apidesc.Pattern(http.MethodPut, moduleVersionPath): apidesc.Name("publishModuleRelease", tagRegistry).
		On(apidesc.KindNamespace).
		WithBodies(apidesc.Typed[publishModuleBody]("PublishModuleReleaseRequest"), moduleReleaseBody),
	apidesc.Pattern(http.MethodGet, modulesPath): apidesc.Name("listRegistryModules", tagRegistry).
		On(apidesc.KindNamespace).
		WithQuery(
			apidesc.IntegerParam("pageSize", "The largest number of modules on the page."),
			apidesc.StringParam("pageToken", "The nextPageToken of the page before."),
		).
		WithBodies(apidesc.NoBody, apidesc.Typed[listModulesResponse](
			"ListRegistryModulesResponse", apidesc.Named[moduleDocument]("RegistryModule"),
		)),
	apidesc.Pattern(http.MethodGet, moduleVersionsPath): apidesc.Name("listModuleReleases", tagRegistry).
		On(apidesc.KindNamespace).
		WithBodies(apidesc.NoBody, apidesc.Typed[listModuleReleasesResponse](
			"ListModuleReleasesResponse", moduleReleaseNames...,
		)),
	apidesc.Pattern(http.MethodGet, moduleVersionPath): apidesc.Name("getModuleRelease", tagRegistry).
		On(apidesc.KindNamespace).
		WithBodies(apidesc.NoBody, moduleReleaseBody),
	apidesc.Pattern(http.MethodPut, pluginVersionPath): apidesc.Name("publishPluginRelease", tagRegistry).
		On(apidesc.KindNamespace).
		WithBodies(apidesc.Typed[publishPluginBody]("PublishPluginReleaseRequest", apidesc.Named[publishFile]("PublishFile")),
			pluginReleaseBody),
	// The answer is the raw bytes of the archive, with the media type
	// application/octet-stream. The description holds JSON bodies only, so it
	// does not show this body.
	apidesc.Pattern(http.MethodGet, pluginFilePath): apidesc.Name("downloadPluginArchive", tagRegistry).
		WithStatus(http.StatusOK).
		On(apidesc.KindNamespace).
		WithBodies(apidesc.NoBody, apidesc.NoBody),
	// The signed download of a plugin archive needs no sign-in: the token in
	// the path is the authorization. The answer is the raw bytes of the
	// archive, which the description does not show.
	apidesc.Pattern(http.MethodGet, pluginDownloadsPath): apidesc.Name("downloadSignedPluginArchive", tagRegistry).
		WithStatus(http.StatusOK).
		WithBodies(apidesc.NoBody, apidesc.NoBody),

	apidesc.Pattern(http.MethodGet, releasesPath): apidesc.Name("listRegistryReleases", tagRegistry).
		On(apidesc.KindNamespace).
		WithQuery(apidesc.BooleanParam("include", "Include retracted and revoked versions.")).
		WithBodies(apidesc.NoBody, apidesc.Typed[versionList]("RegistryVersionList", apidesc.Named[versionDocument]("RegistryVersion"), apidesc.Named[releaseFile]("ProviderReleaseFile"))),
	apidesc.Pattern(http.MethodGet, releasePath): apidesc.Name("showRegistryRelease", tagRegistry).
		On(apidesc.KindNamespace).
		WithQuery(apidesc.StringParam("system", "The target system of a module.")).
		WithBodies(apidesc.NoBody, apidesc.Typed[versionDocument]("RegistryVersion", apidesc.Named[releaseFile]("ProviderReleaseFile"))),
	apidesc.Pattern(http.MethodPost, deprecatePath): apidesc.Name("deprecateRegistryRelease", tagRegistry).
		On(apidesc.KindNamespace).
		WithStatus(http.StatusNoContent).
		WithQuery(apidesc.StringParam("system", "The target system of a module.")).
		WithBodies(apidesc.Typed[moveBody]("RegistryMoveRequest"), apidesc.NoBody),
	apidesc.Pattern(http.MethodPost, yankPath): apidesc.Name("yankRegistryRelease", tagRegistry).
		On(apidesc.KindNamespace).
		WithStatus(http.StatusNoContent).
		WithQuery(apidesc.StringParam("system", "The target system of a module.")).
		WithBodies(apidesc.Typed[moveBody]("RegistryMoveRequest"), apidesc.NoBody),
	apidesc.Pattern(http.MethodPost, revokePath): apidesc.Name("revokeRegistryRelease", tagRegistry).
		On(apidesc.KindNamespace).
		WithStatus(http.StatusNoContent).
		WithQuery(apidesc.StringParam("system", "The target system of a module.")).
		WithBodies(apidesc.Typed[moveBody]("RegistryMoveRequest"), apidesc.NoBody),
	apidesc.Pattern(http.MethodPost, keysPath): apidesc.Name("addRegistryKey", tagRegistry).
		WithStatus(http.StatusCreated).
		On(apidesc.KindNamespace).
		WithBodies(apidesc.Typed[keyBody]("AddRegistryKeyRequest"), keyResponse),
	apidesc.Pattern(http.MethodGet, keysPath): apidesc.Name("listRegistryKeys", tagRegistry).
		On(apidesc.KindNamespace).
		WithBodies(apidesc.NoBody, apidesc.Typed[listKeysResponse]("ListRegistryKeysResponse",
			apidesc.Named[keyDocument]("RegistryKey"))),
	apidesc.Pattern(http.MethodDelete, keyPath): apidesc.Name("removeRegistryKey", tagRegistry).
		On(apidesc.KindNamespace).
		WithBodies(apidesc.NoBody, apidesc.NoBody),
}

// The bodies that several routes share.
//
//nolint:gochecknoglobals // Fixed values; Go has no constant structs.
var (
	releaseNames = []apidesc.Declaration{apidesc.Named[releaseFile]("ProviderReleaseFile")}
	releaseBody  = apidesc.Typed[releaseDocument]("ProviderRelease", releaseNames...)
	keyResponse  = apidesc.Typed[keyDocument]("RegistryKey")

	pluginReleaseBody = apidesc.Typed[pluginReleaseDocument](
		"PluginRelease", apidesc.Named[pluginReleaseFile]("PluginReleaseFile"),
	)

	moduleReleaseNames = []apidesc.Declaration{apidesc.Named[moduleArchiveDocument]("ModuleReleaseArchive")}
	moduleReleaseBody  = apidesc.Typed[moduleReleaseDocument]("ModuleRelease", moduleReleaseNames...)
)

// queryOf returns the query of a request, as the label of its route allows
// the handler to read it.
func queryOf(r *http.Request) apidesc.Query {
	return apidesc.QueryOf(r, operationLabels)
}

// Operations returns the routes of this adapter that the description of the
// tool-neutral REST API holds: the routes under apidesc.Prefix.
func (h *Handler) Operations() []apidesc.Operation {
	rows := make([]apidesc.Row, 0, len(h.routes))

	for _, rt := range h.routes {
		actions := make([]string, 0, len(rt.Actions))
		for _, action := range rt.Actions {
			actions = append(actions, string(action))
		}

		rows = append(rows, apidesc.Row{
			Method: rt.Method, Path: rt.Path, Actions: actions, NamespaceActions: nil,
			Public: rt.Scope == route.ScopePublic, IdempotencyKey: rt.IdempotencyKey,
		})
	}

	return apidesc.Collect(rows, operationLabels)
}
