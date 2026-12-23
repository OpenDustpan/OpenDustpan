package tofuhttp

import (
	"net/http"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// ForceUnlockAsAllowed runs the force-unlock of target as if each check of the route
// before it allowed the caller.
func ForceUnlockAsAllowed(h *Handler, w http.ResponseWriter, r *http.Request, p identity.Principal, target Target) {
	h.releaseForced(w, r, call{principal: p, ref: target.Workspace.Ref, request: r},
		&writeTarget{obj: target.Object, ws: target.Workspace}, target.Workspace.Lock)
}

// Target is the unit of ForceUnlockAsAllowed.
type Target struct {
	Object    identity.Object
	Workspace workspace.Workspace
}
