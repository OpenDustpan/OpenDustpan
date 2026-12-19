package server

import (
	"net/http"

	"opendustpan.org/opendustpan/internal/api/apidesc"
)

// tagCaller is the tag of the operations that serve the signed-in caller.
const tagCaller = "me"

// ownTokenStatusParam is the status filter of the own token list.
func ownTokenStatusParam() apidesc.QueryParam {
	return apidesc.StringParam(
		"status", "Keep the tokens with this status: active, expiring or ended. "+
			"Send no status for every token. Ended holds the expired, revoked and disabled tokens.",
	)
}

// callerOperationLabels names the routes of the signed-in caller: its access,
// its grants and its own access tokens. The key is the pattern of the route.
// The lists take pageSize and pageToken. The token create, rotate and delete
// take the Idempotency-Key header.
func callerOperationLabels() map[string]apidesc.Label {
	page := func(what string) []apidesc.QueryParam {
		return []apidesc.QueryParam{
			apidesc.IntegerParam(
				"pageSize", "The largest number of "+what+" on the page. The default is 50 and the maximum is 200.",
			),
			apidesc.StringParam("pageToken", "The nextPageToken of the page before."),
		}
	}

	token := apidesc.Named[tokenResponse]("AccessToken")

	return map[string]apidesc.Label{
		apidesc.Pattern(http.MethodGet, callerAccessPath): apidesc.Name("getOwnAccess", tagCaller).
			On(apidesc.KindCaller).
			WithQuery(
				apidesc.StringParam("object", "The object to answer for, for example @server or a namespace."),
			).
			WithBodies(apidesc.NoBody, apidesc.Typed[accessResponse](
				"OwnAccess", apidesc.Named[grantResponse]("OwnAccessGrant"),
				apidesc.Named[missingActionResponse]("OwnMissingAction"),
				apidesc.Named[grantedByResponse]("OwnGrantedBy"),
			)),
		apidesc.Pattern(http.MethodGet, callerObjectsPath): apidesc.Name("listOwnAccessObjects", tagCaller).
			On(apidesc.KindCaller).
			WithQuery(append(page("objects"),
				apidesc.StringParam(
					"type", "The kind of the objects to list: namespace, collection, unit or principal.",
				),
				apidesc.StringParam("action", "The action that the listed objects must allow."),
			)...).
			WithBodies(apidesc.NoBody, apidesc.Typed[accessObjectsResponse](
				"ListOwnAccessObjectsResponse", apidesc.Named[accessObjectResponse]("OwnAccessObject"),
				apidesc.Named[accessExcludedResponse]("OwnAccessExcluded"),
			)),
		apidesc.Pattern(http.MethodGet, callerGrantsPath): apidesc.Name("listOwnGrants", tagCaller).
			On(apidesc.KindCaller).
			WithQuery(page("grants")...).
			WithBodies(apidesc.NoBody, apidesc.Typed[callerGrantsResponse](
				"ListOwnGrantsResponse", apidesc.Named[reviewRowResponse]("AccessReviewRow"),
				apidesc.Named[reviewViaResponse]("AccessReviewVia"),
			)),
		apidesc.Pattern(http.MethodGet, ownTokensPath): apidesc.Name("listOwnTokens", tagCaller).
			On(apidesc.KindCaller).
			WithQuery(append(page("tokens"), ownTokenStatusParam())...).
			WithBodies(apidesc.NoBody, apidesc.Typed[ownTokenListResponse]("ListOwnTokensResponse", token)),
		apidesc.Pattern(http.MethodPost, ownTokensPath): apidesc.Name("createOwnToken", tagCaller).
			WithStatus(http.StatusCreated).
			WithKey().
			On(apidesc.KindCaller).
			WithBodies(
				apidesc.Typed[createTokenRequest]("CreateOwnTokenRequest"),
				apidesc.Typed[newTokenResponse]("NewAccessToken"),
			),
		apidesc.Pattern(http.MethodDelete, ownTokenPath): apidesc.Name("deleteOwnToken", tagCaller).
			WithKey().
			On(apidesc.KindCaller).
			WithBodies(apidesc.NoBody, apidesc.NoBody),
		apidesc.Pattern(http.MethodPost, ownTokenPath+"/rotate"): apidesc.Name("rotateOwnToken", tagCaller).
			WithStatus(http.StatusCreated).
			WithKey().
			On(apidesc.KindCaller).
			WithBodies(
				apidesc.Typed[rotateTokenRequest]("RotateOwnTokenRequest"),
				apidesc.Typed[rotationResponse](
					"OwnTokenRotation", token, apidesc.Named[newTokenResponse]("NewAccessToken"),
				),
			),
	}
}

// tokenListOperationLabels names the routes of the own IP allowlist of an
// access token of the caller.
func tokenListOperationLabels() map[string]apidesc.Label {
	return map[string]apidesc.Label{
		apidesc.Pattern(http.MethodPut, ownTokenPath+"/ip-allowlist"): apidesc.Name("setOwnTokenIPAllowlist", tagCaller).
			On(apidesc.KindCaller).
			WithBodies(
				apidesc.Typed[tokenListRequest]("SetOwnTokenIPAllowlistRequest"),
				apidesc.Typed[tokenResponse]("AccessToken"),
			),
		apidesc.Pattern(http.MethodDelete, ownTokenPath+"/ip-allowlist"): apidesc.Name(
			"deleteOwnTokenIPAllowlist", tagCaller,
		).
			WithStatus(http.StatusNoContent).
			On(apidesc.KindCaller).
			WithBodies(apidesc.NoBody, apidesc.NoBody),
	}
}
