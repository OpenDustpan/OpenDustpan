package profile

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"opendustpan.org/opendustpan/internal/api/apidesc"
	"opendustpan.org/opendustpan/internal/api/problem"
	"opendustpan.org/opendustpan/internal/api/route"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/pagetoken"
	"opendustpan.org/opendustpan/pkg/idempotency"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/profile"
)

// The media types that a change of the settings takes.
const (
	mediaMergePatch = "application/merge-patch+json"
	mediaJSON       = "application/json"
	// maxSettingsBytes bounds the body of a change of the settings.
	maxSettingsBytes = 4 << 10
)

// deletedProfileEntry is one deleted profile. DeletedAt and PurgeAfter are
// RFC 3339 times in UTC. After PurgeAfter the purge deletes the profile, and
// a restore answers 404.
type deletedProfileEntry struct {
	ID         string `json:"id"`
	Namespace  string `json:"namespace"`
	Name       string `json:"name"`
	Folder     string `json:"folder,omitempty"`
	Revision   int    `json:"revision"`
	DeletedAt  string `json:"deletedAt"`
	PurgeAfter string `json:"purgeAfter"`
}

// listDeletedResponse is one page of deleted profiles.
type listDeletedResponse struct {
	Profiles      []deletedProfileEntry `json:"profiles"`
	NextPageToken string                `json:"nextPageToken,omitempty"`
}

// deletedPageToken is the opaque cursor of the list of deleted profiles.
type deletedPageToken struct {
	Name        string `json:"n"`
	ID          string `json:"i"`
	Fingerprint string `json:"f"`
}

// settingsBody holds the settings of a profile, as a read and a change
// answer them.
type settingsBody struct {
	DeletionProtection bool `json:"deletionProtection"`
}

// settingsPatch is the body of a change of the settings: a JSON Merge Patch.
// A field that the body leaves out keeps its value.
type settingsPatch struct {
	DeletionProtection *bool `json:"deletionProtection"`
}

// errRestoreByName answers a restore that names a profile by its name.
var errRestoreByName = fmt.Errorf(
	"%w: a restore names the profile by its ID: read the ID with GET .../deleted-profiles",
	profile.ErrInvalid,
)

// errSettingsMediaType answers a change of the settings with another media
// type.
var errSettingsMediaType = problem.Fixed(
	http.StatusUnsupportedMediaType, errcode.RequestBodyInvalid,
	"send the settings as application/merge-patch+json or application/json",
)

func toDeleted(d profile.Deleted) deletedProfileEntry {
	return deletedProfileEntry{
		ID: string(d.ID), Namespace: d.Namespace.String(), Name: string(d.Name), Folder: d.Name.Folder(),
		Revision: d.Latest, DeletedAt: formatTime(d.DeletedAt), PurgeAfter: formatTime(d.PurgeAfter),
	}
}

func deletedFingerprint(ns namespace.Name) string { return "deleted\x00" + ns.String() }

// decodeDeletedToken reads the cursor of the list of deleted profiles of ns.
func decodeDeletedToken(raw string, ns namespace.Name) (profile.DeletedCursor, error) {
	none := profile.DeletedCursor{Name: "", ID: ""}
	if raw == "" {
		return none, nil
	}

	bad := problem.BadRequest(errcode.RequestInvalidQuery,
		"pageToken does not belong to this query: start again without it")

	var t deletedPageToken

	err := pagetoken.Decode(raw, &t)
	if err != nil || !pagetoken.SameFingerprint(t.Fingerprint, deletedFingerprint(ns)) {
		return none, bad
	}

	// Defense in depth: the fingerprint ties the cursor to its query, and the
	// store reads it with placeholders. These checks stay so that a cursor that
	// is not a name and an ID never reaches the store.
	if _, err = profile.ParseName(t.Name); err != nil {
		return none, bad
	}

	if _, err = profile.ParseID(t.ID); err != nil {
		return none, bad
	}

	return profile.DeletedCursor{Name: profile.Name(t.Name), ID: profile.ID(t.ID)}, nil
}

// listDeleted serves GET /deleted-profiles.
func (h *Handler) listDeleted(w http.ResponseWriter, r *http.Request, p identity.Principal, obj identity.Object) {
	ctx := r.Context()
	ns := obj.Namespace()

	size, err := pageSizeOf(r)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	after, err := decodeDeletedToken(queryOf(r).Get("pageToken"), ns)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	page, err := h.profiles.ListDeleted(ctx, actorOf(r, p), profile.DeletedFilter{
		Namespace: ns, After: after, Limit: size,
	})
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	resp := listDeletedResponse{Profiles: make([]deletedProfileEntry, 0, len(page.Profiles)), NextPageToken: ""}
	for i := range page.Profiles {
		resp.Profiles = append(resp.Profiles, toDeleted(page.Profiles[i]))
	}

	if page.Next != nil {
		token, encodeErr := pagetoken.Encode(deletedPageToken{
			Name: string(page.Next.Name), ID: string(page.Next.ID), Fingerprint: deletedFingerprint(ns),
		})
		if encodeErr != nil {
			h.writeError(ctx, w, encodeErr)

			return
		}

		resp.NextPageToken = token
	}

	h.writeJSON(ctx, w, http.StatusOK, resp)
}

// restore serves POST /profiles/{profile}/restore. The path names the
// profile by its ID: a live profile can hold the name of the deleted one.
func (h *Handler) restore(w http.ResponseWriter, r *http.Request, p identity.Principal, obj identity.Object) {
	ctx := r.Context()

	target, err := targetOf(r, obj)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	if target.Ref.ID == "" {
		h.writeError(ctx, w, errRestoreByName)

		return
	}

	restored, err := h.profiles.Restore(ctx, actorOf(r, p), target.Namespace, target.Ref.ID, queryOf(r).Get("reason"))
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	h.send(ctx, w, restoredAnswer(), profile.Written{Profile: restored, Revision: nil, Tag: nil, Labels: nil})
}

// restoredAnswer answers a restore: 200 with the profile and its ETag.
func restoredAnswer() answerFunc {
	return func(result any) (idempotency.Answer, error) {
		w, ok := result.(profile.Written)
		if !ok {
			return idempotency.Answer{}, errWrittenResult
		}

		return jsonAnswer(http.StatusOK, w.Profile.ETag(), toProfile(w.Profile))
	}
}

// settingsAnswer answers a change of the settings: 200 with the settings and
// the ETag of the profile.
func settingsAnswer() answerFunc {
	return func(result any) (idempotency.Answer, error) {
		w, ok := result.(profile.Written)
		if !ok {
			return idempotency.Answer{}, errWrittenResult
		}

		return jsonAnswer(http.StatusOK, w.Profile.ETag(), settingsOf(w.Profile))
	}
}

// jsonAnswer is an answer with status, the ETag etag and body in JSON.
func jsonAnswer(status int, etag string, body any) (idempotency.Answer, error) {
	var buf bytes.Buffer
	if err := json.NewEncoder(&buf).Encode(body); err != nil {
		return idempotency.Answer{}, fmt.Errorf("encode answer: %w", err)
	}

	return idempotency.Answer{
		Headers: map[string]string{"Content-Type": mediaJSON, "ETag": etag},
		Body:    buf.Bytes(),
		Status:  status,
	}, nil
}

func settingsOf(p profile.Profile) settingsBody {
	return settingsBody{DeletionProtection: p.DeletionProtection}
}

// readSettings serves GET /profiles/{profile}/settings.
func (h *Handler) readSettings(w http.ResponseWriter, r *http.Request, p identity.Principal, obj identity.Object) {
	ctx := r.Context()

	target, err := targetOf(r, obj)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	got, err := h.profiles.Get(ctx, actorOf(r, p), target)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	w.Header().Set("ETag", got.ETag())
	h.writeJSON(ctx, w, http.StatusOK, settingsOf(got))
}

// changeSettings serves PATCH /profiles/{profile}/settings.
func (h *Handler) changeSettings(w http.ResponseWriter, r *http.Request, p identity.Principal, obj identity.Object) {
	ctx := r.Context()

	if ct := mediaTypeOf(r); ct != mediaMergePatch && ct != mediaJSON {
		h.writeError(ctx, w, errSettingsMediaType)

		return
	}

	target, err := targetOf(r, obj)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	var body settingsPatch
	if err = route.DecodeBody(w, r, maxSettingsBytes, &body); err != nil {
		h.writeError(ctx, w, err)

		return
	}

	a := actorOf(r, p)

	got, err := h.profiles.Locate(ctx, a, target, identity.ActionProfileManage)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	rev, _, err := ifMatch(r, got)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	set := profile.Settings{DeletionProtection: got.DeletionProtection}
	if body.DeletionProtection != nil {
		set.DeletionProtection = *body.DeletionProtection
	}

	at := profile.Anchor{Namespace: target.Namespace, ID: got.ID, Latest: rev}

	updated, err := h.profiles.SetSettings(ctx, a, at, set, queryOf(r).Get("reason"))
	if err != nil {
		h.writeError(ctx, w, stale(err))

		return
	}

	h.send(ctx, w, settingsAnswer(), profile.Written{Profile: updated, Revision: nil, Tag: nil, Labels: nil})
}

// mediaTypeOf returns the media type of the request, in lower case and
// without its parameters.
func mediaTypeOf(r *http.Request) string {
	head, _, _ := strings.Cut(apidesc.Header(r, "Content-Type"), ";")

	return strings.ToLower(strings.TrimSpace(head))
}
