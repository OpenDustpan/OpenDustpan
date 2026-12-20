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

// labelsBody is the labels of a profile as the API answers them: each key
// with its value.
type labelsBody struct {
	Labels map[string]string `json:"labels"`
}

// labelsPatch is the body of a PATCH of the labels, a JSON Merge Patch of
// labelsBody: a key with a value sets the label, and a key with null removes
// it.
type labelsPatch struct {
	Labels map[string]*string `json:"labels"`
}

// labelKeyEntry is one label key of the namespace with its values.
type labelKeyEntry struct {
	Key    string   `json:"key"`
	Values []string `json:"values"`
}

// listLabelKeysResponse is the label keys of the live profiles of a
// namespace, in key order.
type listLabelKeysResponse struct {
	Labels []labelKeyEntry `json:"labels"`
}

// maxLabelsBodyBytes bounds the body of a PATCH of the labels: 64 keys of 128
// bytes with values of 256 bytes, escaped.
const maxLabelsBodyBytes = 64 << 10

func toLabels(labels []profile.Label) labelsBody {
	out := labelsBody{Labels: make(map[string]string, len(labels))}
	for _, l := range labels {
		out.Labels[l.Key] = l.Value
	}

	return out
}

// getLabels serves GET /profiles/{profile}/labels.
func (h *Handler) getLabels(w http.ResponseWriter, r *http.Request, p identity.Principal, obj identity.Object) {
	ctx := r.Context()

	target, err := targetOf(r, obj)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	_, labels, err := h.profiles.Labels(ctx, actorOf(r, p), target)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	h.writeJSON(ctx, w, http.StatusOK, toLabels(labels))
}

// patchLabels serves PATCH /profiles/{profile}/labels.
func (h *Handler) patchLabels(w http.ResponseWriter, r *http.Request, p identity.Principal, obj identity.Object) {
	ctx := r.Context()

	var body labelsPatch
	if err := route.DecodeBody(w, r, maxLabelsBodyBytes, &body); err != nil {
		h.writeError(ctx, w, err)

		return
	}

	if body.Labels == nil {
		h.writeError(ctx, w, fmt.Errorf("%w: the body names the labels to change in \"labels\"", profile.ErrInvalid))

		return
	}

	target, err := targetOf(r, obj)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	a := actorOf(r, p)
	a.By.Reason = queryOf(r).Get("reason")

	got, labels, err := h.profiles.UpdateLabels(ctx, a, target, body.Labels)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	h.send(ctx, w, labelsAnswer(), profile.Written{Profile: got, Revision: nil, Tag: nil, Labels: labels})
}

// labelsAnswer answers a PATCH of the labels: 200 with the labels after the
// write.
func labelsAnswer() answerFunc {
	return func(result any) (idempotency.Answer, error) {
		w, ok := result.(profile.Written)
		if !ok {
			return idempotency.Answer{}, errWrittenResult
		}

		var buf bytes.Buffer
		if err := json.NewEncoder(&buf).Encode(toLabels(w.Labels)); err != nil {
			return idempotency.Answer{}, fmt.Errorf("encode labels: %w", err)
		}

		return idempotency.Answer{
			Headers: map[string]string{headerContentType: contentTypeJSON}, Body: buf.Bytes(),
			Status: http.StatusOK,
		}, nil
	}
}

// listLabelKeys serves GET /profile-labels.
func (h *Handler) listLabelKeys(w http.ResponseWriter, r *http.Request, p identity.Principal, obj identity.Object) {
	ctx := r.Context()

	keys, err := h.profiles.LabelKeys(ctx, actorOf(r, p), obj.Namespace())
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	resp := listLabelKeysResponse{Labels: make([]labelKeyEntry, 0, len(keys))}
	for _, k := range keys {
		resp.Labels = append(resp.Labels, labelKeyEntry{Key: k.Key, Values: k.Values})
	}

	h.writeJSON(ctx, w, http.StatusOK, resp)
}
