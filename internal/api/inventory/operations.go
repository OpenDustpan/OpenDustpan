package inventory

import (
	"net/http"
	"slices"

	"opendustpan.org/opendustpan/internal/api/apidesc"
	"opendustpan.org/opendustpan/internal/api/problem"
	"opendustpan.org/opendustpan/internal/api/route"
	"opendustpan.org/opendustpan/pkg/identity"
	coreinventory "opendustpan.org/opendustpan/pkg/inventory"
)

// Tags of the operations of this adapter.
const (
	tagUnits       = "units"
	tagCollections = "collections"
	tagLocks       = "locks"
	tagViews       = "views"
	tagSharing     = "output-sharing"
	tagPlacement   = "placement"
)

const (
	namespacePath  = v1Prefix + "/namespaces/{namespace}"
	collectionPath = namespacePath + "/collections/{collection}"
	viewPath       = namespacePath + "/views/{view_id}"
	placementPath  = namespacePath + "/placement-rules"
	placementOne   = placementPath + "/{rule}"
)

// operationLabels names the routes of this adapter that sit under
// apidesc.Prefix. The key is the pattern of the route.
//
//nolint:gochecknoglobals // A fixed table; Go has no constant maps.
var operationLabels = map[string]apidesc.Label{
	apidesc.Pattern(http.MethodGet, holdPath): apidesc.Name("previewUnitChangeHolds", tagUnits).
		On(apidesc.KindUnit).
		WithBodies(apidesc.NoBody,
			apidesc.Typed[releasePreview]("UnitChangeHoldPreview", apidesc.Named[previewOpening]("ChangeHoldOpening"))),
	apidesc.Pattern(http.MethodPost, holdPath+"/release"): apidesc.Name("releaseUnitChangeHolds", tagUnits).
		On(apidesc.KindUnit).
		WithStatus(http.StatusNoContent).
		WithBodies(apidesc.Typed[holdReleaseBody]("ReleaseUnitChangeHoldsRequest"), apidesc.NoBody),
	apidesc.Pattern(http.MethodGet, namespacePath+"/units"): apidesc.Name("listUnits", tagUnits).
		On(apidesc.KindNamespace).
		WithQuery(append(
			slices.Clone(unitPageQuery),
			apidesc.StringParam("label", "Keeps the units with this label, as key=value. All label values must match.").
				Repeat(),
			apidesc.StringParam("reference", "Keeps the unit with this reference in the namespace.").Repeat(),
			apidesc.StringParam("state", "Keeps the units in this state. One of the states must match.").Repeat(),
			apidesc.StringParam("history", "With at, list up to 100 versions of this workspace ID, newest first."),
			apidesc.StringParam(
				"at",
				"Lists the units as they were at this time, an RFC 3339 time with Z or an offset, "+
					"for example 2026-10-18T09:30:00Z. It takes no filter and no page token.",
			),
		)...).
		WithBodies(apidesc.NoBody, unitList),
	apidesc.Pattern(http.MethodGet, namespacePath+"/deleted-units"): apidesc.Name("listDeletedUnits", tagUnits).
		On(apidesc.KindNamespace).
		WithQuery(
			apidesc.IntegerParam("pageSize", "The largest number of deleted units on the page."),
			apidesc.StringParam("pageToken", "The nextPageToken of the page before."),
			apidesc.StringParam("tool", "Keeps the units of this tool."),
			apidesc.StringParam("namePrefix", "Keeps the units whose name starts with this text."),
			apidesc.IntegerParam("purgeWithinDays", "Keeps the units that the server purges within this number of days."),
		).
		WithBodies(apidesc.NoBody, apidesc.Typed[listDeletedUnitsResponse](
			"ListDeletedUnitsResponse", apidesc.Named[deletedUnitEntry]("DeletedUnit"),
		)),

	apidesc.Pattern(http.MethodGet, namespacePath+"/collections"): apidesc.Name("listCollections", tagCollections).
		On(apidesc.KindNamespace).
		WithBodies(apidesc.NoBody, apidesc.Typed[collectionsResponse](
			"ListCollectionsResponse", apidesc.Named[collectionEntry]("Collection"),
		)),
	apidesc.Pattern(http.MethodPost, namespacePath+"/collections"): apidesc.Name("createCollection", tagCollections).
		WithStatus(http.StatusCreated).
		On(apidesc.KindNamespace).
		WithBodies(apidesc.Typed[createCollectionRequest]("CreateCollectionRequest"), collectionBody),
	apidesc.Pattern(http.MethodGet, collectionPath): apidesc.Name("getCollection", tagCollections).
		On(apidesc.KindCollection).
		WithBodies(apidesc.NoBody, collectionBody),
	apidesc.Pattern(http.MethodDelete, collectionPath): apidesc.Name("deleteCollection", tagCollections).
		On(apidesc.KindCollection).
		WithBodies(apidesc.NoBody, apidesc.NoBody),

	apidesc.Pattern(http.MethodGet, placementPath): apidesc.Name("listPlacementRules", tagPlacement).
		On(apidesc.KindNamespace).
		WithBodies(apidesc.NoBody, apidesc.Typed[placementRulesResponse](
			"ListPlacementRulesResponse", apidesc.Named[placementRuleEntry]("PlacementRule"),
		)),
	apidesc.Pattern(http.MethodPost, placementPath): apidesc.Name("createPlacementRule", tagPlacement).
		WithStatus(http.StatusCreated).
		On(apidesc.KindNamespace).
		WithBodies(apidesc.Typed[placementRuleRequest]("PlacementRuleRequest"), placementRuleBody),
	apidesc.Pattern(http.MethodGet, placementOne): apidesc.Name("getPlacementRule", tagPlacement).
		On(apidesc.KindNamespace).
		WithBodies(apidesc.NoBody, placementRuleBody),
	apidesc.Pattern(http.MethodPut, placementOne): apidesc.Name("updatePlacementRule", tagPlacement).
		On(apidesc.KindNamespace).
		WithBodies(apidesc.Typed[placementRuleRequest]("PlacementRuleRequest"), placementRuleBody),
	apidesc.Pattern(http.MethodDelete, placementOne): apidesc.Name("deletePlacementRule", tagPlacement).
		On(apidesc.KindNamespace).
		WithBodies(apidesc.NoBody, apidesc.NoBody),

	apidesc.Pattern(http.MethodPut, collectionPath+"/lock"): apidesc.Name("lockCollection", tagLocks).
		On(apidesc.KindCollection).
		WithBodies(lockRequestBody, manualLockBody),
	apidesc.Pattern(http.MethodGet, collectionPath+"/lock"): apidesc.Name("getCollectionLock", tagLocks).
		On(apidesc.KindCollection).
		WithBodies(apidesc.NoBody, manualLockBody),
	apidesc.Pattern(http.MethodDelete, collectionPath+"/lock"): apidesc.Name("unlockCollection", tagLocks).
		On(apidesc.KindCollection).
		WithBodies(apidesc.NoBody, apidesc.NoBody),
	apidesc.Pattern(http.MethodPost, collectionPath+"/lock/force-unlock"): apidesc.Name(
		"forceUnlockCollection",
		tagLocks,
	).On(apidesc.KindCollection).WithBodies(apidesc.NoBody, apidesc.NoBody),

	apidesc.Pattern(http.MethodPut, namespacePath+"/lock"): apidesc.Name("lockNamespace", tagLocks).
		On(apidesc.KindNamespace).
		WithBodies(lockRequestBody, manualLockBody),
	apidesc.Pattern(http.MethodPost, namespacePath+"/unit-locks/bulk-lock"): apidesc.Name(
		"bulkLockUnits", tagLocks,
	).WithKey().On(apidesc.KindNamespace).WithBodies(bulkLockRequestBody, bulkLockResultBody),
	apidesc.Pattern(http.MethodPost, namespacePath+"/unit-locks/bulk-unlock"): apidesc.Name(
		"bulkUnlockUnits", tagLocks,
	).WithKey().On(apidesc.KindNamespace).WithBodies(bulkUnlockRequestBody, bulkLockResultBody),

	apidesc.Pattern(http.MethodGet, namespacePath+"/lock"): apidesc.Name("getNamespaceLock", tagLocks).
		On(apidesc.KindNamespace).
		WithBodies(apidesc.NoBody, manualLockBody),
	apidesc.Pattern(http.MethodDelete, namespacePath+"/lock"): apidesc.Name("unlockNamespace", tagLocks).
		On(apidesc.KindNamespace).
		WithBodies(apidesc.NoBody, apidesc.NoBody),
	apidesc.Pattern(http.MethodPost, namespacePath+"/lock/force-unlock"): apidesc.Name(
		"forceUnlockNamespace",
		tagLocks,
	).On(apidesc.KindNamespace).WithBodies(apidesc.NoBody, apidesc.NoBody),

	apidesc.Pattern(http.MethodGet, unitRulesPath): apidesc.Name("listUnitSharingRules", tagSharing).
		On(apidesc.KindUnit).WithBodies(apidesc.NoBody, sharingRuleListBody),
	apidesc.Pattern(http.MethodPost, unitRulesPath): apidesc.Name("saveUnitSharingRule", tagSharing).
		On(apidesc.KindUnit).
		WithStatus(http.StatusCreated).
		WithETag().
		WithBodies(apidesc.Typed[sharingRuleRequest]("SharingRuleRequest"), sharingRuleBody),
	apidesc.Pattern(http.MethodGet, unitRulesPath+oneRuleSuffix): apidesc.Name("getUnitSharingRule", tagSharing).
		On(apidesc.KindUnit).
		WithETag().
		WithBodies(apidesc.NoBody, sharingRuleBody),
	apidesc.Pattern(http.MethodPut, unitRulesPath+oneRuleSuffix): apidesc.Name("replaceUnitSharingRule", tagSharing).
		On(apidesc.KindUnit).
		WithKey().
		WithIfMatchRequired().
		WithETag().
		WithBodies(apidesc.Typed[sharingRuleOutputs]("SharingRuleOutputs"), sharingRuleBody),
	apidesc.Pattern(http.MethodDelete, unitRulesPath+oneRuleSuffix): apidesc.Name("removeUnitSharingRule", tagSharing).
		On(apidesc.KindUnit).
		WithBodies(apidesc.NoBody, apidesc.NoBody),
	apidesc.Pattern(http.MethodGet, collectionRulesPath): apidesc.Name("listCollectionSharingRules", tagSharing).
		On(apidesc.KindCollection).WithBodies(apidesc.NoBody, sharingRuleListBody),
	apidesc.Pattern(http.MethodPost, collectionRulesPath): apidesc.Name("saveCollectionSharingRule", tagSharing).
		On(apidesc.KindCollection).
		WithStatus(http.StatusCreated).
		WithETag().
		WithBodies(apidesc.Typed[sharingRuleRequest]("SharingRuleRequest"), sharingRuleBody),
	apidesc.Pattern(http.MethodGet, collectionRulesPath+oneRuleSuffix): apidesc.Name("getCollectionSharingRule", tagSharing).
		On(apidesc.KindCollection).
		WithETag().
		WithBodies(apidesc.NoBody, sharingRuleBody),
	apidesc.Pattern(http.MethodPut, collectionRulesPath+oneRuleSuffix): apidesc.Name("replaceCollectionSharingRule", tagSharing).
		On(apidesc.KindCollection).
		WithKey().
		WithIfMatchRequired().
		WithETag().
		WithBodies(apidesc.Typed[sharingRuleOutputs]("SharingRuleOutputs"), sharingRuleBody),
	apidesc.Pattern(http.MethodDelete, collectionRulesPath+oneRuleSuffix): apidesc.Name("removeCollectionSharingRule", tagSharing).
		On(apidesc.KindCollection).
		WithBodies(apidesc.NoBody, apidesc.NoBody),
	apidesc.Pattern(http.MethodGet, namespaceRulesPath): apidesc.Name("listNamespaceSharingRules", tagSharing).
		On(apidesc.KindNamespace).WithBodies(apidesc.NoBody, sharingRuleListBody),
	apidesc.Pattern(http.MethodPost, namespaceRulesPath): apidesc.Name("saveNamespaceSharingRule", tagSharing).
		On(apidesc.KindNamespace).
		WithStatus(http.StatusCreated).
		WithETag().
		WithBodies(apidesc.Typed[sharingRuleRequest]("SharingRuleRequest"), sharingRuleBody),
	apidesc.Pattern(http.MethodGet, namespaceRulesPath+oneRuleSuffix): apidesc.Name("getNamespaceSharingRule", tagSharing).
		On(apidesc.KindNamespace).
		WithETag().
		WithBodies(apidesc.NoBody, sharingRuleBody),
	apidesc.Pattern(http.MethodPut, namespaceRulesPath+oneRuleSuffix): apidesc.Name("replaceNamespaceSharingRule", tagSharing).
		On(apidesc.KindNamespace).
		WithKey().
		WithIfMatchRequired().
		WithETag().
		WithBodies(apidesc.Typed[sharingRuleOutputs]("SharingRuleOutputs"), sharingRuleBody),
	apidesc.Pattern(http.MethodDelete, namespaceRulesPath+oneRuleSuffix): apidesc.Name("removeNamespaceSharingRule", tagSharing).
		On(apidesc.KindNamespace).
		WithBodies(apidesc.NoBody, apidesc.NoBody),
	apidesc.Pattern(http.MethodGet, outputSharingPath): apidesc.Name("getOutputSharing", tagSharing).
		On(apidesc.KindNamespace).
		WithBodies(apidesc.NoBody, outputSharingBody),
	apidesc.Pattern(http.MethodPut, outputSharingPath): apidesc.Name("setOutputSharing", tagSharing).
		On(apidesc.KindNamespace).
		WithBodies(apidesc.Typed[outputSharingRequest]("OutputSharingRequest"), outputSharingBody),

	apidesc.Pattern(http.MethodGet, dependentsPath): apidesc.Name("getUnitDependents", tagUnits).
		On(apidesc.KindUnit).
		WithBodies(apidesc.NoBody, apidesc.Typed[dependentsDocument]("UnitDependents", apidesc.Named[dependentEdge]("DependentEdge"))),

	apidesc.Pattern(http.MethodGet, outputsPath): apidesc.Name("getUnitOutputs", tagOutputs).
		On(apidesc.KindUnit).
		WithBodies(apidesc.NoBody, outputsBody),

	apidesc.Pattern(http.MethodPost, namespacePath+"/views"): apidesc.Name("createView", tagViews).WithKey().
		WithStatus(http.StatusCreated).
		On(apidesc.KindNamespace).
		WithBodies(apidesc.Typed[createViewBody]("CreateViewRequest", viewNames...), viewBody),
	apidesc.Pattern(http.MethodGet, namespacePath+"/views"): apidesc.Name("listViews", tagViews).
		On(apidesc.KindNamespace).
		WithBodies(apidesc.NoBody, apidesc.Typed[listViewsResponse]("ListViewsResponse", viewNames...)),
	apidesc.Pattern(http.MethodGet, viewPath): apidesc.Name("getView", tagViews).
		On(apidesc.KindNamespace).
		WithBodies(apidesc.NoBody, viewBody),
	apidesc.Pattern(http.MethodDelete, viewPath): apidesc.Name("deleteView", tagViews).WithKey().
		On(apidesc.KindNamespace).
		WithBodies(apidesc.NoBody, apidesc.NoBody),
	apidesc.Pattern(http.MethodGet, viewPath+"/units"): apidesc.Name("listViewUnits", tagViews).
		On(apidesc.KindNamespace).
		WithQuery(unitPageQuery...).
		WithBodies(apidesc.NoBody, unitList),
}

// unitPageQuery is the query of a page of units: the unit list and the units
// of a view.
//
//nolint:gochecknoglobals // Fixed values; Go has no constant slices.
var unitPageQuery = []apidesc.QueryParam{
	apidesc.IntegerParam("pageSize", "The largest number of units on the page."),
	apidesc.StringParam("pageToken", "The nextPageToken of the page before, for the same query."),
}

// queryOf returns the query of a request, as the label of its route allows
// the handler to read it.
func queryOf(r *http.Request) apidesc.Query {
	return apidesc.QueryOf(r, operationLabels)
}

// The bodies that several routes share. The types of the bodies are the types
// that the handlers write and read, so the description cannot drift from
// them.
//
//nolint:gochecknoglobals // Fixed values; Go has no constant structs.
var (
	// unitList is the page of units, for the unit list and for a view.
	unitList = apidesc.Typed[listUnitsResponse](
		"ListUnitsResponse",
		apidesc.Named[unitEntry]("Unit"),
		apidesc.Named[unitOpening]("UnitChangeHold"),
		apidesc.Named[coreinventory.VersionRecord]("VersionRecord"),
		apidesc.Named[stateEntry]("UnitState"),
		apidesc.Named[lockEntry]("UnitLock"),
		apidesc.Named[lastReleaseEntry]("UnitLastRelease"),
	)
	collectionBody    = apidesc.Typed[collectionEntry]("Collection")
	placementRuleBody = apidesc.Typed[placementRuleEntry]("PlacementRule")
	lockRequestBody   = apidesc.Typed[lockRequest]("LockRequest")
	manualLockBody    = apidesc.Typed[lockEntryDocument]("ManualLock")
	// The bodies of the bulk lock routes.
	bulkLockRequestBody = apidesc.Typed[bulkLockBody]("BulkLockUnitsRequest",
		apidesc.Named[bulkItem]("BulkLockUnit"))
	bulkUnlockRequestBody = apidesc.Typed[bulkUnlockBody]("BulkUnlockUnitsRequest",
		apidesc.Named[bulkItem]("BulkLockUnit"))
	bulkLockResultBody = apidesc.Typed[bulkResponse]("BulkLockUnitsResult",
		apidesc.Named[bulkResult]("BulkLockUnitsItem"), apidesc.Named[problem.Body]("BulkLockUnitsError"),
		apidesc.Named[problem.Unit]("BulkLockUnitsErrorUnit"),
		apidesc.Named[lockEntryDocument]("ManualLock"))
	viewBody = apidesc.Typed[viewDocument]("View", viewNames...)
	// sharingRuleBody is one sharing rule.
	sharingRuleBody = apidesc.Typed[sharingRuleDocument]("SharingRule", ruleStateTexts...)
	// sharingRuleListBody is the list of the sharing rules of a producer.
	sharingRuleListBody = apidesc.Typed[sharingRuleList]("SharingRuleList", ruleStateTexts...)
	// ruleStateTexts describe the state of an output in a rule.
	ruleStateTexts = []apidesc.Declaration{
		apidesc.DescribeField[ruleOutput]("state", ruleStateText),
		apidesc.DescribeField[ruleSecretOutput]("state", ruleStateText),
	}
	// outputSharingBody is the output sharing setting of a namespace.
	outputSharingBody = apidesc.Typed[outputSharingDocument]("OutputSharing")
	viewNames         = []apidesc.Declaration{
		apidesc.Named[viewQuery]("ViewQuery"),
		apidesc.Named[viewLabel]("ViewLabel"),
	}
)

// Operations returns the routes of this adapter that the description of the
// tool-neutral REST API holds: the routes under apidesc.Prefix.
//
// The route that reads one unit across namespaces is not in the list. It is
// on apidesc.Undescribed with the reason, and apidesc.Collect leaves it out by
// its exact pattern.
func (h *Handler) Operations() []apidesc.Operation {
	rows := make([]apidesc.Row, 0, len(h.routes))

	for _, rt := range h.routes {
		actions := make([]string, 0, len(rt.NamespaceActions)+len(rt.Actions))
		for _, action := range append(append([]identity.Action(nil), rt.NamespaceActions...), rt.Actions...) {
			actions = append(actions, string(action))
		}

		namespaceActions := make([]string, len(rt.NamespaceActions))
		for i, action := range rt.NamespaceActions {
			namespaceActions[i] = string(action)
		}

		rows = append(rows, apidesc.Row{
			Method: rt.Method, Path: rt.Path, Actions: actions, NamespaceActions: namespaceActions,
			Public: rt.Scope == route.ScopePublic, IdempotencyKey: false,
		})
	}

	return apidesc.Collect(rows, operationLabels)
}
