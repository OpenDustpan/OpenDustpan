package changeorders

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"opendustpan.org/opendustpan/internal/api/apidesc"
	"opendustpan.org/opendustpan/internal/api/idempotent"
	"opendustpan.org/opendustpan/internal/changeordersvc"
	"opendustpan.org/opendustpan/pkg/changeorder"
	"opendustpan.org/opendustpan/pkg/idempotency"
	"opendustpan.org/opendustpan/pkg/identity"
)

// actorResponse names a principal: its stable ID and its subject at the time
// of the write.
type actorResponse struct {
	PrincipalID string `json:"principalID"`
	Subject     string `json:"subject"`
}

// unitResponse names one unit of a revision. The name is the name at the
// time of the revision; the unit ID stays the same after a rename.
type unitResponse struct {
	UnitID string `json:"unitID"`
	Tool   string `json:"tool"`
	Name   string `json:"name"`
}

// revisionResponse is the current revision: its number and its units.
type revisionResponse struct {
	Number int            `json:"number"`
	Units  []unitResponse `json:"units"`
}

// closureResponse records the close of a change order.
type closureResponse struct {
	By     actorResponse `json:"by"`
	Reason string        `json:"reason"`
	At     time.Time     `json:"at"`
}

// orderResponse is the answered document of a change order.
type orderResponse struct {
	ID          string            `json:"id"`
	Namespace   string            `json:"namespace"`
	Title       string            `json:"title"`
	Description string            `json:"description"`
	State       changeorder.State `json:"state"`
	Version     int64             `json:"version"`
	Creator     actorResponse     `json:"creator"`
	Authors     []actorResponse   `json:"authors"`
	Revision    revisionResponse  `json:"revision"`
	// Closure is present only for a closed change order.
	Closure   *closureResponse `json:"closure,omitempty"`
	CreatedAt time.Time        `json:"createdAt"`
	UpdatedAt time.Time        `json:"updatedAt"`
	// IdleTimeoutSeconds is the effective idle timeout: a change order that
	// sees no write for this time expires.
	IdleTimeoutSeconds int64 `json:"idleTimeoutSeconds"`
	// ExpiresAt is the time of the expiry when the change order sees no more
	// write, in RFC 3339, or empty for a terminal state.
	ExpiresAt string `json:"expiresAt"`
}

// listResponse is one page of change orders.
type listResponse struct {
	ChangeOrders []orderResponse `json:"changeOrders"`
	// NextPageToken reads the next page. It is empty on the last page.
	NextPageToken string `json:"nextPageToken"`
	// LeftOut counts the change orders of the page that the caller cannot
	// read on each unit.
	LeftOut int `json:"leftOut"`
}

// closeBody is the body of a close.
type closeBody struct {
	Reason  string `json:"reason"`
	Version int64  `json:"version"`
}

// toActor maps an actor to its wire shape.
func toActor(a changeorder.Actor) actorResponse {
	return actorResponse{PrincipalID: a.PrincipalID, Subject: a.Subject}
}

// toOrder maps a change order to its wire shape.
func toOrder(o changeorder.Order) orderResponse {
	rev := o.Current()

	refs := rev.Units()

	units := make([]unitResponse, 0, len(refs))
	for i := range refs {
		units = append(units, unitResponse{
			UnitID: refs[i].UnitID(), Tool: toolLabel(refs[i].Tool()), Name: refs[i].UnitName(),
		})
	}

	authors := make([]actorResponse, 0, 1)
	for _, a := range o.Authors() {
		authors = append(authors, toActor(a))
	}

	out := orderResponse{
		ID: o.ID().String(), Namespace: o.Namespace().String(), Title: o.Title(), Description: o.Description(),
		State: o.State(), Version: o.Version(), Creator: toActor(o.Creator()), Authors: authors,
		Revision: revisionResponse{Number: rev.Number(), Units: units}, Closure: nil,
		CreatedAt: o.CreatedAt().UTC(), UpdatedAt: o.UpdatedAt().UTC(),
		IdleTimeoutSeconds: int64(changeorder.DefaultIdleTimeout / time.Second), ExpiresAt: "",
	}

	if c, closed := o.Closure(); closed {
		out.Closure = &closureResponse{By: toActor(c.By), Reason: c.Reason, At: c.At.UTC()}
	}

	if at, ok := o.ExpiresAt(); ok {
		out.ExpiresAt = at.UTC().Format(time.RFC3339Nano)
	}

	return out
}

// toolLabel maps a stored lowercase tool code to the tool label of the
// glossary. A code without a label answers unchanged, so that a new tool
// still reads.
func toolLabel(code string) string {
	switch code {
	case "pulumi":
		return "Pulumi"
	case "opentofu":
		return "OpenTofu"
	default:
		return code
	}
}

// etag returns the ETag of o: its version, in quotes.
func etag(o changeorder.Order) string {
	return `"v` + strconv.FormatInt(o.Version(), 10) + `"`
}

// location returns the path of o.
func location(o changeorder.Order) string {
	return "/api/dustpan/v1/namespaces/" + url.PathEscape(o.Namespace().String()) + "/change-orders/" +
		url.PathEscape(o.ID().String())
}

// errResult reports a result of a store write that is not a change order.
var errResult = errors.New("the store passed a result that is not a change order")

// orderAnswer returns the answer of a write of o with status.
func orderAnswer(status int, result any) (idempotency.Answer, error) {
	o, ok := result.(changeorder.Order)
	if !ok {
		return idempotency.Answer{}, errResult
	}

	var buf bytes.Buffer
	if err := json.NewEncoder(&buf).Encode(toOrder(o)); err != nil {
		return idempotency.Answer{}, fmt.Errorf("encode change order: %w", err)
	}

	headers := map[string]string{"Content-Type": "application/json", "Etag": etag(o)}
	if status == http.StatusCreated {
		headers["Location"] = location(o)
	}

	return idempotency.Answer{Status: status, Headers: headers, Body: buf.Bytes()}, nil
}

// createdAnswer returns the answer of a create: 201 with the change order.
func createdAnswer(result any) (idempotency.Answer, error) {
	return orderAnswer(http.StatusCreated, result)
}

// closedAnswer returns the answer of a close: 200 with the change order.
func closedAnswer(result any) (idempotency.Answer, error) {
	return orderAnswer(http.StatusOK, result)
}

// keyed runs serve inside the idempotency middleware when the request has
// the Idempotency-Key header. The key belongs to the stable ID of the
// principal, so a new principal with the same subject cannot replay it. A
// caller with no stored principal runs serve with no record: the service
// refuses it.
func (h *Handler) keyed(
	w http.ResponseWriter, r *http.Request, p identity.Principal,
	build func(any) (idempotency.Answer, error), serve http.HandlerFunc,
) {
	ctx := r.Context()

	if !idempotent.Present(r) {
		serve(w, r)

		return
	}

	if h.idem == nil {
		h.writeError(ctx, w, errKeyUnavailable)

		return
	}

	id := h.service.PrincipalID(ctx, p)
	if id == "" {
		serve(w, r)

		return
	}

	err := h.idem.Handle(w, r, idempotent.Call{
		Build: build, SecretAnswer: nil, Serve: serve, Principal: id, Required: false,
	})
	if err != nil {
		h.writeError(ctx, w, err)
	}
}

// create answers POST .../change-orders with 201 and the change order. The
// wrapper already read the body and allowed namespace:read, and
// changeorder:read and changeorder:author on each unit. The service checks
// each of them again.
func (h *Handler) create(w http.ResponseWriter, r *http.Request, p identity.Principal, t *target) {
	body := t.create

	h.keyed(w, r, p, createdAnswer, func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()

		o, err := h.service.Create(ctx, p, t.ns.Name, changeordersvc.CreateInput{
			Title: body.Title, Description: body.Description, Units: body.Units,
		})
		if err != nil {
			h.writeError(ctx, w, err)

			return
		}

		answer, err := createdAnswer(o)
		if err != nil {
			h.writeError(ctx, w, err)

			return
		}

		idempotent.Write(w, answer)
	})
}

// closeOrder answers POST .../change-orders/{id}/close with 200 and the
// change order.
func (h *Handler) closeOrder(w http.ResponseWriter, r *http.Request, p identity.Principal, t *target) {
	body, err := readBody[closeBody](w, r)
	if err != nil {
		h.writeError(r.Context(), w, err)

		return
	}

	h.keyed(w, r, p, closedAnswer, func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()

		o, err := h.service.Close(ctx, p, t.ns.Name, t.order.ID(), changeordersvc.CloseInput{
			Reason: body.Reason, Version: body.Version,
		})
		if err != nil {
			h.writeError(ctx, w, err)

			return
		}

		answer, err := closedAnswer(o)
		if err != nil {
			h.writeError(ctx, w, err)

			return
		}

		idempotent.Write(w, answer)
	})
}

// get answers GET .../change-orders/{id} with the change order and its ETag.
func (h *Handler) get(w http.ResponseWriter, r *http.Request, p identity.Principal, t *target) {
	ctx := r.Context()

	o, err := h.service.Get(ctx, p, t.ns.Name, t.order.ID())
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	w.Header().Set("ETag", etag(o))
	h.writeJSON(ctx, w, http.StatusOK, toOrder(o))
}

// list answers GET .../change-orders with one page.
func (h *Handler) list(w http.ResponseWriter, r *http.Request, p identity.Principal, t *target) {
	ctx := r.Context()

	q, err := parseListQuery(r, t)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	res, err := h.service.List(ctx, p, q)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	out := listResponse{
		ChangeOrders: make([]orderResponse, 0, len(res.Orders)), NextPageToken: res.NextPageToken, LeftOut: res.LeftOut,
	}
	for i := range res.Orders {
		out.ChangeOrders = append(out.ChangeOrders, toOrder(res.Orders[i]))
	}

	h.writeJSON(ctx, w, http.StatusOK, out)
}

// parseListQuery reads the query of a list. It refuses a name that the
// description does not declare and a value that is not valid, and never
// changes a value to make it valid.
func parseListQuery(r *http.Request, t *target) (changeorder.Filter, error) {
	query := apidesc.QueryOf(r, operationLabels())
	if query.Err() != nil {
		return changeorder.Filter{}, fmt.Errorf("%w: the query cannot be read", errBody)
	}

	if names := query.Undeclared(); len(names) > 0 {
		return changeorder.Filter{}, fmt.Errorf("%w: the query parameter %q is not known", errBody, names[0])
	}

	q := changeorder.Filter{
		Namespace: t.ns.Name, States: nil, Unit: query.Get("unit"), Author: query.Get("author"),
		PageSize: 0, PageToken: query.Get("pageToken"),
	}

	for _, s := range query.All("state") {
		st, err := changeorder.ParseState(s)
		if err != nil {
			return changeorder.Filter{}, fmt.Errorf("%w: state: the value is not a state", errBody)
		}

		q.States = append(q.States, st)
	}

	if raw := query.Get("pageSize"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > changeorder.MaxPageSize {
			return changeorder.Filter{}, fmt.Errorf("%w: pageSize: 1 to %d", errBody, changeorder.MaxPageSize)
		}

		q.PageSize = n
	}

	// Defense in depth: the service and the store check the filter too. This
	// check stays so that a bad value is refused at the boundary.
	if _, err := q.Check(); err != nil {
		return changeorder.Filter{}, err
	}

	return q, nil
}
