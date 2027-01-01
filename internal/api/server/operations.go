package server

import (
	"maps"
	"net/http"

	"opendustpan.org/opendustpan/internal/api/apidesc"
	"opendustpan.org/opendustpan/internal/api/stategate"
	"opendustpan.org/opendustpan/pkg/identity"
)

// Tags of the operations of this adapter.
const (
	tagApprovals   = "approvals"
	tagPreferences = "preferences"
	tagGitHostLink = "git-host-links"
	tagSettings    = "settings"
)

// operationLabels names the routes of this adapter that sit under
// apidesc.Prefix and that the description holds. The key is the pattern of the
// route. A route under the prefix with no entry here has no operationId, so
// the server refuses to start with it.
//
//nolint:gochecknoglobals // A fixed table; Go has no constant maps.
var operationLabels = map[string]apidesc.Label{
	apidesc.Pattern(http.MethodGet, capabilitiesPath): apidesc.Name("getCapabilities", "capabilities").
		WithBodies(apidesc.NoBody, apidesc.Typed[capabilitiesResponse]("Capabilities",
			apidesc.Named[stateWriteGatesBody]("StateWriteGates"),
			apidesc.DeclareOpenEnum[stategate.Mode]("StateWriteGatesMode",
				string(stategate.ModeOn), string(stategate.ModeOff)),
			apidesc.DeclareOpenEnum[stategate.WritePath]("StateWritePath", writePaths()...))),
	apidesc.Pattern(http.MethodGet, openAPIPath): apidesc.Name("getApiDescription", "description").
		WithBodies(apidesc.NoBody, apidesc.Free("ApiDescription")),
	apidesc.Pattern(http.MethodPost, gitHostLinkRequestsPath): apidesc.Name("startGitHostLinkRequest", tagGitHostLink).
		WithStatus(http.StatusCreated).
		On(apidesc.KindCaller).
		WithBodies(apidesc.NoBody, apidesc.Typed[startGitHostLinkResponse]("StartGitHostLinkResponse")),
	apidesc.Pattern(http.MethodPost, gitHostLinkShowPath): apidesc.Name("showGitHostLinkRequest", tagGitHostLink).
		On(apidesc.KindCaller).
		WithBodies(
			apidesc.Typed[gitHostLinkTokenRequest]("GitHostLinkTokenRequest"),
			apidesc.Typed[gitHostLinkRequestResponse](
				"GitHostLinkRequest", apidesc.Named[gitHostAccountBody]("GitHostLinkAccount"),
				apidesc.Named[currentGitHostLinkBody]("CurrentGitHostLink"),
			),
		),
	apidesc.Pattern(http.MethodPost, gitHostLinksPath): apidesc.Name("acceptGitHostLink", tagGitHostLink).
		WithStatus(http.StatusCreated).
		On(apidesc.KindCaller).
		WithBodies(
			apidesc.Typed[acceptGitHostLinkRequest]("AcceptGitHostLinkRequest"),
			apidesc.Typed[acceptGitHostLinkResponse](
				"AcceptGitHostLinkResponse",
				apidesc.Named[gitHostLinkBody]("GitHostLink"), apidesc.Named[gitHostAccountBody]("GitHostLinkAccount"),
			),
		),
	apidesc.Pattern(http.MethodGet, gitHostLinksPath): apidesc.Name("listGitHostLinks", tagGitHostLink).
		On(apidesc.KindCaller).
		WithBodies(
			apidesc.NoBody,
			apidesc.Typed[gitHostLinkListResponse](
				"ListGitHostLinksResponse",
				apidesc.Named[gitHostLinkBody]("GitHostLink"), apidesc.Named[gitHostAccountBody]("GitHostLinkAccount"),
			),
		),
	apidesc.Pattern(http.MethodDelete, gitHostLinkPath): apidesc.Name("deleteGitHostLink", tagGitHostLink).
		On(apidesc.KindCaller).
		WithBodies(apidesc.NoBody, apidesc.NoBody),
	apidesc.Pattern(http.MethodDelete, principalGitHostLinks): apidesc.Name("deletePrincipalGitHostLink", tagGitHostLink).
		On(apidesc.KindServer).
		WithBodies(apidesc.NoBody, apidesc.NoBody),
	apidesc.Pattern(http.MethodGet, preferencesPath): apidesc.Name("getPreferences", tagPreferences).
		WithETag().
		On(apidesc.KindCaller).
		WithBodies(apidesc.NoBody, preferencesSchema),
	apidesc.Pattern(http.MethodPatch, preferencesPath): apidesc.Name("updatePreferences", tagPreferences).
		WithIfMatch().
		WithETag().
		On(apidesc.KindCaller).
		WithBodies(apidesc.Typed[updatePreferencesRequest](
			"UpdatePreferencesRequest", apidesc.Named[terminalSchemesPatchRequest]("TerminalSchemesPatch"),
		), preferencesSchema),
	apidesc.Pattern(http.MethodGet, settingsPath): apidesc.Name("getSettings", tagSettings).
		WithETag().
		On(apidesc.KindServer).
		WithBodies(apidesc.NoBody, installationSettingsSchema),
	apidesc.Pattern(http.MethodPatch, settingsPath): apidesc.Name("updateSettings", tagSettings).
		WithKey().WithIfMatchRequired().
		WithETag().
		On(apidesc.KindServer).
		WithBodies(settingsPatchSchema, settingsSchema),
	apidesc.Pattern(http.MethodGet, namespaceSettingsPath): apidesc.Name("getNamespaceSettings", tagSettings).
		WithETag().
		On(apidesc.KindNamespace).
		WithBodies(apidesc.NoBody, settingsSchema),
	apidesc.Pattern(http.MethodPatch, namespaceSettingsPath): apidesc.Name("updateNamespaceSettings", tagSettings).
		WithKey().WithIfMatchRequired().
		WithETag().
		On(apidesc.KindNamespace).
		WithBodies(settingsPatchSchema, settingsSchema),
	apidesc.Pattern(http.MethodGet, ipAllowlistViewPath): apidesc.Name("getNamespaceIPAllowlist", tagSettings).
		WithETag().
		On(apidesc.KindNamespace).
		WithBodies(apidesc.NoBody, settingsSchema),
	apidesc.Pattern(http.MethodPatch, ipAllowlistViewPath): apidesc.Name("updateNamespaceIPAllowlist", tagSettings).
		WithKey().WithIfMatchRequired().
		WithETag().
		On(apidesc.KindNamespace).
		WithBodies(settingsPatchSchema, settingsSchema),
}

// The bodies that several routes share. The types of the bodies are the types
// that the handlers write and read, so the description cannot drift from
// them.
//
//nolint:gochecknoglobals // Fixed values; Go has no constant structs.
var (
	approvalDefaultSchema = apidesc.Typed[approvalDefaultBody](
		"ApprovalDefault",
		apidesc.Named[approversBody]("Approvers"),
	)
	approvalRuleSchema = apidesc.Typed[approvalRuleBody]("ApprovalRule", apidesc.Named[approversBody]("Approvers"))
	// approvalRuleListSchema is the answer of the list of approval rules.
	approvalRuleListSchema = apidesc.Typed[approvalRuleListBody](
		"ListApprovalRulesResponse", apidesc.Named[approvalRuleBody]("ApprovalRule"),
		apidesc.Named[approversBody]("Approvers"),
	)
	preferencesSchema = apidesc.Typed[preferencesResponse](
		"Preferences", apidesc.Named[terminalSchemesResponse]("TerminalSchemes"),
	)
	settingsSchema = apidesc.Typed[settingsBody](
		"Settings", apidesc.Named[settingBody]("Setting"), settingValueSchema,
	)
	installationSettingsSchema = apidesc.Typed[installationSettingsBody](
		"InstallationSettings", apidesc.Named[settingBody]("Setting"), settingValueSchema,
		apidesc.Named[clientAddressBody]("ClientAddressSettings"),
		apidesc.Named[untrustedForwarderBody]("UntrustedForwarder"),
		apidesc.Named[passkeyLimitsBody]("PasskeySignInLimits"),
	)
	settingsPatchSchema = apidesc.Typed[settingsPatchRequest]("UpdateSettingsRequest", settingValueSchema)
)

// Operations returns the routes of this adapter that the description holds:
// the routes under apidesc.Prefix and the model connection routes on the
// allowed outside prefixes. A route that
// the unmoved paths still serve is not in the list.
//
// The sign-in with the one-time code of the dev command is not in the list.
// It is on apidesc.Undescribed with the reason, and apidesc.Collect leaves it
// out by its exact pattern.
func (h *Handler) Operations() []apidesc.Operation {
	rows := make([]apidesc.Row, 0, len(h.routes))

	for _, route := range h.routes {
		rows = append(rows, apidesc.Row{
			Method: route.Method, Path: route.Path, Actions: actionNames(route.Actions), NamespaceActions: nil,
			Public:         route.Scope == ScopePublic,
			IdempotencyKey: false,
		})
	}

	return apidesc.Collect(rows, allLabels)
}

// allLabels joins the labels of the routes of this adapter: the table that
// Operations and queryOf read.
//
//nolint:gochecknoglobals // A fixed table, built once from the two tables above.
var allLabels = joinLabels()

// joinLabels returns one table with the labels of operationLabels, of
// gitHostOperationLabels, of the gate and access limit routes, of
// storeCheckOperationLabels, of the local user routes, of the passkey routes,
// of the break-glass routes, of the first administrator routes, of the
// access-review export routes, of the backup
// and restore routes, of the maintenance routes, of the directory sign-in
// routes, of the second factor, of the model connection routes and of the session key routes.
func joinLabels() map[string]apidesc.Label {
	labels := maps.Clone(operationLabels)
	maps.Copy(labels, gitHostOperationLabels)
	maps.Copy(labels, gateObjectLabels())
	labels[apidesc.Pattern("GET", gatePacksPath)] = gatePackLabel()
	labels[apidesc.Pattern("POST", gatePackInstallPath)] = gatePackInstallLabel()
	maps.Copy(labels, storeCheckOperationLabels())
	maps.Copy(labels, localUserOperationLabels())
	maps.Copy(labels, passkeyOperationLabels())
	maps.Copy(labels, breakGlassOperationLabels())
	maps.Copy(labels, enrollmentCodeOperationLabels())
	maps.Copy(labels, totpFactorOperationLabels())
	maps.Copy(labels, firstAdministratorOperationLabels())
	maps.Copy(labels, callerOperationLabels())
	maps.Copy(labels, tokenListOperationLabels())
	maps.Copy(labels, reviewOperationLabels())
	maps.Copy(labels, backupOperationLabels())
	maps.Copy(labels, auditChainOperationLabels())
	maps.Copy(labels, maintenanceOperationLabels())
	maps.Copy(labels, directorySignInOperationLabels())
	maps.Copy(labels, secondFactorOperationLabels())
	maps.Copy(labels, proxyRuleOperationLabels())
	maps.Copy(labels, agentOperationLabels())
	maps.Copy(labels, sessionKeyOperationLabels())
	maps.Copy(labels, agreementOperationLabels())

	return labels
}

// queryOf returns the query of a request, as the label of its route allows
// the handler to read it. A route that the unmoved paths still serve is not in
// the description, and its handler reads every name.
func queryOf(r *http.Request) apidesc.Query {
	return apidesc.QueryOf(r, allLabels)
}

// actionNames returns the actions as text.
func actionNames(actions []identity.Action) []string {
	out := make([]string, len(actions))
	for i, action := range actions {
		out[i] = string(action)
	}

	return out
}

// writePaths returns the names of every write path of the state.write gates,
// the values of the enum StateWritePath.
func writePaths() []string {
	all := append(stategate.CheckedPaths(), stategate.UncheckedPaths()...)
	out := make([]string, 0, len(all))

	for _, p := range all {
		out = append(out, string(p))
	}

	return out
}
