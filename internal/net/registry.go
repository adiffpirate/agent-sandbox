package net

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/adiffpirate/agent-sandbox/internal/build"
	"github.com/adiffpirate/agent-sandbox/internal/sandbox"
	"github.com/adiffpirate/agent-sandbox/internal/vm"
)

// RegistryConf is the distribution registry config written by bash before
// starting the local image registry.
func RegistryConf(p Paths, ports sandbox.Ports) string {
	return "version: 0.1\n" +
		"log:\n" +
		"  level: debug\n" +
		"storage:\n" +
		"  filesystem:\n" +
		"    rootdirectory: " + p.RegistryDir + "\n" +
		"http:\n" +
		"  addr: :" + strconv.Itoa(ports.Registry) + "\n"
}

// StartRegistry runs the OCI registry used by `sync docker` and the in-VM
// add-ons. The binary may live in PATH or in the user-local bin directory.
func StartRegistry(p Paths, ports sandbox.Ports, logf func(string)) error {
	if vm.Running("registry", p.RegistryPID) {
		if logf != nil {
			logf("registry already running, skipping")
		}
		return nil
	}
	if portInUse(ports.Registry) {
		return fmt.Errorf("ERROR: Port %d already in use", ports.Registry)
	}

	bin := build.RegistryBinary()
	if logf != nil {
		logf(fmt.Sprintf("Starting registry on port %d...", ports.Registry))
	}
	if err := os.MkdirAll(p.RegistryDir, 0700); err != nil {
		return fmt.Errorf("create registry storage directory: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(p.RegistryConf), 0700); err != nil {
		return fmt.Errorf("create registry config directory: %w", err)
	}
	if err := os.WriteFile(p.RegistryConf, []byte(RegistryConf(p, ports)), 0600); err != nil {
		return fmt.Errorf("write registry config %s: %w", p.RegistryConf, err)
	}
	if err := registryStart(bin, p.RegistryLog, p.RegistryPID, "serve", p.RegistryConf); err != nil {
		return err
	}
	return waitListen(ports.Registry, 50*time.Second, "registry", p.RegistryLog)
}
