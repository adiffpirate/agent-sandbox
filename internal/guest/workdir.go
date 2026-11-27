package guest

import (
	"fmt"
	"strings"
)

// VirtiofsdLog is the host-side virtiofsd console log, named in mount errors
// so a failed virtiofs mount is diagnosable from the host.
var VirtiofsdLog = ""

// SetVirtiofsdLog is called by the run orchestrator before mounting.
func SetVirtiofsdLog(path string) {
	VirtiofsdLog = path
}

// MountWorkdir binds the shared directory inside the guest. The golden image's
// fstab may already mount it, so an existing mountpoint is remounted instead
// of stacking a second virtiofs mount over the same path.
func MountWorkdir(r Runner, ro bool) error {
	remount, mountOpts := "remount,rw", ""
	if ro {
		remount, mountOpts = "remount,ro", "-o ro"
	}
	firstMount := strings.Join(strings.Fields("mount "+mountOpts+" -t virtiofs workdir "+GuestWorkdir), " ")
	cmd := fmt.Sprintf("mkdir -p %s ; modprobe virtiofs 2>/dev/null || true ; "+
		"if mountpoint -q %s; then mount -o %s -t virtiofs workdir %s; else %s; fi",
		GuestWorkdir, GuestWorkdir, remount, GuestWorkdir, firstMount)
	if _, err := r.Exec("root", cmd, false); err != nil {
		return fmt.Errorf("ERROR: could not mount the shared directory inside the VM. Check virtiofsd: %s: %w", VirtiofsdLog, err)
	}
	return nil
}

// ConfigureVMEnv rewrites the exact six-line /etc/environment used by the
// golden image's services.
func ConfigureVMEnv(r Runner, restrict string) error {
	cmd := "printf '' > /etc/environment" +
		" && echo 'RESTRICT_NETWORK=" + restrict + "' >> /etc/environment" +
		" && echo 'QEMU_PROXY_IP=10.0.2.100' >> /etc/environment" +
		" && echo 'LOCAL_LLM_PORT=11434' >> /etc/environment" +
		" && echo 'LOCAL_LLM_URL_BASE=http://10.0.2.100:11434' >> /etc/environment" +
		" && echo 'LOCAL_LLM_URL_FULL=http://10.0.2.100:11434/v1' >> /etc/environment" +
		" && echo 'DOCKER_REGISTRY=10.0.2.100:5000' >> /etc/environment"
	if _, err := r.Exec("root", cmd, false); err != nil {
		return fmt.Errorf("configure VM environment: %w", err)
	}
	return nil
}
