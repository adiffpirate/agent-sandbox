package e2e

import (
	"flag"
	"fmt"
	"os"
	"testing"
)

// TestMain gates the whole live suite. Go only recognises TestMain in a test
// file, so the fixture itself stays in harness.go and this is the entry point.
func TestMain(m *testing.M) {
	flag.Parse() // required before testing.Short() on Go 1.26+
	if testing.Short() {
		fmt.Println("E2E_LIVE suite skipped: -short is set (live VMs are never run in short mode)")
		os.Exit(0)
	}
	if os.Getenv("E2E_LIVE") != "1" {
		fmt.Println("E2E_LIVE suite skipped: set E2E_LIVE=1 to boot real VMs on this host")
		os.Exit(0)
	}
	if err := liveSetup(); err != nil {
		fmt.Fprintln(os.Stderr, "e2e setup failed:", err)
		reportBusy(liveTeardown())
		os.Exit(1)
	}
	code := m.Run()
	busy := liveTeardown()
	reportBusy(busy)
	if code == 0 && len(busy) > 0 {
		code = 1
	}
	os.Exit(code)
}

func reportBusy(busy []string) {
	for _, problem := range busy {
		fmt.Fprintln(os.Stderr, "e2e teardown port audit:", problem)
	}
}
