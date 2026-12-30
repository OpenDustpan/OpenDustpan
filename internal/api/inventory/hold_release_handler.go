package inventory

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"opendustpan.org/opendustpan/internal/api/holdcaller"
	"opendustpan.org/opendustpan/internal/api/idempotent"
	"opendustpan.org/opendustpan/internal/api/refusal"
	"opendustpan.org/opendustpan/internal/api/route"
	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/requestfacts"
	"opendustpan.org/opendustpan/internal/sessionauth"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
	coreinventory "opendustpan.org/opendustpan/pkg/inventory"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// HoldReleaseService checks the person and the permission again. It records
// its own refusals and returns nil only after the release commits.
type HoldReleaseService interface {
	Release(ctx context.Context, in *changehold.Release) error
}

// holdTarget keeps the fence of the lookup. When the unit is missing, obj
// names only the scope where the authorization step records the refusal.
type holdTarget struct {
	obj   identity.Object
	fence namespace.Fence
	owner namespace.ID
	// Non-nil even on a deleted lookup miss. Never retry a selector as live.
	deletedAt *time.Time
}

// HoldReleaseHandler builds the POST handler for a namespace and unit_id.
// It registers no route.
func (h *Handler) HoldReleaseHandler(service HoldReleaseService) http.HandlerFunc {
	return route.Enforce(h.kit(), HoldReleaseErrors(h.logger).Write, h.holdReleaseSteps(service))
}

func (h *Handler) holdReleaseSteps(service HoldReleaseService) route.Steps[holdTarget] {
	writer := HoldReleaseErrors(h.logger)
	return route.Steps[holdTarget]{
		Scope: route.ScopeAuthorized,
		Actions: []identity.Action{
			identity.ActionNamespaceRead,
			identity.ActionUnitRead,
			identity.ActionUnitWriteForced,
		},
		Resolve:   h.resolveHoldRelease,
		Authorize: h.authorizeHoldRelease,
		Serve: func(w http.ResponseWriter, r *http.Request, p identity.Principal, target holdTarget) {
			if service == nil {
				writer.Write(r.Context(), w, ErrMissingDependency)
				return
			}
			// Capture only the bytes read by the bounded decoder. A keyed
			// replay still has to pass validation and the current state gates.
			var body bytes.Buffer
			if idempotent.Present(r) && r.Body != nil {
				r.Body = io.NopCloser(io.TeeReader(r.Body, &body))
			}
			req, err := DecodeHoldRelease(w, r)
			if err != nil {
				// Use the response code as the limiter key so an oversized
				// request cannot suppress a malformed-body denial.
				failure, _ := classifyHoldRelease(err)
				h.recordHoldRefusal(r, p, target.obj, failure.Code, "invalid change hold release request")
				writer.Write(r.Context(), w, err)
				return
			}
			// Both the workspace fence and Pulumi cancellation are forced
			// unlocks. They must pass the same state gates as the tool APIs.
			check := stateCheck{action: identity.ActionUnitWriteForced, op: gate.OperationUnlock}
			if !h.guardStateWrite(w, r, p, target.obj, check) {
				return
			}
			var in changehold.Release
			in.Unit, in.Fence, in.Principal, in.Request = target.obj, target.fence, p, req
			facts := requestfacts.Read(r, sessionauth.AuditChannel(r, channelHeader))
			in.By.SourceIP, in.By.UserAgent = facts.SourceIP(), facts.UserAgent()
			in.By.RequestID, in.By.Channel = facts.RequestID(), facts.Channel()
			serve := func(w http.ResponseWriter, r *http.Request) {
				if err := service.Release(r.Context(), &in); err != nil {
					writer.Write(r.Context(), w, err)
					return
				}
				w.WriteHeader(http.StatusNoContent)
			}
			if !idempotent.Present(r) {
				serve(w, r)
				return
			}
			r.Body = io.NopCloser(&body)
			h.keyedHoldRelease(w, r, target, p, serve)
		},
	}
}

func (h *Handler) resolveHoldRelease(_ http.ResponseWriter, r *http.Request) (holdTarget, error) {
	var target holdTarget
	target.obj = identity.ServerObject()
	name, err := namespace.ParseName(r.PathValue("namespace"))
	if errors.Is(err, namespace.ErrInvalidName) {
		return target, nil
	}
	if err != nil {
		return target, fmt.Errorf("parse release namespace: %w", err)
	}

	ns, err := h.namespaces.Get(r.Context(), name)
	if errors.Is(err, namespace.ErrNotFound) {
		return target, nil
	}
	if err != nil {
		return target, fmt.Errorf("read change hold namespace: %w", err)
	}
	if ns.Name != name {
		return target, nil
	}

	target.obj = identity.NamespaceObject(name)
	target.owner = ns.ID
	id := r.PathValue("unit_id")
	unit, err := h.liveUnitByID(r.Context(), id)
	if errors.Is(err, coreinventory.ErrUnitNotFound) {
		return target, nil
	}
	if err != nil {
		return target, err
	}
	if unit.Namespace() != name {
		return target, nil
	}

	// liveUnitByID compared the ID from the store with this path value.
	target.obj = unit.WithUnitID(id)
	target.fence = ns.Fence()

	return target, nil
}

func (h *Handler) authorizeHoldRelease(r *http.Request, p identity.Principal, target holdTarget) error {
	if err := h.authorizeHoldActor(r, p, target); err != nil {
		return err
	}
	// A selector for a different inventory snapshot must never fall
	// through to the live unit, even if its stable ID matches.
	if q := queryOf(r); q.Err() != nil || len(q.Except()) != 0 {
		h.recordHoldRefusal(r, p, target.obj, errcode.RequestInvalidQuery, "unexpected change hold selector")
		return errInvalidQuery
	}
	return nil
}

func (h *Handler) authorizeHoldActor(r *http.Request, p identity.Principal, target holdTarget) error {
	if !target.obj.IsUnit() {
		h.recordHoldRefusal(r, p, target.obj, errcode.LockTargetNotFound, "change hold target not found")
		return coreinventory.ErrUnitNotFound
	}

	err := h.kit().AuthorizeObject(r.Context(), r, p, target.obj, route.Checks{
		Namespace: identity.NamespaceObject(target.fence.Namespace),
		Reads:     []identity.Action{identity.ActionUnitRead},
		Actions: []identity.Action{
			identity.ActionUnitWriteForced,
		},
		NotFound:      coreinventory.ErrUnitNotFound,
		RequireAction: true,
	})
	if err != nil {
		return err
	}

	var by audit.Entry
	by.Channel = sessionauth.AuditChannel(r, channelHeader)
	if !holdcaller.Person(r, p, &by) {
		h.recordHoldRefusal(r, p, target.obj, errcode.AccessDenied, "only a person can release a change hold")
		return identity.ErrDenied
	}

	return nil
}

func (h *Handler) recordHoldRefusal(r *http.Request, p identity.Principal, obj identity.Object, code, reason string) {
	h.guard.RecordKeyed(r.Context(), r, p, refusal.Denial{
		Action: identity.ActionUnitWriteForced, Object: obj, Reason: reason, ReasonWithin: nil, Window: 0,
	}, refusal.KeyHint{Code: code, ByClient: false})
}

// keyedHoldRelease binds the answer to the namespace incarnation and unit.
// The middleware also fingerprints the deletedAt selector and exact body.
func (h *Handler) keyedHoldRelease(
	w http.ResponseWriter,
	r *http.Request,
	t holdTarget,
	p identity.Principal,
	serve http.HandlerFunc,
) {
	if h.keys == nil {
		h.writeError(r.Context(), w, errIdempotencyKeyOff)
		return
	}
	id := string(t.owner) + "/" + t.obj.UnitID()
	err := h.keys.HandleObject(w, r, id, idempotent.Call{
		Principal: p.Subject, Build: noContentAnswer, Serve: serve, SecretAnswer: nil, Required: false,
	})
	if err != nil {
		h.writeError(r.Context(), w, err)
	}
}
