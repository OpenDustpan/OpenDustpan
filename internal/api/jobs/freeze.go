package jobs

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"time"

	"opendustpan.org/opendustpan/internal/api/apidesc"
	"opendustpan.org/opendustpan/internal/api/refusal"
	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/internal/pagetoken"
	"opendustpan.org/opendustpan/internal/sessionauth"
	"opendustpan.org/opendustpan/internal/textbody"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/idempotency"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
)

const (
	// freezesPath is the path of the change freezes of a namespace.
	freezesPath = "/api/dustpan/v1/namespaces/{namespace}/freezes"
	// currentFreezeEndPath is the path that ends the active freeze of a namespace.
	currentFreezeEndPath = freezesPath + "/current/end"
	// freezeIDPrefix is the prefix of the ID of a freeze.
	freezeIDPrefix = "frz-"
	// maxFreezeBody bounds the body of a create. A reason of 500 characters is far less.
	maxFreezeBody = 16 << 10
)

// errFreezeUnlisted is the failure of a store that does not list a freeze that
// it has just ended. The answer is a 500 with the generic text.
var errFreezeUnlisted = errors.New("the store does not list an ended freeze")

// errFreezePageToken is the refusal of a page token of the freeze list. It is an
// errPageToken, so the answer is 400, and its text names the list route.
var errFreezePageToken error = freezePageTokenError{}

type freezePageTokenError struct{}

func (freezePageTokenError) Error() string {
	return "invalid query parameter: pageToken does not belong to this query; " +
		"start again without it: GET " + freezesPath
}

func (freezePageTokenError) Is(target error) bool {
	return target == errPageToken
}

// freezeBody is the body of the request that creates a freeze. A field that is
// not in this type fails the request.
type freezeBody struct {
	Reason string `json:"reason"`
}

// freezeResponse is the answered document of a freeze. EndsAt and EndedBy are
// empty while the freeze is open.
type freezeResponse struct {
	ID        string     `json:"id"`
	Namespace string     `json:"namespace"`
	Reason    string     `json:"reason"`
	CreatedBy string     `json:"createdBy"`
	StartsAt  time.Time  `json:"startsAt"`
	EndsAt    *time.Time `json:"endsAt,omitempty"`
	EndedBy   string     `json:"endedBy,omitempty"`
	Active    bool       `json:"active"`
}

// listFreezesResponse is the answered document of the freeze list.
type listFreezesResponse struct {
	Freezes       []freezeResponse `json:"freezes"`
	NextPageToken string           `json:"nextPageToken,omitempty"`
}

// freezePageTokenWire is the opaque page token of the freeze list.
type freezePageTokenWire struct {
	After string `json:"f"`
	// StartsMs is the start of the freeze After, in Unix milliseconds.
	StartsMs    int64  `json:"s"`
	Fingerprint string `json:"n"`
}

type freezePageQuery struct {
	after job.FreezeCursor
	size  int
}

func parseFreezePageQuery(r *http.Request, ns namespace.Name) (freezePageQuery, error) {
	query := queryOf(r)
	q := freezePageQuery{after: job.FreezeCursor{StartsAt: time.Time{}, ID: ""}, size: 0}

	size, err := parsePageSize(query.Get("pageSize"))
	if err != nil {
		return q, err
	}
	q.size = size

	raw := query.Get("pageToken")
	if raw == "" {
		return q, nil
	}

	var wire freezePageTokenWire
	if err := pagetoken.Decode(raw, &wire); err != nil || wire.After == "" || wire.StartsMs <= 0 ||
		!ident.Valid(wire.After, maxIDLength) ||
		!pagetoken.SameFingerprint(wire.Fingerprint, freezePageFingerprint(ns)) {
		return q, errFreezePageToken
	}
	q.after = job.FreezeCursor{StartsAt: time.UnixMilli(wire.StartsMs).UTC(), ID: wire.After}

	return q, nil
}

func freezePageFingerprint(ns namespace.Name) string {
	return pagetoken.Fingerprint("ns=" + ns.String())
}

// createFreeze answers POST /api/dustpan/v1/namespaces/{namespace}/freezes with
// the freeze that the request stores. The route wrapper allowed
// namespace:manage-freezes on the namespace. The store checks the fence and
// refuses a second open freeze of the namespace in its transaction.
func (h *Handler) createFreeze(w http.ResponseWriter, r *http.Request, p identity.Principal, t *target) {
	ctx := r.Context()

	if !h.authorizeFreezeManage(w, r, p, t) {
		return
	}

	if h.refuseFreezeKey(ctx, w, r, p, t.ns.Name) {
		return
	}

	var body freezeBody

	err := textbody.Decode(w, r, maxFreezeBody, &body)
	if err != nil {
		if errors.Is(err, textbody.ErrTooLarge) {
			err = fmt.Errorf("%w: the reason of a freeze is at most %d characters", job.ErrInvalid, audit.MaxReasonLen)
			h.recordFreezeRefusal(ctx, r, p, t.ns.Name, "the reason of a freeze is too long")
			h.writeError(ctx, w, err)

			return
		}
		h.recordFreezeRefusal(ctx, r, p, t.ns.Name, "the body of the freeze is not valid")
		h.writeError(ctx, w, err)

		return
	}

	err = job.CheckReason(body.Reason)
	if err != nil {
		h.recordFreezeRefusal(ctx, r, p, t.ns.Name, "the reason of a freeze is not valid")
		h.writeError(ctx, w, err)

		return
	}

	now := h.clock().UTC()
	f := job.Freeze{
		ID: ident.NewID(freezeIDPrefix), Namespace: t.ns.Name, Reason: body.Reason, StartsAt: now,
		EndsAt: time.Time{}, CreatedBy: p.Subject, EndedBy: "",
	}

	e := freezeEntry(r, now, p, &f, f.Reason)

	err = h.freezes.CreateFreeze(ctx, f, t.ns.Fence(), e)
	if err != nil {
		reason := "the store refused the freeze"
		if errors.Is(err, job.ErrFreezeActive) {
			reason = reasonFreezeActive
		}
		h.recordFreezeRefusal(ctx, r, p, t.ns.Name, reason)
		h.writeError(ctx, w, err)

		return
	}

	h.writeJSON(ctx, w, http.StatusCreated, toFreezeResponse(&f, now))
}

// endFreeze answers POST /api/dustpan/v1/namespaces/{namespace}/freezes/current/end
// with the freeze after its end. The route wrapper allowed
// namespace:manage-freezes on the namespace. A namespace with no active freeze
// answers 404.
func (h *Handler) endFreeze(w http.ResponseWriter, r *http.Request, p identity.Principal, t *target) {
	ctx := r.Context()

	if !h.authorizeFreezeManage(w, r, p, t) {
		return
	}

	if h.refuseFreezeKey(ctx, w, r, p, t.ns.Name) {
		return
	}

	now := h.clock().UTC()

	active, found, err := h.activeFreeze(ctx, t.ns.Name, now)
	if err != nil {
		h.recordFreezeRefusal(ctx, r, p, t.ns.Name, reasonFreezeRead)
		h.writeError(ctx, w, err)

		return
	}

	if !found {
		h.recordFreezeRefusal(ctx, r, p, t.ns.Name, reasonNoActiveFreeze)
		h.writeError(ctx, w, job.ErrNoActiveFreeze)

		return
	}

	e := freezeEntry(r, now, p, &active, "")

	err = h.freezes.EndFreeze(ctx, active.ID, p.Subject, t.ns.Fence(), e)
	// A freeze that another caller ended after the read is no active freeze now.
	if errors.Is(err, job.ErrFinished) {
		h.recordFreezeRefusal(ctx, r, p, t.ns.Name, reasonNoActiveFreeze)
		h.writeError(ctx, w, job.ErrNoActiveFreeze)

		return
	}

	if err != nil {
		h.recordFreezeRefusal(ctx, r, p, t.ns.Name, "the store refused the end of the freeze")
		h.writeError(ctx, w, err)

		return
	}

	ended, err := h.freezeByID(ctx, t.ns.Name, active.ID)
	if err != nil {
		// The end is stored and its success entry is written. The read for the
		// answer failed, so the refusal of the answer has its own entry.
		reason := reasonFreezeRead

		switch {
		case errors.Is(err, errFreezeUnlisted):
			reason = reasonFreezeUnlisted
		case errors.Is(err, job.ErrFreezeDamaged):
			reason = reasonFreezeDamaged
		default:
			// reason stays reasonFreezeRead for any other store read failure.
		}

		h.recordFreezeRefusal(ctx, r, p, t.ns.Name, reason)
		h.writeError(ctx, w, err)

		return
	}

	h.writeJSON(ctx, w, http.StatusOK, toFreezeResponse(&ended, h.clock()))
}

// listFreezes answers GET /api/dustpan/v1/namespaces/{namespace}/freezes with
// the freezes of the namespace in the order of their start. The route wrapper
// allowed namespace:read on the namespace.
func (h *Handler) listFreezes(w http.ResponseWriter, r *http.Request, p identity.Principal, t *target) {
	ctx := r.Context()

	page, err := parseFreezePageQuery(r, t.ns.Name)
	if err != nil {
		reason := reasonPageToken
		if !errors.Is(err, errPageToken) {
			reason = "the query of the freeze list is not valid"
		}

		h.recordFreezeListRefusal(ctx, r, p, t.ns.Name, reason)
		h.writeError(ctx, w, err)

		return
	}

	// Read one freeze more than the page holds: it tells whether a next page
	// exists. The page size is at most maxPageSize, so the read is bounded.
	freezes, err := h.freezes.ListFreezes(ctx, t.ns.Name, time.Time{},
		job.FreezePage{After: page.after, Limit: page.size + 1})
	if err != nil {
		h.recordFreezeListRefusal(ctx, r, p, t.ns.Name, reasonFreezeRead)
		h.writeError(ctx, w, fmt.Errorf("list freezes: %w", err))

		return
	}

	// Defense in depth: the store refuses a freeze with an empty ID too; this
	// check stays so that a store without it never gives out a freeze that no
	// page token can follow.
	for i := range freezes {
		if freezes[i].ID == "" {
			h.recordFreezeListRefusal(ctx, r, p, t.ns.Name, reasonFreezeDamaged)
			h.writeError(ctx, w,
				fmt.Errorf("%w: a freeze of namespace %s has an empty ID", job.ErrFreezeDamaged, t.ns.Name))

			return
		}
	}

	shown := freezes[:min(page.size, len(freezes))]
	out := listFreezesResponse{Freezes: make([]freezeResponse, 0, len(shown)), NextPageToken: ""}
	now := h.clock()

	for i := range shown {
		out.Freezes = append(out.Freezes, toFreezeResponse(&shown[i], now))
	}

	if len(freezes) > len(shown) {
		last := shown[len(shown)-1]

		token, err := pagetoken.Encode(freezePageTokenWire{
			After: last.ID, StartsMs: last.StartsAt.UnixMilli(), Fingerprint: freezePageFingerprint(t.ns.Name),
		})
		if err != nil {
			h.writeError(ctx, w, fmt.Errorf("encode page token: %w", err))

			return
		}
		out.NextPageToken = token
	}

	h.writeJSON(ctx, w, http.StatusOK, out)
}

// activeFreeze returns the freeze of ns that is active at now. The bool is false
// when no freeze is active.
func (h *Handler) activeFreeze(ctx context.Context, ns namespace.Name, now time.Time) (job.Freeze, bool, error) {
	gate, err := job.NewFreezeGate(ctx, h.freezes, ns, now)
	if err != nil {
		return job.Freeze{}, false, err
	}

	active, found := gate.Active()

	return active, found, nil
}

// freezeByID returns the freeze of ns with the ID id. A freeze that the store
// does not list after its own write is a failure of the store.
func (h *Handler) freezeByID(ctx context.Context, ns namespace.Name, id string) (job.Freeze, error) {
	var none job.Freeze

	page := job.FreezePage{After: job.FreezeCursor{StartsAt: time.Time{}, ID: ""}, Limit: job.MaxFreezePage}

	for {
		freezes, err := h.freezes.ListFreezes(ctx, ns, time.Time{}, page)
		if err != nil {
			return none, fmt.Errorf("list freezes: %w", err)
		}

		if len(freezes) == 0 {
			return none, fmt.Errorf("%w: freeze %s", errFreezeUnlisted, id)
		}

		if i := slices.IndexFunc(freezes, func(f job.Freeze) bool { return f.ID == id }); i >= 0 {
			return freezes[i], nil
		}

		if len(freezes) < page.Limit {
			return none, fmt.Errorf("%w: freeze %s", errFreezeUnlisted, id)
		}

		// An empty ID gives an empty cursor, which reads the first page again.
		// It is an error, never "no cursor".
		last := &freezes[len(freezes)-1]
		if last.ID == "" {
			return none, fmt.Errorf("%w: a freeze of namespace %s has an empty ID", job.ErrFreezeDamaged, ns)
		}

		page.After = job.CursorAfter(last)
	}
}

// authorizeFreezeManage checks namespace:manage-freezes on the namespace of t at
// the point of use. It writes the refusal and its denial entry, and reports
// false, when the principal does not hold the action.
//
// Defense in depth: the route wrapper checks the same action from the Actions
// of the route row. This check stays so that a route row that loses its action
// does not open the freeze writes. It does not rely on the wrapper.
func (h *Handler) authorizeFreezeManage(
	w http.ResponseWriter, r *http.Request, p identity.Principal, t *target,
) bool {
	ctx := r.Context()
	action := identity.ActionNamespaceManageFreezes
	obj := identity.NamespaceObject(t.ns.Name)

	err := h.authz.Authorize(ctx, p, action, obj)
	if err == nil {
		return true
	}

	denied := &job.DeniedError{Action: action, Object: obj, Err: err}

	switch {
	case errors.Is(err, identity.ErrDenied):
		h.recordFreezeRefusal(ctx, r, p, t.ns.Name, reasonFreezeDenied)
		h.writeError(ctx, w, denied)
	case errors.Is(err, namespace.ErrUnavailable):
		// An outage is not a refusal: the client may send the request again. The
		// write does not go on.
		h.recordFreezeRefusal(ctx, r, p, t.ns.Name, refusal.FailureReason(err))
		h.writeError(ctx, w, fmt.Errorf("authorize %s: %w", action, err))
	default:
		// A failed authorizer is not a refusal of policy. The entry says so.
		denied.Err = fmt.Errorf("%w: %w: %w", identity.ErrDenied, job.ErrAuthorizerFailed, err)
		h.recordFreezeRefusal(ctx, r, p, t.ns.Name, refusal.FailureReason(err))
		h.writeError(ctx, w, denied)
	}

	return false
}

// refuseFreezeKey answers 400 when the request holds an Idempotency-Key header,
// because the freeze routes take none, and reports true. The server never
// ignores a key in silence.
func (h *Handler) refuseFreezeKey(
	ctx context.Context, w http.ResponseWriter, r *http.Request, p identity.Principal, ns namespace.Name,
) bool {
	if len(apidesc.HeaderValues(r, idempotencyHeader)) == 0 {
		return false
	}

	h.recordFreezeRefusal(ctx, r, p, ns, "the freeze routes take no Idempotency-Key")

	h.writeError(ctx, w, fmt.Errorf("%w: this route takes no Idempotency-Key", idempotency.ErrInvalidKey))

	return true
}

const (
	reasonFreezeActive   = "a change freeze is active"
	reasonNoActiveFreeze = "no change freeze is active"
	reasonPageToken      = "the page token of the freeze list is not valid"
	reasonFreezeRead     = "the change freezes could not be read"
	reasonFreezeDamaged  = "a stored change freeze is damaged"

	reasonFreezeDenied = "the principal does not hold namespace:manage-freezes"

	reasonFreezeUnlisted = "the store does not list the ended change freeze"
)

// recordFreezeRefusal records a refusal of a freeze write, which checks
// namespace:manage-freezes.
func (h *Handler) recordFreezeRefusal(
	ctx context.Context, r *http.Request, p identity.Principal, ns namespace.Name, reason string,
) {
	h.guard.Record(ctx, r, p, refusal.Denial{
		Action: identity.ActionNamespaceManageFreezes, Object: identity.NamespaceObject(ns), Reason: reason,
		ReasonWithin: nil, Window: 0,
	})
}

// recordFreezeListRefusal records a refusal of the freeze list, which checks
// namespace:read.
func (h *Handler) recordFreezeListRefusal(
	ctx context.Context, r *http.Request, p identity.Principal, ns namespace.Name, reason string,
) {
	h.guard.Record(ctx, r, p, refusal.Denial{
		Action: identity.ActionNamespaceRead, Object: identity.NamespaceObject(ns), Reason: reason,
		ReasonWithin: nil, Window: 0,
	})
}

// freezeEntry returns the audit entry of the write of f by p in the request r.
// The action is the freeze manage action of the namespace. The entry names the
// subject, the freeze, the reason and the channel, and no other request data.
func freezeEntry(r *http.Request, at time.Time, p identity.Principal, f *job.Freeze, reason string) audit.Entry {
	action := identity.ActionNamespaceManageFreezes

	return audit.Entry{
		At:         at,
		Namespace:  f.Namespace,
		Subject:    p.Subject,
		IDPSubject: "",
		TokenID:    p.TokenID,
		Action:     string(action),
		Object: identity.NamespaceObject(f.Namespace).
			String(),
		Version:       "",
		ValuePath:     "",
		ValueCount:    nil,
		Changes:       nil,
		SourceIP:      "",
		UserAgent:     "",
		Channel:       sessionauth.AuditChannel(r, channelHeader),
		Kind:          audit.KindChange,
		Outcome:       audit.OutcomeSuccess,
		RequestID:     "",
		ObjectID:      f.ID,
		PrevHash:      "",
		Hash:          "",
		Sequence:      0,
		FenceVersion:  0,
		PrincipalKind: string(p.Kind),
		JobID:         "",
		Reason:        reason,
		Origin:        nil,
	}
}

// toFreezeResponse maps a freeze to its wire shape at the time now.
func toFreezeResponse(f *job.Freeze, now time.Time) freezeResponse {
	return freezeResponse{
		ID: f.ID, Namespace: f.Namespace.String(), Reason: f.Reason, CreatedBy: f.CreatedBy,
		StartsAt: f.StartsAt, EndsAt: timeOrNil(f.EndsAt), EndedBy: f.EndedBy, Active: f.ActiveAt(now),
	}
}
