package server

import (
	"net/http"

	"opendustpan.org/opendustpan/internal/api/apidesc"
	"opendustpan.org/opendustpan/internal/gatepack"
	"opendustpan.org/opendustpan/pkg/identity"
)

// A separate path keeps every gate ID available under /gates/{id}.
const gatePacksPath = gateNamespaceBase + "/gate-packs"

type gatePackBody struct {
	ID        string `json:"id"`
	Version   int    `json:"version"`
	Framework string `json:"framework"`
}

type gatePackListBody struct {
	Packs []gatePackBody `json:"packs"`
}

func (h *Handler) gatePackRoute() Route {
	return authorizedRoute(
		http.MethodGet,
		gatePacksPath,
		[]identity.Action{identity.ActionNamespaceReadGates},
		resolveNamespacePath,
		h.listGatePacks,
	)
}

func gatePackLabel() apidesc.Label {
	return apidesc.Name("listGatePacks", tagGates).On(apidesc.KindNamespace).WithBodies(apidesc.NoBody,
		apidesc.Typed[gatePackListBody]("ListGatePacksResponse", apidesc.Named[gatePackBody]("GatePack")))
}

func (h *Handler) listGatePacks(w http.ResponseWriter, r *http.Request, _ identity.Principal, _ identity.Object) {
	packs, err := gatepack.List()
	if err != nil {
		h.writeError(r.Context(), w, err)
		return
	}
	out := gatePackListBody{Packs: make([]gatePackBody, 0, len(packs))}
	for i := range packs {
		p := &packs[i]
		out.Packs = append(out.Packs, gatePackBody{ID: p.ID, Version: p.Version, Framework: p.Framework})
	}
	h.writeJSON(r.Context(), w, http.StatusOK, out)
}
