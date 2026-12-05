#!/bin/sh
# Craterium panel installer: runs the panel in Docker on this machine.
#
#   curl -fsSL https://raw.githubusercontent.com/Craterium/Craterium/main/install.sh -o install.sh
#   less install.sh                       # read it first
#   sudo sh install.sh --port 6493
#
# Or in one line; without options it asks for the ports interactively:
#   curl -fsSL https://raw.githubusercontent.com/Craterium/Craterium/main/install.sh | sudo sh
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

die() { printf 'craterium install: %s\n' "$*" >&2; exit 1; }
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

# interactive questions read the terminal, so they also work with curl ... | sudo sh
if [ -n "$ASK" ] && [ -z "$UNINSTALL" ] && { : </dev/tty; } 2>/dev/null; then
  ask() { # ask QUESTION DEFAULT -> ANSWER
    printf '%s [%s]: ' "$1" "$2" >/dev/tty
    IFS= read -r a </dev/tty || a=
    [ -n "$a" ] && printf '%s' "$a" || printf '%s' "$2"
  }
  echo "Craterium installer. Press Enter to keep the value in brackets." >/dev/tty
  d=$PORT; while :; do PORT=$(ask "Web interface port" "$d"); port_ok "$PORT" && break; echo "  not a port number" >/dev/tty; done
  d=$GAME_PORT; while :; do GAME_PORT=$(ask "Minecraft port for players" "$d"); port_ok "$GAME_PORT" && [ "$GAME_PORT" != "$PORT" ] && break; echo "  not a port number, or the same as the web port" >/dev/tty; done
  URL=$(ask "Public URL behind a reverse proxy (empty for none), e.g. https://panel.example.com" "")
  if [ -n "$URL" ]; then
    TRUSTED=$(ask "IP of the reverse proxy (a proxy on this machine: keep the default)" "$TRUSTED")
    case "$TRUSTED" in */*|*,*) ;; *:*) TRUSTED="$TRUSTED/128" ;; *) TRUSTED="$TRUSTED/32" ;; esac
  fi
  q="Folder with servers to import (e.g. Crafty), empty for none"
  for c in /var/opt/minecraft/crafty /crafty /opt/crafty; do [ -d "$c" ] && { q="Folder with servers to import (Crafty found at $c), empty for none"; break; }; done
  while :; do
    a=$(ask "$q" "")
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

command -v docker >/dev/null 2>&1 || die "Docker is not installed. Install it first: https://docs.docker.com/engine/install/ (or your distribution's docker package)"
docker info >/dev/null 2>&1 || die "Docker is installed but not running (try: systemctl enable --now docker)"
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

in_use() {
  if command -v ss >/dev/null 2>&1; then
    ss -ltnH "( sport = :$1 )" 2>/dev/null | grep -q .
  else
    return 1
  fi
}
EXISTING=
[ -f "$DIR/docker-compose.yml" ] && EXISTING=1
if [ -z "$EXISTING" ]; then
  in_use "$PORT" && die "port $PORT is already in use (pick another with --port)"
  in_use "$GAME_PORT" && die "port $GAME_PORT is already in use (another Minecraft server? pick another with --game-port)"
fi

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

if [ -n "$EXISTING" ]; then
  cp "$DIR/docker-compose.yml" "$DIR/docker-compose.yml.bak"
  say "updating $DIR/docker-compose.yml (the old one is docker-compose.yml.bak)"
fi
cat > "$DIR/docker-compose.yml" <<EOF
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

say "downloading $IMAGE:$VERSION (about 40 MB; usually under a minute)"
rc=0
# docker pull (not compose pull, which only spins): each layer shows its
# downloaded/total MB, so a stalled download is visible
$LIMIT docker pull "$IMAGE:$VERSION" || rc=$?
if [ "$rc" -ne 0 ]; then
  if docker image inspect "$IMAGE:$VERSION" >/dev/null 2>&1; then
    say "could not download; using the $IMAGE:$VERSION image already on this machine"
  elif [ "$rc" -eq 124 ]; then
    die "the download did not finish in 10 minutes. Try it by hand to see the error: docker pull $IMAGE:$VERSION
  Common causes: a Docker credential helper waiting for a keyring (remove \"credsStore\" from ~/.docker/config.json or /root/.docker/config.json),
  broken IPv6 to ghcr.io (test: curl -6 -sI https://ghcr.io), or a proxy/firewall blocking ghcr.io and pkg-containers.githubusercontent.com"
  else
    die "could not download $IMAGE:$VERSION (no internet, or ghcr.io is blocked); try: docker pull $IMAGE:$VERSION"
  fi
fi
say "starting the panel"
rc=0
(cd "$DIR" && $LIMIT $COMPOSE up -d) || rc=$?
if [ "$rc" -eq 124 ]; then
  die "Docker did not start the container in 10 minutes; see: docker ps -a, and journalctl -u docker"
elif [ "$rc" -ne 0 ]; then
  die "Docker could not start the panel (exit $rc); the error is above"
fi

say "waiting for the panel"
i=0
until curl -fsS "http://127.0.0.1:$PORT/healthz" >/dev/null 2>&1; do
  i=$((i + 1))
  if [ "$i" -ge 60 ]; then
    (cd "$DIR" && $COMPOSE logs --tail 50)
    die "the panel did not come up; the log is above"
  fi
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
