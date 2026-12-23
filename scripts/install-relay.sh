#!/usr/bin/env bash
#
# SquadVoice private relay: installer and manager (Linux x86_64).
#
# What it does
#   Fresh server: asks how the relay should run, then installs it either
#     1) as a hardened systemd service under its own unprivileged user (the
#        binary is checked against the release checksums), or
#     2) in a Docker container (the published image, volume for the state),
#   opens the UDP port in the firewall (ufw or firewalld, if you agree),
#   initialises the relay and prints its address and a claim code.
#   Already installed: shows a menu (update, status, address, new claim code,
#   live logs, restart, uninstall) for whichever method is installed.
#
# One-liner (on the server):
#   curl -fsSL https://github.com/ahmadyazdanii/squad-voice/releases/latest/download/install-relay.sh | sudo bash
#   wget -qO- https://github.com/ahmadyazdanii/squad-voice/releases/latest/download/install-relay.sh | sudo bash
#
# Read it first (recommended): download it, read it, then run it.
#   curl -fsSLo install-relay.sh https://github.com/ahmadyazdanii/squad-voice/releases/latest/download/install-relay.sh
#   less install-relay.sh
#   sudo bash install-relay.sh
#
# The script is also listed in SHA256SUMS.txt of every release and covered by
# the release's build provenance attestation.
#
# It never writes the relay address or the claim code to a file or a log: they
# are shown on the terminal only. Data is never deleted without the explicit
# word `delete` (menu) or --purge. It never runs third-party install scripts:
# missing tools come from your distribution's own packages.
#
# Options (all optional; run with --help for the list).
set -euo pipefail

REPO="ahmadyazdanii/squad-voice"
SVC="squadvoice-relay"
USR="squadvoice-relay"
DATA="/var/lib/squadvoice-relay"
BIN="/usr/local/bin/squadvoice-relay"
UNIT="/etc/systemd/system/squadvoice-relay.service"
ASSET="squadvoice-relay-linux-amd64"
DEFAULT_PORT=7788
CT="squadvoice-relay"                          # container name
VOL="squadvoice-relay"                         # docker volume
IMG_REPO="ghcr.io/ahmadyazdanii/squadvoice-relay"
CT_BIN="/usr/local/bin/squadvoice-relay"       # binary inside the image

# Options (set by parse_args).
ACTION=""
YES=0
VERSION=""
BINARY=""
PUBLIC=""
PORT=""
NO_FIREWALL=0
PURGE=0
METHOD=""
IMAGE=""

# State.
HAVE_TTY=0
HAVE_SYSTEMD=0
PM=""
DISTRO="Linux"
DISTRO_ID=""
TMP=""
TAG=""
LATEST_TAG=""
REPLY=""
ADDRESS=""
CLAIM=""
FOUND=""
NEWBIN=""
MISS_PK=()
MISS_NAMES=()
C_BOLD="" C_DIM="" C_RED="" C_GREEN="" C_YELLOW="" C_CYAN="" C_OFF=""

# ---------------------------------------------------------------- output ----

setup_colors() {
  if [ -t 1 ] && [ -z "${NO_COLOR:-}" ]; then
    C_BOLD=$'\033[1m'
    C_DIM=$'\033[2m'
    C_RED=$'\033[31m'
    C_GREEN=$'\033[32m'
    C_YELLOW=$'\033[33m'
    C_CYAN=$'\033[36m'
    C_OFF=$'\033[0m'
  fi
}

step() { printf '\n%s→ %s%s\n' "$C_BOLD$C_CYAN" "$*" "$C_OFF"; }
ok() { printf '  %s✔%s %s\n' "$C_GREEN" "$C_OFF" "$*"; }
info() { printf '    %s%s%s\n' "$C_DIM" "$*" "$C_OFF"; }
warn() { printf '  %s!%s %s\n' "$C_YELLOW" "$C_OFF" "$*" >&2; }
bad() { printf '  %s✖%s %s\n' "$C_RED" "$C_OFF" "$*" >&2; }
die() {
  bad "$*"
  exit 1
}

banner() {
  printf '\n%s  SquadVoice relay%s %s- installer and manager%s\n' "$C_BOLD" "$C_OFF" "$C_DIM" "$C_OFF"
  printf '  %sA private relay for your voice room. Takes about a minute.%s\n' "$C_DIM" "$C_OFF"
}

rule() { printf '%s══════════════════════════════════════════════════════════════%s\n' "$C_GREEN" "$C_OFF"; }

usage() {
  cat <<'EOF'
SquadVoice private relay: installer and manager

Usage: sudo bash install-relay.sh [options]

With no action: installs the relay on a fresh server (asking whether to use a
systemd service or a Docker container), or shows a menu when it is already
installed. Without a terminal and without an action on an installed relay it
only prints the status.

Actions (non-interactive):
  --update             update the installed relay (data is kept)
  --status             show the relay status
  --reset-owner        forget the owner and print a new claim code
  --uninstall          remove the service/container (data is kept)
    --purge            with --uninstall: also delete the data (key, owner, ...)

Options:
  --method systemd|docker
                       how to run the relay (default: ask; --yes: systemd).
                       Also picks which one to manage if both exist.
  --yes                accept the defaults, never ask (needs --public if the
                       address cannot be detected)
  --version vX.Y.Z     install this release instead of the latest
  --binary PATH        systemd: install this local file instead of downloading
                       (offline/CI; the checksum is NOT checked)
  --image REF          docker: use this image instead of
                       ghcr.io/ahmadyazdanii/squadvoice-relay:<version>
                       (not pulled if it exists locally)
  --public HOST[,...]  public IP(s) or name members reach the relay at
  --port N             UDP port (default 7788, 1024 or higher)
  --no-firewall        do not touch the host firewall
  -h, --help           this text

Examples:
  sudo bash install-relay.sh
  sudo bash install-relay.sh --yes --public 203.0.113.5
  sudo bash install-relay.sh --method docker --yes --public 203.0.113.5
  sudo bash install-relay.sh --update --yes
EOF
}

# ----------------------------------------------------------------- input ----

have() { command -v "$1" >/dev/null 2>&1; }

detect_tty() {
  if (exec </dev/tty) 2>/dev/null; then HAVE_TTY=1; fi
}

# prompt_text QUESTION DEFAULT FLAG_HINT -> REPLY
prompt_text() {
  local q=$1 def=$2 hint=$3 ans=""
  if [ "$YES" = 1 ] && [ -n "$def" ]; then
    REPLY=$def
    return 0
  fi
  if [ "$HAVE_TTY" = 0 ]; then
    die "I need to ask \"$q\" but there is no terminal. Pass $hint (and --yes to accept the other defaults)."
  fi
  while true; do
    if [ -n "$def" ]; then
      printf '  %s %s[%s]%s: ' "$q" "$C_BOLD" "$def" "$C_OFF" >/dev/tty
    else
      printf '  %s: ' "$q" >/dev/tty
    fi
    IFS= read -r ans </dev/tty || die "No answer (the terminal was closed)."
    ans=${ans//[[:space:]]/}
    REPLY=${ans:-$def}
    if [ -n "$REPLY" ]; then return 0; fi
  done
}

# confirm QUESTION DEFAULT(y|n): returns 0 for yes. --yes answers yes.
confirm() {
  local q=$1 def=${2:-y} ans="" hint="[Y/n]"
  if [ "$YES" = 1 ]; then return 0; fi
  if [ "$HAVE_TTY" = 0 ]; then
    die "\"$q\" needs an answer but there is no terminal. Re-run with --yes to accept."
  fi
  if [ "$def" = n ]; then hint="[y/N]"; fi
  while true; do
    printf '  %s %s%s%s ' "$q" "$C_BOLD" "$hint" "$C_OFF" >/dev/tty
    IFS= read -r ans </dev/tty || die "No answer (the terminal was closed)."
    case "${ans,,}" in
      y | yes) return 0 ;;
      n | no) return 1 ;;
      "")
        if [ "$def" = y ]; then return 0; fi
        return 1
        ;;
      *) printf '  Please answer y or n.\n' >/dev/tty ;;
    esac
  done
}

# ask_delete WHERE -> REPLY: "delete" only if --purge or typed by the user.
ask_delete() {
  REPLY=""
  if [ "$PURGE" = 1 ]; then
    REPLY=delete
    return 0
  fi
  if [ "$YES" = 1 ] || [ "$HAVE_TTY" = 0 ]; then return 0; fi
  printf '  %sData%s in %s holds the relay key and owner. Deleting it ends this relay for good.\n' "$C_BOLD" "$C_OFF" "$1" >/dev/tty
  printf '  Type "delete" to erase it, or press Enter to keep it: ' >/dev/tty
  IFS= read -r REPLY </dev/tty || REPLY=""
}

# ------------------------------------------------------------- environment --

cleanup() {
  if [ -n "$TMP" ]; then rm -rf -- "$TMP"; fi
}

make_tmp() {
  TMP=$(mktemp -d) || die "Cannot create a temporary directory."
}

preflight() {
  step "Checking this server"
  [ "$(id -u)" = 0 ] || die "This needs root. Re-run with sudo (for example: curl ... | sudo bash)."
  [ "$(uname -s)" = Linux ] || die "This is $(uname -s); the relay installer supports Linux only."
  local arch t
  arch=$(uname -m)
  [ "$arch" = x86_64 ] || die "This server is $arch; the relay is built for x86_64 (AMD64) only."
  if [ -r /etc/os-release ]; then
    # shellcheck source=/dev/null
    DISTRO=$(. /etc/os-release 2>/dev/null && printf '%s' "${PRETTY_NAME:-${ID:-Linux}}")
    # shellcheck source=/dev/null
    DISTRO_ID=$(. /etc/os-release 2>/dev/null && printf '%s' "${ID:-}")
  fi
  if [ -d /run/systemd/system ]; then HAVE_SYSTEMD=1; fi
  for t in apt-get dnf yum zypper; do
    if have "$t"; then
      case $t in
        apt-get) PM=apt ;;
        *) PM=$t ;;
      esac
      break
    fi
  done
  if [ "$HAVE_SYSTEMD" = 1 ]; then
    ok "$DISTRO, x86_64, systemd"
  else
    ok "$DISTRO, x86_64 (no systemd: only the Docker method is possible)"
  fi
}

pkg_install() {
  case $PM in
    apt)
      apt-get update -q
      DEBIAN_FRONTEND=noninteractive apt-get install -y -q "$@"
      ;;
    dnf) dnf install -y -q "$@" ;;
    yum) yum install -y -q "$@" ;;
    zypper) zypper --non-interactive install "$@" ;;
    *) return 1 ;;
  esac
}

# compute_missing: fills MISS_PK / MISS_NAMES for the chosen method.
compute_missing() {
  local need_dl=0
  MISS_PK=()
  MISS_NAMES=()
  if [ "$METHOD" = systemd ]; then
    if ! have runuser; then
      MISS_PK+=(util-linux)
      MISS_NAMES+=(runuser)
    fi
    if ! have install; then
      MISS_PK+=(coreutils)
      MISS_NAMES+=(install)
    fi
    if ! have useradd; then
      case $PM in
        apt) MISS_PK+=(passwd) ;;
        zypper) MISS_PK+=(shadow) ;;
        *) MISS_PK+=(shadow-utils) ;;
      esac
      MISS_NAMES+=(useradd)
    fi
    if [ -z "$BINARY" ]; then
      need_dl=1
      if ! have sha256sum; then
        MISS_PK+=(coreutils)
        MISS_NAMES+=(sha256sum)
      fi
    fi
  elif [ -z "$IMAGE" ] && [ -z "$VERSION" ]; then
    need_dl=1
  fi
  if [ "$need_dl" = 1 ] && ! have curl && ! have wget; then
    MISS_PK+=(curl)
    MISS_NAMES+=("curl or wget")
  fi
}

# ensure_tools: installs what the script needs, after asking.
ensure_tools() {
  compute_missing
  if [ "${#MISS_PK[@]}" -eq 0 ]; then
    ok "Required tools are present"
    return 0
  fi
  warn "Missing tools: ${MISS_NAMES[*]}"
  if [ -z "$PM" ]; then
    die "No supported package manager (apt-get, dnf, yum, zypper) found. Install: ${MISS_PK[*]}"
  fi
  if ! confirm "Install ${MISS_PK[*]} with $PM now?" y; then
    die "Cannot continue without: ${MISS_NAMES[*]}"
  fi
  pkg_install "${MISS_PK[@]}" || die "Installing ${MISS_PK[*]} failed."
  compute_missing
  if [ "${#MISS_PK[@]}" -ne 0 ]; then die "Still missing after the install: ${MISS_NAMES[*]}"; fi
  ok "Tools installed"
}

as_relay() { runuser -u "$USR" -- "$@"; }

is_installed() { [ -e "$BIN" ] || [ -e "$UNIT" ]; }

dir_nonempty() {
  [ -d "$1" ] && [ -n "$(find "$1" -mindepth 1 -maxdepth 1 -print -quit 2>/dev/null)" ]
}

# --- docker helpers ---

dk_exists() { have docker && docker container inspect "$CT" >/dev/null 2>&1; }
dk_volume_exists() { have docker && docker volume inspect "$VOL" >/dev/null 2>&1; }
dk_container_image() { docker inspect -f '{{.Config.Image}}' "$CT" 2>/dev/null; }
dk_running() { [ "$(docker inspect -f '{{.State.Running}}' "$CT" 2>/dev/null || true)" = true ]; }

ensure_docker() {
  local pkg=""
  if ! have docker; then
    case $PM in
      apt) pkg=docker.io ;;
      zypper | yum) pkg=docker ;;
      dnf)
        case $DISTRO_ID in
          fedora) pkg=moby-engine ;;
          *) pkg=docker ;;
        esac
        ;;
      *) die "Docker is not installed and this distribution has no supported package manager. Install Docker from your distribution (docs.docker.com/engine/install) and run this again." ;;
    esac
    warn "Docker is not installed."
    if ! confirm "Install the distribution package '$pkg' with $PM?" y; then
      die "Cannot continue without Docker (or choose the systemd method)."
    fi
    pkg_install "$pkg" || die "Installing $pkg failed. Install Docker from docs.docker.com/engine/install and run this again."
    have docker || die "The docker command is still missing after the install."
    if [ "$HAVE_SYSTEMD" = 1 ]; then systemctl enable --now docker >/dev/null 2>&1 || true; fi
    ok "Docker installed"
  fi
  if ! docker info >/dev/null 2>&1; then
    if [ "$HAVE_SYSTEMD" = 1 ]; then
      systemctl enable --now docker >/dev/null 2>&1 || true
      sleep 2
    fi
    docker info >/dev/null 2>&1 || die "The Docker daemon is not running. Start it and run this again."
  fi
  ok "Docker is ready"
}

# dk_image_ref: image to run (after resolve_tag).
dk_image_ref() {
  if [ -n "$IMAGE" ]; then
    printf '%s' "$IMAGE"
  elif [ -n "$TAG" ]; then
    printf '%s:%s' "$IMG_REPO" "${TAG#v}"
  else
    printf '%s:latest' "$IMG_REPO"
  fi
}

# dk_prepare_image REF: makes sure the image is local.
dk_prepare_image() {
  local ref=$1
  step "Getting the image $ref"
  if [ -n "$IMAGE" ] && docker image inspect "$ref" >/dev/null 2>&1; then
    ok "Using the local image"
    return 0
  fi
  docker pull -q "$ref" >/dev/null || die "Could not pull $ref. Images are published for stable releases only (not betas); check the version, or use the systemd method."
  ok "Image pulled"
}

# dk_run_container IMAGE PORT
dk_run_container() {
  local image=$1 port=$2
  local args=(run -d --name "$CT" --restart unless-stopped -p "$port:$port/udp"
    --read-only --cap-drop ALL --security-opt no-new-privileges
    -v "$VOL:$DATA" "$image" run)
  if [ "$port" != "$DEFAULT_PORT" ]; then args+=(--listen ":$port"); fi
  docker "${args[@]}" >/dev/null
}

# --- method-aware helpers ---

svc_active() {
  if [ "$METHOD" = docker ]; then dk_running; else systemctl is-active --quiet "$SVC"; fi
}

svc_state() {
  if svc_active; then printf 'active'; else printf 'not active'; fi
}

svc_restart() {
  if [ "$METHOD" = docker ]; then docker restart "$CT" >/dev/null; else systemctl restart "$SVC"; fi
}

show_journal() {
  if [ "$METHOD" = docker ]; then
    docker logs --tail 20 "$CT" >&2 || true
  else
    journalctl -u "$SVC" -n 20 --no-pager >&2 || true
  fi
}

# cli SUBCOMMAND [args]: runs a relay command for the managed install.
cli() {
  local sub=$1
  shift
  if [ "$METHOD" = docker ]; then
    if dk_running; then
      docker exec "$CT" "$CT_BIN" "$sub" "$@"
    else
      docker run --rm -v "$VOL:$DATA" "$(dk_container_image)" "$sub" "$@"
    fi
  else
    as_relay "$BIN" "$sub" --data "$DATA" "$@"
  fi
}

installed_version() {
  if [ "$METHOD" = docker ]; then
    cli version 2>/dev/null | awk 'NR == 1 {print $2}' || true
  elif [ -x "$BIN" ]; then
    "$BIN" version 2>/dev/null | awk 'NR == 1 {print $2}' || true
  fi
}

# current_port: the port of the installed relay.
current_port() {
  local p=""
  if [ "$METHOD" = docker ]; then
    p=$(docker inspect -f '{{range $k, $v := .HostConfig.PortBindings}}{{$k}}{{end}}' "$CT" 2>/dev/null || true)
    p=${p%%/*}
  else
    if [ -f "$UNIT" ]; then
      p=$(grep -o -- '--listen :[0-9]*' "$UNIT" 2>/dev/null | head -n 1 | sed 's/.*://' || true)
    fi
    if [ -z "$p" ] && [ -x "$BIN" ] && dir_nonempty "$DATA" && id "$USR" >/dev/null 2>&1; then
      p=$(as_relay "$BIN" status --data "$DATA" 2>/dev/null | awk '/^port:/ {print $2; exit}' || true)
    fi
  fi
  printf '%s' "${p:-$DEFAULT_PORT}"
}

# ---------------------------------------------------------------- download --

fetch() { # URL OUTFILE
  if have curl; then
    curl -fsSL --proto '=https' --tlsv1.2 --retry 3 --connect-timeout 15 -o "$2" "$1"
  elif have wget; then
    wget -q --https-only --tries=3 --timeout=30 -O "$2" "$1"
  else
    return 1
  fi
}

# latest_tag: prints the tag of the newest stable release, or fails.
latest_tag() {
  local url="https://github.com/$REPO/releases/latest" final="" tag
  if have curl; then
    final=$(curl -fsSLI --proto '=https' --tlsv1.2 --connect-timeout 15 -o /dev/null -w '%{url_effective}' "$url" 2>/dev/null) || return 1
  elif have wget; then
    final=$({ wget -S --spider --max-redirect=0 --https-only --timeout=30 "$url" 2>&1 || true; } |
      awk 'tolower($1) == "location:" {print $2; exit}')
  else
    return 1
  fi
  final=${final//$'\r'/}
  tag=${final##*/}
  if [[ $tag =~ ^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$ ]]; then
    printf '%s' "$tag"
    return 0
  fi
  return 1
}

release_url() { # FILE
  if [ -n "$TAG" ]; then
    printf 'https://github.com/%s/releases/download/%s/%s' "$REPO" "$TAG" "$1"
  else
    printf 'https://github.com/%s/releases/latest/download/%s' "$REPO" "$1"
  fi
}

# resolve_tag: sets TAG from --version, else the newest release.
resolve_tag() {
  if [ -n "$VERSION" ]; then
    TAG=$VERSION
    return 0
  fi
  if [ -n "$IMAGE" ] || { [ "$METHOD" = systemd ] && [ -n "$BINARY" ]; }; then
    TAG=""
    return 0
  fi
  if TAG=$(latest_tag); then
    return 0
  fi
  TAG=""
  warn "Could not look up the newest version; using 'latest'."
}

# download_verify: downloads the binary and checks it. Sets NEWBIN.
download_verify() {
  local want got
  step "Downloading the relay ${TAG:-(latest)}"
  fetch "$(release_url "$ASSET")" "$TMP/$ASSET" || die "Download failed: $(release_url "$ASSET")"
  fetch "$(release_url SHA256SUMS.txt)" "$TMP/SHA256SUMS.txt" || die "Download failed: $(release_url SHA256SUMS.txt)"
  want=$(awk -v f="$ASSET" '$2 == f || $2 == "*" f {print $1; exit}' "$TMP/SHA256SUMS.txt")
  [[ $want =~ ^[0-9a-f]{64}$ ]] || die "SHA256SUMS.txt has no valid line for $ASSET. Not installing."
  got=$(sha256sum "$TMP/$ASSET" | awk '{print $1}')
  [ "$got" = "$want" ] || die "Checksum MISMATCH for $ASSET (expected $want, got $got). Not installing."
  ok "SHA-256 matches the release checksums"
  if have gh && [ "$YES" = 0 ]; then
    if confirm "gh is installed. Also verify the build provenance (gh attestation verify)?" n; then
      if GH_PROMPT_DISABLED=1 gh attestation verify "$TMP/$ASSET" -R "$REPO"; then
        ok "Build provenance verified"
      elif ! confirm "The attestation check failed (it may need 'gh auth login'). Continue anyway?" n; then
        die "Stopped: provenance not verified."
      fi
    fi
  fi
  NEWBIN="$TMP/$ASSET"
}

# prepare_binary: NEWBIN is either --binary or a verified download.
prepare_binary() {
  if [ -n "$BINARY" ]; then
    warn "Using the local file $BINARY; its checksum is not checked."
    NEWBIN=$BINARY
  else
    download_verify
  fi
}

# ----------------------------------------------------------------- service --

write_unit() { # PORT
  local exec_line="$BIN run --data $DATA"
  if [ "$1" != "$DEFAULT_PORT" ]; then exec_line="$exec_line --listen :$1"; fi
  cat >"$UNIT" <<UNIT_EOF
[Unit]
Description=SquadVoice private relay
After=network-online.target
Wants=network-online.target

[Service]
User=$USR
ExecStart=$exec_line
Restart=on-failure
RestartSec=2
NoNewPrivileges=yes
ProtectSystem=strict
ProtectHome=yes
PrivateTmp=yes
ReadWritePaths=$DATA
AmbientCapabilities=
CapabilityBoundingSet=
RestrictAddressFamilies=AF_INET AF_INET6 AF_UNIX
SystemCallFilter=@system-service
SystemCallArchitectures=native
PrivateDevices=yes
ProtectKernelTunables=yes
ProtectKernelModules=yes
ProtectControlGroups=yes
RestrictNamespaces=yes
LockPersonality=yes
MemoryDenyWriteExecute=yes
MemoryMax=512M
UMask=0077

[Install]
WantedBy=multi-user.target
UNIT_EOF
  chmod 644 "$UNIT"
}

wait_active() {
  local _
  for _ in 1 2 3 4 5 6 7 8 9 10; do
    if svc_active; then
      sleep 1
      if svc_active; then return 0; fi
    fi
    sleep 0.5
  done
  return 1
}

# ---------------------------------------------------------------- firewall --

is_private_v4() {
  local a b
  IFS=. read -r a b _ _ <<<"$1"
  case $a in 0 | 10 | 127) return 0 ;; esac
  if [ "$a" = 169 ] && [ "$b" = 254 ]; then return 0; fi
  if [ "$a" = 172 ] && [ "$b" -ge 16 ] && [ "$b" -le 31 ]; then return 0; fi
  if [ "$a" = 192 ] && [ "$b" = 168 ]; then return 0; fi
  if [ "$a" = 100 ] && [ "$b" -ge 64 ] && [ "$b" -le 127 ]; then return 0; fi
  if [ "$a" -ge 224 ]; then return 0; fi
  return 1
}

# detect_public: global IPv4/IPv6 addresses of this server, comma separated.
# Reads the interfaces only; no outside service is asked.
detect_public() {
  local list=() ip
  if have ip; then
    while read -r ip; do
      if [ -n "$ip" ] && ! is_private_v4 "$ip"; then list+=("$ip"); fi
    done < <(ip -o -4 addr show scope global 2>/dev/null | awk '{sub(/\/.*/, "", $4); print $4}')
    while read -r ip; do
      [ -n "$ip" ] || continue
      case "${ip,,}" in fc* | fd* | fe80* | ::1) continue ;; esac
      list+=("$ip")
    done < <(ip -o -6 addr show scope global 2>/dev/null | awk '!/temporary|deprecated|tentative/ {sub(/\/.*/, "", $4); print $4}')
  fi
  local IFS=,
  printf '%s' "${list[*]-}"
}

firewalld_active() { have firewall-cmd && firewall-cmd --state >/dev/null 2>&1; }

ufw_is_active() { ufw status 2>/dev/null | grep -q 'Status: active'; }

ssh_ports() {
  { sshd -T 2>/dev/null | awk '$1 == "port" {print $2}'; ss -Htlnp 2>/dev/null | awk '/"sshd"/ {sub(/.*:/, "", $4); print $4}'; } | sort -un || true
}

firewall_rules() { # PORT
  local port=$1 p ports
  if [ "$NO_FIREWALL" = 1 ]; then
    info "Skipped (--no-firewall)."
    return 0
  fi
  if firewalld_active; then
    if confirm "Open UDP port $port in firewalld?" y; then
      if ! { firewall-cmd --permanent --add-port="$port/udp" >/dev/null && firewall-cmd --reload >/dev/null; }; then
        die "firewalld: could not open $port/udp."
      fi
      ok "firewalld: UDP $port opened (permanent)"
    fi
    return 0
  fi
  if ! have ufw; then
    if [ "$PM" = apt ]; then
      if confirm "ufw is not installed. Install it to open UDP port $port?" y; then
        pkg_install ufw || die "Installing ufw failed."
      else
        warn "No firewall rule added."
        return 0
      fi
    else
      info "No ufw or firewalld found: nothing on this host blocks UDP $port."
      return 0
    fi
  fi
  if ! confirm "Open UDP port $port in ufw (IPv4 and IPv6)?" y; then
    warn "No firewall rule added."
    return 0
  fi
  if [ -f /etc/default/ufw ]; then sed -i 's/^IPV6=.*/IPV6=yes/' /etc/default/ufw; fi
  ufw allow "$port/udp" >/dev/null
  ok "ufw: UDP $port allowed"
  if ufw_is_active; then
    ufw reload >/dev/null 2>&1 || true
    return 0
  fi
  # ufw is installed but off: the port is not blocked by it. Turning it on
  # blocks everything else coming in, so SSH is allowed first.
  ports=$(ssh_ports)
  if [ -z "$ports" ]; then
    warn "ufw is off and no SSH port was found, so it stays off to not lock you out."
    return 0
  fi
  if [ "$YES" = 1 ]; then
    info "ufw is off, so it does not block the relay; --yes leaves it off."
    return 0
  fi
  if confirm "ufw is off. Turn it on? It then blocks all incoming traffic except SSH (port $(printf '%s' "$ports" | tr '\n' ' ')) and UDP $port." y; then
    while read -r p; do
      ufw allow "$p/tcp" >/dev/null
    done <<<"$ports"
    ufw --force enable >/dev/null
    ok "ufw enabled (SSH allowed first)"
  else
    info "ufw left off."
  fi
}

open_firewall() { # PORT
  step "Firewall"
  firewall_rules "$1"
  if [ "$METHOD" = docker ]; then
    info "Note: Docker publishes ports itself and bypasses ufw/firewalld rules, so UDP $1 is reachable anyway."
  fi
  info "Your provider's cloud firewall / security group must allow UDP $1 as well."
}

close_firewall() { # PORT
  local port=$1
  if [ "$NO_FIREWALL" = 1 ]; then return 0; fi
  if firewalld_active; then
    if firewall-cmd --permanent --query-port="$port/udp" >/dev/null 2>&1 && confirm "Remove UDP $port from firewalld?" y; then
      firewall-cmd --permanent --remove-port="$port/udp" >/dev/null && firewall-cmd --reload >/dev/null || true
      ok "firewalld: UDP $port closed"
    fi
    return 0
  fi
  if have ufw && ufw status 2>/dev/null | grep -q "^$port/udp"; then
    if confirm "Remove the ufw rule for UDP $port?" y; then
      ufw --force delete allow "$port/udp" >/dev/null 2>&1 || true
      ok "ufw: rule for UDP $port removed"
    fi
  fi
}

# ------------------------------------------------------------------ output --

print_summary() { # PORT NOTE
  printf '\n'
  rule
  printf '  %s%sThe relay is running.%s\n' "$C_BOLD" "$C_GREEN" "$C_OFF"
  rule
  printf '\n  Relay address:\n    %s%s%s\n' "$C_BOLD$C_GREEN" "$ADDRESS" "$C_OFF"
  if [ -n "$CLAIM" ]; then
    printf '\n  Claim code:\n    %s%s%s\n' "$C_BOLD$C_GREEN" "$CLAIM" "$C_OFF"
  else
    printf '\n  %s%s%s\n' "$C_DIM" "$2" "$C_OFF"
  fi
  printf '\n  In the app, on the home screen: Add a relay, paste both.\n'
  printf '  The claim code works once, for 10 minutes.\n'
  printf '  (Lost or expired? Run this installer again and choose "New claim code".)\n'
  printf '\n  %sDo not forget:%s allow UDP %s in your provider'"'"'s cloud firewall / security group too.\n' "$C_YELLOW" "$C_OFF" "$1"
  if [ "$METHOD" = systemd ]; then
    if have gh; then
      printf '  Optional: gh attestation verify %s -R %s\n' "$BIN" "$REPO"
    else
      printf '  Optional: with the GitHub CLI, run: gh attestation verify %s -R %s (proves where the binary was built).\n' "$BIN" "$REPO"
    fi
    printf '  Logs: journalctl -u %s -f\n' "$SVC"
  else
    printf '  Logs: docker logs -f %s\n' "$CT"
  fi
  rule
}

parse_init() { # OUTPUT -> ADDRESS, CLAIM
  ADDRESS=$(printf '%s\n' "$1" | awk '/^Relay address/ {getline; sub(/^[ \t]+/, ""); print; exit}')
  CLAIM=$(printf '%s\n' "$1" | awk '/^Claim code/ {getline; sub(/^[ \t]+/, ""); print; exit}')
}

# ---------------------------------------------------------- fresh install ---

validate_port() {
  [[ $1 =~ ^[0-9]+$ ]] || die "Port must be a number, got \"$1\"."
  if [ "$1" -lt 1024 ] || [ "$1" -gt 65535 ]; then
    die "Port $1 is not allowed: use 1024-65535."
  fi
}

validate_public() {
  local re='^[][A-Za-z0-9.:,_-]+$'
  [[ $1 =~ $re ]] && [[ $1 != -* ]] || die "\"$1\" is not a valid address list (use IPs or names, comma separated)."
}

map_method() { # REPLY -> METHOD
  case "${1,,}" in
    1 | systemd) METHOD=systemd ;;
    2 | docker) METHOD=docker ;;
    *) die "Please answer 1 (systemd) or 2 (docker)." ;;
  esac
}

choose_method() {
  if [ -z "$METHOD" ]; then
    step "How should the relay run?"
    printf '    1) As a systemd service (recommended: lighter, no Docker needed)\n'
    printf '    2) In a Docker container\n'
    prompt_text "Choose" "1" "--method systemd|docker"
    map_method "$REPLY"
  fi
  if [ "$METHOD" = systemd ] && [ "$HAVE_SYSTEMD" = 0 ]; then
    die "systemd is not running here. Use the Docker method (--method docker)."
  fi
  ok "Method: $METHOD"
}

fresh_install() {
  local detected="" have_data=0 plan_pub where
  choose_method
  if [ "$METHOD" = docker ] && is_installed; then
    warn "A systemd relay is installed here too; two relays on the same UDP port cannot both run."
    confirm "Continue anyway?" n || die "Cancelled. Nothing was changed."
  fi
  if [ "$METHOD" = systemd ] && dk_exists; then
    warn "A Docker relay exists here too; two relays on the same UDP port cannot both run."
    confirm "Continue anyway?" n || die "Cancelled. Nothing was changed."
  fi

  step "Checking tools"
  ensure_tools

  step "Choosing settings"
  resolve_tag
  if [ "$METHOD" = docker ]; then
    info "Image: $(dk_image_ref)"
    if dk_volume_exists; then have_data=1; fi
  else
    if [ -n "$BINARY" ]; then
      info "Version: local file $BINARY"
    else
      info "Version: ${TAG:-latest}"
    fi
    if dir_nonempty "$DATA"; then have_data=1; fi
  fi

  if [ "$have_data" = 1 ]; then
    where=$DATA
    if [ "$METHOD" = docker ]; then where="volume $VOL"; fi
    info "Found existing relay data ($where): it is kept (same address and key)."
    if [ "$METHOD" = systemd ] && [ -z "$PORT" ]; then PORT=$(current_port); fi
  else
    if [ -z "$PUBLIC" ]; then
      detected=$(detect_public)
      if [ -n "$detected" ]; then
        info "Detected public address(es) on this server: $detected"
      else
        info "No public address found on the interfaces (NAT'd server?). Enter the public IP or name."
      fi
      prompt_text "Public address (members connect here)" "$detected" "--public IP[,IP...]"
      PUBLIC=$REPLY
    fi
    validate_public "$PUBLIC"
    if [ -z "$PORT" ]; then
      prompt_text "UDP port" "$DEFAULT_PORT" "--port N"
      PORT=$REPLY
    fi
  fi
  if [ -n "$PORT" ]; then validate_port "$PORT"; fi

  plan_pub=${PUBLIC:-"(kept from the existing data)"}
  printf '\n  %sPlan%s\n    method         : %s\n    public address : %s\n    UDP port       : %s\n' \
    "$C_BOLD" "$C_OFF" "$METHOD" "$plan_pub" "${PORT:-"(from the existing data)"}"
  if [ "$METHOD" = docker ]; then
    printf '    container      : %s (volume %s)\n' "$CT" "$VOL"
  else
    printf '    service        : %s (user %s)\n    data           : %s\n    binary         : %s\n' "$SVC" "$USR" "$DATA" "$BIN"
  fi
  if ! confirm "Continue?" y; then die "Cancelled. Nothing was changed."; fi

  if [ "$METHOD" = docker ]; then
    fresh_docker "$have_data"
  else
    fresh_systemd "$have_data"
  fi
}

fresh_systemd() { # HAVE_DATA
  local have_data=$1 out
  step "Preparing"
  prepare_binary

  step "Installing"
  if ! id "$USR" >/dev/null 2>&1; then
    useradd --system --home-dir "$DATA" --no-create-home --shell "$(command -v nologin || echo /usr/sbin/nologin)" "$USR"
    ok "Created system user $USR"
  fi
  install -d -m 700 -o "$USR" -g "$(id -gn "$USR")" "$DATA"
  ok "Data directory $DATA (mode 0700)"
  systemctl stop "$SVC" 2>/dev/null || true
  install -m 755 -o root -g root "$NEWBIN" "$BIN"
  "$BIN" version >/dev/null 2>&1 || die "The installed binary does not run on this server."
  ok "Installed $BIN ($(installed_version))"
  write_unit "$PORT"
  systemctl daemon-reload
  ok "Wrote $UNIT"

  open_firewall "$PORT"

  step "Starting the relay"
  if [ "$have_data" = 0 ]; then
    out=$(as_relay "$BIN" init --public "$PUBLIC" --port "$PORT" --data "$DATA" 2>&1) || {
      bad "init failed:"
      printf '%s\n' "$out" >&2
      exit 1
    }
    parse_init "$out"
    if [ -z "$ADDRESS" ] || [ -z "$CLAIM" ]; then
      bad "Could not read the init output; showing it as it is:"
      printf '%s\n' "$out"
    fi
    out=""
  else
    ADDRESS=$(as_relay "$BIN" address --data "$DATA" 2>/dev/null) || ADDRESS="(run: $BIN address)"
    CLAIM=""
  fi
  systemctl enable --now "$SVC" >/dev/null 2>&1 || true
  if ! wait_active; then
    show_journal
    die "The service did not start. See the log lines above (journalctl -u $SVC)."
  fi
  ok "Service $SVC is active and starts on boot"

  print_summary "$PORT" "This relay already had data, so there is no new claim code. Choose \"New claim code\" in this installer if you need one."
  CLAIM=""
  ADDRESS=""
}

fresh_docker() { # HAVE_DATA
  local have_data=$1 out st image saved
  step "Preparing Docker"
  ensure_docker
  image=$(dk_image_ref)
  dk_prepare_image "$image"

  if [ "$have_data" = 1 ]; then
    st=$(docker run --rm -v "$VOL:$DATA" "$image" status 2>/dev/null || true)
    if printf '%s\n' "$st" | grep -q 'initialised: yes'; then
      saved=$(printf '%s\n' "$st" | awk '/^port:/ {print $2; exit}')
      if [ -z "$PORT" ]; then PORT=${saved:-$DEFAULT_PORT}; fi
    else
      info "The volume $VOL is not initialised; setting it up."
      have_data=0
    fi
  fi
  if [ "$have_data" = 0 ]; then
    if [ -z "$PUBLIC" ]; then
      prompt_text "Public address (members connect here)" "$(detect_public)" "--public IP[,IP...]"
      PUBLIC=$REPLY
      validate_public "$PUBLIC"
    fi
    if [ -z "$PORT" ]; then
      prompt_text "UDP port" "$DEFAULT_PORT" "--port N"
      PORT=$REPLY
    fi
  fi
  validate_port "$PORT"

  step "Installing"
  docker volume create "$VOL" >/dev/null
  ok "Volume $VOL"
  if dk_exists; then
    docker rm -f "$CT" >/dev/null
    info "Replaced the old container (data kept)."
  fi

  open_firewall "$PORT"

  step "Starting the relay"
  if [ "$have_data" = 0 ]; then
    out=$(docker run --rm -v "$VOL:$DATA" "$image" init --public "$PUBLIC" --port "$PORT" 2>&1) || {
      bad "init failed:"
      printf '%s\n' "$out" >&2
      exit 1
    }
    parse_init "$out"
    if [ -z "$ADDRESS" ] || [ -z "$CLAIM" ]; then
      bad "Could not read the init output; showing it as it is:"
      printf '%s\n' "$out"
    fi
    out=""
  else
    ADDRESS=$(docker run --rm -v "$VOL:$DATA" "$image" address 2>/dev/null) || ADDRESS="(run: docker exec $CT $CT_BIN address)"
    CLAIM=""
  fi
  dk_run_container "$image" "$PORT" || die "docker run failed."
  if ! wait_active; then
    show_journal
    die "The container did not stay up. See the log lines above (docker logs $CT)."
  fi
  ok "Container $CT is running and restarts with Docker"

  print_summary "$PORT" "This relay already had data, so there is no new claim code. Choose \"New claim code\" in this installer if you need one."
  CLAIM=""
  ADDRESS=""
}

# ----------------------------------------------------------------- actions --

action_status() {
  step "Status"
  if svc_active; then ok "$METHOD: active"; else warn "$METHOD: not active"; fi
  cli status
}

action_address() {
  step "Relay address"
  local a
  a=$(cli address) || die "Could not read the address (is the relay initialised?)."
  printf '    %s%s%s\n' "$C_BOLD$C_GREEN" "$a" "$C_OFF"
}

action_reset_owner() {
  local rc=0
  step "New claim code / new owner"
  warn "This forgets the current owner device. Remembered members, invites and guest passes are gone:"
  warn "members must join again with new invites."
  confirm "Forget the owner and make a new claim code?" n || return 10
  cli reset-owner || rc=$?
  if [ "$rc" = 3 ]; then
    warn "The running relay did not confirm the reset. The old owner may still control the room until it restarts."
    if confirm "Restart the relay now?" y; then
      svc_restart
      if wait_active; then ok "Restarted"; else show_journal; die "The relay did not come back."; fi
    fi
  elif [ "$rc" != 0 ]; then
    die "reset-owner failed (exit code $rc)."
  fi
  printf '\n  In the app, on the home screen: Add a relay, paste the address and this claim code.\n'
  printf '  The claim code works once, for 10 minutes. Show the address again with "Show relay address".\n'
}

action_logs() {
  step "Live logs (Ctrl+C to return)"
  trap ':' INT
  if [ "$METHOD" = docker ]; then
    docker logs -f --tail 50 "$CT" || true
  else
    journalctl -u "$SVC" -n 30 -f --no-pager || true
  fi
  trap - INT
  printf '\n'
}

action_restart() {
  step "Restarting"
  svc_restart
  if wait_active; then ok "Relay restarted and active"; else show_journal; die "The relay did not come back."; fi
}

# update_same_check CUR NEW: returns 0 to go on, 10 to stop, 11 when up to date.
update_same_check() {
  local cur=$1 new=$2
  if [ -z "$cur" ] || [ "$cur" != "$new" ]; then return 0; fi
  if [ -n "$BINARY" ] || [ -n "$IMAGE" ]; then
    info "Same version; reinstalling the one you gave."
    return 0
  fi
  if [ "$YES" = 1 ]; then
    ok "Already up to date ($cur)."
    return 11
  fi
  confirm "Already at $cur. Reinstall anyway?" n || return 10
  return 0
}

action_update() {
  local cur new="" rc=0
  step "Update"
  cur=$(installed_version)
  ensure_tools
  if [ "$METHOD" = systemd ] && [ -n "$BINARY" ]; then
    new=$("$BINARY" version 2>/dev/null | awk 'NR == 1 {print $2}' || true)
  else
    resolve_tag
    new=${TAG#v}
  fi
  info "Installed: ${cur:-unknown}   New: ${new:-latest}"
  update_same_check "$cur" "$new" || rc=$?
  if [ "$rc" = 11 ]; then return 0; fi
  if [ "$rc" != 0 ]; then return "$rc"; fi
  if [ "$METHOD" = docker ]; then update_docker; else update_systemd; fi
}

update_systemd() {
  prepare_binary
  if [ -x "$BIN" ]; then cp -p -- "$BIN" "$TMP/previous"; fi
  systemctl stop "$SVC" 2>/dev/null || true
  install -m 755 -o root -g root "$NEWBIN" "$BIN"
  if [ ! -f "$UNIT" ]; then
    write_unit "$(current_port)"
    systemctl daemon-reload
  fi
  systemctl start "$SVC" || true
  if "$BIN" version >/dev/null 2>&1 && wait_active; then
    ok "Updated to $(installed_version); data kept"
    return 0
  fi
  show_journal
  if [ -f "$TMP/previous" ]; then
    warn "The new version did not start. Putting the previous binary back."
    install -m 755 -o root -g root "$TMP/previous" "$BIN"
    systemctl restart "$SVC" || true
    wait_active || true
  fi
  die "Update failed; see the log lines above."
}

update_docker() {
  local old_image port image
  ensure_docker
  old_image=$(dk_container_image)
  port=$(current_port)
  image=$(dk_image_ref)
  dk_prepare_image "$image"
  docker stop "$CT" >/dev/null 2>&1 || true
  docker rm "$CT" >/dev/null 2>&1 || true
  dk_run_container "$image" "$port" || true
  if wait_active; then
    ok "Updated to $(installed_version); data kept (volume $VOL)"
    return 0
  fi
  show_journal
  warn "The new image did not start. Putting the previous one back."
  docker rm -f "$CT" >/dev/null 2>&1 || true
  dk_run_container "$old_image" "$port" || true
  wait_active || true
  die "Update failed; see the log lines above."
}

action_uninstall() {
  local port what="service and binary"
  step "Uninstall ($METHOD)"
  if [ "$METHOD" = docker ]; then what=container; fi
  if [ "$YES" = 0 ]; then
    confirm "Remove the relay $what? (Data is kept unless you ask below.)" n || return 10
  fi
  port=$(current_port)
  if [ "$METHOD" = docker ]; then
    uninstall_docker "$port"
  else
    uninstall_systemd "$port"
  fi
}

uninstall_systemd() { # PORT
  systemctl disable --now "$SVC" >/dev/null 2>&1 || true
  rm -f -- "$UNIT" "$BIN"
  systemctl daemon-reload
  ok "Service and binary removed"
  close_firewall "$1"
  if dir_nonempty "$DATA"; then ask_delete "$DATA"; else REPLY=""; fi
  if [ "$REPLY" = delete ]; then
    if [ "$DATA" = /var/lib/squadvoice-relay ]; then rm -rf -- "$DATA"; fi
    if id "$USR" >/dev/null 2>&1; then userdel "$USR" >/dev/null 2>&1 || true; fi
    ok "Data and the service user deleted"
  else
    ok "Data kept in $DATA (install again to reuse it)"
  fi
}

uninstall_docker() { # PORT
  local image=""
  if dk_exists; then
    image=$(dk_container_image)
    docker stop "$CT" >/dev/null 2>&1 || true
    docker rm "$CT" >/dev/null 2>&1 || true
    ok "Container removed"
  fi
  close_firewall "$1"
  if [ -n "$image" ] && [ "$YES" = 0 ] && confirm "Also remove the image $image?" n; then
    docker rmi "$image" >/dev/null 2>&1 || warn "Could not remove the image."
  fi
  if dk_volume_exists; then ask_delete "volume $VOL"; else REPLY=""; fi
  if [ "$REPLY" = delete ]; then
    docker volume rm "$VOL" >/dev/null 2>&1 || warn "Could not remove the volume $VOL."
    ok "Volume $VOL deleted"
  else
    ok "Data kept in volume $VOL (install again to reuse it)"
  fi
}

menu() {
  local cur choice rc
  step "Relay is installed ($METHOD)"
  while true; do
    cur=$(installed_version)
    if [ -z "$LATEST_TAG" ]; then LATEST_TAG=$(latest_tag 2>/dev/null) || LATEST_TAG="unknown"; fi
    printf '\n  Method: %s%s%s   Installed: %s%s%s   Latest: %s%s%s   Status: %s\n\n' \
      "$C_BOLD" "$METHOD" "$C_OFF" "$C_BOLD" "${cur:-unknown}" "$C_OFF" "$C_BOLD" "$LATEST_TAG" "$C_OFF" "$(svc_state)"
    printf '    1) Update to %s\n' "$LATEST_TAG"
    printf '    2) Status\n'
    printf '    3) Show relay address\n'
    printf '    4) New claim code / new owner\n'
    printf '    5) Live logs\n'
    printf '    6) Restart\n'
    printf '    7) Uninstall\n'
    printf '    0) Quit\n\n'
    printf '  Choose [0-7]: ' >/dev/tty
    IFS= read -r choice </dev/tty || return 0
    rc=0
    case "${choice//[[:space:]]/}" in
      1) (action_update) || rc=$? ;;
      2) (action_status) || rc=$? ;;
      3) (action_address) || rc=$? ;;
      4) (action_reset_owner) || rc=$? ;;
      5) (action_logs) || rc=$? ;;
      6) (action_restart) || rc=$? ;;
      7)
        (action_uninstall) || rc=$?
        if [ "$rc" = 0 ]; then return 0; fi
        ;;
      0 | q | Q) return 0 ;;
      *) warn "Please choose a number from 0 to 7." ;;
    esac
  done
}

# choose_target: finds what is installed and sets FOUND and METHOD.
choose_target() {
  local sys=0 dock=0
  if [ "$ACTION" = uninstall ]; then
    if is_installed || dir_nonempty "$DATA"; then sys=1; fi
    if dk_exists || dk_volume_exists; then dock=1; fi
  else
    if is_installed && dir_nonempty "$DATA"; then sys=1; fi
    if dk_exists; then dock=1; fi
  fi
  FOUND=""
  if [ -n "$METHOD" ]; then
    if [ "$METHOD" = systemd ] && [ "$sys" = 1 ]; then FOUND=systemd; fi
    if [ "$METHOD" = docker ] && [ "$dock" = 1 ]; then FOUND=docker; fi
    return 0
  fi
  if [ "$sys" = 1 ] && [ "$dock" = 1 ]; then
    warn "Found both a systemd service and a Docker container for the relay."
    if [ "$YES" = 1 ] || [ "$HAVE_TTY" = 0 ]; then
      die "Pass --method systemd or --method docker to say which one to manage."
    fi
    printf '    1) systemd service\n    2) Docker container\n'
    prompt_text "Which one do you want to manage?" "" "--method systemd|docker"
    map_method "$REPLY"
    FOUND=$METHOD
  elif [ "$sys" = 1 ]; then
    FOUND=systemd
    METHOD=systemd
  elif [ "$dock" = 1 ]; then
    FOUND=docker
    METHOD=docker
  fi
}

# -------------------------------------------------------------------- main --

parse_args() {
  local need
  while [ $# -gt 0 ]; do
    case $1 in
      -h | --help)
        usage
        exit 0
        ;;
      --yes | -y) YES=1 ;;
      --no-firewall) NO_FIREWALL=1 ;;
      --purge) PURGE=1 ;;
      --update | --status | --reset-owner | --uninstall)
        [ -z "$ACTION" ] || die "Only one action at a time (got --$ACTION and $1)."
        ACTION=${1#--}
        ;;
      --version | --binary | --public | --port | --method | --image)
        need=$1
        [ $# -ge 2 ] || die "$need needs a value."
        shift
        case $need in
          --version) VERSION=$1 ;;
          --binary) BINARY=$1 ;;
          --public) PUBLIC=$1 ;;
          --port) PORT=$1 ;;
          --method) METHOD=$1 ;;
          --image) IMAGE=$1 ;;
        esac
        ;;
      --version=*) VERSION=${1#*=} ;;
      --binary=*) BINARY=${1#*=} ;;
      --public=*) PUBLIC=${1#*=} ;;
      --port=*) PORT=${1#*=} ;;
      --method=*) METHOD=${1#*=} ;;
      --image=*) IMAGE=${1#*=} ;;
      *) die "Unknown option: $1 (try --help)" ;;
    esac
    shift
  done
  if [ "$PURGE" = 1 ] && [ "$ACTION" != uninstall ]; then die "--purge only goes with --uninstall."; fi
  if [ -n "$METHOD" ]; then
    case $METHOD in systemd | docker) ;; *) die "--method must be systemd or docker." ;; esac
  fi
  if [ -n "$VERSION" ]; then
    case $VERSION in v*) ;; *) VERSION="v$VERSION" ;; esac
    [[ $VERSION =~ ^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$ ]] || die "--version must look like v2.0.0."
  fi
  if [ -n "$IMAGE" ]; then
    [[ $IMAGE =~ ^[A-Za-z0-9][A-Za-z0-9._/:@-]*$ ]] || die "--image is not a valid image reference."
  fi
  if [ -n "$BINARY" ]; then
    [ -f "$BINARY" ] || die "--binary: $BINARY is not a file."
    BINARY=$(readlink -f -- "$BINARY")
  fi
  if [ -n "$PORT" ]; then validate_port "$PORT"; fi
  if [ -n "$PUBLIC" ]; then validate_public "$PUBLIC"; fi
  return 0
}

main() {
  parse_args "$@"
  setup_colors
  detect_tty
  trap cleanup EXIT
  banner
  preflight
  make_tmp
  cd /

  choose_target

  if [ "$ACTION" = uninstall ]; then
    if [ -z "$FOUND" ]; then
      ok "Nothing to uninstall."
      exit 0
    fi
    action_uninstall
    exit 0
  fi

  if [ -n "$FOUND" ]; then
    case $ACTION in
      update)
        action_update
        exit 0
        ;;
      status)
        action_status
        exit 0
        ;;
      reset-owner)
        action_reset_owner || true
        exit 0
        ;;
    esac
    if [ "$HAVE_TTY" = 1 ] && [ "$YES" = 0 ]; then
      menu
      exit 0
    fi
    # No terminal (or --yes) and no action: only look.
    action_status || true
    exit 0
  fi

  if [ -n "$ACTION" ]; then
    die "The relay is not installed here (or has no data), so --$ACTION cannot run. Run the installer without options first."
  fi
  fresh_install
}

main "$@"
