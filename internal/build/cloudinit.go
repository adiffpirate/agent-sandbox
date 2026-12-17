// Cloud-init rendering for the golden VM image. The template below is the
// exact text of the reference create_cloud_init heredoc (see
// tests/fixtures/cloudinit-user-data); only the placeholders are dynamic.
package build

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// CloudInitInput is everything the cloud-config template needs.
type CloudInitInput struct {
	SSHPub           string
	AgentUser        string
	AgentUID         int
	AgentGID         int
	OpenCodeTarget   string
	OpenCodeVersion  string
	HermesRef        string
	HermesWebui      string
	HermesMode       string
	ExtraPackages    []string
	RootPassword     string
	ExtraCmd         string
	RegistryEndpoint string
	CustomCAConfig   string
}

// customCADir is the host directory the bash script scans for extra CA certs.
// It is a variable so tests can point the scan at a temporary directory.
var customCADir = "/usr/local/share/ca-certificates"

// CollectCustomCA mirrors the bash create_cloud_init custom_ca_config block:
// it scans the host's trusted CA directory and returns the ready-to-render
// bootcmd/ca_certs block (with no trailing newline, like bash's
// $(echo -e "$custom_ca_config")), or "" when there are no *.crt files.
func CollectCustomCA() string {
	certs, err := filepath.Glob(filepath.Join(customCADir, "*.crt"))
	if err != nil || len(certs) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("bootcmd:\n  - [ cloud-init-per, instance, setup-ca, sh, -c, \"update-ca-certificates\" ]\n\n")
	b.WriteString("ca_certs:\n  trusted:")
	for _, cert := range certs {
		b.WriteString("\n    - |\n")
		data, err := os.ReadFile(cert)
		if err != nil {
			// bash's sed emits nothing (and warns) when a cert is unreadable.
			continue
		}
		// sed 's/^/      /' prefixes every line; $(...) strips the trailing
		// newlines of the sed output.
		content := strings.TrimRight(string(data), "\n")
		if content == "" {
			continue
		}
		b.WriteString("      " + strings.ReplaceAll(content, "\n", "\n      "))
	}
	return b.String()
}

const (
	provisionSentinel  = "agent-sandbox-provision-ok"
	hermesWebuiRepoURL = "https://github.com/nesquena/hermes-webui"
	cloudInitMetaData  = "instance-id: agent-sandbox\nlocal-hostname: agent-sandbox\n"
)

// CloudInitMetaData is the fixed cloud-init meta-data for the golden image.
func CloudInitMetaData() string { return cloudInitMetaData }

// CloudInitUserData renders user-data with the supplied build inputs.
func CloudInitUserData(in CloudInitInput) string {
	mode := in.HermesMode
	if mode == "" {
		mode = "stable"
		if in.HermesRef != "" {
			mode = "branch"
		}
	}
	var extra strings.Builder
	for _, pkg := range in.ExtraPackages {
		extra.WriteString("  - " + pkg + "\n")
	}
	pairs := []string{
		"{{CUSTOM_CA_CONFIG}}", in.CustomCAConfig,
		"{{EXTRA_PACKAGES}}", strings.TrimSuffix(extra.String(), "\n"),
		"{{SSH_PUB}}", strings.TrimRight(in.SSHPub, "\r\n"),
		"{{USER}}", in.AgentUser,
		"{{UID}}", strconv.Itoa(in.AgentUID),
		"{{GID}}", strconv.Itoa(in.AgentGID),
		"{{TARGET}}", in.OpenCodeTarget,
		"{{VERSION}}", in.OpenCodeVersion,
		"{{HERMES_REF}}", in.HermesRef,
		"{{WEBUI}}", in.HermesWebui,
		"{{MODE}}", mode,
		"{{EXTRA_CMD}}", in.ExtraCmd,
		"{{SENTINEL}}", provisionSentinel,
		"{{ROOTPW}}", in.RootPassword,
		"{{REGISTRY}}", in.RegistryEndpoint,
		"{{HERMES_VENDOR_SCRIPT_PATH}}", hermesVendorScriptPath,
		"{{HERMES_VENDOR_STEP}}", hermesVendorCloudInitStep,
		"{{HERMES_VENDOR_SCRIPT}}", indentYAMLBlock(hermesVendorScript()),
	}
	return strings.NewReplacer(pairs...).Replace(cloudInitTemplate)
}

// indentYAMLBlock prefixes every non-empty line of s with six spaces so it
// can sit inside a cloud-init 'content: |' block scalar (the indentation
// every other write_files entry in the template uses). Empty lines stay
// empty. The trailing newline is dropped; the template supplies it.
func indentYAMLBlock(s string) string {
	lines := strings.Split(strings.TrimSuffix(s, "\n"), "\n")
	for i, line := range lines {
		if line != "" {
			lines[i] = "      " + line
		}
	}
	return strings.Join(lines, "\n")
}

const cloudInitTemplate = `#cloud-config

{{CUSTOM_CA_CONFIG}}

package_update: true
package_upgrade: false
apt:
  conf: |
    Acquire::Retries "5";
    Acquire::http::Pipeline-Depth "0";
    Apt::Install-Recommends "false";
    Apt::AutoRemove::RecommendsImportant "false";
packages:
  - git
  - rsync
  - nftables
  - ripgrep
  - vim-tiny
  - apparmor
  - docker.io
  # libatomic1 is a hard requirement of the managed Node.js runtime the Hermes
  # installer provisions; python3-venv lets the build inspect/extend Python
  # environments. Nothing else is added to the lean image.
  - python3-venv
  - libatomic1
{{EXTRA_PACKAGES}}
# Nothing else. The golden image stays lean: no build toolchain, no python3-dev,
# no node. Add what a project needs with EXTRA_PACKAGES="build-essential python3-pip".

# Neutralise the image's built-in default user; {{USER}} is defined explicitly below.
system_info:
  default_user:
    name: ubuntu
    lock_passwd: true
    shell: /usr/sbin/nologin
    groups: []

users:
  - name: root
    lock_passwd: false
    ssh_authorized_keys:
      - {{SSH_PUB}}
  - name: {{USER}}
    shell: /bin/bash
    lock_passwd: false
    ssh_authorized_keys:
      - {{SSH_PUB}}

runcmd:
  # cloud-init runs this file with /bin/sh, which is dash on Ubuntu, so stay
  # POSIX: 'set -o pipefail' is a bashism that would abort the whole script.
  - set -eux
  # --- Pin the agent account to the ids virtiofsd maps onto the host user ---
  # cloud-init assigns the first free ids, which vary by base image; the shared
  # workdir only works when the guest ids match virtiofsd's uid/gid maps.
  # This must be the FIRST step: 'usermod -u' refuses a user that has live
  # processes, and agent installs create some (the Hermes installer leaves
  # helper processes owned by the agent user behind). pkill is belt-and-braces
  # for anything already running under that account when runcmd starts.
  - getent group {{USER}} || groupadd -g {{GID}} {{USER}}
  - groupmod -g {{GID}} {{USER}}
  - pkill -u {{USER}} || true
  - usermod -u {{UID}} {{USER}}
  - chown -R {{UID}}:{{GID}} /home/{{USER}}
  - id {{USER}}
  - test "$(id -u {{USER}})" = "{{UID}}" && test "$(id -g {{USER}})" = "{{GID}}"
  # --- The one agent: OpenCode V2 (glibc build, no node/npm runtime needed) ---
  - curl -fsSL --retry 5 -o /tmp/opencode.tgz "https://registry.npmjs.org/@opencode%2f{{TARGET}}/-/{{TARGET}}-{{VERSION}}.tgz"
  - tar -xzf /tmp/opencode.tgz -C /tmp
  - install -m 0755 /tmp/package/bin/opencode /usr/local/bin/opencode
  - rm -rf /tmp/opencode.tgz /tmp/package
  - opencode --version
  # --- The second agent: Hermes Agent + hermes-webui (community web UI) ---
  - agent-sandbox-install-hermes.sh "{{HERMES_REF}}" "{{WEBUI}}" "{{MODE}}"
  # --- Vendor the pinned web assets. The browser air-gap rule and the
  # framed agent UI (assistant iframe inside Homebase) require the Hermes UI
  # to make zero off-origin/CDN requests, so this step -- after the install
  # above, before the slim-down -- rewrites every cdn.jsdelivr.net reference
  # to a root-relative /static/vendor/ path and verifies each SHA-256 pin.
  # Bumping the hermes-webui pin (v0.52.735 today) requires updating
  # hermesVendorAssets in internal/build/hermes_vendor.go (and the pinned
  # fixtures) or this step exits 1 -- drift, leftover external references,
  # or checksum mismatch -- and 'set -e' fails the build; success logs
  # 'HERMES-VENDORED assets=8 index.html=7 boot.js=2' to the build log. ---
  - {{HERMES_VENDOR_STEP}}
  # --- Slim down the base image ---
  - apt-get purge -y --auto-remove snapd || true
  - rm -rf /snap /var/snap /var/lib/snapd /var/cache/snapd /etc/systemd/system/snapd.service.d /etc/apparmor.d/snap*
  - apt-get autoremove --purge -y || true
  - apt-get clean
  - rm -rf /var/lib/apt/lists/*
  # --- Keep the image's own default user unusable, if the base image has one ---
  - usermod -L -s /usr/sbin/nologin ubuntu || true
  # --- Docker, reachable by the agent user through the socket group ---
  # The group is created by the docker.io package, so this runs after the
  # package install step of the same cloud-init pass.
  - getent group docker || groupadd -r docker
  - usermod -aG docker {{USER}}
  - systemctl enable docker
  # Install docker wrapper to force images be pulled from local registry
  - mv "$(which docker)" /usr/bin/docker.real
  - curl -L https://github.com/adiffpirate/docker-wrapper-custom-registry/raw/refs/heads/main/docker.py -o /usr/local/bin/docker
  - chmod +x /usr/local/bin/docker
  # Disable GRUB timeout so VM boots instantly
  - sed -i 's/^GRUB_TIMEOUT=.*/GRUB_TIMEOUT=0/' /etc/default/grub
  - echo 'GRUB_TIMEOUT_STYLE=hidden' >> /etc/default/grub
  - grub-mkconfig -o /boot/grub/grub.cfg
  # --- Share the workdir automatically, even after a guest reboot ---
  # 'nofail' keeps booting alive if the virtiofs device is ever absent.
  - mkdir -p /home/{{USER}}/workdir
  - grep -q 'virtiofs' /etc/fstab || echo 'workdir /home/{{USER}}/workdir virtiofs nofail 0 0' >> /etc/fstab
  # Disable cloud-init for future boots
  - touch /etc/cloud/cloud-init.disabled
  - sync
  # Run extra cmd
  - bash -c '{{EXTRA_CMD}}'
  # This marker proves cloud-init REACHED the end of runcmd: the entries
  # share one shell with 'set -e', so the first failing entry aborts the
  # rest, including this echo. 'build' greps the serial log for the marker
  # anchored at line start, which nothing else in the log can fake (the
  # xtrace line and the final_message both carry a cloud-init prefix).
  # AS-HERMES-VERSION is a second marker: it proves the Hermes step
  # specifically and carries its version into the image stamp.
  - echo {{SENTINEL}} > /dev/console

chpasswd:
  expire: false
  list: |
    root:{{ROOTPW}}
    {{USER}}:{{USER}}

ssh_pwauth: false

write_files:
  - path: /etc/bash.bashrc
    append: true
    content: |
      if [ -f /etc/environment ]; then
        set -a
        . /etc/environment
        set +a
      fi
  - path: /etc/ssh/sshd_config.d/99-hardening.conf
    permissions: '0644'
    content: |
      PermitRootLogin prohibit-password
      PasswordAuthentication no
      KbdInteractiveAuthentication no
      PubkeyAuthentication yes
      AuthenticationMethods publickey
      AllowUsers {{USER}} root
      MaxAuthTries 3
      LoginGraceTime 20
      AllowTcpForwarding no
      PermitTunnel no
      X11Forwarding no
      ClientAliveInterval 300
      ClientAliveCountMax 2
  - path: /etc/systemd/journald.conf.d/00-volatile.conf
    permissions: '0644'
    content: |
      [Journal]
      Storage=volatile
      SystemMaxUse=64M
  - path: /etc/docker/daemon.json
    content: |
      {
        "insecure-registries": ["{{REGISTRY}}"]
      }
  - path: /usr/local/bin/agent-sandbox-install-hermes.sh
    permissions: '0755'
    content: |
      #!/bin/bash
      # Bakes Hermes Agent and hermes-webui into the golden image. Runs once at
      # build time, as root. Args: <hermes-ref> <webui-tag> <mode:stable|branch>.
      set -eux
      hermes_ref="$1"; webui_tag="$2"; hermes_mode="${3:-stable}"
      agent_home="/home/{{USER}}"
      repo="$agent_home/.hermes/hermes-agent"

      # 1. The agent: official installer (pinned toolchain it verifies itself),
      # without the browser / computer-use extras (out of sandbox scope).
      if [ "$hermes_mode" = branch ]; then
        runuser -l {{USER}} -c "curl -fsSL --retry 5 https://raw.githubusercontent.com/NousResearch/hermes-agent/{{HERMES_REF}}/scripts/install.sh | bash -s -- --non-interactive --skip-browser --skip-computer-use --branch {{HERMES_REF}}"
      else
        runuser -l {{USER}} -c "curl -fsSL --retry 5 https://raw.githubusercontent.com/NousResearch/hermes-agent/main/scripts/install.sh | bash -s -- --non-interactive --skip-browser --skip-computer-use"
      fi
      runuser -l {{USER}} -c "$agent_home/.local/bin/hermes --version"

      # 2. The web UI (pinned tag). It runs the agent in-process, so it must
      # execute on the agent's own dependency interpreter.
      git clone --depth 1 --branch "$webui_tag" https://github.com/nesquena/hermes-webui /opt/hermes-webui

      # 3. Find that interpreter. A PM-managed install (the installer's git
      # method) has NO in-tree venv: uv environments live under
      # ~/.hermes/installs/<key>/environments/<generation> and facts.json
      # records the selected one. Ask PM's own resolver (pm.environments),
      # run by the installer's own store Python (~/.hermes/tools/python-*/),
      # exactly like the checkout's scripts/_activation.sh does.
      store_py="$(ls "$agent_home/.hermes"/tools/python-*/bin/python3 2>/dev/null | head -n1)"
      agent_python=""
      if [ -n "$store_py" ]; then
        agent_python="$(runuser -l {{USER}} -c "PYTHONPATH=$repo '$store_py' /usr/local/bin/agent-sandbox-hermes-vprobe.py '$repo'" 2>/dev/null || true)"
      fi
      if [ ! -x "$agent_python" ]; then
        echo "ERROR: could not locate the Hermes agent venv python." >&2
        ls -l "$agent_home/.hermes" "$agent_home/.hermes/tools" >&2 || true
        ls -l "$agent_home/.hermes/installs" 2>/dev/null >&2 || true
        cat "$agent_home/.hermes/installs"/*/facts.json 2>/dev/null >&2 || true
        exit 1
      fi
      # The web UI's own two dependencies (requirements.txt) join the agent
      # environment; the bootstrap re-exec into it needs them present there.
      if ! "$agent_python" -c 'import yaml, cryptography' 2>/dev/null; then
        uv_bin="$(ls "$agent_home/.hermes"/tools/uv-*/uv 2>/dev/null | head -n1)"
        [ -x "$uv_bin" ] || uv_bin="$(command -v uv)"
        runuser -l {{USER}} -c "'$uv_bin' pip install --python '$agent_python' pyyaml cryptography"
      fi
      # Record what the run-time unit needs (start_hermes reads this file).
      mkdir -p /etc/hermes
      printf 'agent_python=%s\nagent_dir=%s\n' "$agent_python" "$repo" > /etc/hermes/build-info

      # 3. Memory backend: initialize HERMES_HOME at build so the built-in
      # stores (memories/MEMORY.md + USER.md, SQLite/FTS5 session db) exist and
      # report healthy before the first boot. doctor may warn; memory status
      # must pass.
      runuser -l {{USER}} -c "$agent_home/.local/bin/hermes doctor" || echo "WARNING: hermes doctor reported issues (see build log)"
      runuser -l {{USER}} -c "$agent_home/.local/bin/hermes memory status"
      runuser -l {{USER}} -c "test -d $agent_home/.hermes/memories"

      # 4. Report the installed version to the serial console so 'build' can
      # record it in the image stamp (same channel as PROVISION_SENTINEL).
      # cloud-init keeps going after a failed runcmd entry, so this marker is
      # also the proof that every step above ran: 'build' fails without it.
      hermes_ver="$(runuser -l {{USER}} -c "$agent_home/.local/bin/hermes --version" | head -n1)"
      echo "AS-HERMES-VERSION $hermes_ver" > /dev/console
  - path: /usr/local/bin/agent-sandbox-hermes-vprobe.py
    permissions: '0755'
    content: |
      #!/usr/bin/env python3
      # Print the dependency interpreter of a PM-managed Hermes install.
      # PM records the selected environment generation in facts.json; the
      # checkout's own pm.environments module is the only component that
      # knows how to read that record, so we call it instead of guessing
      # in-tree venv paths (a PM install has none). Runs on Hermes' store
      # Python, with the checkout on PYTHONPATH (like scripts/_activation.sh).
      import sys
      from pathlib import Path

      repo = Path(sys.argv[1]).resolve()
      sys.path.insert(0, str(repo))
      from pm.environments import committed_venv, venv_python

      env = committed_venv(repo) or Path(repo).resolve() / "venv"
      py = venv_python(env)
      if not py.is_file():
          sys.exit(f"no usable Hermes dependency interpreter found (tried: {py})")
      print(py)
  - path: {{HERMES_VENDOR_SCRIPT_PATH}}
    permissions: '0755'
    content: |
{{HERMES_VENDOR_SCRIPT}}

# Always power off: 'build' decides success from the marker in the serial log.
# A condition here would leave QEMU running forever on any cloud-init warning,
# because the guest logs always contain the word "Error".
power_state:
  mode: poweroff
  message: "agent-sandbox: powering off the provisioning VM"

final_message: |
  agent-sandbox: cloud-init reached its final stage.
  If the end-of-runcmd console marker is missing from the console log,
  provisioning failed: investigate the cloud-init logs shown above.
`
