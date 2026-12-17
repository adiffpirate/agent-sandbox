package sandbox

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
)

// ErrBadFolder is returned when a requested project folder is not strictly
// inside <stateDir>/projects. The message is also the API error body.
var ErrBadFolder = errors.New("Sandbox folders live under the projects directory.")

// ProjectsDir is the only root in which sandbox project folders may live.
func ProjectsDir(stateDir string) string { return filepath.Join(stateDir, "projects") }

// ConfineFolder cleans folder, resolves any symlink in the deepest existing
// prefix (so a projects/link -> /etc cannot escape), and verifies that the
// result is strictly inside <stateDir>/projects. It returns the cleaned path
// to create or delete; callers must re-check before a later RemoveAll.
func ConfineFolder(stateDir, folder string) (string, error) {
	root, err := filepath.Abs(ProjectsDir(stateDir))
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(root, 0700); err != nil {
		return "", err
	}
	realRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", err
	}
	clean := filepath.Clean(folder)
	if !filepath.IsAbs(clean) {
		clean = filepath.Join(root, clean)
	}
	resolved, err := evalExistingPrefix(clean)
	if err != nil {
		return "", ErrBadFolder
	}
	if !strictlyWithin(realRoot, resolved) {
		return "", ErrBadFolder
	}
	return clean, nil
}

// evalExistingPrefix evaluates symlinks on the longest prefix that exists and
// appends the remaining (not-yet-created) components lexically.
func evalExistingPrefix(path string) (string, error) {
	cur := filepath.Clean(path)
	var tail []string
	for {
		_, err := os.Lstat(cur)
		if err == nil {
			resolved, err := filepath.EvalSymlinks(cur)
			if err != nil {
				return "", err
			}
			for i := len(tail) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, tail[i])
			}
			return filepath.Clean(resolved), nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return filepath.Clean(path), nil
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
	}
}

func strictlyWithin(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	if err != nil || rel == "." || rel == ".." {
		return false
	}
	return !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// Ports is the family of host ports reserved for one sandbox slot.
type Ports struct {
	SSH       int
	LLMProxy  int
	AgentWeb  int
	AgentVM   int
	Registry  int
	HostProxy int
	WebPipe   int
}

const portStride = 10

// PortsForSlot returns the stable port family for a slot (0..9).
func PortsForSlot(slot int) Ports {
	return Ports{
		SSH:       2222 + slot*portStride,
		LLMProxy:  11434 + slot*portStride,
		AgentWeb:  9090 + slot*portStride,
		AgentVM:   19090 + slot*portStride,
		Registry:  5000 + slot*portStride,
		HostProxy: 14000 + slot*portStride,
		WebPipe:   15000 + slot*portStride,
	}
}

// ForwardPort is one declared port forward: the guest port the operator
// listed and the host port this slot's reserved family assigns to it.
type ForwardPort struct {
	Host  int `json:"host"`
	Guest int `json:"guest"`
}

// forwardHostBase opens the reserved host family for sandbox port forwards.
// Every other family tops out at the webpipe's 15000 + slot*10 and the
// default server-config ports (panel 7678, model 8080, searxng 8888, tor
// 9050, reader 8081) all sit below it, so the family is collision-free by
// construction under default server config — the same accepted risk every
// fixed family carries.
const forwardHostBase = 20000

// ForwardHostPorts maps the sandbox's declared guest ports — declaration
// order preserved — onto this slot's reserved forward family:
// 20000 + slot*10 + index. The slot is derived from the SSH port because
// PortsForSlot is the only producer of Ports (SSH = 2222 + slot*10).
func ForwardHostPorts(ports Ports, guestPorts []int) []ForwardPort {
	slot := (ports.SSH - 2222) / portStride
	out := make([]ForwardPort, 0, len(guestPorts))
	for i, guest := range guestPorts {
		out = append(out, ForwardPort{Host: forwardHostBase + slot*portStride + i, Guest: guest})
	}
	return out
}

// ForwardInternalPort is the loopback-only slirp port standing behind a
// forward's family port while the LAN toggle is on: haproxy publishes the
// family port on every host interface and relays here. The +1000 offset keeps
// the internal family (21000…) clear of every other reserved family.
func ForwardInternalPort(host int) int { return host + 1000 }

// Paths lists the host-side files belonging to one sandbox instance. The file
// names match the bash reference implementation.
type Paths struct {
	Dir             string
	SessionImage    string
	OVMFVars        string
	FSSock          string
	QEMUPID         string
	QEMULog         string
	VirtiofsdPID    string
	VirtiofsdLog    string
	HAProxyConf     string
	HAProxyPID      string
	HAProxyLog      string
	RegistryConf    string
	RegistryPID     string
	RegistryLog     string
	RegistryDir     string
	HostProxyScript string
	HostProxyPID    string
	HostProxyLog    string
	WhitelistFile   string
	EnvFile         string
	HomeBackups     string
}

// PathsFor returns the instance paths for an id under stateDir.
func PathsFor(stateDir, id string) Paths {
	dir := filepath.Join(stateDir, "instances", id)
	return Paths{
		Dir:             dir,
		SessionImage:    filepath.Join(dir, "vm-session-disk.qcow2"),
		OVMFVars:        filepath.Join(dir, "OVMF_VARS.fd"),
		FSSock:          filepath.Join(dir, "virtiofsd.sock"),
		QEMUPID:         filepath.Join(dir, "qemu.pid"),
		QEMULog:         filepath.Join(dir, "qemu.log"),
		VirtiofsdPID:    filepath.Join(dir, "virtiofsd.pid"),
		VirtiofsdLog:    filepath.Join(dir, "virtiofsd.log"),
		HAProxyConf:     filepath.Join(dir, "haproxy.conf"),
		HAProxyPID:      filepath.Join(dir, "haproxy.pid"),
		HAProxyLog:      filepath.Join(dir, "haproxy.log"),
		RegistryConf:    filepath.Join(dir, "registry.conf"),
		RegistryPID:     filepath.Join(dir, "registry.pid"),
		RegistryLog:     filepath.Join(dir, "registry.log"),
		RegistryDir:     filepath.Join(dir, "registry"),
		HostProxyScript: filepath.Join(dir, "host_proxy.py"),
		HostProxyPID:    filepath.Join(dir, "host_proxy.pid"),
		HostProxyLog:    filepath.Join(dir, "host_proxy.log"),
		WhitelistFile:   filepath.Join(dir, "dns-whitelist.txt"),
		EnvFile:         filepath.Join(dir, ".env"),
		HomeBackups:     filepath.Join(dir, "home-backups"),
	}
}
