package e2e

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os/exec"
	"strings"
	"testing"
	"time"

	asbnet "github.com/adiffpirate/agent-sandbox/internal/net"
)

// waitHTTPStatus polls url until it answers 200, or fails the test.
func waitHTTPStatus(t *testing.T, url string, limit time.Duration) {
	t.Helper()
	deadline := time.Now().Add(limit)
	var last string
	for time.Now().Before(deadline) {
		c := &http.Client{Timeout: 5 * time.Second}
		resp, err := c.Get(url) //nolint:gosec // local harness URL
		if err == nil {
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
			resp.Body.Close()
			if resp.StatusCode == 200 {
				return
			}
			last = resp.Status
		} else {
			last = err.Error()
		}
		time.Sleep(500 * time.Millisecond)
	}
	t.Fatalf("%s never answered 200 (last: %s)", url, last)
}

// pollHTTP polls url until it answers 200, returning the last error instead
// of failing the test (the caller decides what to do with the failure).
func pollHTTP(url string, limit time.Duration) error {
	deadline := time.Now().Add(limit)
	var last error
	for time.Now().Before(deadline) {
		c := &http.Client{Timeout: 5 * time.Second}
		resp, err := c.Get(url) //nolint:gosec // local harness URL
		if err == nil {
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
			resp.Body.Close()
			if resp.StatusCode == 200 {
				return nil
			}
			last = fmt.Errorf("%s: %s", url, resp.Status)
		} else {
			last = err
		}
		time.Sleep(500 * time.Millisecond)
	}
	return last
}

// mustOutput runs cmd and returns its stdout (diagnostics only: the error
// would be a missing tool, and a diagnostic that fails is not worth a fatal).
func mustOutput(cmd *exec.Cmd) []byte {
	out, _ := cmd.Output() //nolint:gosec // diagnostic probes on the test host
	return out
}

// grepLines keeps the lines of s containing needle.
func grepLines(s, needle string) string {
	var out []string
	for _, line := range strings.Split(s, "\n") {
		if strings.Contains(line, needle) {
			out = append(out, line)
		}
	}
	return strings.Join(out, "\n")
}

// waitDialFail polls url until every dial fails, and reports whether it ever
// did within the limit.
func waitDialFail(url string, limit time.Duration) bool {
	deadline := time.Now().Add(limit)
	for time.Now().Before(deadline) {
		c := &http.Client{Timeout: 5 * time.Second}
		resp, err := c.Get(url) //nolint:gosec // local harness URL
		if err != nil {
			return true
		}
		resp.Body.Close()
		time.Sleep(500 * time.Millisecond)
	}
	return false
}

// TestPortForwardLive pins the port-forward path end to end on real hardware:
// a listener running inside the guest is reachable from the host on the
// appliance-assigned port — on loopback always, and on the host's LAN address
// while the LAN toggle is on — and the instruction file installed in the
// guest carries the resolved mapping. Flipping the toggle off pins the
// retraction: loopback keeps working, the LAN address stops answering. And a
// guest listener bound to the guest's OWN 127.0.0.1 stays unreachable through
// a forward — the documented caveat, now with a pin.
func TestPortForwardLive(t *testing.T) {
	auditScenario(t)
	ensureGolden(t)
	sb, j := createSandboxWithJob(t, sandboxOptions{
		Name: "E2E Forward Probe", Agent: "opencode",
		NetworkMode: "sites",
	})
	if done := waitJob(t, j.ID, vmJobTimeout); done.Status != "done" {
		t.Fatalf("start = %+v\nlogs:\n%s", done, strings.Join(done.Logs, "\n"))
	}

	// Two forwards, LAN on: 3000 will be served on all interfaces inside the
	// guest, 3001 on the guest's loopback only (the caveat pin below).
	j2 := patchSettings(t, sb.ID, map[string]any{
		"forwards": []int{3000, 3001}, "forwardsLAN": true,
	})
	if j2.ID != "" {
		if done := waitJob(t, j2.ID, vmJobTimeout); done.Status != "done" {
			t.Fatalf("forwards bounce = %+v\nlogs:\n%s", done, strings.Join(done.Logs, "\n"))
		}
	}

	code, raw := request(context.Background(), authClient, http.MethodGet, "/api/sandboxes/"+sb.ID, nil)
	var detail struct {
		ForwardPorts []struct {
			Host  int `json:"host"`
			Guest int `json:"guest"`
		} `json:"forwardPorts"`
	}
	decodeOK(t, code, raw, &detail)
	if len(detail.ForwardPorts) != 2 {
		t.Fatalf("forwardPorts = %+v, want two mappings", detail.ForwardPorts)
	}
	lanHost, loopHost := detail.ForwardPorts[0].Host, detail.ForwardPorts[1].Host

	r := guestRunner(t, sb)
	guestExec(t, r, "agent",
		"nohup python3 -m http.server 3000 --bind 0.0.0.0 >/tmp/asb-fwd-a.log 2>&1 & "+
			"nohup python3 -m http.server 3001 --bind 127.0.0.1 >/tmp/asb-fwd-b.log 2>&1 & "+
			"sleep 2; echo started")

	// Loopback always works; with the toggle on, the LAN address works too.
	loopURL := fmt.Sprintf("http://127.0.0.1:%d/", lanHost)
	waitHTTPStatus(t, loopURL, 30*time.Second)
	lanIP := asbnet.LANIP()
	lanURL := ""
	if lanIP != "" {
		lanURL = fmt.Sprintf("http://%s:%d/", lanIP, lanHost)
		if err := pollHTTP(lanURL, 6*time.Second); err != nil {
			// Diagnostics: capture the connection state on BOTH ends while
			// a probe dial is in flight, so the break localizes to the host
			// accept, the slirp→guest hop, or the guest answer.
			dialDone := make(chan error, 1)
			go func() {
				c := &http.Client{Timeout: 8 * time.Second}
				resp, gerr := c.Get(lanURL) //nolint:gosec // local harness URL
				if resp != nil {
					resp.Body.Close()
				}
				dialDone <- gerr
			}()
			// A counter rule at the head of the guest input chain settles
			// where the connection dies: a nonzero counter means the guest
			// saw the guest-side SYN, a zero counter means slirp never made
			// it at all.
			guestExec(t, r, "root",
				"nft insert rule ip sandbox_filter chain input position 0 tcp dport 3000 counter; true")
			time.Sleep(2 * time.Second)
			hostSS, _ := exec.Command("ss", "-tn").Output() //nolint:gosec
			t.Logf("host tcp while dialing:\n%s", grepLines(string(hostSS), "2000"))
			t.Logf("guest input counters while dialing:\n%s",
				guestExec(t, r, "root", "nft list chain ip sandbox_filter input | head -5"))
			t.Logf("guest tcp while dialing:\n%s", guestExec(t, r, "root", "ss -tn state established '( sport = :3000 )'"))
			// Peer-dependence check: while the LAN dial hangs, loopback must
			// still answer — a global slirp jam would fail both.
			t.Logf("loopback re-dial while LAN hangs: %v", pollHTTP(loopURL, 4*time.Second))
			t.Logf("in-flight dial: %v", <-dialDone)
			t.Fatalf("LAN dial %s: %v", lanURL, err)
		}
	} else {
		t.Log("no LAN address on this host: the LAN dial phase is skipped")
	}

	// The guest's own instruction file carries the resolved mapping.
	agentsMD := guestExec(t, r, "agent", "cat /home/agent/.config/opencode/AGENTS.md")
	if !strings.Contains(agentsMD, "## Forwarded ports") {
		t.Fatalf("guest AGENTS.md lacks the mapping section:\n%s", agentsMD)
	}
	if lanIP != "" {
		if !strings.Contains(agentsMD, fmt.Sprintf("%s:%d", lanIP, lanHost)) {
			t.Fatalf("guest AGENTS.md lacks the LAN mapping line %s:%d:\n%s", lanIP, lanHost, agentsMD)
		}
	}

	// The caveat: a guest listener on the guest's OWN loopback is not
	// reachable through the forward (hostfwd targets the guest's eth0).
	if !waitDialFail(fmt.Sprintf("http://127.0.0.1:%d/", loopHost), 8*time.Second) {
		t.Fatalf("guest 127.0.0.1:3001 answered through the forward — the documented caveat does not hold")
	}

	// Toggle off: the bounce reboots the guest, so the listeners come back
	// with the phase. Loopback keeps working; the LAN address stops.
	j3 := patchSettings(t, sb.ID, map[string]any{"forwardsLAN": false})
	if j3.ID != "" {
		if done := waitJob(t, j3.ID, vmJobTimeout); done.Status != "done" {
			t.Fatalf("toggle-off bounce = %+v\nlogs:\n%s", done, strings.Join(done.Logs, "\n"))
		}
	}
	guestExec(t, r, "agent",
		"nohup python3 -m http.server 3000 --bind 0.0.0.0 >/tmp/asb-fwd-a.log 2>&1 & "+
			"sleep 2; echo started")
	waitHTTPStatus(t, loopURL, 30*time.Second)
	if lanURL != "" {
		if !waitDialFail(lanURL, 10*time.Second) {
			t.Fatalf("after the toggle went off, %s still answered — the LAN bind did not retract", lanURL)
		}
		agentsMD = guestExec(t, r, "agent", "cat /home/agent/.config/opencode/AGENTS.md")
		if strings.Contains(agentsMD, fmt.Sprintf("%s:%d", lanIP, lanHost)) {
			t.Fatalf("guest AGENTS.md still claims the LAN mapping after the toggle went off:\n%s", agentsMD)
		}
		if !strings.Contains(agentsMD, fmt.Sprintf("127.0.0.1:%d", lanHost)) {
			t.Fatalf("guest AGENTS.md lacks the loopback mapping line after the toggle went off:\n%s", agentsMD)
		}
	}
}
