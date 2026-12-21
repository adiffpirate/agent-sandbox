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
