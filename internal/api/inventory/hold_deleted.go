package inventory

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"opendustpan.org/opendustpan/internal/api/apidesc"
	"opendustpan.org/opendustpan/internal/api/route"
	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/internal/changeholdsvc"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/internal/requestfacts"
	"opendustpan.org/opendustpan/internal/sessionauth"
	"opendustpan.org/opendustpan/pkg/identity"
	coreinventory "opendustpan.org/opendustpan/pkg/inventory"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/stack"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// These steps are deliberately not registered. ADR 474 has one release path.
// Only an explicit deletion timestamp can select this branch of that path.
type deletedHoldTarget struct {
	holdTarget

	at time.Time
}

func (h *Handler) resolveDeletedHold(_ http.ResponseWriter, r *http.Request) (deletedHoldTarget, error) {
	var target deletedHoldTarget
	target.obj = identity.ServerObject()
	name, err := namespace.ParseName(r.PathValue("namespace"))
	if errors.Is(err, namespace.ErrInvalidName) {
		return target, nil
	}
	if err != nil {
		return target, fmt.Errorf("parse deleted hold namespace: %w", err)
	}

	at, ok := deletionSelector(r)
	id := r.PathValue("unit_id")
	if !ok || !ident.Valid(id, maxUnitIDLength) {
		return target, nil
	}
	ns, err := h.namespaces.Get(r.Context(), name)
	if errors.Is(err, namespace.ErrNotFound) {
		return target, nil
	}
	if err != nil {
		return target, fmt.Errorf("read deleted hold namespace: %w", err)
	}
	if !validDeletedNamespace(&ns, name) {
		return target, nil
	}
	target.obj = identity.NamespaceObject(name)
	obj, err := h.deletedHoldObject(r.Context(), name, id, at)
	if errors.Is(err, coreinventory.ErrUnitNotFound) {
		return target, nil
	}
	if err != nil {
		return target, err
	}
	target.obj, target.owner, target.fence, target.at = obj, ns.ID, ns.Fence(), at
	return target, nil
}

func validDeletedNamespace(ns *namespace.Namespace, name namespace.Name) bool {
	_, err := namespace.ParseID(ns.ID.String())
	return err == nil && ns.Name == name && ns.FailoverVersion > 0
}

func deletionSelector(r *http.Request) (time.Time, bool) {
	param := apidesc.StringParam("deletedAt", "The exact UTC deletion time from deleted inventory.").Require()
	labels := map[string]apidesc.Label{
		apidesc.Pattern(http.MethodGet, holdPath): apidesc.Name("previewUnitChangeHolds", tagUnits).
			WithQuery(param),
		apidesc.Pattern(http.MethodPost, holdPath+"/release"): apidesc.Name("releaseUnitChangeHolds", tagUnits).
			WithQuery(param),
	}
	if _, ok := labels[r.Pattern]; !ok {
		return time.Time{}, false
	}
	values := apidesc.QueryOf(r, labels)
	if values.Err() != nil || len(values.Undeclared()) != 0 || len(values.All("deletedAt")) != 1 {
		return time.Time{}, false
	}
	stamp := values.Get("deletedAt")
	at, err := time.Parse(time.RFC3339Nano, stamp)
	return at, err == nil && !at.IsZero() && formatTime(at) == stamp && at.Equal(time.UnixMilli(at.UnixMilli()))
}

func (h *Handler) deletedHoldObject(
	ctx context.Context,
	ns namespace.Name,
	id string,
	at time.Time,
) (identity.Object, error) {
	var zero identity.Object
	tool := deletedUnitTool(id)
	if tool == "" {
		return zero, coreinventory.ErrUnitNotFound
	}
	entry, err := h.deleted.GetDeletedUnit(ctx, ns, tool, id)
	if errors.Is(err, coreinventory.ErrNotFound) {
		return zero, coreinventory.ErrUnitNotFound
	}
	if err != nil {
		return zero, fmt.Errorf("read deleted hold unit: %w", err)
	}
	if entry.Namespace != ns || entry.Tool != tool || entry.UnitID != id || !entry.DeletedAt.Equal(at) {
		return zero, coreinventory.ErrUnitNotFound
	}
	obj, err := deletedObject(entry)
	if err != nil {
		return zero, coreinventory.ErrUnitNotFound
	}
	// A live inventory row for this ID makes the tombstone ambiguous.
	_, err = h.units.GetUnit(ctx, id)
	if err == nil {
		return zero, coreinventory.ErrUnitNotFound
	}
	if !errors.Is(err, coreinventory.ErrUnitNotFound) {
		return zero, fmt.Errorf("check deleted hold identity: %w", err)
	}
	return obj, nil
}

type deletedHoldCommit func(ctx context.Context, in *changehold.Release) error

func (c deletedHoldCommit) Release(ctx context.Context, in *changehold.Release) error {
	return c(ctx, in)
}

func (h *Handler) deletedHoldReleaseSteps(s *changeholdsvc.DeletedService) route.Steps[deletedHoldTarget] {
	return route.Steps[deletedHoldTarget]{
		Scope: route.ScopeAuthorized,
		Actions: []identity.Action{
			identity.ActionNamespaceRead,
			identity.ActionUnitRead,
			identity.ActionUnitWriteForced,
		},
		Resolve: h.resolveDeletedHold,
		Authorize: func(r *http.Request, p identity.Principal, t deletedHoldTarget) error {
			return h.authorizeDeletedActor(r, p, t)
		},
		Serve: func(w http.ResponseWriter, r *http.Request, p identity.Principal, t deletedHoldTarget) {
			// Reuse strict body decoding, gate, refusal audit and request metadata.
			commit := deletedHoldCommit(func(ctx context.Context, in *changehold.Release) error {
				err := s.ReleaseAt(ctx, t.owner, t.at, in)
				if errors.Is(err, namespace.ErrNotFound) || errors.Is(err, namespace.ErrFenced) {
					h.recordHoldRefusal(
						r,
						p,
						identity.ServerObject(),
						errcode.LockTargetNotFound,
						"change hold target not found",
					)
					return coreinventory.ErrUnitNotFound
				}
				return err
			})
			h.holdReleaseSteps(commit).Serve(w, r, p, t.holdTarget)
		},
	}
}

func (h *Handler) deletedHoldPreviewSteps(s *changeholdsvc.DeletedService) route.Steps[deletedHoldTarget] {
	return route.Steps[deletedHoldTarget]{
		Scope: route.ScopeAuthorized,
		Actions: []identity.Action{
			identity.ActionNamespaceRead,
			identity.ActionUnitRead,
			identity.ActionUnitWriteForced,
			identity.ActionJobRead,
		},
		Resolve: h.resolveDeletedHold,
		Authorize: func(r *http.Request, p identity.Principal, t deletedHoldTarget) error {
			if err := h.authorizeDeletedActor(r, p, t); err != nil {
				return err
			}
			return h.authorizeHoldJobs(r, p, t.holdTarget)
		},
		Serve: func(w http.ResponseWriter, r *http.Request, p identity.Principal, t deletedHoldTarget) {
			var in changehold.Release
			in.Unit, in.Fence, in.Principal = t.obj, t.fence, p
			facts := requestfacts.Read(r, sessionauth.AuditChannel(r, channelHeader))
			in.By.SourceIP, in.By.UserAgent = facts.SourceIP(), facts.UserAgent()
			in.By.RequestID, in.By.Channel = facts.RequestID(), facts.Channel()
			rows, err := s.Preview(r.Context(), t.owner, t.at, &in)
			if err != nil {
				if releaseTargetMissing(err) {
					h.recordHoldRefusal(
						r,
						p,
						identity.ServerObject(),
						errcode.LockTargetNotFound,
						"change hold target not found",
					)
				}
				HoldReleaseErrors(h.logger).Write(r.Context(), w, err)
				return
			}
			h.writeHoldPreview(w, r, &in, rows)
		},
	}
}

func deletedUnitTool(id string) string {
	switch {
	case strings.HasPrefix(id, "ws-") && len(id) > len("ws-"):
		return workspace.InventoryTool
	case strings.HasPrefix(id, "stk-") && len(id) > len("stk-"):
		return stack.InventoryTool
	default:
		return ""
	}
}

func (h *Handler) authorizeDeletedActor(r *http.Request, p identity.Principal, t deletedHoldTarget) error {
	if err := h.authorizeHoldActor(r, p, t.holdTarget); err != nil {
		return err
	}
	if workspace.JobFrom(r.Context()) != "" || stack.JobFrom(r.Context()) != "" {
		h.recordHoldRefusal(r, p, t.obj, errcode.AccessDenied, "only a person can release a change hold")
		return identity.ErrDenied
	}
	return nil
}
