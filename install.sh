#!/bin/sh
# Craterium panel installer: runs the panel in Docker on this machine.
#
#   curl -fsSL https://raw.githubusercontent.com/Craterium/Craterium/main/install.sh -o install.sh
#   less install.sh                       # read it first
#   sudo sh install.sh --port 6493
#
# Or in one line; without options it asks for the ports interactively:
#   sudo sh -c "$(curl -fsSL https://raw.githubusercontent.com/Craterium/Craterium/main/install.sh)"
# (not "curl ... | sudo sh": sudo then cannot pass your typing to the script;
# depending on the sudo version it hangs or silently takes every default.
# With options and no questions a pipe is fine: curl ... | sudo sh -s -- --port 6493)
#
# Options:
#   --port N        web interface (and agents) port        default 8420
#   --game-port N   Minecraft port for players             default 25565
#   --dir PATH      where the compose file and data live   default /opt/craterium
#   --url URL       the URL people open, e.g. https://panel.example.com
#                   (default: asked in the browser during setup)
#   --trusted-proxy LIST  reverse proxy addresses whose X-Forwarded-For/-Proto
#                   are believed, comma separated          default 127.0.0.1/32,::1/128
#                   (a proxy on this machine; for Nginx Proxy Manager in Docker
#                   use its container IP, never a whole Docker range)
#   --version V     image tag, e.g. 0.1.1                  default latest
#   --import-dir PATH  a folder with servers to import (Crafty Controller, e.g.
#                   /var/opt/minecraft/crafty or /crafty), mounted read-only at
#                   the same path so Servers, Import can see it; repeatable.
#                   Re-running without it keeps the folders mounted before;
#                   --import-dir none removes them.
#   --uninstall     stop and remove the panel container (keeps the data folder)
#
# Bedrock players: turn Geyser on in the panel (Settings, Bedrock). It runs in
# its own container on the host network, so its ports (19132/tcp+udp and
# 19133/udp by default) are set in the panel and need no option here; open
# them in the firewall.
#
# SFTP: the panel's SFTP server listens on 2022/tcp (host network). Nothing
# can log in until SFTP is turned on for a server (Files tab); open the port
# in the firewall if you use it. Another port: set CRATERIUM_SFTP_ADDR in the
# compose file.
#
# Game servers keep running when the panel restarts or updates. Updates are one
# click in Settings, Updates once installed.
set -eu

PORT=8420
GAME_PORT=25565
DIR=/opt/craterium
URL=
TRUSTED=127.0.0.1/32,::1/128
VERSION=latest
UNINSTALL=
IMPORT_DIRS=      # colon separated
IMPORT_SET=
ASK=
[ $# -eq 0 ] && ASK=1
IMAGE=ghcr.io/craterium/craterium

die() {
  [ -n "${NEWCOMPOSE:-}" ] && rm -f "$NEWCOMPOSE"
  printf 'craterium install: %s\n' "$*" >&2
  [ -n "${EXISTING:-}" ] && [ -n "${NEWCOMPOSE:-}" ] && printf '  (the existing installation in %s was not changed)\n' "$DIR" >&2
  exit 1
}
say() { printf '==> %s\n' "$*"; }

while [ $# -gt 0 ]; do
  case "$1" in
    --port) PORT=${2:-}; shift 2 ;;
    --game-port) GAME_PORT=${2:-}; shift 2 ;;
    --dir) DIR=${2:-}; shift 2 ;;
    --url) URL=${2:-}; shift 2 ;;
    --trusted-proxy) TRUSTED=${2:-}; shift 2 ;;
    --version) VERSION=${2:-}; shift 2 ;;
    --import-dir)
      IMPORT_SET=1
      if [ "${2:-}" = none ]; then IMPORT_DIRS=; else IMPORT_DIRS="${IMPORT_DIRS:+$IMPORT_DIRS:}${2:-}"; fi
      shift 2 ;;
    --uninstall) UNINSTALL=1; shift ;;
    --interactive) ASK=1; shift ;;
    -h|--help) echo "see the top of https://github.com/Craterium/Craterium/blob/main/install.sh"; exit 0 ;;
    *) die "unknown option $1 (see --help)" ;;
  esac
done

port_ok() { case "$1" in ''|*[!0-9]*) return 1 ;; esac; [ "$1" -ge 1 ] && [ "$1" -le 65535 ]; }

# Questions read the terminal. Under sudo with the script on a pipe
# (curl ... | sudo sh) sudo does not pass the keyboard on: classic sudo hangs
# at the first question, sudo-rs gives no input at all. Say so instead.
ONELINER='sudo sh -c "$(curl -fsSL https://raw.githubusercontent.com/Craterium/Craterium/main/install.sh)"'
if [ -n "$ASK" ] && [ -z "$UNINSTALL" ] && [ -n "${SUDO_USER:-}${SUDO_UID:-}" ] && [ ! -t 0 ]; then
  die "the installer was piped into sudo (curl ... | sudo sh), so it cannot read your answers.
  Run it like this instead (same script, it asks the questions):
    $ONELINER
  Or pass the options and skip the questions:
    curl -fsSL https://raw.githubusercontent.com/Craterium/Craterium/main/install.sh | sudo sh -s -- --port 8420 --game-port 25565"
fi
if [ -n "$ASK" ] && [ -z "$UNINSTALL" ] && { : </dev/tty; } 2>/dev/null; then
  ask() { # ask QUESTION DEFAULT -> ANSWER; fails when nothing can be read
    printf '%s [%s]: ' "$1" "$2" >/dev/tty
    IFS= read -r a </dev/tty || return 1
    [ -n "$a" ] && printf '%s' "$a" || printf '%s' "$2"
  }
  noinput() {
    die "could not read an answer from the terminal (no input arrives).
  Run: $ONELINER
  or pass options instead of answering: sh install.sh --port 8420 --game-port 25565"
  }
  echo "Craterium installer. Press Enter to keep the value in brackets." >/dev/tty
  d=$PORT; while :; do PORT=$(ask "Web interface port" "$d") || noinput; port_ok "$PORT" && break; echo "  not a port number" >/dev/tty; done
  d=$GAME_PORT; while :; do GAME_PORT=$(ask "Minecraft port for players" "$d") || noinput; port_ok "$GAME_PORT" && [ "$GAME_PORT" != "$PORT" ] && break; echo "  not a port number, or the same as the web port" >/dev/tty; done
  URL=$(ask "Public URL behind a reverse proxy (empty for none), e.g. https://panel.example.com" "") || noinput
  if [ -n "$URL" ]; then
    TRUSTED=$(ask "IP of the reverse proxy (a proxy on this machine: keep the default)" "$TRUSTED") || noinput
    case "$TRUSTED" in */*|*,*) ;; *:*) TRUSTED="$TRUSTED/128" ;; *) TRUSTED="$TRUSTED/32" ;; esac
  fi
  q="Folder with servers to import (e.g. Crafty), empty for none"
  for c in /var/opt/minecraft/crafty /crafty /opt/crafty; do [ -d "$c" ] && { q="Folder with servers to import (Crafty found at $c), empty for none"; break; }; done
  while :; do
    a=$(ask "$q" "") || noinput
    [ -z "$a" ] && break
    [ -d "$a" ] && { IMPORT_SET=1; IMPORT_DIRS="${IMPORT_DIRS:+$IMPORT_DIRS:}$a"; break; }
    echo "  no such folder" >/dev/tty
  done
fi
port_ok "$PORT" || die "--port must be a port number"
port_ok "$GAME_PORT" || die "--game-port must be a port number"
[ "$PORT" != "$GAME_PORT" ] || die "--port and --game-port must differ"
case "$DIR" in /*) ;; *) die "--dir must be an absolute path" ;; esac
case "$VERSION" in latest|[0-9]*.[0-9]*.[0-9]*) ;; *) die "--version looks like 0.1.1 (or latest)" ;; esac
case "$VERSION" in *[!0-9A-Za-z.+-]*) die "bad --version" ;; esac
# import folders: absolute, existing, and safe to write into the compose file
set -f; OLDIFS=$IFS; IFS=:
for d in $IMPORT_DIRS; do
  case "$d" in /*) ;; *) die "--import-dir must be an absolute path: $d" ;; esac
  case "$d" in *[!A-Za-z0-9._/+@-]*) die "--import-dir may only contain letters, digits and . _ / + @ -: $d" ;; esac
  [ "$d" != / ] || die "--import-dir / would mount the whole disk; name the server folder"
  [ -d "$d" ] || die "--import-dir $d is not a folder on this machine"
done
IFS=$OLDIFS; set +f
case "$TRUSTED" in *[!0-9A-Fa-f.:/,]*) die "--trusted-proxy is a comma separated list of IPs or CIDRs" ;; esac
if [ -n "$URL" ]; then
  case "$URL" in http://*|https://*) ;; *) die "--url must start with https:// (or http://)" ;; esac
  case "$URL" in *[\ \"\'\\\$\`]*) die "--url must not contain spaces, quotes or backslashes" ;; esac
fi

[ "$(id -u)" = 0 ] || die "run it as root (sudo sh install.sh ...): it installs a system service"
[ "$(uname -s)" = Linux ] || die "this installer is for Linux; see the README for other systems"

case "$(uname -m)" in
  x86_64|amd64|aarch64|arm64) ;;
  *) die "the panel image is built for amd64 and arm64; this machine is $(uname -m)" ;;
esac
command -v docker >/dev/null 2>&1 || die "Docker is not installed. Install Docker Engine first: https://docs.docker.com/engine/install/ (or: apt install docker.io docker-compose-v2)"
if ! DOCKER_INFO=$(docker info 2>&1); then
  why=$(printf '%s\n' "$DOCKER_INFO" | grep -i -m1 -E 'error|cannot|permission|denied' || printf '%s\n' "$DOCKER_INFO" | head -1)
  hint="start it: systemctl enable --now docker"
  if command -v systemctl >/dev/null 2>&1 && systemctl is-failed -q docker 2>/dev/null; then
    hint="the docker service failed; its log: journalctl -u docker -n 50 --no-pager"
  fi
  die "Docker is installed but does not answer: $why
  ($hint)"
fi
if docker compose version >/dev/null 2>&1; then
  COMPOSE="docker compose"
elif command -v docker-compose >/dev/null 2>&1; then
  COMPOSE=docker-compose
else
  die "the Docker Compose plugin is missing (package docker-compose-plugin)"
fi

# Things that make the image download hang without a word (seen on desktop
# Linux): a credential helper waiting for a keyring that never asks under
# sudo, and Docker Desktop, whose containers cannot use the host network.
CTX=$(docker context show 2>/dev/null || echo default)
case "$CTX" in
  default|"") ;;
  *desktop*) say "warning: Docker context \"$CTX\" is Docker Desktop. The panel needs Docker Engine (host networking); install docker-ce, or run: docker context use default" ;;
  *) say "note: using Docker context \"$CTX\"" ;;
esac
for cfg in "${HOME:-/root}/.docker/config.json" /root/.docker/config.json; do
  if [ -f "$cfg" ] && grep -q '"credsStore"' "$cfg" 2>/dev/null; then
    say "note: $cfg uses a credential helper (credsStore). If the download below hangs, that helper is waiting for a keyring; the image is public, so removing the credsStore line is safe"
    break
  fi
done

if [ -n "$UNINSTALL" ]; then
  [ -f "$DIR/docker-compose.yml" ] || die "no installation in $DIR"
  (cd "$DIR" && $COMPOSE down)
  say "the panel is stopped and removed; data stays in $DIR/data"
  say "game servers in Docker keep running; remove them with: docker ps --filter label=app.craterium.server"
  exit 0
fi

in_use() { # in_use PORT: a TCP listener on it (ss, or /proc when ss is missing)
  if command -v ss >/dev/null 2>&1; then
    ss -ltnH "( sport = :$1 )" 2>/dev/null | grep -q .
    return
  fi
  hex=$(printf ':%04X' "$1")
  cat /proc/net/tcp /proc/net/tcp6 2>/dev/null | awk -v p="$hex" '$4 == "0A" && substr($2, length($2) - 4) == p { f = 1 } END { exit !f }'
}
# who_uses PORT: the program listening there, when ss can tell
who_uses() {
  command -v ss >/dev/null 2>&1 || return 0
  ss -ltnpH "( sport = :$1 )" 2>/dev/null | sed -n 's/.*users:(("\([^"]*\)".*/\1/p' | head -1
}
# free_mb PATH: free megabytes on the file system holding PATH (or its parent)
free_mb() {
  d=$1
  while [ ! -e "$d" ] && [ "$d" != / ]; do d=$(dirname "$d"); done
  df -Pk "$d" 2>/dev/null | awk 'NR == 2 { print int($4 / 1024) }'
}
EXISTING=
[ -f "$DIR/docker-compose.yml" ] && EXISTING=1
if [ -z "$EXISTING" ]; then
  if in_use "$PORT"; then
    p=$(who_uses "$PORT"); die "port $PORT is already in use${p:+ by $p} (pick another with --port)"
  fi
  if in_use "$GAME_PORT"; then
    p=$(who_uses "$GAME_PORT"); die "port $GAME_PORT is already in use${p:+ by $p} (another Minecraft server? pick another with --game-port)"
  fi
fi

# the image (~150 MB unpacked) and a first server need room
for where in "$(docker info -f '{{.DockerRootDir}}' 2>/dev/null)" "$DIR"; do
  [ -n "$where" ] || continue
  mb=$(free_mb "$where" || true)
  [ -n "$mb" ] || continue
  [ "$mb" -ge 1024 ] || die "only $mb MB free on the disk with $where; the panel needs about 1 GB to start (servers need more). Free some space and run the installer again"
done
mkdir -p "$DIR/data"
chmod 750 "$DIR"

URL_LINE="      # CRATERIUM_SERVER_PUBLIC_URL: \"https://panel.example.com\"   # or set it in the browser during setup"
[ -n "$URL" ] && URL_LINE="      CRATERIUM_SERVER_PUBLIC_URL: \"$URL\""

if [ -n "$EXISTING" ] && [ -z "$IMPORT_SET" ]; then
  # keep the import folders of the last run
  IMPORT_DIRS=$(sed -n 's/^ *CRATERIUM_IMPORT_DIRS: "\([A-Za-z0-9._/+@:-]*\)".*/\1/p' "$DIR/docker-compose.yml" | head -1)
fi
IMPORT_VOLUMES=
IMPORT_ENV=
if [ -n "$IMPORT_DIRS" ]; then
  KEPT=
  set -f; OLDIFS=$IFS; IFS=:
  for d in $IMPORT_DIRS; do
    [ -d "$d" ] || { say "leaving out the import folder $d: it no longer exists"; continue; }
    KEPT="${KEPT:+$KEPT:}$d"
    IMPORT_VOLUMES="$IMPORT_VOLUMES
      - $d:$d:ro"
  done
  IFS=$OLDIFS; set +f
  IMPORT_DIRS=$KEPT
fi
if [ -n "$IMPORT_DIRS" ]; then
  IMPORT_VOLUMES="
      # servers to import (Servers, Import), read-only at the same path$IMPORT_VOLUMES"
  IMPORT_ENV="
      CRATERIUM_IMPORT_DIRS: \"$IMPORT_DIRS\""
fi

# the new compose file goes live only after the image is here, so a failed
# run leaves a working installation exactly as it was
NEWCOMPOSE="$DIR/docker-compose.yml.new"
cat > "$NEWCOMPOSE" <<EOF
# Craterium panel, written by install.sh. Re-run the installer to change ports.
services:
  craterium:
    image: $IMAGE:$VERSION
    container_name: craterium
    restart: unless-stopped
    # host networking: the panel listens on the host's ports directly, and game
    # servers publish theirs on 127.0.0.1 only, where just the panel's proxy
    # reaches them
    network_mode: host
    volumes:
      - ./data:/data
      # the panel runs game servers in Docker and updates itself through it
      - /var/run/docker.sock:/var/run/docker.sock$IMPORT_VOLUMES
    environment:
      CRATERIUM_SERVER_ADDR: ":$PORT"
      CRATERIUM_PROXY_ADDR: ":$GAME_PORT"
      # the reverse proxy in front of the web port (its X-Forwarded-* headers count)
      CRATERIUM_SERVER_TRUSTED_PROXIES: "$TRUSTED"$IMPORT_ENV
$URL_LINE
    logging:
      driver: json-file
      options:
        max-size: "10m"
        max-file: "3"
EOF

# at most this long for the download and the start, so a stuck Docker never
# leaves the installer spinning without an explanation
LIMIT=
command -v timeout >/dev/null 2>&1 && LIMIT="timeout 600"

# diag_registry explains a failed or stuck download: DNS, IPv4 and IPv6 to
# the registry, the Docker daemon's proxy, credential helpers
diag_registry() {
  echo "Checking the connection to the registry (a few seconds):" >&2
  v4='' v6='' has6=''
  for h in ghcr.io pkg-containers.githubusercontent.com; do
    addrs=$(getent ahosts "$h" 2>/dev/null | awk '{ print $1 }' | sort -u | tr '\n' ' ' || true)
    if [ -n "$addrs" ]; then echo "  DNS $h: $addrs" >&2; else echo "  DNS $h: does not resolve" >&2; fi
    case "$addrs" in *:*) has6=1 ;; esac
  done
  if command -v curl >/dev/null 2>&1; then
    for v in 4 6; do
      # IPv6 only matters when the registry has IPv6 addresses
      [ "$v" = 6 ] && [ -z "$has6" ] && continue
      code=$(curl -"$v" -s -o /dev/null -m 8 -w '%{http_code}' https://ghcr.io/v2/ 2>/dev/null || true)
      case "$code" in
        200|401) echo "  IPv$v to ghcr.io: works" >&2; eval "v$v=ok" ;;
        000|"") echo "  IPv$v to ghcr.io: no connection" >&2; eval "v$v=no" ;;
        *) echo "  IPv$v to ghcr.io: answered HTTP $code" >&2; eval "v$v=odd" ;;
      esac
    done
  fi
  proxy=$(docker info -f '{{.HTTPProxy}} {{.HTTPSProxy}}' 2>/dev/null | tr -s ' ' || true)
  proxy=${proxy# }
  [ -n "${proxy% }" ] && echo "  the Docker daemon uses a proxy: $proxy" >&2
  creds=''
  for cfg in /root/.docker/config.json "${HOME:-/root}/.docker/config.json"; do
    [ -f "$cfg" ] && grep -q '"credsStore"' "$cfg" 2>/dev/null && creds=$cfg
  done
  echo >&2
  if [ -z "$(getent ahosts ghcr.io 2>/dev/null || true)" ]; then
    echo "Likely cause: DNS does not resolve ghcr.io. Check /etc/resolv.conf and the DNS server." >&2
  elif [ "$v4" = no ] && [ "$v6" != ok ]; then
    echo "Likely cause: this machine cannot reach GitHub's container registry (a firewall, or a proxy is needed). Allow https to ghcr.io and pkg-containers.githubusercontent.com." >&2
  elif [ "$v6" = no ] && [ "$v4" = ok ]; then
    echo "Likely cause: IPv6 is broken here (IPv4 works) and Docker tries it first. Fix the IPv6 route, or turn IPv6 off for now: sysctl -w net.ipv6.conf.all.disable_ipv6=1, then run the installer again." >&2
  elif [ -n "${proxy% }" ]; then
    echo "Likely cause: this machine reaches the registry directly, but the Docker daemon goes through the proxy above. Check that proxy, or remove it from Docker's configuration (systemctl show docker -p Environment)." >&2
  elif [ -n "$creds" ]; then
    echo "Likely cause: $creds uses a credential helper (credsStore) that can wait for a keyring nobody unlocks under sudo. The image is public: remove the credsStore line and run the installer again." >&2
  else
    echo "The connection to the registry works, so the Docker daemon itself has a problem. Its log: journalctl -u docker -n 50 --no-pager" >&2
  fi
}

# diag_start shows why the panel container is not up
diag_start() {
  st=$(docker inspect -f '{{.State.Status}} (exit code {{.State.ExitCode}}, restarts {{.RestartCount}}) {{.State.Error}}' craterium 2>/dev/null || true)
  logs=$(docker logs --tail 15 craterium 2>&1 || true)
  echo "Container: ${st:-not created}" >&2
  # the conclusion first, the log after it
  if printf '%s' "$logs$st" | grep -qi 'address already in use'; then
    for q in "$PORT" "$GAME_PORT" 2022; do
      printf '%s' "$logs" | grep -q ":$q: bind" || continue
      p=$(who_uses "$q")
      echo "Likely cause: port $q is taken by ${p:-another program}. Stop it, or pick another port (--port / --game-port; SFTP: CRATERIUM_SFTP_ADDR)." >&2
    done
  elif printf '%s' "$logs" | grep -qi 'permission denied'; then
    echo "Likely cause: a permission problem. The panel must be able to write $DIR/data and use /var/run/docker.sock." >&2
  elif printf '%s' "$logs" | grep -qi 'no space left'; then
    echo "Likely cause: the disk is full." >&2
  fi
  if [ -n "$logs" ]; then
    echo "The panel's last log lines:" >&2
    printf '%s\n' "$logs" | sed 's/^/  /' >&2
  fi
}

say "downloading $IMAGE:$VERSION (about 40 MB; usually under a minute)"
rc=0
errf=$(mktemp)
# docker pull (not compose pull, which only spins): each layer shows its
# downloaded/total MB, so a stalled download is visible; errors are kept
$LIMIT docker pull "$IMAGE:$VERSION" 2>"$errf" || rc=$?
err=$(cat "$errf"); rm -f "$errf"
if [ "$rc" -ne 0 ]; then
  [ -n "$err" ] && printf 'Docker said: %s\n' "$err" >&2
  if docker image inspect "$IMAGE:$VERSION" >/dev/null 2>&1; then
    say "could not download; using the $IMAGE:$VERSION image already on this machine"
  else
    if [ "$rc" -eq 124 ]; then
      echo "The download did not finish in time (${LIMIT#timeout } s)." >&2
    elif printf '%s' "$err" | grep -qi 'no space left'; then
      die "the disk is full: Docker could not unpack the image. Free some space (docker system prune removes unused images) and run the installer again"
    elif printf '%s' "$err" | grep -qi -E 'manifest unknown|not found'; then
      die "there is no image $IMAGE:$VERSION; check --version (e.g. 0.4.0, or latest)"
    fi
    diag_registry
    die "could not download $IMAGE:$VERSION (see above)"
  fi
fi
if [ -n "$EXISTING" ]; then
  cp "$DIR/docker-compose.yml" "$DIR/docker-compose.yml.bak"
  say "updating $DIR/docker-compose.yml (the old one is docker-compose.yml.bak)"
fi
mv "$NEWCOMPOSE" "$DIR/docker-compose.yml"
NEWCOMPOSE=
say "starting the panel"
rc=0
(cd "$DIR" && $LIMIT $COMPOSE up -d) || rc=$?
if [ "$rc" -ne 0 ]; then
  [ "$rc" -eq 124 ] && echo "Docker did not start the container in time (${LIMIT#timeout } s)." >&2
  diag_start
  die "Docker could not start the panel (see above; Docker's own log: journalctl -u docker -n 50 --no-pager)"
fi

say "waiting for the panel"
i=0
until curl -fsS -m 3 "http://127.0.0.1:$PORT/healthz" >/dev/null 2>&1; do
  i=$((i + 1))
  # a container that exits or restarts will not answer: stop waiting
  case "$(docker inspect -f '{{.State.Status}}' craterium 2>/dev/null)" in
    exited|dead|restarting)
      if [ "$i" -ge 5 ]; then diag_start; die "the panel stopped while starting (see above)"; fi ;;
  esac
  if [ "$i" -ge 90 ]; then
    diag_start
    die "the panel did not answer on http://127.0.0.1:$PORT/healthz within 90 seconds (see above)"
  fi
  [ $((i % 15)) -eq 0 ] && say "still starting ($i s)"
  sleep 1
done

IP=$(hostname -I 2>/dev/null | awk '{print $1}')
[ -n "$IP" ] || IP=this-server
CODE=$(cd "$DIR" && $COMPOSE logs 2>/dev/null | sed -n 's/.*setup_code=\([A-Za-z0-9-]*\).*/\1/p' | tail -1)

echo
say "Craterium is running."
echo "    Web interface:  ${URL:-http://$IP:$PORT}"
echo "    Players join:   $IP:$GAME_PORT (mark a server as Default server, or give servers hostnames)"
if [ -n "$CODE" ]; then
  echo "    Setup code:     $CODE   (enter it in the browser to create the first admin)"
elif [ -z "$EXISTING" ]; then
  echo "    Setup code:     see: cd $DIR && $COMPOSE logs craterium"
fi
echo
echo "    Open port $PORT/tcp (web) and $GAME_PORT/tcp (Minecraft) in your firewall."
echo "    Bedrock players (Settings, Bedrock): also open 19132/tcp+udp and 19133/udp (the defaults;"
echo "    the ports are chosen in the panel, Geyser shares the host network, nothing to map here)."
echo "    SFTP (opt-in per server, Files tab): open 2022/tcp if you use it."
echo "    For https, put a reverse proxy (Caddy, Nginx, Nginx Proxy Manager) in front of port $PORT."
echo "    Data and config: $DIR/data   Logs: cd $DIR && $COMPOSE logs -f"
if [ -n "$IMPORT_DIRS" ]; then
  echo "    Import from (read-only): $(echo "$IMPORT_DIRS" | sed 's/:/, /g')   in the panel: Servers, Import"
fi
