package notifications

import (
	"net/http"

	"opendustpan.org/opendustpan/pkg/idempotency"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/notify"
)

// signingKeyDocument is one signing key of a webhook sink as a read answers
// it. It never holds the value of the key.
type signingKeyDocument struct {
	ID string `json:"id"`
}

// addedKeyDocument is the answer of an added signing key. No other answer
// holds SigningKey.
type addedKeyDocument struct {
	ID         string `json:"id"`
	SigningKey string `json:"signingKey"`
}

// signingKeysOf returns the signing keys of s, the oldest first.
func signingKeysOf(s *notify.Sink) []signingKeyDocument {
	ids := s.SigningKeyIDs()
	out := make([]signingKeyDocument, 0, len(ids))

	for _, id := range ids {
		out = append(out, signingKeyDocument{ID: id})
	}

	return out
}

// newestSigningKeyID returns the ID of the key that an add made: the last key
// of the stored sink. A replay of the add names it, because the first answer
// held the key.
func newestSigningKeyID(result any) string {
	s, err := sinkOf(result)
	if err != nil {
		return ""
	}

	ids := s.SigningKeyIDs()
	if len(ids) == 0 {
		return ""
	}

	return ids[len(ids)-1]
}

// signingKeyAnswer answers an added key: 201 with its ID and its value.
func signingKeyAnswer(st *requestState) answerFunc {
	return func(result any) (idempotency.Answer, error) {
		if _, err := sinkOf(result); err != nil {
			return idempotency.Answer{}, err
		}

		return jsonAnswer(
			http.StatusCreated,
			addedKeyDocument{ID: newestSigningKeyID(result), SigningKey: st.signingKey},
			nil,
		)
	}
}

// addSigningKey serves POST /sinks/{sink_id}/signing-keys.
func (h *Handler) addSigningKey(w http.ResponseWriter, r *http.Request, p identity.Principal, obj identity.Object) {
	ctx := r.Context()

	made, err := h.sinks.AddSigningKey(ctx, caller(r, p), obj.Namespace(), r.PathValue("sink_id"))
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	st := stateOf(ctx)
	st.signingKey = made.Value

	h.send(w, r, signingKeyAnswer(st), made.Sink)
}

// deleteSigningKey serves DELETE /sinks/{sink_id}/signing-keys/{key_id}.
func (h *Handler) deleteSigningKey(w http.ResponseWriter, r *http.Request, p identity.Principal, obj identity.Object) {
	ctx := r.Context()
	id := r.PathValue("sink_id")

	if err := h.sinks.DeleteSigningKey(ctx, caller(r, p), obj.Namespace(), id, r.PathValue("key_id")); err != nil {
		h.writeError(ctx, w, err)

		return
	}

	h.send(w, r, deletedAnswer(stateOf(ctx)), id)
}
