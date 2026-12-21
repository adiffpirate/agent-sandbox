package webui

import (
	"strings"
	"testing"
)

func TestMonitoringFrontendModulesContract(t *testing.T) {
	for _, file := range []string{"js/format.js", "js/charts.js"} {
		text := readWebFile(t, file)
		for _, banned := range []string{"innerHTML", "insertAdjacentHTML", "http://", "https://", "fetch("} {
			if strings.Contains(text, banned) {
				t.Errorf("%s contains banned %q", file, banned)
			}
		}
	}
	charts := readWebFile(t, "js/charts.js")
	for _, want := range []string{`export function lineChart`, `createElementNS`, `chart-line`, `chart-empty`, `No history in this range.`, `role`, `aria-label`} {
		if !strings.Contains(charts, want) {
			t.Errorf("js/charts.js lost %q", want)
		}
	}
	fmtjs := readWebFile(t, "js/format.js")
	for _, want := range []string{"export function formatBytes", "export function formatPercent", "export function formatLoad"} {
		if !strings.Contains(fmtjs, want) {
			t.Errorf("js/format.js lost %q", want)
		}
	}
	css := readWebFile(t, "css/app.css")
	for _, want := range []string{".chart-frame {", ".chart-svg {", ".chart-line {", ".chart-grid {", ".chart-empty {"} {
		if !strings.Contains(css, want) {
			t.Errorf("app.css lost %q", want)
		}
	}
}

func TestMonitoringPageAndShellContract(t *testing.T) {
	app := readWebFile(t, "js/app.js")
	for _, want := range []string{`"#/monitoring"`, `renderMonitor`, `return "Monitoring";`} {
		if !strings.Contains(app, want) {
			t.Errorf("js/app.js lost %q", want)
		}
	}
	shell := readWebFile(t, "js/shell.js")
	if !strings.Contains(shell, `href === "#/monitoring"`) {
		t.Errorf("shell.js does not mark the #/monitoring nav link active")
	}
	cmd := readWebFile(t, "js/command.js")
	if !strings.Contains(cmd, `"Go to Monitoring"`) || !strings.Contains(cmd, `"#/monitoring"`) {
		t.Errorf("command.js lost Go to Monitoring action")
	}
	view := readWebFile(t, "js/views/monitor.js")
	for _, want := range []string{
		"Keep history", "Custom days", "This server", "Sandboxes",
		"Healthy", "Needs attention", "Critical", "Collecting the first sample",
		"No sandboxes yet.", "1 hour", "24 hours", "7 days", "30 days", "All",
		"lineChart", "apiFetch", "cleanup", "clearTimeout",
	} {
		if !strings.Contains(view, want) {
			t.Errorf("js/views/monitor.js lost %q", want)
		}
	}
	for _, banned := range []string{"innerHTML", "insertAdjacentHTML", "http://", "https://", ">= 85", ">= 95", "fetch("} {
		if strings.Contains(view, banned) {
			t.Errorf("js/views/monitor.js contains banned %q", banned)
		}
	}
}
