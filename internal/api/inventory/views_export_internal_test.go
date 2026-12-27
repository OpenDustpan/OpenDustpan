package inventory

import (
	"net/http"

	"opendustpan.org/opendustpan/pkg/identity"
)

// ViewCallerError returns the refusal of p as the owner of a view, as if each check
// of the route before it allowed the caller.
func ViewCallerError(h *Handler, r *http.Request, p identity.Principal, obj identity.Object) error {
	_, err := h.viewCaller(r, p, obj, identity.ActionViewRead)

	return err
}
