package profile

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"

	"opendustpan.org/opendustpan/internal/api/route"
	"opendustpan.org/opendustpan/pkg/idempotency"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/profile"
)

// tagEntry is one revision tag as the API answers it. UpdatedBy is empty for
// latest, which the server moves at each save.
type tagEntry struct {
	Name      string `json:"name"`
	Revision  int    `json:"revision"`
	UpdatedBy string `json:"updatedBy,omitempty"`
	UpdatedAt string `json:"updatedAt"`
}

// listTagsResponse is the tags of a profile: latest first, then the other
// tags by name.
type listTagsResponse struct {
	Tags []tagEntry `json:"tags"`
}

// tagBody is the body of a PUT of a tag: the revision that the tag names.
type tagBody struct {
	Revision int    `json:"revision"`
	Reason   string `json:"reason,omitempty"`
}

func toTag(t profile.Tag) tagEntry {
	return tagEntry{
		Name: string(t.Name), Revision: t.Revision, UpdatedBy: t.UpdatedBy, UpdatedAt: formatTime(t.UpdatedAt),
	}
}

// tagOf reads the tag of the path. It accepts latest: the service refuses a
// write of it.
func tagOf(r *http.Request) (profile.TagName, error) {
	tag, err := profile.ParseTagName(r.PathValue("tag"))
	if err != nil {
		return "", fmt.Errorf("tag: %w", err)
	}

	return tag, nil
}

// listTags serves GET /profiles/{profile}/tags.
func (h *Handler) listTags(w http.ResponseWriter, r *http.Request, p identity.Principal, obj identity.Object) {
	ctx := r.Context()

	target, err := targetOf(r, obj)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	got, tags, err := h.profiles.Tags(ctx, actorOf(r, p), target)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	resp := listTagsResponse{Tags: make([]tagEntry, 0, len(tags))}
	for _, tag := range tags {
		resp.Tags = append(resp.Tags, toTag(tag))
	}

	w.Header().Set("ETag", got.ETag())
	h.writeJSON(ctx, w, http.StatusOK, resp)
}

// getTag serves GET /profiles/{profile}/tags/{tag}.
func (h *Handler) getTag(w http.ResponseWriter, r *http.Request, p identity.Principal, obj identity.Object) {
	ctx := r.Context()

	target, err := targetOf(r, obj)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	name, err := tagOf(r)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	_, tag, err := h.profiles.Tag(ctx, actorOf(r, p), target, name)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	h.writeJSON(ctx, w, http.StatusOK, toTag(tag))
}

// putTag serves PUT /profiles/{profile}/tags/{tag}: it creates or moves the
// tag to the revision of the body.
func (h *Handler) putTag(w http.ResponseWriter, r *http.Request, p identity.Principal, obj identity.Object) {
	ctx := r.Context()

	var body tagBody
	if err := route.DecodeBody(w, r, maxTagBodyBytes, &body); err != nil {
		h.writeError(ctx, w, err)

		return
	}

	if body.Revision < 1 {
		h.writeError(ctx, w, fmt.Errorf("%w: revision must be 1 or more: send DELETE to delete a tag",
			profile.ErrInvalid))

		return
	}

	h.writeTag(w, r, p, obj, tagWrite{revision: body.Revision, reason: body.Reason})
}

// deleteTag serves DELETE /profiles/{profile}/tags/{tag}.
func (h *Handler) deleteTag(w http.ResponseWriter, r *http.Request, p identity.Principal, obj identity.Object) {
	h.writeTag(w, r, p, obj, tagWrite{revision: 0, reason: queryOf(r).Get("reason")})
}

// tagWrite is one write of a tag: the revision that the tag names after it,
// 0 to delete the tag, and the reason for the audit entry.
type tagWrite struct {
	revision int
	reason   string
}

// writeTag runs one write of the tag of the path.
func (h *Handler) writeTag(
	w http.ResponseWriter,
	r *http.Request,
	p identity.Principal,
	obj identity.Object,
	in tagWrite,
) {
	ctx := r.Context()

	target, err := targetOf(r, obj)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	name, err := tagOf(r)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	a := actorOf(r, p)
	a.By.Reason = in.reason

	got, tag, err := h.profiles.SetTag(ctx, a, target, name, in.revision)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	if in.revision == 0 {
		var none profile.Written

		h.send(ctx, w, deletedAnswer(), none)

		return
	}

	h.send(ctx, w, tagAnswer(), profile.Written{Profile: got, Revision: nil, Tag: &tag, Labels: nil})
}

// tagAnswer answers a PUT of a tag: 200 with the tag after the write.
func tagAnswer() answerFunc {
	return func(result any) (idempotency.Answer, error) {
		w, ok := result.(profile.Written)
		if !ok || w.Tag == nil {
			return idempotency.Answer{}, errWrittenResult
		}

		return encodeTag(*w.Tag)
	}
}

// encodeTag is the answer that holds one tag.
func encodeTag(tag profile.Tag) (idempotency.Answer, error) {
	var buf bytes.Buffer
	if err := json.NewEncoder(&buf).Encode(toTag(tag)); err != nil {
		return idempotency.Answer{}, fmt.Errorf("encode tag: %w", err)
	}

	return idempotency.Answer{
		Headers: map[string]string{headerContentType: contentTypeJSON}, Body: buf.Bytes(), Status: http.StatusOK,
	}, nil
}

// maxTagBodyBytes bounds the body of a PUT of a tag.
const maxTagBodyBytes = 4 << 10
