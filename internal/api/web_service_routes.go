package api

import (
	"context"
	"net/http"

	"github.com/adiffpirate/agent-sandbox/internal/webservices"
)

// webServiceAbsentSentence is the one gate message for a server that cannot
// run the web pipe: the daemon has no web manager threaded in, or the
// manager's docker call failed — no CLI, no daemon, or one that went away
// under us. The status route reports it inside a 200 response, never as an
// error status: the web UI renders it to tell the operator the add-on needs
// a daemon. The exact wording is part of the API contract (it mirrors
// dockerAbsentSentence).
const webServiceAbsentSentence = "this server has no Docker daemon running — web browse needs it."

// webServiceDTO is the stable JSON shape of one status row; webservices.
// Service has no JSON tags, so it is mapped explicitly here (the
// prereqDTO pattern).
type webServiceDTO struct {
	Name  string `json:"name"`
	State string `json:"state"`
	Image string `json:"image"`
}

// webStatusReporter is the status slice of the daemon-wide web container
// manager. The service threads the boot/stop slice (orchestrator.WebServices)
// through sandboxService; Status lives on the concrete *webservices.Manager,
// and this narrow assertion reuses that ONE manager (ruling R8) instead of
// re-constructing one or dragging Status into the boot seam.
type webStatusReporter interface {
	Status(ctx context.Context) ([]webservices.Service, error)
}

// webService handles GET /api/server/web-service. Availability travels
// inside the body: {"available":true,"services":[...]} or
// {"available":false,"error":webServiceAbsentSentence}, always with status
// 200. The manager's Status call doubles as the availability probe, exactly
// like dockerImages lets Catalog's failure be the verdict.
func (h *handler) webService(w http.ResponseWriter, r *http.Request) {
	unavailable := func() {
		writeJSON(w, http.StatusOK, map[string]any{
			"available": false,
			"error":     webServiceAbsentSentence,
		})
	}
	status, ok := h.svc.web.(webStatusReporter)
	if !ok {
		// No manager threaded in (nil interface): this daemon cannot run
		// the pipe, and no docker call can change that.
		unavailable()
		return
	}
	services, err := status.Status(r.Context())
	if err != nil {
		unavailable()
		return
	}
	rows := make([]webServiceDTO, 0, len(services))
	for _, svc := range services {
		rows = append(rows, webServiceDTO{Name: svc.Name, State: svc.State, Image: svc.Image})
	}
	writeJSON(w, http.StatusOK, map[string]any{"available": true, "services": rows})
}
