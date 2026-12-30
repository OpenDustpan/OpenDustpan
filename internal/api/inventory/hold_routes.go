package inventory

import (
	"fmt"
	"net/http"

	"opendustpan.org/opendustpan/internal/api/route"
	"opendustpan.org/opendustpan/internal/changeholdsvc"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
)

const holdPath = namespacePath + "/units/{unit_id}/change-hold"

// HoldAPI adds the paired live routes at construction, before serving traffic.
// Keep the full resolved target through authorization and release so the
// namespace and fence come from the same lookup.
func (h *Handler) HoldAPI(
	store changeholdsvc.PreviewStore,
	log audit.Store,
	service HoldReleaseService,
) (*Handler, error) {
	if store == nil || log == nil || service == nil {
		return nil, fmt.Errorf("%w: change holds", ErrMissingDependency)
	}
	h.registerHold(http.MethodGet, holdPath, h.holdPreviewSteps(store, log))
	h.registerHold(http.MethodPost, holdPath+"/release", h.holdReleaseSteps(service))
	return h, nil
}

func (h *Handler) registerHold(method, path string, steps route.Steps[holdTarget]) {
	var declaration Route
	declaration.Method, declaration.Path, declaration.Scope = method, path, steps.Scope
	for _, action := range steps.Actions {
		if action == identity.ActionNamespaceRead {
			declaration.NamespaceActions = append(declaration.NamespaceActions, action)
		} else {
			declaration.Actions = append(declaration.Actions, action)
		}
	}
	h.mux.HandleFunc(declaration.Pattern(), route.Enforce(h.kit(), HoldReleaseErrors(h.logger).Write, steps))
	h.routes = append(h.routes, declaration)
}
