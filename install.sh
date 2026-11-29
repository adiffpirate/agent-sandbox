#!/usr/bin/env bash
# install.sh — the root install step for the agent-sandbox web appliance.
#
# Documented one-liner (the $(whoami) is expanded by YOUR shell, before
# sudo runs, so the service user is the account you are sitting in):
#
#   curl -sL https://raw.githubusercontent.com/adiffpirate/agent-sandbox/main/install.sh | sudo -E bash -s - $(whoami)
#
# What it does:
#   1. ROOT section only: apt-get installs the host prereqs the daemon's
#      own diagnostics check (every non-advisory row of
#      internal/build/prereqs.go), adds the service user to the kvm group,
#      and — with --with-docker — installs Docker and says out loud what
#      the docker group means.
#   2. Service-user-owned section: the daemon binary (fetched from GitHub
#      Releases, sha256-verified against SHA256SUMS.txt) and the
#      distribution OCI registry land in ~/.local/bin of the SERVICE USER;
#      the systemd USER unit goes to ~/.config/systemd/user/; the unit is
#      enabled and started in the user's own systemd instance (runuser),
#      and loginctl enable-linger keeps it running without a login.
#   No root inside the user section, no sudo calls in the script itself.
#
# The names below mirror internal/update/update.go — BinaryName, UnitName,
# AssetName, SumsName are the cross-task contract: this installer drops
# ~/.local/bin/<BinaryName> + <UnitName>, and the daemon's self-update
# swaps and restarts exactly those. internal/update/install_contract_test.go
# pins the unit file and these names; never rename on one side only.
#
# Assumes an apt-based Ubuntu 22.04/24.04 host (apt-get, runuser, loginctl).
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

# One apt package per non-advisory prereq row of internal/build/prereqs.go:
#   curl→curl  ssh+ssh-keygen→openssh-client  qemu-system-x86_64→qemu-system-x86
#   qemu-img→qemu-utils  newuidmap→uidmap  nc→netcat-openbsd  haproxy→haproxy
#   socat→socat  rsync→rsync  python3→python3  ISO tool→xorriso
#   virtiofsd→virtiofsd  UEFI firmware→ovmf  (registry binary: tarball below;
#   /dev/kvm: kvm group, added as root below; docker: advisory, --with-docker)
APT_PACKAGES=(
	curl openssh-client qemu-system-x86 qemu-utils ovmf virtiofsd
	haproxy socat xorriso uidmap rsync python3 netcat-openbsd
)
# --with-docker. The daemon only needs the docker CLI + daemon (no compose
# calls in the Go code), so docker.io is the honest minimal set: it exists
# on Ubuntu 22.04 and 24.04 and pulls in containerd. (`docker compose` as a
# CLI plugin is a separate apt package, e.g. docker-compose-v2 on 24.04;
# not installed here because the appliance never invokes it.)
DOCKER_PACKAGES=(docker.io)

usage() {
	cat <<'EOF'
usage: install.sh [OPTIONS] [SERVICE_USER]

Root install step for the agent-sandbox appliance. Intended to run as:

  curl -sL https://raw.githubusercontent.com/adiffpirate/agent-sandbox/main/install.sh | sudo -E bash -s - $(whoami)

SERVICE_USER names the account that will run the daemon (default:
$SUDO_USER). The apt/prereq part needs root; everything else installs
into that user's home and runs their systemd USER unit.

options:
  --with-docker   also apt-install Docker and add the service user to the
                  docker group (this group is root-equivalent — see the
                  note the script prints)
  --dry-run       print every step it would run; installs nothing, uses no
                  network
  --help, -h      this text
EOF
}

say() { printf '%s\n' "$*"; }
die() { printf 'install.sh: %s\n' "$*" >&2; exit 1; }

run() {
	if [ "$DRY_RUN" -eq 1 ]; then
		printf 'dry-run: %s\n' "$*"
	else
		"$@"
	fi
}

fetch() { # fetch URL DEST
	if [ "$DRY_RUN" -eq 1 ]; then
		printf 'dry-run: curl -fsSL -o %s %s\n' "$2" "$1"
		return 0
	fi
	curl -fsSL --retry 3 -o "$2" "$1"
}

# as_service runs a shell command string as the service user's systemd
# instance needs to see it (systemctl --user must talk to the user's own
# manager, never root's).
as_service() { # as_service COMMAND_STRING
	local cmd="$1"
	if [ "$DRY_RUN" -eq 1 ]; then
		printf 'dry-run: as %s: %s\n' "$SERVICE_USER" "$cmd"
		return 0
	fi
	if [ "$EUID" -eq 0 ]; then
		runuser -l "$SERVICE_USER" -c "XDG_RUNTIME_DIR=/run/user/${SERVICE_UID} DBUS_SESSION_BUS_ADDRESS=unix:///run/user/${SERVICE_UID}/bus $cmd"
	else
		bash -c "$cmd"
	fi
}

# ensure_user_dir creates a directory in the service user's home owned by
# them (root creates it, the user owns it).
ensure_user_dir() { # ensure_user_dir PATH
	if [ "$DRY_RUN" -eq 1 ]; then
		printf 'dry-run: mkdir -p %s (owner %s)\n' "$1" "$SERVICE_USER"
		return 0
	fi
	mkdir -p "$1"
	if [ "$EUID" -eq 0 ]; then
		chown "${SERVICE_UID}:${SERVICE_UID}" "$1"
	fi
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

SERVICE_USER=""
WITH_DOCKER=0
DRY_RUN=0
while [ $# -gt 0 ]; do
	case "$1" in
	--help | -h)
		usage
		exit 0
		;;
	--dry-run) DRY_RUN=1 ;;
	--with-docker) WITH_DOCKER=1 ;;
	-*)
		printf 'install.sh: unknown option: %s\n' "$1" >&2
		usage >&2
		exit 2
		;;
	*)
		if [ -n "$SERVICE_USER" ]; then
			die "more than one service user given ('$SERVICE_USER' then '$1')"
		fi
		SERVICE_USER="$1"
		;;
	esac
	shift
done

if [ "$EUID" -eq 0 ]; then
	SERVICE_USER="${SERVICE_USER:-${SUDO_USER:-}}"
	if [ -z "$SERVICE_USER" ]; then
		if [ "$DRY_RUN" -eq 1 ]; then
			SERVICE_USER="$(id -un)"
			say "dry-run: no service user given; narrating the steps for $(id -un)"
		else
			die "running as root with no service user to install for — run the one-liner as: curl -sL ${RAW_BASE}/install.sh | sudo -E bash -s - $(whoami)"
		fi
	fi
else
	SERVICE_USER="${SERVICE_USER:-$(id -un)}"
	if [ "$DRY_RUN" -eq 0 ]; then
		die "the prereq step needs root. Run the documented one-liner with sudo: curl -sL ${RAW_BASE}/install.sh | sudo -E bash -s - $(id -un)"
	fi
fi
# Shape guard before the name reaches id/usermod/runuser (POSIX-ish account
# names only; the trailing $ covers home-dir service accounts like gitlab-runner$).
if ! [[ "$SERVICE_USER" =~ ^[a-z_][a-z0-9_-]*\$?$ ]]; then
	die "service user '$SERVICE_USER' is not a plausible local account name (want ^[a-z_][a-z0-9_-]*\$?\$)"
fi
if ! SERVICE_UID=$(id -u "$SERVICE_USER" 2>/dev/null); then
	die "user '$SERVICE_USER' does not exist on this host — pass the account that should run the panel"
fi
SERVICE_HOME=$(getent passwd "$SERVICE_UID" | cut -d: -f6)
if [ "${SERVICE_HOME:0:1}" != "/" ]; then
	die "cannot find a sane home directory for user '$SERVICE_USER' (got '${SERVICE_HOME:-nothing}')"
fi

USER_BIN="$SERVICE_HOME/.local/bin"
UNIT_DIR="$SERVICE_HOME/.config/systemd/user"

tmp=$(mktemp -d)
tmp_bin=""
# Clean the staging binary too: a failed fetch/mv must not leave a
# root-written file in the user's bin dir (rm tolerates it being absent
# after the successful mv, and unset before the binary section starts).
trap 'rm -rf "$tmp" ${tmp_bin:+"$tmp_bin"}' EXIT

# ---- root section: host prereqs (the only part that needs root) ----------
say "==> Host prereqs (apt)"
packages=("${APT_PACKAGES[@]}")
if [ "$WITH_DOCKER" -eq 1 ]; then
	packages+=("${DOCKER_PACKAGES[@]}")
fi
run env DEBIAN_FRONTEND=noninteractive apt-get update
run env DEBIAN_FRONTEND=noninteractive apt-get install -y "${packages[@]}"
if getent group kvm >/dev/null 2>&1; then
	run usermod -aG kvm "$SERVICE_USER"
	say "(new group memberships like kvm take effect at the next login; the daemon's diagnostics will say if /dev/kvm is still off-limits)"
else
	say "no 'kvm' group on this host yet — /dev/kvm access needs it (the qemu packages create it); re-run this one-liner after a boot that loaded kvm."
fi
if [ "$WITH_DOCKER" -eq 1 ]; then
	run usermod -aG docker "$SERVICE_USER"
	say "NOTE: the docker group is root-equivalent on the host — the spec says it plainly: joining it lets the service user's processes act as root on this machine. You asked for --with-docker, so '$SERVICE_USER' was added to it."
else
	say "Docker was not installed. The Docker add-on needs it: re-run with --with-docker (joining the docker group is root-equivalent on the host — decide on purpose)."
fi

# ---- service-user section: daemon binary ----------------------------------
say "==> Daemon binary ($ASSET_NAME + $SUMS_NAME from $RELEASE_BASE)"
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
fetch "$RELEASE_BASE/$ASSET_NAME" "$tmp_bin"
fetch "$RELEASE_BASE/$SUMS_NAME" "$tmp/$SUMS_NAME"
if [ "$DRY_RUN" -eq 1 ]; then
	printf 'dry-run: verify sha256 of %s against %s (basename-exact line, refuse on mismatch)\n' "$ASSET_NAME" "$SUMS_NAME"
	printf 'dry-run: chmod 0755 + chown %s %s, then mv -f -> %s/%s (same-filesystem atomic swap)\n' "$SERVICE_USER" "$tmp_bin" "$USER_BIN" "$BINARY_NAME"
else
	verify_sha256 "$tmp_bin" "$tmp/$SUMS_NAME"
	chmod 0755 "$tmp_bin"
	if [ "$EUID" -eq 0 ]; then
		chown "${SERVICE_UID}:${SERVICE_UID}" "$tmp_bin"
	fi
	new_version=$("$tmp_bin" --version 2>/dev/null || echo "unknown")
	# same-filesystem rename: an atomic swap, mirroring internal/update's
	# swap — a crash leaves either the old binary or the new one.
	mv -f "$tmp_bin" "$USER_BIN/$BINARY_NAME"
	say "Daemon binary: $old_version -> $new_version (installed as $USER_BIN/$BINARY_NAME)"
fi

# ---- service-user section: OCI registry binary ----------------------------
say "==> OCI registry binary (distribution v$REGISTRY_VERSION)"
if [ "$DRY_RUN" -eq 0 ] && { command -v registry >/dev/null 2>&1 || [ -x "$USER_BIN/registry" ]; }; then
	say "registry already present: $(command -v registry 2>/dev/null || echo "$USER_BIN/registry") — left alone"
else
	if [ "$DRY_RUN" -eq 1 ]; then
		printf 'dry-run: fetch %s (only if no registry is in PATH or %s)\n' "$REGISTRY_URL" "$USER_BIN"
		printf 'dry-run: tar --no-same-owner -xzf (tarball) -C (temp) registry; check plain non-symlink file; chmod 0755 + chown %s; mv -f -> %s/registry\n' "$SERVICE_USER" "$USER_BIN"
	else
		fetch "$REGISTRY_URL" "$tmp/registry.tar.gz"
		if ! tar --no-same-owner -xzf "$tmp/registry.tar.gz" -C "$tmp" registry; then
			die "could not extract ./registry from the registry tarball — install the registry yourself (see README)"
		fi
		if [ ! -f "$tmp/registry" ] || [ -L "$tmp/registry" ]; then
			die "the registry tarball did not contain a plain ./registry file — install the registry yourself (see README)"
		fi
		chmod 0755 "$tmp/registry"
		if [ "$EUID" -eq 0 ]; then
			chown "${SERVICE_UID}:${SERVICE_UID}" "$tmp/registry"
		fi
		mv -f "$tmp/registry" "$USER_BIN/registry"
		say "registry installed as $USER_BIN/registry"
	fi
fi

# ---- service-user section: systemd user unit ------------------------------
say "==> systemd user unit ($UNIT_NAME)"
# Only trust a sibling deploy/ copy when the script itself was run from a
# real file. If it arrived via stdin (the curl one-liner), do NOT trust any
# repo checkout sitting in the current directory — fetch the unit from the
# same raw URL the one-liner served this script.
script_dir=""
main_src="${BASH_SOURCE[0]:-$0}"
if [ -n "$main_src" ] && [ -f "$main_src" ]; then
	script_dir=$(cd -- "$(dirname -- "$main_src")" 2>/dev/null && pwd) || script_dir=""
fi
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
ensure_user_dir "$SERVICE_HOME/.config"
ensure_user_dir "$SERVICE_HOME/.config/systemd"
ensure_user_dir "$UNIT_DIR"
if [ "$DRY_RUN" -eq 1 ]; then
	printf 'dry-run: install -m 0644 -T %s %s/%s; chown %s (installed verbatim: %%h expands at systemd runtime)\n' "$unit_src" "$UNIT_DIR" "$UNIT_NAME" "$SERVICE_USER"
else
	install -m 0644 -T "$unit_src" "$UNIT_DIR/$UNIT_NAME"
	if [ "$EUID" -eq 0 ]; then
		chown "${SERVICE_UID}:${SERVICE_UID}" "$UNIT_DIR/$UNIT_NAME"
	fi
fi

# ---- service-user section: enable + linger + start ------------------------
say "==> Enable and start the user service"
# Linger first: it creates the user's runtime dir and starts their systemd
# user manager, so the systemctl --user calls below have a bus to talk to.
run loginctl enable-linger "$SERVICE_USER"
as_service "systemctl --user daemon-reload"
as_service "systemctl --user enable $UNIT_NAME"
as_service "systemctl --user restart $UNIT_NAME"

# ---- honest closing notes --------------------------------------------------
host_ip=$(hostname -I 2>/dev/null | awk '{print $1}')
[ -n "$host_ip" ] || host_ip="localhost"
say ""
say "Done. The panel:"
say "  http://${host_ip}:${PANEL_PORT}/    (http://localhost:${PANEL_PORT}/ on this machine)"
say "First run: open that URL and set the household passphrase."
say "The daemon is a systemd USER service ($UNIT_NAME, lingering on): it starts"
say "at boot without a login and self-updates later without root from the panel."
say "Check it with: systemctl --user status $UNIT_NAME (as $SERVICE_USER)"
say ""
say "Docker note: the daemon reaches Docker through DOCKER_HOST when it is set."
say "If you use rootless Docker, uncomment the commented Environment=DOCKER_HOST="
say "line in $UNIT_DIR/$UNIT_NAME and set it to your rootless socket — commonly"
say "/run/user/${SERVICE_UID}/docker.sock — then run (as $SERVICE_USER):"
say "  systemctl --user daemon-reload && systemctl --user restart $UNIT_NAME"
say "Prereq changes later: re-run the same one-liner."
