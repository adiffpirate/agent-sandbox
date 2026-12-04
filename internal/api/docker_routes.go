package api

import (
	"context"
	"net/http"

	"github.com/adiffpirate/agent-sandbox/internal/hostdocker"
	"github.com/adiffpirate/agent-sandbox/internal/jobs"
)

// dockerAbsentSentence is the one gate message for a server with no Docker
// daemon. The catalog route reports it inside a 200 response, never as an
// error status: the web UI renders it to tell the operator the add-on needs
// a daemon. The exact wording is part of the API contract.
const dockerAbsentSentence = "this server has no Docker daemon running — the Docker add-on needs it."

// dockerImageDTO is the stable JSON shape of one catalog row; hostdocker.
// Image has no JSON tags, so it is mapped explicitly here (the prereqDTO
// pattern).
type dockerImageDTO struct {
	Name string `json:"name"`
	Size string `json:"size"`
}

// dockerImages handles GET /api/server/docker/images. Availability travels
// inside the body: {"available":true,"images":[...]} or
// {"available":false,"error":dockerAbsentSentence}, always with status 200.
// The availability verdict is Available() — `docker info -f json`, a
// daemon question — never a side effect of listing: an empty image store
// on a live daemon is available:true with zero rows. Catalog's own
// failure after that verdict means the daemon went away under us, and
// gets the same honest gate.
func (h *handler) dockerImages(w http.ResponseWriter, _ *http.Request) {
	unavailable := func() {
		writeJSON(w, http.StatusOK, map[string]any{
			"available": false,
			"error":     dockerAbsentSentence,
		})
	}
	if err := hostdocker.Available(); err != nil {
		unavailable()
		return
	}
	imgs, err := hostdocker.Catalog()
	if err != nil {
		unavailable()
		return
	}
	rows := make([]dockerImageDTO, 0, len(imgs))
	for _, img := range imgs {
		rows = append(rows, dockerImageDTO{Name: img.Name, Size: img.Size})
	}
	writeJSON(w, http.StatusOK, map[string]any{"available": true, "images": rows})
}

type dockerPullRequest struct {
	Image string `json:"image"`
}

// dockerPull handles POST /api/server/docker/pull. It mirrors the build
// route exactly: a valid name queues a server-wide job (empty sandboxID, so
// the Manager's global barrier refuses a second concurrent job with
// job_running/409) and answers 200 with the standard {"job":...} envelope.
// Availability is not gated here; with no daemon the job itself fails with
// the docker CLI's honest complaint in its log and error fields.
func (h *handler) dockerPull(w http.ResponseWriter, r *http.Request) {
	var body dockerPullRequest
	if err := decodeBody(r, &body); err != nil {
		WriteError(w, http.StatusBadRequest, "bad_request", "Invalid JSON body: "+err.Error())
		return
	}
	if err := hostdocker.ValidImageName(body.Image); err != nil {
		WriteError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	image := body.Image
	j := queueJob(w, h.srv.jobs, "pull", "", func(j *jobs.Job) error {
		j.AppendStep("Pulling " + image)
		return hostdocker.Pull(context.Background(), image, j.Log)
	})
	if j != nil {
		writeJSON(w, http.StatusOK, withJob(j))
	}
}
