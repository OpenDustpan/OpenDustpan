package profile

import (
	"net/http"

	"opendustpan.org/opendustpan/internal/api/apidesc"
)

// tagProfiles is the tag of every operation of this adapter.
const tagProfiles = "profiles"

// operationLabels names the routes of this adapter. The key is the pattern of
// the route. The Idempotency-Key flag comes from Route.IdempotencyKey, whose
// comment says what the wrapper does with the header, so no label sets it.
//
//nolint:gochecknoglobals // A fixed table; Go has no constant maps.
var operationLabels = map[string]apidesc.Label{
	apidesc.Pattern(http.MethodGet, profilesPath): apidesc.Name("listProfiles", tagProfiles).
		On(apidesc.KindNamespace).
		WithQuery(
			apidesc.StringParam("folder", "Keeps the profiles in this folder."),
			apidesc.IntegerParam("pageSize", "The largest number of profiles on the page."),
			apidesc.StringParam("pageToken", "The nextPageToken of the page before, for the same folder."),
		).
		WithBodies(apidesc.NoBody, apidesc.Typed[listResponse]("ListProfilesResponse", profileNames...)),
	apidesc.Pattern(http.MethodPost, profilesPath): apidesc.Name("createProfile", tagProfiles).WithETag().
		WithStatus(http.StatusCreated).
		On(apidesc.KindNamespace).
		WithBodies(apidesc.Typed[createBody]("CreateProfileRequest"), profileBody),
	apidesc.Pattern(http.MethodGet, profilePath): apidesc.Name("getProfile", tagProfiles).WithETag().
		On(apidesc.KindNamespace).
		WithQuery(showSecretsQuery).
		WithBodies(apidesc.NoBody, profileBody),
	apidesc.Pattern(http.MethodDelete, profilePath): apidesc.Name("deleteProfile", tagProfiles).WithIfMatch().
		On(apidesc.KindNamespace).
		WithQuery(apidesc.StringParam("reason", "Why the profile is deleted. The audit record holds it.")).
		WithBodies(apidesc.NoBody, apidesc.NoBody),
	apidesc.Pattern(http.MethodGet, revisionsPath): apidesc.Name("listProfileRevisions", tagProfiles).
		On(apidesc.KindNamespace).
		WithQuery(
			apidesc.IntegerParam("pageSize", "The largest number of revisions on the page."),
			apidesc.StringParam("pageToken", "The nextPageToken of the page before."),
		).
		WithBodies(apidesc.NoBody, apidesc.Typed[listRevisionsResponse]("ListProfileRevisionsResponse", profileNames...)),
	apidesc.Pattern(http.MethodPost, revisionsPath): apidesc.Name("createProfileRevision", tagProfiles).
		WithStatus(http.StatusCreated).
		WithIfMatchRequired().
		WithETag().
		On(apidesc.KindNamespace).
		WithBodies(apidesc.Typed[saveBody]("CreateProfileRevisionRequest"), profileBody),
	apidesc.Pattern(http.MethodGet, revisionsPath+"/{revision}"): apidesc.Name("getProfileRevision", tagProfiles).
		WithETag().
		On(apidesc.KindNamespace).
		WithQuery(showSecretsQuery).
		WithBodies(apidesc.NoBody, apidesc.Typed[revisionEntry]("ProfileRevision", profileNames...)),
	apidesc.Pattern(http.MethodGet, tagsPath): apidesc.Name("listProfileTags", tagProfiles).WithETag().
		On(apidesc.KindNamespace).
		WithBodies(apidesc.NoBody, apidesc.Typed[listTagsResponse]("ListProfileTagsResponse", tagNames()...)),
	apidesc.Pattern(http.MethodGet, tagPath): apidesc.Name("getProfileTag", tagProfiles).
		On(apidesc.KindNamespace).
		WithBodies(apidesc.NoBody, tagBodyOut),
	apidesc.Pattern(http.MethodPut, tagPath): apidesc.Name("putProfileTag", tagProfiles).
		On(apidesc.KindNamespace).
		WithBodies(apidesc.Typed[tagBody]("PutProfileTagRequest"), tagBodyOut),
	apidesc.Pattern(http.MethodDelete, tagPath): apidesc.Name("deleteProfileTag", tagProfiles).
		On(apidesc.KindNamespace).
		WithQuery(apidesc.StringParam("reason", "Why the tag is deleted. The audit record holds it.")).
		WithBodies(apidesc.NoBody, apidesc.NoBody),
	apidesc.Pattern(http.MethodGet, labelsPath): apidesc.Name("getProfileLabels", tagProfiles).
		On(apidesc.KindNamespace).
		WithBodies(apidesc.NoBody, labelsBodyOut),
	apidesc.Pattern(http.MethodPatch, labelsPath): apidesc.Name("updateProfileLabels", tagProfiles).
		On(apidesc.KindNamespace).
		WithQuery(apidesc.StringParam("reason", "Why the labels change. The audit record holds it.")).
		WithBodies(apidesc.Typed[labelsPatch]("UpdateProfileLabelsRequest"), labelsBodyOut),
	apidesc.Pattern(http.MethodGet, labelKeysPath): apidesc.Name("listProfileLabelKeys", tagProfiles).
		On(apidesc.KindNamespace).
		WithBodies(apidesc.NoBody, apidesc.Typed[listLabelKeysResponse]("ListProfileLabelKeysResponse",
			apidesc.Named[labelKeyEntry]("ProfileLabelKey"))),
	apidesc.Pattern(http.MethodPost, rollbackPath): apidesc.Name("rollbackProfile", tagProfiles).
		WithStatus(http.StatusCreated).
		WithIfMatchRequired().
		WithETag().
		On(apidesc.KindNamespace).
		WithBodies(apidesc.Typed[rollbackBody]("RollbackProfileRequest"), profileBody),
	apidesc.Pattern(http.MethodPost, retractPath): apidesc.Name("retractProfileRevision", tagProfiles).
		WithIfMatch().
		WithETag().
		On(apidesc.KindNamespace).
		WithBodies(apidesc.Typed[retractBody]("RetractProfileRevisionRequest"),
			apidesc.Typed[revisionEntry]("ProfileRevision", profileNames...)),
	apidesc.Pattern(http.MethodGet, diffPath): apidesc.Name("diffProfileRevisions", tagProfiles).
		On(apidesc.KindNamespace).
		WithQuery(
			apidesc.StringParam("from", "The revision to compare from: a number, latest or a tag."),
			apidesc.StringParam("to", "The revision to compare to: a number, latest or a tag. The default is latest."),
			apidesc.StringParam("toProfile", "Another profile of the namespace, by name or ID, for the side to."),
			showSecretsQuery,
		).
		WithBodies(apidesc.NoBody, apidesc.Typed[diffResponse]("ProfileDiff",
			apidesc.Named[diffSide]("ProfileDiffSide"), apidesc.Named[diffSecret]("ProfileDiffSecret"))),
	apidesc.Pattern(http.MethodPost, openPath): apidesc.Name("openProfile", tagProfiles).
		WithStatus(http.StatusCreated).
		On(apidesc.KindNamespace).
		WithBodies(apidesc.Typed[openBody]("OpenProfileRequest"), apidesc.Typed[openResponse]("OpenProfileResponse")),
	apidesc.Pattern(http.MethodGet, deletedPath): apidesc.Name("listDeletedProfiles", tagProfiles).
		On(apidesc.KindNamespace).
		WithQuery(
			apidesc.IntegerParam("pageSize", "The largest number of deleted profiles on the page."),
			apidesc.StringParam("pageToken", "The nextPageToken of the page before."),
		).
		WithBodies(apidesc.NoBody, apidesc.Typed[listDeletedResponse](
			"ListDeletedProfilesResponse", apidesc.Named[deletedProfileEntry]("DeletedProfile"),
		)),
	apidesc.Pattern(http.MethodPost, restorePath): apidesc.Name("restoreProfile", tagProfiles).WithETag().
		On(apidesc.KindNamespace).
		WithQuery(apidesc.StringParam("reason", "Why the profile is restored. The audit record holds it.")).
		WithBodies(apidesc.NoBody, profileBody),
	apidesc.Pattern(http.MethodGet, settingsPath): apidesc.Name("getProfileSettings", tagProfiles).WithETag().
		On(apidesc.KindNamespace).
		WithBodies(apidesc.NoBody, apidesc.Typed[settingsBody]("ProfileSettings")),
	apidesc.Pattern(http.MethodPatch, settingsPath): apidesc.Name("updateProfileSettings", tagProfiles).
		WithIfMatch().WithETag().
		On(apidesc.KindNamespace).
		WithQuery(apidesc.StringParam("reason", "Why the settings change. The audit record holds it.")).
		WithBodies(apidesc.Typed[settingsPatch]("UpdateProfileSettingsRequest"), apidesc.Typed[settingsBody]("ProfileSettings")),
	apidesc.Pattern(http.MethodGet, attachmentsPath): apidesc.Name("listProfileAttachments", tagProfiles).
		On(apidesc.KindNamespace).
		WithQuery(
			apidesc.StringParam("profile", "Keeps the attachments of this profile, by name or ID."),
			apidesc.StringParam("unit", "Keeps the attachments that the unit with this ID holds itself."),
			apidesc.IntegerParam("pageSize", "The largest number of attachments on the page, from 1 to 100."),
			apidesc.StringParam("pageToken", "The nextPageToken of the page before, for the same filters."),
		).
		WithBodies(apidesc.NoBody, apidesc.Typed[listAttachmentsResponse](
			"ListProfileAttachmentsResponse", attachmentNames()...,
		)),
	apidesc.Pattern(http.MethodPost, attachmentsPath): apidesc.Name("attachProfile", tagProfiles).
		WithStatus(http.StatusCreated).WithETag().
		On(apidesc.KindNamespace).
		WithBodies(
			apidesc.Typed[attachBody](
				"AttachProfileRequest",
				apidesc.Named[attachmentObject]("ProfileAttachmentTarget"),
			),
			attachmentBodyOut,
		),
	apidesc.Pattern(http.MethodGet, attachmentPath): apidesc.Name("getProfileAttachment", tagProfiles).WithETag().
		On(apidesc.KindNamespace).
		WithBodies(apidesc.NoBody, attachmentBodyOut),
	apidesc.Pattern(http.MethodDelete, attachmentPath): apidesc.Name("detachProfile", tagProfiles).
		WithIfMatchRequired().
		On(apidesc.KindNamespace).
		WithQuery(apidesc.StringParam("reason", "Why the profile is detached. The audit record holds it.")).
		WithBodies(apidesc.NoBody, apidesc.NoBody),
	apidesc.Pattern(http.MethodPost, reauthorizePath): apidesc.Name("reauthorizeProfileAttachment", tagProfiles).
		WithIfMatchRequired().WithETag().
		On(apidesc.KindNamespace).
		WithQuery(apidesc.StringParam("reason", "Why the authority changes. The audit record holds it.")).
		WithBodies(apidesc.NoBody, attachmentBodyOut),
	apidesc.Pattern(http.MethodGet, sessionPath): apidesc.Name("readProfileSession", tagProfiles).
		On(apidesc.KindNamespace).
		WithQuery(
			apidesc.StringParam("path", "Reads only this path of the open session."),
		).
		WithBodies(apidesc.NoBody, apidesc.Typed[sessionResponse]("ReadProfileSessionResponse", openProfileNames()...)),
}

// showSecretsQuery is the query parameter of a read of a profile that shows
// the values of its secrets.
//
//nolint:gochecknoglobals // A fixed value; Go has no constant structs.
var showSecretsQuery = apidesc.BooleanParam(
	"showSecrets", "Shows the values of the secrets. The caller needs the permission to reveal them.",
)

// openProfileNames returns the declarations of the JSON forms inside the open
// bodies: a session value holds any JSON value. A function keeps the fixed
// values out of package state.
func openProfileNames() []apidesc.Declaration {
	return []apidesc.Declaration{
		apidesc.Named[sessionValue]("ProfileSessionValue"),
		apidesc.Declare[jsonValue](map[string]any{"description": "Any JSON value."}),
	}
}

// queryOf returns the query of a request, as the label of its route allows
// the handler to read it.
func queryOf(r *http.Request) apidesc.Query {
	return apidesc.QueryOf(r, operationLabels)
}

// attachmentNames returns the declarations inside the list of attachments.
func attachmentNames() []apidesc.Declaration {
	return []apidesc.Declaration{
		apidesc.Named[attachmentEntry]("ProfileAttachment"),
		apidesc.Named[attachmentObjectEntry]("ProfileAttachmentObject"),
	}
}

// tagNames returns the declaration of the tag inside the list of tags. A
// function keeps the fixed values out of package state.
func tagNames() []apidesc.Declaration {
	return []apidesc.Declaration{apidesc.Named[tagEntry]("ProfileTag")}
}

// The bodies that several routes share.
//
//nolint:gochecknoglobals // Fixed values; Go has no constant structs.
var (
	profileBody       = apidesc.Typed[profileEntry]("Profile", profileNames...)
	tagBodyOut        = apidesc.Typed[tagEntry]("ProfileTag")
	attachmentBodyOut = apidesc.Typed[attachmentEntry](
		"ProfileAttachment", apidesc.Named[attachmentObjectEntry]("ProfileAttachmentObject"),
	)
	labelsBodyOut = apidesc.Typed[labelsBody]("ProfileLabels")
	profileNames  = []apidesc.Declaration{
		apidesc.Named[revisionEntry]("ProfileRevision"),
		apidesc.Named[entryValue]("ProfileEntry"),
		apidesc.Named[loginBlock]("ProfileLoginBlock"),
		apidesc.DescribeField[entryValue]("id", "The stable ID of the entry."),
		apidesc.DescribeField[entryValue]("access", "Who can get the secret: read, write or read+write (default). "+
			"An expression can also have none or unknown. "+
			"A plan gets no secret with write, and an apply gets none with read."),
		apidesc.DescribeField[entryValue]("allowUntrustedPreviews", "The plan of an untrusted ref gets the secret. "+
			flagRecord),
		apidesc.DescribeField[entryValue]("allowReviewUnitApplies", "The applies of a review unit get the secret. "+
			flagRecord),
		apidesc.DescribeField[loginBlock]("allowUntrustedPreviews", "The plan of an untrusted ref uses the login. "+
			flagRecord),
		apidesc.Declare[jsonValue](map[string]any{"description": "Any JSON value."}),
	}
)

// Operations returns the routes of this adapter that the description of the
// tool-neutral REST API holds: the routes under apidesc.Prefix.
func (h *Handler) Operations() []apidesc.Operation {
	rows := make([]apidesc.Row, 0, len(h.routes))

	for i := range h.routes {
		rt := &h.routes[i]

		actions := make([]string, 0, len(rt.Actions))
		for _, action := range rt.Actions {
			actions = append(actions, string(action))
		}

		rows = append(rows, apidesc.Row{
			Method: rt.Method, Path: rt.Path, Actions: actions, NamespaceActions: nil,
			Public: false, IdempotencyKey: rt.IdempotencyKey,
		})
	}

	return apidesc.Collect(rows, operationLabels)
}

// flagRecord says that nothing applies the flags of an entry.
const flagRecord = "Today this is a record only: no such job opens a profile."
