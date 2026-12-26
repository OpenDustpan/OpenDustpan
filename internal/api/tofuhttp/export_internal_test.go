package tofuhttp

import (
	"context"
	"net/http"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// ForceUnlockAsAllowed runs the force-unlock of target as if each check of the route
// before it allowed the caller.
func ForceUnlockAsAllowed(h *Handler, w http.ResponseWriter, r *http.Request, p identity.Principal, target *Target) {
	h.releaseForced(w, r, call{principal: p, ref: target.Workspace.Ref, request: r},
		&forcedRelease{obj: target.Object, ws: target.Workspace, expect: target.Workspace.Lock})
}

// CreateAsAllowed makes the workspace ref with an empty placement, as if the guard and
// the placer allowed the caller.
func CreateAsAllowed(ctx context.Context, h *Handler, p identity.Principal, ref workspace.Ref) error {
	var (
		c         call
		placement workspace.Placement
	)

	c.principal, c.ref = p, ref
	_, err := h.createPlaced(ctx, &c, placement)

	return err
}

// Target is the unit of ForceUnlockAsAllowed.
type Target struct {
	Object    identity.Object
	Workspace workspace.Workspace
}
