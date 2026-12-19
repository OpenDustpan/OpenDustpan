package server

import (
	"net/http"
	"strconv"

	"opendustpan.org/opendustpan/internal/api/apidesc"
	"opendustpan.org/opendustpan/pkg/access"
)

// tagAccessReview is the tag of the access-review export operations.
const tagAccessReview = "access-review"

// reviewQueryParams returns the query parameters of every access-review
// export: the page, the window of a history, the subject filter and the
// expansion of groups.
func reviewQueryParams() []apidesc.QueryParam {
	return []apidesc.QueryParam{
		apidesc.IntegerParam("limit", "The largest number of rows on the page, from 1 to "+
			strconv.Itoa(access.MaxLimit)+". The default is "+strconv.Itoa(access.DefaultLimit)+"."),
		apidesc.StringParam("cursor", "The nextCursor of the page before. A cursor of another export answers 400."),
		apidesc.IntegerParam("from", "The start of a history, in Unix milliseconds. Send from and to, or neither "+
			"for a snapshot."),
		apidesc.IntegerParam("to", "The end of a history, in Unix milliseconds, not included. Send from and to, "+
			"or neither for a snapshot."),
		apidesc.StringParam("subject", "Keep the rows of this subject. For a principal, keep the rows of its "+
			"groups too, for the time it was a member."),
		apidesc.StringParam("expand", "The value members puts each member of a group in its own row."),
	}
}

// reviewOperationLabels names the access-review export routes: one route for
// each kind of object, each with its own read-access action on that object.
// The key is the pattern of the route.
func reviewOperationLabels() map[string]apidesc.Label {
	body := apidesc.Typed[reviewResponse](
		"AccessReview",
		apidesc.Named[reviewRowResponse]("AccessReviewRow"), apidesc.Named[reviewViaResponse]("AccessReviewVia"),
	)
	label := func(id, kind string, extra ...apidesc.QueryParam) apidesc.Label {
		return apidesc.Name(id, tagAccessReview).
			On(kind).
			WithQuery(append(reviewQueryParams(), extra...)...).
			WithBodies(apidesc.NoBody, body)
	}

	return map[string]apidesc.Label{
		apidesc.Pattern(http.MethodGet, serverReviewPath):    label("listAccessReview", apidesc.KindServer),
		apidesc.Pattern(http.MethodGet, namespaceReviewPath): label("listNamespaceAccessReview", apidesc.KindNamespace),
		apidesc.Pattern(http.MethodGet, collectionReviewPath): label(
			"listCollectionAccessReview", apidesc.KindCollection,
		),
		apidesc.Pattern(http.MethodGet, unitReviewPath): label(
			"listUnitAccessReview", apidesc.KindUnit,
			apidesc.StringParam("tool", "The tool of the unit: pulumi or opentofu.").Require(),
			apidesc.StringParam("unit", "The name of the unit in its tool.").Require(),
		),
		apidesc.Pattern(http.MethodGet, principalReviewPath): label(
			"listPrincipalAccessReview", apidesc.KindServer,
		),
	}
}
