package pulumi

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"

	"opendustpan.org/opendustpan/pkg/stack"
)

// journalEntries stores one journal batch of a running update (ADR 43, decision
// 6). The lease token authorizes the write. The server answers 2xx only after
// the batch is committed (decision 6.2). The body is the batch as the CLI sent
// it, gzipped or not. A batch over the journal batch bound answers 413, and the
// CLI splits it. A batch with one entry may hold up to the checkpoint bound,
// because the CLI cannot split one entry.
func (h *Handler) journalEntries(w http.ResponseWriter, r *http.Request, call LeaseCall) {
	serveBody(h, w, r, bodyRoute[[]byte]{
		owner: call.Starter, limit: int64(h.updates.MaxCheckpointBytes()), tooLarge: stack.ErrTooLarge,
		decode: decodeJSONText,
		use:    func(w http.ResponseWriter, body []byte) { h.storeJournal(w, r, call, body) }, start: nil,
	})
}

func (h *Handler) storeJournal(w http.ResponseWriter, r *http.Request, call LeaseCall, body []byte) {
	ctx := r.Context()
	limit := int64(h.updates.MaxJournalBatchBytes())

	// Defense in depth: the journal writer of the update service refuses a
	// large batch with more than one entry too; this check stays so that the
	// adapter answers 413 before the service decodes the body, and so that a
	// service without that check cannot take one.
	if int64(len(body)) > limit && !h.singleEntry(w, r, body, limit) {
		return
	}

	if err := h.updates.AppendJournal(ctx, call.Ref, call.ID, call.Token, body); err != nil {
		h.writeLeaseError(w, r, leaseRefusal{call: call, request: leaseJournal}, err)

		return
	}

	h.writeJSON(ctx, w, http.StatusOK, struct{}{})
}

// singleEntry reports whether body holds one journal entry. A batch over the
// batch bound still passes when it holds one entry, so it answers 413 only
// for larger batches. limit is the batch bound for the 413 message.
func (h *Handler) singleEntry(w http.ResponseWriter, r *http.Request, body []byte, limit int64) bool {
	var batch struct {
		Entries []json.RawMessage `json:"entries"`
	}

	if err := json.Unmarshal(body, &batch); err != nil || len(batch.Entries) != 1 {
		h.writeError(r.Context(), w, stack.BatchOverLimit(len(body), int(limit)))

		return false
	}

	return true
}

// decodeJSONText reads the body as the JSON text that the client sent, after the
// decompression.
func decodeJSONText(d *bodyDecoder) ([]byte, error) {
	body, err := io.ReadAll(d.raw)
	if err != nil {
		return nil, fmt.Errorf("read the body: %w", err)
	}

	if !json.Valid(body) {
		return nil, fmt.Errorf("%w: not JSON", errInvalidBody)
	}

	return body, nil
}
