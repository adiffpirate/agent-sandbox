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
		liveTeardown()
		os.Exit(1)
	}
	code := m.Run()
	liveTeardown()
	os.Exit(code)
}
