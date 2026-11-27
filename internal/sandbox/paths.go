package sandbox

import "path/filepath"

// Ports is the family of host ports reserved for one sandbox slot.
type Ports struct {
	SSH       int
	LLMProxy  int
	AgentWeb  int
	AgentVM   int
	Registry  int
	HostProxy int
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
	}
}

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
