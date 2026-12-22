package tofuhttp

import (
	"net/http"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// ForceUnlockAsAllowed runs the force-unlock of ws as if each check of the route
// before it allowed the caller.
func ForceUnlockAsAllowed(
	h *Handler,
	w http.ResponseWriter,
	r *http.Request,
	p identity.Principal,
	obj identity.Object,
	ws workspace.Workspace,
) {
	h.releaseForced(w, r, call{principal: p, ref: ws.Ref, request: r}, writeTarget{obj: obj, ws: ws}, ws.Lock)
}
