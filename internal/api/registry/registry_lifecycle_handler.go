package registry

import (
	"net/http"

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
		if err := h.service.ChangeState(ctx, callerOf(r, p), move, body.Reason); err != nil {
			h.writeError(ctx, w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}
