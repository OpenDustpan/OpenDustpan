package inventory

import (
	"net/http"

	"opendustpan.org/opendustpan/internal/api/route"
	"opendustpan.org/opendustpan/internal/changeholdsvc"
)

// DeletedHoldForTest attaches only the two private steps to a test mux.
func (h *Handler) DeletedHoldForTest(
	service *changeholdsvc.DeletedService,
) http.Handler {
	m := http.NewServeMux()
	write := HoldReleaseErrors(h.logger).Write
	m.HandleFunc("GET "+holdPath, route.Enforce(h.kit(), write, h.deletedHoldPreviewSteps(service)))
	m.HandleFunc("POST "+holdPath+"/release", route.Enforce(h.kit(), write, h.deletedHoldReleaseSteps(service)))
	return m
}
