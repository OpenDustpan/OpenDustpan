package registry

import (
	"errors"
	"net/http"

	"opendustpan.org/opendustpan/internal/api/refusal"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/registry"
)

type moveBody struct {
	Reason string `json:"reason"`
}

func versionAddress(r *http.Request, obj identity.Object) registry.Address {
	return registry.Address{
		Namespace: obj.Namespace(),
		Kind:      registry.Kind(r.PathValue("kind")),
		Name:      r.PathValue("name"),
		System:    queryOf(r).Get("system"),
	}
}

func (h *Handler) moveVersion(to registry.State) RouteHandler {
	return func(w http.ResponseWriter, r *http.Request, p identity.Principal, obj identity.Object) {
		ctx := r.Context()
		var body moveBody
		if err := readBody(w, r, &body); err != nil {
			h.writeError(ctx, w, err)
			return
		}
		move := registry.Move{Address: versionAddress(r, obj), Version: r.PathValue("version"), Target: to}
		// Defense in depth: the service and the store refuse a target that the
		// kind does not allow, for example a yank of a provider. This check stays
		// so that the refusal and its audit entry happen at the boundary, before
		// any store read. It does not rely on the service or on the store.
		// Other errors of CheckTarget (an unknown kind) go on to the service,
		// which refuses them with its own entry.
		if err := move.CheckTarget(); errors.Is(err, registry.ErrYankUnsupported) {
			h.guard.Record(ctx, r, p, refusal.Denial{
				Action: identity.ActionRegistryManage, Object: obj, Reason: handlerYankReason,
				ReasonWithin: nil, Window: 0,
			})
			h.writeError(ctx, w, err)
			return
		}
		if err := h.service.ChangeState(ctx, callerOf(r, p), move, body.Reason); err != nil {
			h.writeError(ctx, w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

// handlerYankReason is the reason of the entry of a yank that the handler
// refuses. It differs from the reason of the service, so the audit log shows
// which layer refused the request.
const handlerYankReason = "yank refused at the API boundary: a provider or a module has no yank"
