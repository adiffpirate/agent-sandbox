package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"testing"

	"github.com/adiffpirate/agent-sandbox/internal/config"
	"github.com/adiffpirate/agent-sandbox/internal/jobs"
	"github.com/adiffpirate/agent-sandbox/internal/webservices"
)

// wantWebServiceAbsentSentence pins the operator-facing gate message
// verbatim (em dash included): it is part of the API contract, so the
// test carries its own copy instead of borrowing the handler's constant
// (the wantDockerAbsentSentence pattern).
const wantWebServiceAbsentSentence = "this server has no Docker daemon running — web browse needs it."

type webServiceRow struct {
	Name  string `json:"name"`
	State string `json:"state"`
	Image string `json:"image"`
}

type webServiceResponse struct {
	Available bool            `json:"available"`
	Services  []webServiceRow `json:"services"`
	Error     string          `json:"error"`
}

// fakeWebServiceManager is the docker-free stand-in for the daemon-wide
// webservices.Manager threaded through Deps. Unlike web_stop_routes_test.go's
// fakeWebManager (the boot seam) it also answers Status, so it satisfies the
// status route's seam too without ever exec-ing docker.
type fakeWebServiceManager struct {
	statusRows []webservices.Service
	statusErr  error
}

func (f *fakeWebServiceManager) Ensure(context.Context) error { return nil }
func (f *fakeWebServiceManager) Stop(context.Context) error   { return nil }

func (f *fakeWebServiceManager) Ports() webservices.Ports {
	return webservices.Ports{Searxng: 8888, Tor: 9050, Reader: 8081}
}

func (f *fakeWebServiceManager) Status(_ context.Context) ([]webservices.Service, error) {
	return f.statusRows, f.statusErr
}

// getWebService answers GET /api/server/web-service and pins its status:
// the route is a status report, so 200 carries every verdict.
func getWebService(t *testing.T, h http.Handler) webServiceResponse {
	t.Helper()
	rec := serverRequest(t, h, http.MethodGet, "/api/server/web-service", nil)
	responseCode(t, rec, http.StatusOK)
	var got webServiceResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("web-service body %q is not JSON: %v", rec.Body, err)
	}
	return got
}

// TestServerWebServiceRoute pins GET /api/server/web-service in both
// verdicts and every state between: no web manager on this daemon at all,
// a manager whose docker ps fails (no daemon — the honest Status error),
// and a manager that answers with the three pinned rows. Availability and
// the sentence travel inside the body, never as an error status.
func TestServerWebServiceRoute(t *testing.T) {
	// 1. No web manager threaded into this daemon at all.
	h := NewHandler(Deps{
		Cfg:      &config.ServerConfig{},
		StateDir: t.TempDir(),
		Jobs:     jobs.NewManager(),
	})
	got := getWebService(t, h)
	if got.Available || got.Error != wantWebServiceAbsentSentence || got.Services != nil {
		t.Errorf("no-manager verdict = %+v, want available:false with exactly the sentence and no services", got)
	}

	// 2. Manager present, but its docker ps fails: the daemon verdict is
	// the same honest sentence.
	svc, h2, _, _ := newTestService(t)
	svc.web = &fakeWebServiceManager{statusErr: errors.New("web pipe status: docker: Cannot connect to the Docker daemon at unix:///var/run/docker.sock")}
	got = getWebService(t, h2)
	if got.Available || got.Error != wantWebServiceAbsentSentence || got.Services != nil {
		t.Errorf("failed-status verdict = %+v, want available:false with exactly the sentence and no services", got)
	}

	// 3. The services-listed path: rows pass through with name/state/image
	// as the Manager reports them (absent containers included).
	fake := &fakeWebServiceManager{statusRows: []webservices.Service{
		{Name: webservices.SearxngName, State: "running", Image: webservices.SearxngImage},
		{Name: webservices.TorName, State: webservices.StateAbsent},
		{Name: webservices.ReaderName, State: "exited", Image: "asb/reader:" + webservices.WebImageTag},
	}}
	svc.web = fake
	got = getWebService(t, h2)
	if !got.Available || got.Error != "" {
		t.Fatalf("services verdict = %+v, want available:true with no error", got)
	}
	if len(got.Services) != 3 {
		t.Fatalf("services = %v, want the three pinned rows", got.Services)
	}
	want := []webServiceRow{
		{Name: webservices.SearxngName, State: "running", Image: webservices.SearxngImage},
		{Name: webservices.TorName, State: webservices.StateAbsent, Image: ""},
		{Name: webservices.ReaderName, State: "exited", Image: "asb/reader:" + webservices.WebImageTag},
	}
	for i, w := range want {
		if got.Services[i] != w {
			t.Errorf("services[%d] = %+v, want %+v", i, got.Services[i], w)
		}
	}
}
