package inventory

import (
	"fmt"
	"net/http"

	"opendustpan.org/opendustpan/internal/api/apidesc"
	"opendustpan.org/opendustpan/internal/api/route"
	"opendustpan.org/opendustpan/internal/changeholdsvc"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
)

const holdPath = namespacePath + "/units/{unit_id}/change-hold"

// HoldAPI keeps the routes separate from the default inventory mux. Their
// typed target includes the namespace ID and fence from the live unit lookup.
type HoldAPI struct {
	mux    *route.Mux
	rows   []apidesc.Row
	labels map[string]apidesc.Label
}

// HoldAPI builds the paired preview and release routes without changing h.
func (h *Handler) HoldAPI(
	store changeholdsvc.PreviewStore,
	log audit.Store,
	service HoldReleaseService,
) (*HoldAPI, error) {
	if store == nil || log == nil || service == nil {
		return nil, fmt.Errorf("%w: change holds", ErrMissingDependency)
	}
	api := &HoldAPI{mux: route.NewMux(), rows: nil, labels: make(map[string]apidesc.Label)}
	register := func(method, path string, steps route.Steps[holdTarget], label apidesc.Label) {
		pattern := apidesc.Pattern(method, path)
		api.mux.HandleFunc(pattern, route.Enforce(h.kit(), HoldReleaseErrors(h.logger).Write, steps))
		api.rows = append(api.rows, holdRow(method, path, steps))
		api.labels[pattern] = label.On(apidesc.KindUnit)
	}
	register(http.MethodGet, holdPath, h.holdPreviewSteps(store, log),
		apidesc.Name("previewUnitChangeHolds", tagUnits).WithBodies(apidesc.NoBody,
			apidesc.Typed[releasePreview]("UnitChangeHoldPreview", apidesc.Named[previewOpening]("ChangeHoldOpening"))))
	register(http.MethodPost, holdPath+"/release", h.holdReleaseSteps(service),
		apidesc.Name("releaseUnitChangeHolds", tagUnits).WithStatus(http.StatusNoContent).
			WithBodies(apidesc.Typed[holdReleaseBody]("ReleaseUnitChangeHoldsRequest"), apidesc.NoBody))
	return api, nil
}

func holdRow(method, path string, steps route.Steps[holdTarget]) apidesc.Row {
	row := apidesc.Row{
		Method:           method,
		Path:             path,
		Actions:          nil,
		NamespaceActions: nil,
		Public:           steps.Scope == route.ScopePublic,
		IdempotencyKey:   false,
	}
	for _, a := range steps.Actions {
		row.Actions = append(row.Actions, string(a))
		if a == identity.ActionNamespaceRead {
			row.NamespaceActions = append(row.NamespaceActions, string(a))
		}
	}
	return row
}

// ServeHTTP serves only the two registered change hold patterns.
func (a *HoldAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) { a.mux.ServeHTTP(w, r) }

// RegisteredPatterns returns the paths in the format used by the v1 mux.
func (a *HoldAPI) RegisteredPatterns() []string { return a.mux.Patterns() }

// Operations describes the private route table independently of the default inventory.
func (a *HoldAPI) Operations() []apidesc.Operation { return apidesc.Collect(a.rows, a.labels) }
