package server

import (
	"errors"
	"fmt"
	"io"
	"net/http"

	"opendustpan.org/opendustpan/internal/api/apidesc"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/gatepack"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/idempotency"
	"opendustpan.org/opendustpan/pkg/identity"
)

// A separate path keeps every gate ID available under /gates/{id}.
const (
	gatePacksPath       = gateNamespaceBase + "/gate-packs"
	gatePackInstallPath = gatePacksPath + "/{id}/install"
)

type gatePackBody struct {
	ID        string `json:"id"`
	Version   int    `json:"version"`
	Framework string `json:"framework"`
}

type gatePackListBody struct {
	Packs []gatePackBody `json:"packs"`
}

// gatePackInstallBody is the answer of an install: the pack and the gate that
// the namespace now holds.
type gatePackInstallBody struct {
	Pack gatePackBody `json:"pack"`
	Gate gateBody     `json:"gate"`
}

// errNoGatePack answers an install of a pack that the server does not ship.
var errNoGatePack = &codedError{
	status: http.StatusNotFound, code: errcode.GateNotFound, args: nil,
	message: "no such starter pack: list the packs with GET /api/dustpan/v1/namespaces/{namespace}/gate-packs",
}

// gatePackRoutes returns the list and the install of the starter packs. An
// install never asks for a fresh sign-in: it only adds a gate in evaluate mode,
// and such a gate refuses no change. The switch of that gate to enforce is a
// write of the gate, which asks for one while freshAuthEnabled is on.
func (h *Handler) gatePackRoutes() []Route {
	manage := identity.ActionNamespaceManageGates

	return []Route{
		authorizedRoute(http.MethodGet, gatePacksPath, []identity.Action{identity.ActionNamespaceReadGates},
			resolveNamespacePath, h.listGatePacks),
		authorizedRoute(http.MethodPost, gatePackInstallPath, []identity.Action{manage},
			resolveNamespacePath, h.auditGateRefusal(manage, h.installGatePack)),
	}
}

func gatePackLabel() apidesc.Label {
	return apidesc.Name("listGatePacks", tagGates).On(apidesc.KindNamespace).WithBodies(apidesc.NoBody,
		apidesc.Typed[gatePackListBody]("ListGatePacksResponse", apidesc.Named[gatePackBody]("GatePack")))
}

func gatePackInstallLabel() apidesc.Label {
	return apidesc.Name("installGatePack", tagGates).
		On(apidesc.KindNamespace).
		WithStatus(http.StatusCreated).
		WithETag().
		WithKey().
		WithBodies(apidesc.NoBody, apidesc.Typed[gatePackInstallBody]("InstallGatePackResponse",
			apidesc.Named[gatePackBody]("GatePack"), apidesc.Named[gateBody]("Gate")))
}

// errPackBody reports a body of an install, which takes none.
var errPackBody = &codedError{
	status: http.StatusBadRequest, code: errcode.RequestBodyInvalid, args: nil,
	message: "the install takes no body: send the request again without one",
}

// packBodyOf returns the wire form of p.
func packBodyOf(p *gatepack.Pack) gatePackBody {
	return gatePackBody{ID: p.ID, Version: p.Version, Framework: p.Framework}
}

// packFindError returns the answer for the error err of gatepack.Find.
func packFindError(err error) error {
	if errors.Is(err, gatepack.ErrNotFound) {
		return errNoGatePack
	}
	return err
}

// installGatePack serves POST {namespace}/gate-packs/{id}/install. A pack has
// one gate, so one write installs it all or not at all. The write takes version
// 0, so the store refuses a gate ID that the namespace holds, also when two
// installs run at the same time.
func (h *Handler) installGatePack(
	w http.ResponseWriter, r *http.Request, p identity.Principal, obj identity.Object,
) {
	pack, err := gatepack.Find(r.PathValue("id"))
	if err != nil {
		h.writeError(r.Context(), w, packFindError(err))

		return
	}

	serveGateSet(h, w, r, p, gateSet[gate.Gate]{
		object: obj,
		put: func(_ http.ResponseWriter, r *http.Request) (gate.Gate, error) {
			return h.putPackGate(r, p, obj, pack)
		},
		answer: func(stored gate.Gate) (idempotency.Answer, error) {
			return jsonAnswer(http.StatusCreated, stored.Version,
				gatePackInstallBody{Pack: packBodyOf(&pack), Gate: gateOf(stored)}, "")
		},
		refuse: h.refuseGate,
	})
}

// putPackGate stores the gate of pack.
func (h *Handler) putPackGate(
	r *http.Request, p identity.Principal, obj identity.Object, pack gatepack.Pack,
) (gate.Gate, error) {
	ctx := r.Context()

	// The route takes no body. A body that it ignored could look like an
	// accepted mode.
	//
	// Defense in depth: a refusal of the caller after the body never matches
	// io.EOF. The exact comparison stays so that no error that wraps io.EOF
	// ends the body.
	if n, readErr := io.ReadFull(r.Body, make([]byte, 1)); n != 0 || readErr != io.EOF {
		return gate.Gate{}, errPackBody
	}

	g, err := pack.GateAt(gate.NamespaceScope(obj.Namespace()))
	if err != nil {
		return gate.Gate{}, err
	}

	entry := gateEntry(r, p, obj)
	// The entry of a console session holds the change sessionId, and PutGate
	// takes only the changes of held locks. A gate of a pack has none. The
	// entry then names the person and the channel, but not the session.
	entry.Changes = nil
	entry.Reason = fmt.Sprintf("installed from starter pack %s version %d", pack.ID, pack.Version)

	stored, err := h.gates.PutGate(ctx, g, 0, "", entry)
	if errors.Is(err, gate.ErrConflict) {
		err = &codedError{
			status: http.StatusConflict,
			code:   errcode.GateVersionConflict,
			args:   nil,
			message: fmt.Sprintf(
				"the namespace has a gate with the ID %s: read it before you delete it to install the pack",
				g.ID,
			),
		}
	}
	if err != nil {
		return gate.Gate{}, err
	}

	return stored, nil
}

func (h *Handler) listGatePacks(w http.ResponseWriter, r *http.Request, _ identity.Principal, _ identity.Object) {
	packs, err := gatepack.List()
	if err != nil {
		h.writeError(r.Context(), w, err)
		return
	}
	out := gatePackListBody{Packs: make([]gatePackBody, 0, len(packs))}
	for i := range packs {
		out.Packs = append(out.Packs, packBodyOf(&packs[i]))
	}
	h.writeJSON(r.Context(), w, http.StatusOK, out)
}
