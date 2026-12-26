package notifications

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"opendustpan.org/opendustpan/internal/api/problem"
	"opendustpan.org/opendustpan/internal/api/refusal"
	"opendustpan.org/opendustpan/internal/api/route"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/pagetoken"
	"opendustpan.org/opendustpan/internal/store/notifystore"
	"opendustpan.org/opendustpan/internal/subscriptionsvc"
	"opendustpan.org/opendustpan/pkg/idempotency"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/notify"
	"opendustpan.org/opendustpan/pkg/principal"
)

const (
	subscriptionsPath = v1Prefix + "/namespaces/{namespace}/subscriptions"
	subscriptionPath  = subscriptionsPath + "/{subscription_id}"
	historyPath       = subscriptionPath + "/deliveries"
	redeliverPath     = v1Prefix + "/namespaces/{namespace}/deliveries/{delivery_id}/redeliver"

	// defaultPageSize and maxPageSize bound a page of the delivery history.
	defaultPageSize = 50
	maxPageSize     = 200
)

// filterDocument is the filter of a subscription. An empty type list selects
// every type. Empty objects and tools select every object. MinSeverity is info,
// warning or critical.
//
// Contract: never remove or rename these fields.
type filterDocument struct {
	Types       []string               `dustpan:"optional" json:"types"`
	Objects     []filterObjectDocument `dustpan:"optional" json:"objects"`
	Tools       []string               `dustpan:"optional" json:"tools"`
	MinSeverity string                 `dustpan:"optional" json:"minSeverity"`
}

// filterObjectDocument is one object entry of a filter. Kind is unit,
// collection or settings. ID is the stable ID of the unit or the collection,
// and is empty for settings. Reference is the current reference of the unit or
// the collection, a label for people. Missing says that the namespace no
// longer holds the unit or the collection: the entry matches nothing.
//
// Contract: never remove or rename these fields.
type filterObjectDocument struct {
	Kind      string `json:"kind"`
	ID        string `json:"id,omitempty"`
	Reference string `json:"reference,omitempty"`
	Missing   bool   `json:"missing"`
}

// subscriptionDocument is one subscription as the API answers it. Reason says
// why a suspended subscription delivers nothing. CreatedBy is the principal
// whose access the dispatcher checks before each delivery.
//
// Contract: never remove or rename these fields.
type subscriptionDocument struct {
	ID        string         `json:"id"`
	Namespace string         `json:"namespace"`
	Sink      string         `json:"sink"`
	Filter    filterDocument `json:"filter"`
	State     string         `json:"state"`
	Reason    string         `json:"reason,omitempty"`
	CreatedBy string         `json:"createdBy"`
	Version   int64          `json:"version"`
}

type subscriptionListResponse struct {
	Subscriptions []subscriptionDocument `json:"subscriptions"`
}

// deliveryDocument is one delivery as the API answers it. LastError is the
// class of the last error and nothing else. The claim of the dispatcher is not
// part of it.
//
// Contract: never remove or rename these fields.
type deliveryDocument struct {
	ID              string     `json:"id"`
	Notification    string     `json:"notification"`
	Subscription    string     `json:"subscription"`
	Sink            string     `json:"sink"`
	Contact         string     `json:"contact,omitempty"`
	Principal       string     `json:"principal"`
	State           string     `json:"state"`
	Attempts        int        `json:"attempts"`
	CreatedAt       time.Time  `json:"createdAt"`
	NextAt          time.Time  `json:"nextAt"`
	LastError       string     `json:"lastError,omitempty"`
	DeliveredAt     time.Time  `json:"deliveredAt,omitzero"`
	RedeliverableAt *time.Time `json:"redeliverableAt,omitempty"`
	// SinkHost is the current host of the destination, for a delivery that can be
	// sent again and in the answer of a redelivery. It is never another part of the
	// URL, and it is absent for a destination with an address.
	SinkHost string `json:"sinkHost,omitempty"`
	// RedeliveryLimit is the largest number of manual redeliveries of a
	// delivery. RedeliveriesRemaining is the number that it has left.
	RedeliveryLimit       int   `json:"redeliveryLimit"`
	RedeliveriesRemaining int   `json:"redeliveriesRemaining"`
	Version               int64 `json:"version"`
}

// historyResponse is one page of the delivery history, newest first.
// NextPageToken is empty on the last page.
type historyResponse struct {
	Deliveries    []deliveryDocument `json:"deliveries"`
	NextPageToken string             `json:"nextPageToken"`
}

// subscriptionCaller makes the caller of the subscription service from the
// request.
func subscriptionCaller(r *http.Request, p identity.Principal) *subscriptionsvc.Caller {
	c := caller(r, p)

	return &subscriptionsvc.Caller{Principal: c.Principal, PrincipalID: "", By: c.By}
}

// subscriptionWriter returns the caller of a create or a replace: the caller
// with the stable ID of its stored principal record, which the subscription
// keeps as its creator. A caller with no active record, such as the bootstrap
// administrator, is refused and the refusal writes a denial entry: the
// dispatcher reads the principal by this ID, so a subscription of a caller
// with no record could never send.
func (h *Handler) subscriptionWriter(
	r *http.Request, p identity.Principal, obj identity.Object,
) (*subscriptionsvc.Caller, error) {
	ctx := r.Context()

	refuse := func(reason string) (*subscriptionsvc.Caller, error) {
		h.guard.Record(ctx, r, p, refusal.Denial{
			Action: identity.ActionNamespaceManageNotifications, Object: obj, Reason: reason,
			ReasonWithin: nil, Window: 0,
		})

		return nil, fmt.Errorf("%w: %s", identity.ErrDenied, reason)
	}

	rec, err := h.principals.GetPrincipalBySubject(ctx, p.Subject)
	if errors.Is(err, principal.ErrNotFound) {
		return refuse("the caller has no principal record")
	}

	if err != nil {
		return nil, fmt.Errorf("find principal: %w", err)
	}

	if !rec.DisabledAt.IsZero() {
		return refuse("the principal record of the caller is disabled")
	}

	c := subscriptionCaller(r, p)
	c.PrincipalID = rec.ID

	st := stateOf(ctx)
	st.creatorID, st.creatorSubject = rec.ID, rec.Subject

	return c, nil
}

// reasonFilterObject is the reason of the denial entry of a filter entry that
// names a unit or a collection which the namespace does not hold.
const reasonFilterObject = "the filter names a unit or a collection that the namespace does not hold"

// reasonFilterObjectHidden is the reason of the denial entry of a filter entry
// that names a unit or a collection which the caller cannot read.
const reasonFilterObjectHidden = "the filter names a unit or a collection that the caller cannot read"

// recordObjectRefusal writes the denial entry of err when the service refused
// a filter entry with an ID that the namespace does not hold, or with an ID of
// a unit or a collection that the caller cannot read. Such an ID can be the ID
// of a unit of another namespace or of a hidden unit, so the refusal is a
// security event.
func (h *Handler) recordObjectRefusal(r *http.Request, p identity.Principal, obj identity.Object, err error) {
	var reason string

	switch {
	case errors.Is(err, subscriptionsvc.ErrObjectNotInNamespace):
		reason = reasonFilterObject
	case errors.Is(err, subscriptionsvc.ErrObjectNotReadable):
		reason = reasonFilterObjectHidden
	default:
		return
	}

	h.guard.Record(r.Context(), r, p, refusal.Denial{
		Action: identity.ActionNamespaceManageNotifications, Object: obj, Reason: reason,
		ReasonWithin: nil, Window: 0,
	})
}

// showWriter sets the creator of s to the subject of the writer, the label
// that the API answers, when the creator of s is the stored principal of the
// writer. Create and replace make the writer the creator.
func (st *requestState) showWriter(s *notify.Subscription) {
	if st.creatorID != "" && s.CreatedBy == st.creatorID {
		s.CreatedBy = st.creatorSubject
	}
}

// showCreator sets the creator of s to the subject of its principal, the label
// that the API answers, and keeps the stable ID when the record is gone.
func (h *Handler) showCreator(ctx context.Context, s *notify.Subscription) {
	rec, err := h.principals.GetPrincipal(ctx, s.CreatedBy)
	if err == nil && rec.Subject != "" {
		s.CreatedBy = rec.Subject
	}
}

func toSubscriptionDocument(s *notify.Subscription) subscriptionDocument {
	return subscriptionDocument{
		ID: s.ID, Namespace: s.Scope.String(), Sink: s.Sink, Filter: toFilterDocument(s.Filter),
		State: string(s.State), Reason: s.Reason, CreatedBy: s.CreatedBy, Version: s.Version,
	}
}

func toFilterDocument(f notify.Filter) filterDocument {
	// The zero severity selects every notification, as info does.
	severity := max(f.MinSeverity, notify.SeverityInfo)

	objects := make([]filterObjectDocument, 0, len(f.Objects))
	for _, e := range f.Objects {
		objects = append(objects, filterObjectDocument{
			Kind: string(e.Kind()), ID: e.ID(), Reference: e.Reference(), Missing: e.Missing(),
		})
	}

	return filterDocument{
		Types: nonNil(f.Types), Objects: objects, Tools: nonNil(f.Tools), MinSeverity: severity.String(),
	}
}

func nonNil(list []string) []string {
	if list == nil {
		return []string{}
	}

	return list
}

func toDeliveryDocument(d *notify.Delivery) deliveryDocument {
	doc := deliveryDocument{
		ID: d.ID, Notification: d.Notification, Subscription: d.Subscription, Sink: d.Sink, Contact: d.Contact,
		Principal: d.Principal, State: string(d.State), Attempts: d.Attempts, CreatedAt: d.CreatedAt.UTC(),
		NextAt:    d.NextAt.UTC(),
		LastError: d.LastError, DeliveredAt: d.DeliveredAt.UTC(), RedeliverableAt: nil, SinkHost: "",
		RedeliveryLimit: notify.MaxAttempts, RedeliveriesRemaining: notify.RedeliveriesRemaining(*d),
		Version: d.Version,
	}

	// A delivery that was sent again keeps the time of its last stop in the store.
	if d.State == notify.DeliveryPending {
		doc.DeliveredAt = time.Time{}
	}

	// A stopped delivery with no stop time shows no redeliverableAt.
	if d.State != notify.DeliveryPending && notify.RedeliveriesRemaining(*d) > 0 {
		if at, ok := notify.RedeliverableAt(*d); ok {
			at = at.UTC()
			doc.RedeliverableAt = &at
		}
	}

	return doc
}

// filterBody is the filter of a write. A missing field selects everything.
type filterBody struct {
	Types       []string           `dustpan:"optional" json:"types"`
	Objects     []filterObjectBody `dustpan:"optional" json:"objects"`
	Tools       []string           `dustpan:"optional" json:"tools"`
	MinSeverity *string            `dustpan:"optional" json:"minSeverity"`
}

// filterObjectBody is one object entry of a write: kind unit or collection
// with the stable ID, or kind settings with no ID.
type filterObjectBody struct {
	Kind *string `dustpan:"required" json:"kind"`
	ID   *string `dustpan:"optional" json:"id"`
	// text holds a JSON string that the body sent in place of an entry. The
	// decode keeps it so that filterOf can refuse it with a text that names
	// the field tools.
	text *string
}

// filterObjectFields is filterObjectBody with no decode method.
type filterObjectFields struct {
	Kind *string `json:"kind"`
	ID   *string `json:"id"`
}

// UnmarshalJSON reads one entry: an object with the fields kind and id and no
// other field, or a string, which filterOf refuses.
func (b *filterObjectBody) UnmarshalJSON(data []byte) error {
	var text string
	if err := json.Unmarshal(data, &text); err == nil {
		*b = filterObjectBody{Kind: nil, ID: nil, text: &text}

		return nil
	}

	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()

	var f filterObjectFields
	if err := dec.Decode(&f); err != nil {
		return fmt.Errorf("decode filter entry: %w", err)
	}

	*b = filterObjectBody{Kind: f.Kind, ID: f.ID, text: nil}

	return nil
}

// createSubscriptionBody is the body of a create.
type createSubscriptionBody struct {
	Sink   *string     `dustpan:"required" json:"sink"`
	Filter *filterBody `dustpan:"optional" json:"filter"`
}

// replaceSubscriptionBody is the body of a replace. State is active or
// suspended: a person resumes a suspended subscription with active.
type replaceSubscriptionBody struct {
	Version *int64      `dustpan:"required" json:"version"`
	Sink    *string     `dustpan:"required" json:"sink"`
	Filter  *filterBody `dustpan:"optional" json:"filter"`
	State   *string     `dustpan:"required" json:"state"`
}

var errSubscriptionResult = errors.New("the store passed a result that is not a subscription")

func subscriptionOf(result any) (notify.Subscription, error) {
	s, ok := result.(notify.Subscription)
	if !ok {
		return notify.Subscription{}, errSubscriptionResult
	}

	return s, nil
}

func subscriptionLocation(ns namespace.Name, id string) string {
	return v1Prefix + "/namespaces/" + url.PathEscape(ns.String()) + "/subscriptions/" + url.PathEscape(id)
}

// subscriptionCreatedAnswer answers a create: 201 with the subscription and
// its Location.
func subscriptionCreatedAnswer(st *requestState) answerFunc {
	return func(result any) (idempotency.Answer, error) {
		s, err := subscriptionOf(result)
		if err != nil {
			return idempotency.Answer{}, err
		}

		st.showWriter(&s)
		doc := toSubscriptionDocument(&s)

		return jsonAnswer(
			http.StatusCreated, doc, map[string]string{"Location": subscriptionLocation(s.Scope.Name(), s.ID)},
		)
	}
}

// subscriptionReplacedAnswer answers a replace: 200 with the subscription.
func subscriptionReplacedAnswer(st *requestState) answerFunc {
	return func(result any) (idempotency.Answer, error) {
		s, err := subscriptionOf(result)
		if err != nil {
			return idempotency.Answer{}, err
		}

		st.showWriter(&s)

		return jsonAnswer(http.StatusOK, toSubscriptionDocument(&s), nil)
	}
}

// parseSeverity reads the minimum severity of a filter. A missing value is
// info, the lowest severity.
func parseSeverity(raw *string) (notify.Severity, error) {
	if raw == nil {
		return notify.SeverityInfo, nil
	}

	for _, s := range []notify.Severity{notify.SeverityInfo, notify.SeverityWarning, notify.SeverityCritical} {
		if s.String() == *raw {
			return s, nil
		}
	}

	return 0, problem.BadRequest(errcode.SinkSubscriptionInvalid, "minSeverity must be info, warning or critical")
}

// filterOf reads the filter of a body. A nil body selects everything. It
// refuses an object entry that is a string, such as a unit reference or the
// pattern "opentofu:shop/*", an entry that names a unit or a collection by
// anything but its stable ID, and a tool that a filter cannot select.
func filterOf(b *filterBody) (notify.Filter, error) {
	if b == nil {
		return notify.Filter{Types: nil, Objects: nil, Tools: nil, MinSeverity: notify.SeverityInfo}, nil
	}

	severity, err := parseSeverity(b.MinSeverity)
	if err != nil {
		return notify.Filter{}, err
	}

	objects, err := objectsOf(b.Objects)
	if err != nil {
		return notify.Filter{}, err
	}

	for _, t := range b.Tools {
		if !slices.Contains(notify.FilterTools(), t) {
			return notify.Filter{}, problem.BadRequest(errcode.SinkSubscriptionInvalid,
				"filter.tools has an unknown tool: use "+strings.Join(notify.FilterTools(), " or "))
		}
	}

	return notify.Filter{Types: b.Types, Objects: objects, Tools: b.Tools, MinSeverity: severity}, nil
}

// The texts of a refused object entry.
const (
	textEntryPattern = "a filter entry names one unit or one collection by its ID, not a pattern: " +
		"to select each unit of a tool, use filter.tools"
	textEntryString = "a filter entry is an object with kind and id: " +
		"name a unit or a collection by its stable ID, not by its name"
	textEntryKind = "a filter entry has the kind unit, collection or settings"
	textEntryID   = "a unit entry has the ID of a unit (stk- or ws-), a collection entry has the ID of a " +
		"collection (col-), and a settings entry has no ID: read the ID from the inventory"
)

// objectsOf builds the object entries of a body with notify.NewObjectEntry, so
// a name, a reference or a pattern never becomes an entry. The service then
// checks that the namespace holds each ID.
func objectsOf(body []filterObjectBody) ([]notify.ObjectEntry, error) {
	if len(body) == 0 {
		return nil, nil
	}

	out := make([]notify.ObjectEntry, 0, len(body))

	for _, b := range body {
		switch {
		case b.text != nil && strings.HasSuffix(*b.text, "/*"):
			return nil, problem.BadRequest(errcode.SinkSubscriptionInvalid, textEntryPattern)
		case b.text != nil:
			return nil, problem.BadRequest(errcode.SinkSubscriptionInvalid, textEntryString)
		case b.Kind == nil:
			return nil, problem.BadRequest(errcode.SinkSubscriptionInvalid, textEntryKind)
		}

		kind := notify.EntryKind(*b.Kind)
		if kind != notify.EntryUnit && kind != notify.EntryCollection && kind != notify.EntrySettings {
			return nil, problem.BadRequest(errcode.SinkSubscriptionInvalid, textEntryKind)
		}

		id := ""
		if b.ID != nil {
			id = *b.ID
		}

		e, err := notify.NewObjectEntry(kind, id)
		if err != nil {
			return nil, problem.BadRequest(errcode.SinkSubscriptionInvalid, textEntryID)
		}

		out = append(out, e)
	}

	return out, nil
}

// subscriptionErrors maps the errors of the subscription routes, and then the
// errors of the sink service.
func subscriptionErrors(err error) (problem.Problem, bool) {
	switch {
	case errors.Is(err, subscriptionsvc.ErrObjectNotInNamespace),
		errors.Is(err, subscriptionsvc.ErrObjectNotReadable):
		// The same answer for both, so that it does not tell whether a unit
		// that the caller cannot read exists.
		return problem.New(http.StatusNotFound, errcode.SinkSubscriptionObjectNotFound,
			"the namespace holds no unit or collection with an ID of the filter: "+
				"use the ID of a unit or a collection of this namespace"), true
	case errors.Is(err, subscriptionsvc.ErrSinkNotInNamespace):
		return problem.New(http.StatusUnprocessableEntity, errcode.SinkSubscriptionSinkNotFound,
			"the namespace holds no notification destination with this ID: "+
				"use the ID of a destination of this namespace"), true
	case errors.Is(err, notify.ErrNotFound):
		return problem.New(http.StatusNotFound, errcode.SinkSubscriptionNotFound, "subscription not found"), true
	case errors.Is(err, notify.ErrConflict):
		return problem.New(http.StatusConflict, errcode.SinkSubscriptionConflict,
			"the subscription changed since you read it: read it again and send the new version"), true
	case errors.Is(err, notify.ErrInvalid):
		return problem.New(http.StatusBadRequest, errcode.SinkSubscriptionInvalid,
			"the subscription is not valid: check the sink, the state and the filter"), true
	default:
		return sinkErrors(err)
	}
}

// deliveryErrors maps the errors of the redelivery route, and then the errors
// of the sink service.
func deliveryErrors(err error) (problem.Problem, bool) {
	switch {
	case errors.Is(err, subscriptionsvc.ErrRedeliverLimit):
		return problem.New(http.StatusConflict, errcode.SinkDeliveryRedeliverLimit,
			"the delivery has no redeliveries left"), true
	case errors.Is(err, subscriptionsvc.ErrRedeliverTooSoon):
		wait := notify.RetryWait(1)
		if tooSoon, ok := errors.AsType[*notify.TooSoonError](err); ok {
			wait = tooSoon.Wait
		}

		p := problem.New(http.StatusTooManyRequests, errcode.SinkDeliveryTooSoon,
			"the delivery stopped too recently: send it again after the Retry-After time")
		p.RetryAfter = min(wait, notify.MaxRetryWait)

		return p, true
	case errors.Is(err, subscriptionsvc.ErrNotRedeliverable):
		return problem.New(http.StatusConflict, errcode.SinkDeliveryNotRedeliverable,
			"the delivery cannot be sent again: only a delivered, abandoned or skipped delivery of an active "+
				"subscription that sends to the same destination can be sent again"), true
	case errors.Is(err, notify.ErrNotFound):
		return problem.New(http.StatusNotFound, errcode.SinkDeliveryNotFound, "delivery not found"), true
	default:
		return sinkErrors(err)
	}
}

// writeSubscriptionError answers err with the codes of the subscription
// routes.
func (h *Handler) writeSubscriptionError(ctx context.Context, w http.ResponseWriter, err error) {
	problem.Writer{Logger: h.logger, KeepDenied: nil, Classify: subscriptionErrors}.Write(ctx, w, err)
}

// writeDeliveryError answers err with the codes of the delivery routes.
func (h *Handler) writeDeliveryError(ctx context.Context, w http.ResponseWriter, err error) {
	problem.Writer{Logger: h.logger, KeepDenied: nil, Classify: deliveryErrors}.Write(ctx, w, err)
}

// listSubscriptions serves GET /subscriptions.
func (h *Handler) listSubscriptions(
	w http.ResponseWriter, r *http.Request, p identity.Principal, obj identity.Object,
) {
	ctx := r.Context()

	all, err := h.subscriptions.List(ctx, p, obj.Namespace())
	if err != nil {
		h.writeSubscriptionError(ctx, w, err)

		return
	}

	resp := subscriptionListResponse{Subscriptions: make([]subscriptionDocument, 0, len(all))}
	for i := range all {
		h.showCreator(ctx, &all[i])
		resp.Subscriptions = append(resp.Subscriptions, toSubscriptionDocument(&all[i]))
	}

	w.Header().Set("Cache-Control", "no-store")
	h.writeJSON(ctx, w, resp)
}

// getSubscription serves GET /subscriptions/{subscription_id}.
func (h *Handler) getSubscription(
	w http.ResponseWriter, r *http.Request, p identity.Principal, obj identity.Object,
) {
	ctx := r.Context()

	s, err := h.subscriptions.Get(ctx, p, obj.Namespace(), r.PathValue("subscription_id"))
	if err != nil {
		h.writeSubscriptionError(ctx, w, err)

		return
	}

	w.Header().Set("Cache-Control", "no-store")
	h.showCreator(ctx, &s)
	h.writeJSON(ctx, w, toSubscriptionDocument(&s))
}

// createSubscription serves POST /subscriptions.
func (h *Handler) createSubscription(
	w http.ResponseWriter, r *http.Request, p identity.Principal, obj identity.Object,
) {
	ctx := r.Context()

	var body createSubscriptionBody
	if err := route.DecodeBody(w, r, maxBodyBytes, &body); err != nil {
		h.writeSubscriptionError(ctx, w, err)

		return
	}

	if body.Sink == nil {
		h.writeSubscriptionError(ctx, w, problem.BadRequest(errcode.SinkSubscriptionInvalid, "send the field sink"))

		return
	}

	filter, err := filterOf(body.Filter)
	if err != nil {
		h.writeSubscriptionError(ctx, w, err)

		return
	}

	writer, err := h.subscriptionWriter(r, p, obj)
	if err != nil {
		h.writeSubscriptionError(ctx, w, err)

		return
	}

	made, err := h.subscriptions.Create(ctx, writer, obj.Namespace(), subscriptionsvc.New{
		Sink: *body.Sink, Filter: filter,
	})
	if err != nil {
		h.recordObjectRefusal(r, p, obj, err)
		h.writeSubscriptionError(ctx, w, err)

		return
	}

	h.send(w, r, subscriptionCreatedAnswer(stateOf(ctx)), made)
}

// replaceSubscription serves PUT /subscriptions/{subscription_id}.
func (h *Handler) replaceSubscription(
	w http.ResponseWriter, r *http.Request, p identity.Principal, obj identity.Object,
) {
	ctx := r.Context()

	var body replaceSubscriptionBody
	if err := route.DecodeBody(w, r, maxBodyBytes, &body); err != nil {
		h.writeSubscriptionError(ctx, w, err)

		return
	}

	if body.Version == nil || body.Sink == nil || body.State == nil {
		h.writeSubscriptionError(ctx, w, problem.BadRequest(errcode.SinkSubscriptionInvalid,
			"send the fields version, sink and state"))

		return
	}

	filter, err := filterOf(body.Filter)
	if err != nil {
		h.writeSubscriptionError(ctx, w, err)

		return
	}

	writer, err := h.subscriptionWriter(r, p, obj)
	if err != nil {
		h.writeSubscriptionError(ctx, w, err)

		return
	}

	next, err := h.subscriptions.Replace(ctx, writer, obj.Namespace(), r.PathValue("subscription_id"),
		subscriptionsvc.Change{
			Version: *body.Version, Sink: *body.Sink, Filter: filter, State: notify.SubscriptionState(*body.State),
		})
	if err != nil {
		h.recordObjectRefusal(r, p, obj, err)
		h.writeSubscriptionError(ctx, w, err)

		return
	}

	h.send(w, r, subscriptionReplacedAnswer(stateOf(ctx)), next)
}

// deleteSubscription serves DELETE /subscriptions/{subscription_id}.
func (h *Handler) deleteSubscription(
	w http.ResponseWriter, r *http.Request, p identity.Principal, obj identity.Object,
) {
	ctx := r.Context()
	id := r.PathValue("subscription_id")

	if err := h.subscriptions.Delete(ctx, subscriptionCaller(r, p), obj.Namespace(), id); err != nil {
		h.writeSubscriptionError(ctx, w, err)

		return
	}

	h.send(w, r, deletedAnswer(stateOf(ctx)), id)
}

// historyToken is the page token of the delivery history. CreatedAt is the
// Unix millisecond creation time of the last delivery of the page before and
// ID is its ID: the next page starts after that pair. Fingerprint binds the
// token to one namespace and subscription.
type historyToken struct {
	CreatedAt   int64  `json:"t"`
	ID          string `json:"i"`
	Fingerprint string `json:"f"`
}

func historyFingerprint(ns namespace.Name, id string) string {
	return ns.String() + "\x00" + id
}

var errPageToken = problem.BadRequest(errcode.RequestPageTokenInvalid,
	"pageToken does not belong to this subscription: start again without it")

// historyPage reads the size and the cursor of the request.
func historyPage(r *http.Request, fp string) (subscriptionsvc.HistoryRequest, error) {
	q := queryOf(r)
	size := defaultPageSize

	if raw := q.Get("pageSize"); raw != "" {
		n, convErr := strconv.Atoi(raw)
		if convErr != nil || n < 1 || n > maxPageSize {
			return subscriptionsvc.HistoryRequest{}, problem.BadRequest(errcode.RequestInvalidQuery,
				fmt.Sprintf("pageSize must be a number from 1 to %d", maxPageSize))
		}

		size = n
	}

	raw := q.Get("pageToken")
	if raw == "" {
		return subscriptionsvc.HistoryRequest{After: nil, Size: size}, nil
	}

	var t historyToken
	if decodeErr := pagetoken.Decode(raw, &t); decodeErr != nil || !pagetoken.SameFingerprint(t.Fingerprint, fp) ||
		t.CreatedAt < 0 {
		return subscriptionsvc.HistoryRequest{}, errPageToken
	}

	// Defense in depth: the store binds the cursor ID as a parameter, so a
	// value that is not a delivery ID cannot change a query. This check stays
	// so that a value of a token never reaches a store as a cursor at all.
	if !notify.ValidDeliveryID(t.ID) {
		return subscriptionsvc.HistoryRequest{}, errPageToken
	}

	return subscriptionsvc.HistoryRequest{
		After: &notify.DeliveryCursor{CreatedAt: time.UnixMilli(t.CreatedAt).UTC(), ID: t.ID},
		Size:  size,
	}, nil
}

// history serves GET /subscriptions/{subscription_id}/deliveries.
func (h *Handler) history(w http.ResponseWriter, r *http.Request, _ identity.Principal, obj identity.Object) {
	ctx := r.Context()
	ns, id := obj.Namespace(), r.PathValue("subscription_id")
	fp := historyFingerprint(ns, id)

	window, err := historyPage(r, fp)
	if err != nil {
		h.writeSubscriptionError(ctx, w, err)

		return
	}

	page, err := h.subscriptions.History(ctx, ns, id, window)
	if err != nil {
		h.writeSubscriptionError(ctx, w, err)

		return
	}

	resp := historyResponse{Deliveries: make([]deliveryDocument, 0, len(page.Deliveries)), NextPageToken: ""}
	for i := range page.Deliveries {
		resp.Deliveries = append(resp.Deliveries, toDeliveryDocument(&page.Deliveries[i]))
	}

	if err = h.showHosts(ctx, ns, resp.Deliveries); err != nil {
		h.writeSubscriptionError(ctx, w, err)

		return
	}

	if page.More {
		last := page.Deliveries[len(page.Deliveries)-1]
		token, encodeErr := pagetoken.Encode(historyToken{
			CreatedAt: last.CreatedAt.UnixMilli(), ID: last.ID, Fingerprint: fp,
		})
		if encodeErr != nil {
			h.writeSubscriptionError(ctx, w, encodeErr)

			return
		}

		resp.NextPageToken = token
	}

	w.Header().Set("Cache-Control", "no-store")
	h.writeJSON(ctx, w, resp)
}

// sinkHost returns the host of s for a delivery document. Only the kinds that send
// to a URL have one. The check is an allowlist: a new kind shows nothing until a
// person adds it here.
func (h *Handler) sinkHost(s *notify.Sink) string {
	if s.Kind == notify.SinkWebhook || s.Kind == notify.SinkChat {
		return h.answerTarget(s)
	}

	return ""
}

// showsHost reports whether the history shows a host for d: it can be sent again, and
// it goes to a sink and not to the contact of a person.
func showsHost(d deliveryDocument) bool { return d.RedeliverableAt != nil && d.Contact == "" }

// showHosts sets the host of each document of docs that can be sent again. It reads
// the sinks of ns one time, and only when a document needs it. A document whose sink
// is gone keeps no host.
func (h *Handler) showHosts(ctx context.Context, ns namespace.Name, docs []deliveryDocument) error {
	if !slices.ContainsFunc(docs, showsHost) {
		return nil
	}

	all, err := h.sinks.List(ctx, ns)
	if err != nil {
		return fmt.Errorf("read the destinations of the deliveries: %w", err)
	}

	hosts := make(map[string]string, len(all))
	for i := range all {
		hosts[all[i].ID] = h.sinkHost(&all[i])
	}

	for i := range docs {
		if showsHost(docs[i]) {
			docs[i].SinkHost = hosts[docs[i].Sink]
		}
	}

	return nil
}

var errRedeliveryResult = errors.New("the store passed a result that is not a redelivery")

// redeliveredAnswer answers a redelivery: 200 with the delivery and the host that it
// goes to. Both come from the transaction of the write.
func (h *Handler) redeliveredAnswer(*requestState) answerFunc {
	return func(result any) (idempotency.Answer, error) {
		out, ok := result.(notifystore.Redelivery)
		if !ok {
			return idempotency.Answer{}, errRedeliveryResult
		}

		doc := toDeliveryDocument(&out.Delivery)
		// The answer is also the stored answer of an idempotency key. The contact is
		// the address of a person, so the answer never holds it.
		doc.Contact = ""
		// Defense in depth: the store gives no sink for a delivery to a contact. This
		// check stays so that the answer never names a host for one, and it does not
		// rely on the store.
		if out.Delivery.Contact == "" {
			doc.SinkHost = h.sinkHost(&out.Sink)
		}

		return jsonAnswer(http.StatusOK, doc, nil)
	}
}

// recordRedeliverRefusal records a refusal of the redeliver route with the
// reason through the denial limiter. Both refusals of the route share one key
// of the limiter for one person and one namespace.
func (h *Handler) recordRedeliverRefusal(
	ctx context.Context, r *http.Request, p identity.Principal, obj identity.Object, reason string,
) {
	h.guard.Record(ctx, r, p, refusal.Denial{
		Action: identity.ActionNamespaceManageNotifications, Object: obj,
		Reason: reason, ReasonWithin: nil, Window: 0,
	})
}

// redeliver serves POST /deliveries/{delivery_id}/redeliver.
func (h *Handler) redeliver(w http.ResponseWriter, r *http.Request, p identity.Principal, obj identity.Object) {
	ctx := r.Context()
	id := r.PathValue("delivery_id")

	d, sink, err := h.subscriptions.Redeliver(ctx, subscriptionCaller(r, p), obj.Namespace(), id)
	if err != nil {
		// A refusal at the limit and a refusal that comes too soon are denials
		// that a caller can repeat. The service writes no entry for them, so the
		// adapter records them through the shared denial limiter.
		switch {
		case errors.Is(err, subscriptionsvc.ErrRedeliverLimit):
			h.recordRedeliverRefusal(ctx, r, p, obj, errcode.SinkDeliveryRedeliverLimit)
		case errors.Is(err, subscriptionsvc.ErrRedeliverTooSoon):
			h.recordRedeliverRefusal(ctx, r, p, obj, errcode.SinkDeliveryTooSoon)
		default:
		}

		h.writeDeliveryError(ctx, w, err)

		return
	}

	h.send(w, r, h.redeliveredAnswer(stateOf(ctx)), notifystore.Redelivery{Delivery: d, Sink: sink})
}
