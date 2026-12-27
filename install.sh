#!/usr/bin/env bash
# install.sh — the user-mode installer for the agent-sandbox web appliance.
#
# Documented one-liner (no sudo anywhere — it must NOT run as root):
#
#   curl -sL https://raw.githubusercontent.com/adiffpirate/agent-sandbox/main/install.sh | bash
#
# Design rule: the installer NEVER runs as root and NEVER installs system
# packages — system-wide choices belong to the user. It PROBES the host
# against the daemon's own prereq list (internal/build/prereqs.go) and
# prints the exact commands the user runs themselves (sudo apt...,
# sudo usermod..., links included, rootless Docker recommended for
# security). Everything else it does inside the invoking user's own
# account:
#
#   1. prereq probe (hard gaps => prints the sudo commands and exits; KVM
#      and Docker are advisory: guidance printed, install proceeds).
#   2. the daemon binary (fetched from GitHub Releases, sha256-verified
#      against SHA256SUMS.txt — or, with --dev, built from the repo
#      checkout that hosts this script) and the distribution OCI registry
#      land in ~/.local/bin of the INVOKING user.
#   3. the systemd USER unit goes to ~/.config/systemd/user/; a detected
#      rootless Docker is auto-wired via a drop-in (DOCKER_HOST); the unit
#      is enabled and started in the user's own systemd instance.
#   4. linger is enabled for the user directly (set-self-linger needs no
#      root on modern polkit); if that is refused, the exact sudo command
#      is printed instead.
#
# The names below mirror internal/update/update.go — BinaryName, UnitName,
# AssetName, SumsName are the cross-task contract: this installer drops
# ~/.local/bin/<BinaryName> + <UnitName>, and the daemon's self-update
# swaps and restarts exactly those. internal/update/install_contract_test.go
# pins the unit file, these names, and the narrated apt guidance line;
# never rename on one side only.
#
# Assumes an apt-based Ubuntu host (the guidance lines are apt-shaped).
set -euo pipefail
umask 022

REPO="adiffpirate/agent-sandbox"
RAW_BASE="https://raw.githubusercontent.com/${REPO}/main"
RELEASE_BASE="https://github.com/${REPO}/releases/latest/download"

# Contract constants — keep in lockstep with internal/update/update.go.
BINARY_NAME="agentsandboxd"            # update.BinaryName
UNIT_NAME="agentsandboxd.service"      # update.UnitName
ASSET_NAME="agentsandboxd-linux-amd64" # update.AssetName
SUMS_NAME="SHA256SUMS.txt"             # update.SumsName

# Registry binary is not in apt; the daemon looks for it in PATH or
# ~/.local/bin (internal/build.RegistryBinary). Same tarball as README.
REGISTRY_VERSION="3.1.0"
REGISTRY_URL="https://github.com/distribution/distribution/releases/download/v${REGISTRY_VERSION}/registry_${REGISTRY_VERSION}_linux_amd64.tar.gz"

PANEL_PORT=7678

# Canonical apt line printed when the prereq probe finds gaps: the package
# behind every non-advisory prereqs.go row (curl→curl, ssh+ssh-keygen→
# openssh-client, qemu-system-x86_64→qemu-system-x86, qemu-img→qemu-utils,
# newuidmap→uidmap, nc→netcat-openbsd, haproxy→haproxy, socat→socat,
# rsync→rsync, python3→python3, ISO tool→xorriso, virtiofsd→virtiofsd,
# UEFI firmware→ovmf). install_contract_test pins this exact string; keep
# it in lockstep with prereqs.go on both sides.
APT_LINE="sudo apt-get update && sudo apt-get install -y curl openssh-client qemu-system-x86 qemu-utils ovmf virtiofsd haproxy socat xorriso uidmap rsync python3 netcat-openbsd"

usage() {
	cat <<'EOF'
usage: install.sh [OPTIONS]

User-mode installer for the agent-sandbox appliance. Run as the account
that should own the panel — NEVER as root:

  curl -sL https://raw.githubusercontent.com/adiffpirate/agent-sandbox/main/install.sh | bash

The installer never installs system packages; it probes the host and
PRINTS the exact sudo commands for the parts only you can run (apt
prereqs, kvm group, Docker — rootless Docker recommended for security).
Everything else lands in your own account: ~/.local/bin binaries, the
systemd user unit, linger.

options:
  --dev           build the daemon binary from the checkout hosting THIS
                  script instead of fetching the latest GitHub Release
                  (git clone the branch first; the curl one-liner has no
                  checkout to build from). The binary is stamped version
                  "dev", which deliberately disables the panel's
                  self-update ("Development build — update unavailable");
                  update by re-running this command after a git pull.
                  Needs a Go >= 1.21 toolchain on your PATH, or --go.
  --go PATH       the Go binary for --dev (default: first go found in PATH,
                  then /usr/local/go/bin/go, /usr/lib/go-*/bin/go,
                  /snap/bin/go, and ~/go/bin/go)
  --dry-run       print every step it would run; installs nothing
  --help, -h      this text
EOF
}

say() { printf '%s\n' "$*"; }
die() { printf 'install.sh: %s\n' "$*" >&2; exit 1; }

# ensure_user_dir DIR: create (or narrate) a directory this installer
# writes into. A real run also insists it is writable by the invoking
# user: an earlier root-mode installer could have left these root-owned,
# and the fix is a chown the USER runs (printed, never executed).
ensure_user_dir() {
	if [ "$DRY_RUN" -eq 1 ]; then
		printf 'dry-run: mkdir -p %s\n' "$1"
		return 0
	fi
	mkdir -p "$1" || die "cannot create $1"
	if [ ! -w "$1" ]; then
		die "$1 is not writable by $USER_NAME (an old root-mode install may have left it root-owned). Fix it yourself with: sudo chown -R ${USER_NAME}: ${1} — then re-run the installer"
	fi
}

fetch() { # fetch URL DEST
	if [ "$DRY_RUN" -eq 1 ]; then
		printf 'dry-run: curl -fsSL -o %s %s\n' "$2" "$1"
		return 0
	fi
	curl -fsSL --retry 3 -o "$2" "$1"
}

verify_sha256() { # verify_sha256 FILE SUMS_FILE — digests like update.shaForAsset: basename-exact match, one digest only
	local file="$1" sums_file="$2" want got rc=0
	# awk exit codes: 2=no line for the asset, 3=malformed digest line,
	# 4=ambiguous (two different digests). RS tolerates CRLF (Windows-hosted
	# release tooling), mirroring update.shaForAsset's TrimSpace.
	# Note the `|| rc=$?` shape: an `if ! cmd` then-branch would see $? as
	# the NEGATION's status (always 0), lying in three of four refusals.
	want=$(awk -v name="$ASSET_NAME" '
		BEGIN { RS = "\r?\n" }
		NF < 2 { next }
		{
			f = $NF
			sub(/^\*/, "", f)
			n = split(f, parts, "/")
			if (parts[n] != name) next
			d = tolower($1)
			if (d !~ /^[0-9a-f]{64}$/) { bad = 1; next }
			if (!(d in seen)) { seen[d] = 1; digests[++count] = d }
		}
		END {
			if (bad) exit 3
			if (count == 0) exit 2
			if (count > 1) exit 4
			print digests[1]
		}
	' "$sums_file") || rc=$?
	if [ "$rc" -ne 0 ]; then
		case "$rc" in
		2) die "$SUMS_NAME has no checksum line for $ASSET_NAME — refusing to install an unverified download" ;;
		3) die "$SUMS_NAME has a malformed checksum line for $ASSET_NAME — refusing to install an unverified download" ;;
		*) die "$SUMS_NAME is ambiguous: it carries more than one digest for $ASSET_NAME — refusing to install an unverified download" ;;
		esac
	fi
	got=$(sha256sum "$file" | cut -d' ' -f1)
	if [ "$got" != "$want" ]; then
		die "checksum mismatch: the downloaded $ASSET_NAME hashes to ${got:0:12}, $SUMS_NAME says ${want:0:12} — nothing was changed"
	fi
}

# find_go locates a Go toolchain for --dev: PATH first, then the usual
# install locations (official tarball, apt, snap, tarball-in-home).
find_go() {
	if [ -n "$GO_BIN" ]; then
		printf '%s' "$GO_BIN"
		return 0
	fi
	local c cand
	if c=$(command -v go 2>/dev/null) && [ -x "$c" ]; then
		printf '%s' "$c"
		return 0
	fi
	for cand in /usr/local/go/bin/go /usr/lib/go-*/bin/go /snap/bin/go "$USER_HOME/go/bin/go"; do
		if [ -x "$cand" ]; then
			printf '%s' "$cand"
			return 0
		fi
	done
	return 1
}

DRY_RUN=0
DEV_BUILD=0
GO_BIN=""
while [ $# -gt 0 ]; do
	case "$1" in
	--help | -h)
		usage
		exit 0
		;;
	--dry-run) DRY_RUN=1 ;;
	--dev) DEV_BUILD=1 ;;
	--go)
		if [ $# -lt 2 ] || [[ "$2" == -* ]]; then
			die "--go needs a path to the Go binary"
		fi
		GO_BIN="$2"
		shift
		;;
	*)
		printf 'install.sh: unknown option: %s\n' "$1" >&2
		usage >&2
		exit 2
		;;
	esac
	shift
done

# ---- identity: the invoking user, never root -------------------------------
if [ "$EUID" -eq 0 ]; then
	die "install.sh must NOT run as root — re-run it as your own user (no sudo). Missing system prereqs are PRINTED as the exact sudo commands for you to run yourself; that is the whole design."
fi
USER_NAME=$(id -un)
USER_UID=$(id -u)
USER_HOME=$(getent passwd "$USER_UID" | cut -d: -f6)
USER_HOME=${USER_HOME:-$HOME}
if [ "${USER_HOME:0:1}" != "/" ]; then
	die "cannot find a home directory for user '$USER_NAME' (got '${USER_HOME:-nothing}')"
fi

USER_BIN="$USER_HOME/.local/bin"
UNIT_DIR="$USER_HOME/.config/systemd/user"

tmp=$(mktemp -d)
tmp_bin=""
# Clean the staging binary too: a failed fetch/mv must not leave a stray
# file in the user's bin dir (rm tolerates it being absent after the
# successful mv, and unset before the binary section starts).
trap 'rm -rf "$tmp" ${tmp_bin:+"$tmp_bin"}' EXIT

# Where this script itself lives. Only a script run from a real file has a
# repo checkout next to it (the --dev build and the deploy/ unit source
# both key off this; a curl-piped script has none, and must not trust any
# checkout sitting in the current directory).
script_dir=""
main_src="${BASH_SOURCE[0]:-$0}"
if [ -n "$main_src" ] && [ -f "$main_src" ]; then
	script_dir=$(cd -- "$(dirname -- "$main_src")" 2>/dev/null && pwd) || script_dir=""
fi

# ---- prereq probe: print what only YOU can install, then act ---------------
say "==> Host prereqs (probe; nothing is installed for you)"
missing=()
for c in curl ssh ssh-keygen qemu-system-x86_64 qemu-img newuidmap nc haproxy socat rsync python3; do
	command -v "$c" >/dev/null 2>&1 || missing+=("$c")
done
{ command -v genisoimage >/dev/null 2>&1 || command -v mkisofs >/dev/null 2>&1 || command -v xorriso >/dev/null 2>&1; } ||
	missing+=("ISO tool (one of genisoimage / mkisofs / xorriso)")
# virtiofsd and UEFI firmware mirror the daemon's own lookups exactly
# (internal/build FindVirtiofsd / UEFICodeCandidates): PATH first, then the
# distro packaging paths — a PATH-only probe would cry "missing" on every
# Ubuntu host, because the virtiofsd package installs /usr/lib/qemu/virtiofsd.
{ command -v virtiofsd >/dev/null 2>&1 || [ -x /usr/libexec/virtiofsd ] || [ -x /usr/lib/qemu/virtiofsd ]; } ||
	missing+=("virtiofsd")
firmware_ok=0
for f in "${OVMF_CODE_SOURCE:-}" /usr/share/OVMF/OVMF_CODE_4M.fd /usr/share/OVMF/OVMF_CODE.fd /usr/share/qemu/OVMF_CODE_4M.fd /usr/share/edk2/ovmf/OVMF_CODE_4M.fd /usr/share/ovmf/OVMF_CODE.fd /usr/share/ovmf/OVMF.fd; do
	[ -n "$f" ] && [ -r "$f" ] && firmware_ok=1 && break
done
[ "$firmware_ok" -eq 1 ] || missing+=("UEFI firmware (ovmf)")
if [ "${#missing[@]}" -gt 0 ]; then
	say "MISSING: ${missing[*]}"
	say ""
	say "This installer never runs sudo. Run exactly this, then re-run the installer:"
	say "  $APT_LINE"
	if [ "$DRY_RUN" -eq 1 ]; then
		say "(dry-run: gaps never stop the narration — a real run would end here)"
	else
		exit 1
	fi
fi
if [ "$DRY_RUN" -eq 1 ]; then
	# Deterministic narration of the guidance a gap produces, so the pinned
	# contract test always sees the canonical package list.
	printf 'dry-run: %s\n' "$APT_LINE"
fi
if [ "${#missing[@]}" -eq 0 ]; then
	say "prereqs present."
fi

# /dev/kvm: advisory — the daemon's diagnostics say the same in prose.
if [ -e /dev/kvm ] && [ -r /dev/kvm ] && [ -w /dev/kvm ]; then
	say "/dev/kvm: usable."
else
	say "/dev/kvm: NOT usable for $USER_NAME. If the device exists, join the group (new shell afterwards):"
	say "  sudo usermod -aG kvm $USER_NAME"
	say "No KVM at all? The daemon runs emulated with SANDBOX_ACCEL=tcg (slow but honest)."
fi

# Docker: advisory — and this installer never installs it. Rootless first
# for security; a system (rootful) Docker is detected and used if present.
DOCKER_SOCK=""      # the rootless socket when one exists
DOCKER_STATE=""     # rootless | rootful | none
if [ -S "/run/user/${USER_UID}/docker.sock" ]; then
	DOCKER_STATE=rootless
	DOCKER_SOCK="/run/user/${USER_UID}/docker.sock"
elif [ -S "$USER_HOME/.docker/run/docker.sock" ]; then
	DOCKER_STATE=rootless
	DOCKER_SOCK="$USER_HOME/.docker/run/docker.sock"
elif systemctl --user is-enabled docker.socket 2>/dev/null | grep -qx enabled; then
	DOCKER_STATE=rootless # enabled but not up yet; the socket lands at %t/docker.sock
	DOCKER_SOCK="/run/user/${USER_UID}/docker.sock"
elif [ -S /var/run/docker.sock ]; then
	DOCKER_STATE=rootful
else
	DOCKER_STATE=none
fi
case "$DOCKER_STATE" in
rootless) say "Docker: rootless detected for $USER_NAME ($DOCKER_SOCK) — DOCKER_HOST will be wired into the service automatically." ;;
rootful)
	say "Docker: a system (rootful) daemon is present at /var/run/docker.sock."
	if [ ! -w /var/run/docker.sock ]; then
		say "  You cannot access it yet. Either grant group access:"
		say "    sudo usermod -aG docker $USER_NAME   # new shell needed; NOTE: that group is root-equivalent on this host"
		say "  or — recommended for this appliance — set up rootless Docker instead (next run detects it and wires it):"
		say "    https://docs.docker.com/engine/security/rootless/"
	fi
	;;
none)
	say "Docker: none found. The web-pipe services (SearXNG, Tor, reader) and the Docker add-on need one."
	say "  RECOMMENDED: rootless Docker — the daemon stays per-user, no root-equivalent"
	say "  system service:"
	say "    1. install Docker Engine:   curl -fsSL https://get.docker.com | sudo sh"
	say "    2. enable rootless mode for $USER_NAME:   dockerd-rootless-setuptool.sh install"
	say "       then: systemctl --user enable docker"
	say "    docs: https://docs.docker.com/engine/security/rootless/"
	say "  (A system-wide docker.io/docker-ce install works too, but adds the root-equivalent 'docker' group;"
	say "   re-run this installer afterwards and it wires whatever socket it finds.)"
	;;
esac

# ---- user section: daemon binary -------------------------------------------
if [ "$DEV_BUILD" -eq 1 ]; then
	say "==> Daemon binary (dev: built from the checkout hosting this script)"
	if [ -z "$script_dir" ] || [ ! -f "$script_dir/cmd/agentsandboxd/main.go" ]; then
		die "--dev builds the daemon from the checkout that hosts this script — git clone the branch and run ./install.sh --dev from inside it (the curl one-liner has no checkout to build from)"
	fi
else
	say "==> Daemon binary ($ASSET_NAME + $SUMS_NAME from $RELEASE_BASE)"
fi
ensure_user_dir "$USER_BIN"
old_version="(not installed)"
if [ "$DRY_RUN" -eq 0 ] && [ -x "$USER_BIN/$BINARY_NAME" ]; then
	old_version=$("$USER_BIN/$BINARY_NAME" --version 2>/dev/null || echo "unknown")
fi
if [ "$DRY_RUN" -eq 1 ]; then
	tmp_bin="$USER_BIN/.${BINARY_NAME}.install.XXXXXX" # narrated placeholder only
else
	# mktemp in the target dir: unpredictable name (no PID-guessable,
	# symlink-followable staging path) AND same-filesystem later rename.
	tmp_bin=$(mktemp -p "$USER_BIN" ".${BINARY_NAME}.install.XXXXXX") ||
		die "create a staging file in $USER_BIN"
fi
if [ "$DEV_BUILD" -eq 1 ]; then
	# Deliberately unstamped: main.version stays "dev", so the panel's own
	# update check answers "Development build — update unavailable"
	# (internal/api/update.go refuses "dev"). A dev install is never
	# silently replaced by a GitHub Release; the update path is re-running
	# this command after a git pull.
	if [ "$DRY_RUN" -eq 1 ]; then
		printf 'dry-run: go build -C %s -o %s ./cmd/agentsandboxd (no version stamp: "dev")\n' "$script_dir" "$tmp_bin"
	else
		go_bin=$(find_go) ||
			die "--dev needs a Go toolchain (>= 1.21; an older Go fetches the pinned 1.23 toolchain automatically). Install one (https://go.dev/dl unpacked to /usr/local/go works) or pass its path with --go PATH"
		if [ ! -x "$go_bin" ]; then
			die "--go: $go_bin is not an executable Go binary"
		fi
		say "building with $("$go_bin" version 2>/dev/null || echo "$go_bin")"
		if ! "$go_bin" build -C "$script_dir" -o "$tmp_bin" ./cmd/agentsandboxd; then
			die "the dev build failed — nothing was installed"
		fi
	fi
else
	fetch "$RELEASE_BASE/$ASSET_NAME" "$tmp_bin"
	fetch "$RELEASE_BASE/$SUMS_NAME" "$tmp/$SUMS_NAME"
fi
if [ "$DRY_RUN" -eq 1 ]; then
	if [ "$DEV_BUILD" -eq 0 ]; then
		printf 'dry-run: verify sha256 of %s against %s (basename-exact line, refuse on mismatch)\n' "$ASSET_NAME" "$SUMS_NAME"
	fi
	printf 'dry-run: chmod 0755, then mv -f -> %s/%s (same-filesystem atomic swap)\n' "$USER_BIN" "$BINARY_NAME"
	if [ "$DEV_BUILD" -eq 1 ]; then
		printf 'dry-run: write %s/.local/share/agent-sandbox/deploy.stamp (branch/commit/checkout/deployed)\n' "$USER_HOME"
	fi
else
	if [ "$DEV_BUILD" -eq 1 ]; then
		git_ref=$(git -C "$script_dir" rev-parse --abbrev-ref HEAD 2>/dev/null || echo "checkout")
		git_sha=$(git -C "$script_dir" rev-parse --short HEAD 2>/dev/null || echo "?")
		say "built from $git_ref@$git_sha: sha256 $(sha256sum "$tmp_bin" | cut -d' ' -f1)"
		if [ "$git_ref" = "HEAD" ]; then
			say "WARNING: this checkout is detached — the stamp records branch=HEAD; the panel tracks it, but upgrades refuse until you check out a branch."
		fi
	else
		verify_sha256 "$tmp_bin" "$tmp/$SUMS_NAME"
	fi
	chmod 0755 "$tmp_bin"
	new_version=$("$tmp_bin" --version 2>/dev/null || echo "unknown")
	# same-filesystem rename: an atomic swap, mirroring internal/update's
	# swap — a crash leaves either the old binary or the new one.
	mv -f "$tmp_bin" "$USER_BIN/$BINARY_NAME"
	tmp_bin=""
	say "Daemon binary: $old_version -> $new_version (installed as $USER_BIN/$BINARY_NAME)"
	if [ "$DEV_BUILD" -eq 1 ]; then
		# The deploy manifest (internal/update/branch.go reads it): which
		# branch this build came from, where the checkout lives, when. The
		# panel's About card tracks it and the upgrade button acts on it.
		# Written AFTER the successful swap: a failed build must not leave a
		# stamp claiming a deploy.
		stamp_dir="$USER_HOME/.local/share/agent-sandbox"
		mkdir -p "$stamp_dir"
		printf 'branch=%s\ncommit=%s\ncheckout=%s\ndeployed=%s\n' \
			"$git_ref" "$git_sha" "$script_dir" "$(date -u +%Y-%m-%dT%H:%M:%SZ)" \
			> "$stamp_dir/deploy.stamp"
		say "Dev build: the panel's update card tracks this branch — Check branch / Upgrade now. Manual path: git pull && ./install.sh --dev"
	fi
fi

# ---- user section: OCI registry binary --------------------------------------
say "==> OCI registry binary (distribution v$REGISTRY_VERSION)"
if [ "$DRY_RUN" -eq 0 ] && { command -v registry >/dev/null 2>&1 || [ -x "$USER_BIN/registry" ]; }; then
	say "registry already present: $(command -v registry 2>/dev/null || echo "$USER_BIN/registry") — left alone"
else
	if [ "$DRY_RUN" -eq 1 ]; then
		printf 'dry-run: fetch %s (only if no registry is in PATH or %s)\n' "$REGISTRY_URL" "$USER_BIN"
		printf 'dry-run: tar --no-same-owner -xzf (tarball) -C (temp) registry; check plain non-symlink file; chmod 0755; mv -f -> %s/registry\n' "$USER_BIN"
	else
		fetch "$REGISTRY_URL" "$tmp/registry.tar.gz"
		if ! tar --no-same-owner -xzf "$tmp/registry.tar.gz" -C "$tmp" registry; then
			die "could not extract ./registry from the registry tarball — install the registry yourself (see README)"
		fi
		if [ ! -f "$tmp/registry" ] || [ -L "$tmp/registry" ]; then
			die "the registry tarball did not contain a plain ./registry file — install the registry yourself (see README)"
		fi
		chmod 0755 "$tmp/registry"
		mv -f "$tmp/registry" "$USER_BIN/registry"
		say "registry installed as $USER_BIN/registry"
	fi
fi

# ---- user section: systemd user unit ----------------------------------------
say "==> systemd user unit ($UNIT_NAME)"
# Trust the sibling deploy/ copy only when script_dir (computed once, early)
# is set — i.e. this script ran from a real file next to its repo. A script
# piped in by curl has no script_dir and must NOT trust any checkout in the
# current directory: it fetches the unit from the raw URL instead.
unit_src=""
if [ -n "$script_dir" ] && [ -f "$script_dir/deploy/$UNIT_NAME" ]; then
	unit_src="$script_dir/deploy/$UNIT_NAME"
	if [ "$DRY_RUN" -eq 1 ]; then
		say "dry-run: unit source: local repo file $unit_src"
	fi
else
	unit_src="$tmp/$UNIT_NAME"
	fetch "$RAW_BASE/deploy/$UNIT_NAME" "$unit_src"
fi
ensure_user_dir "$UNIT_DIR"
if [ "$DRY_RUN" -eq 1 ]; then
	printf 'dry-run: install -m 0644 -T %s %s/%s (installed verbatim: %%h expands at systemd runtime)\n' "$unit_src" "$UNIT_DIR" "$UNIT_NAME"
else
	if [ -e "$UNIT_DIR/$UNIT_NAME" ] && [ ! -w "$UNIT_DIR/$UNIT_NAME" ]; then
		# Root-owned leftover from the old root-mode installer: removing it
		# works because the DIRECTORY belongs to the invoking user, and the
		# fresh install below then lands owned by them.
		rm -f "$UNIT_DIR/$UNIT_NAME" ||
			die "cannot replace $UNIT_DIR/$UNIT_NAME (it is root-owned and so is its directory). Remove it yourself: sudo rm $UNIT_DIR/$UNIT_NAME — then re-run the installer"
	fi
	install -m 0644 -T "$unit_src" "$UNIT_DIR/$UNIT_NAME"
fi

# ---- rootless Docker auto-wiring --------------------------------------------
# If a rootless Docker was detected for this user, write a drop-in that sets
# DOCKER_HOST so the daemon starts pointed at the right socket — no manual
# unit editing. A system /var/run/docker.sock needs no wiring (it is the
# default). With no Docker at all, a drop-in left by an earlier run is
# removed, so this section converges. The unit file's commented placeholder
# lines stay untouched: the update contract pins them verbatim, and a
# drop-in survives unit reinstallation and lets systemd expand %t/%h itself.
CONF_DIR="$UNIT_DIR/${UNIT_NAME}.d"
CONF_FILE="$CONF_DIR/10-docker-host.conf"
WIRE_SPEC=""
case "$DOCKER_STATE" in
rootless)
	# DOCKER_HOST must carry the unix:// scheme: a bare path is parsed by
	# the docker CLI as a PATH ON tcp://localhost:2375 (proved live on
	# 29.x), so the scheme-less form — the same shape the bash-era unit
	# comment carried — silently points at a nonexistent TCP endpoint.
	# %t expands to $XDG_RUNTIME_DIR (/run/user/<uid>) — where the runtime
	# socket lives; the ~/.docker/run variant gets the %h form.
	if [ "$DOCKER_SOCK" = "$USER_HOME/.docker/run/docker.sock" ]; then
		WIRE_SPEC='unix://%h/.docker/run/docker.sock'
	else
		WIRE_SPEC='unix://%t/docker.sock'
	fi
	;;
esac
if [ "$DRY_RUN" -eq 1 ]; then
	printf 'dry-run: if rootless Docker (detected above): write %s ([Service] Environment=DOCKER_HOST=unix://%%t/docker.sock — scheme included: bare paths parse as TCP); rootful/none: no wiring, and drop any stale %s\n' "$CONF_FILE" "$CONF_FILE"
elif [ -n "$WIRE_SPEC" ]; then
	ensure_user_dir "$CONF_DIR"
	printf '[Service]\n# wired by install.sh: rootless Docker detected for this user\nEnvironment=DOCKER_HOST=%s\n' "$WIRE_SPEC" >"$CONF_FILE"
	say "Rootless Docker wired: DOCKER_HOST=$WIRE_SPEC via $CONF_FILE (no manual edit needed)"
elif [ -f "$CONF_FILE" ]; then
	rm -f "$CONF_FILE"
	rmdir "$CONF_DIR" 2>/dev/null
	say "Removed a stale DOCKER_HOST drop-in ($CONF_FILE): this run detected no rootless Docker."
fi

# ---- enable + linger + start -------------------------------------------------
say "==> Enable and start the user service"
# Linger keeps the service running without a login. Enabling one's own
# linger needs no root on modern polkit (set-self-linger); if this refuses,
# print the sudo command rather than pretending to fix it.
if [ "$DRY_RUN" -eq 1 ]; then
	printf 'dry-run: loginctl enable-linger %s (prints the sudo fallback if polkit refuses)\n' "$USER_NAME"
elif loginctl enable-linger "$USER_NAME" 2>/dev/null; then
	say "linger: on"
else
	say "linger: refused to $USER_NAME — run this yourself, then re-run the installer:"
	say "  sudo loginctl enable-linger $USER_NAME"
fi
as_user() { # as_user COMMAND_STRING (we already run as the service user)
	if [ "$DRY_RUN" -eq 1 ]; then
		printf 'dry-run: %s\n' "$*"
	else
		bash -c "$*"
	fi
}
as_user "systemctl --user daemon-reload"
if ! as_user "systemctl --user enable $UNIT_NAME"; then
	# The usual cause: a transient unit (systemd-run, common on dev boxes)
	# of the same name shadows the installed unit file, and systemd refuses
	# to enable it. Name the fix instead of dying on systemd's raw message.
	say "Could not enable $UNIT_NAME. If the error above says it is transient or generated, a dev-mode (systemd-run) unit of the same name is shadowing the installed one. Remove it and re-run the installer:"
	say "  systemctl --user stop $UNIT_NAME   # then re-run this installer"
	exit 1
fi
as_user "systemctl --user restart $UNIT_NAME"

# ---- honest closing notes -----------------------------------------------------
host_ip=$(hostname -I 2>/dev/null | awk '{print $1}')
[ -n "$host_ip" ] || host_ip="localhost"
say ""
say "Done. The panel:"
say "  http://${host_ip}:${PANEL_PORT}/    (http://localhost:${PANEL_PORT}/ on this machine)"
say "First run: open that URL and set the household passphrase."
say "The daemon is a systemd USER service ($UNIT_NAME): it self-updates later"
say "without root, and VMs outlive daemon restarts (KillMode=process)."
say "Check it with: systemctl --user status $UNIT_NAME"
say ""
case "$DOCKER_STATE" in
rootless) say "Docker: DOCKER_HOST is wired for your rootless daemon — the web services come up on it automatically." ;;
rootful) say "Docker: the service will use the system socket /var/run/docker.sock (make sure this user can access it; rootless is the safer choice)." ;;
none) say "Docker note: none detected, so the web-pipe services stay down until you install one — the guidance above names the recommended rootless path; re-run this installer afterwards." ;;
esac
say "Prereq changes later: re-run the same one-liner (it only probes and prints)."
