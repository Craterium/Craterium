# Design decisions

Decisions made with the maintainer on 2026-11-11. "v1" means the first usable release.

## Architecture

- **The panel host is a node by default** (`local_node.enabled = true`). It runs in-process with no agent and reports host info and CPU, RAM and disk metrics.
- **Panel + node agents.** The panel (this repo, Go + chi, AGPL-3.0) holds the UI, API, database and the game proxy. Each machine runs an agent ([Craterium/Agent](https://github.com/Craterium/Agent), separate repo) that dials out to the panel over a TLS WebSocket with a node token. Nodes need no open ports.
- **Runtimes:** Docker or native Java, chosen per server.
  - Docker uses our own minimal images, `ghcr.io/craterium/java:<distro>-<major>`. Admins may set a custom image per server.
  - Decided 2026-11-25: until our images are published, the default falls back to the official `eclipse-temurin:<major>-jre`. Images are built from `images/java` (Temurin base, non-root, tini) by CI.
  - **Strict by default:** non-root user, all capabilities dropped, `no-new-privileges`, read-only root filesystem with a tmpfs `/tmp`, PID limit. The server folder is the only writable mount. Admins can loosen this per server.
  - Memory limit = heap + overhead. An optional **CPU limit** per server (cores, unlimited by default); native servers ignore it for now.
  - Containers outlive the panel like native servers do; the console reattaches through the Docker API.
  - Native Java: the distribution (Temurin, Zulu, GraalVM, Corretto) can be picked per server. Downloads are checksum-verified.
- **Database:** SQLite now (pure Go, `modernc.org/sqlite`), PostgreSQL later. Migrations use goose and the SQL is kept portable.
- **Frontend:** SvelteKit (static SPA) embedded in the Go binary. No CDNs; fonts, icons and logos are bundled.
- **Server software:** comes from the [Craterium API](https://github.com/Craterium/API). The public instance is the default and the URL can be changed. Manual JAR upload is also supported.

## Servers

- **Creating a server is a step-by-step wizard:** software, then version, resources (node, runtime, RAM slider with recommendations), network (name, hostname), then review.
- **EULA:** a checkbox per server. Accepting is stored with the user and time and written to `eula.txt`.
- **Files** live in `<data dir>/servers/<server id>`.
- **Internal ports** are picked automatically from 30000–39999 per node. Players only see the hostname.
- Every download is checksum-verified when the Craterium API provides a hash. Forge and NeoForge installers run automatically.
- Java is chosen per server: the smallest installed version that the Minecraft version supports.
- **Servers outlive the panel.** If the panel crashes, restarts or updates, servers keep running and the panel reconnects on start.
  - Console output goes to `.craterium/console.log`.
  - Commands go through a FIFO on Linux and macOS. On Windows, reconnected servers can be stopped but cannot receive commands until they restart.
  - A pidfile, checked against the process start time, makes sure a recycled PID is never taken for a server.
  - `local_node.keep_servers_running = false` stops servers together with the panel instead.
- While a server installs, a step-by-step progress screen shows lookup, Java, download (with progress), checksum, installer and configure. After a fresh install, a "ready" card offers a Start button.

- **Importing existing servers** (2026-12-01): Servers, Import takes a Crafty Controller 4 install (its `crafty.sqlite` read from a temporary copy, or its `servers/` folder scanned), any server folder on the panel host, or a zip upload. Admin only and audited, since it reads host folders; `/`, system folders, a home folder and anything overlapping the panel's data dir are refused. The source is only read (os.Root; symlinks copied only when they stay inside), a server whose world is locked (`session.lock` held) is refused, and softer signs (port answers, Crafty says running) need a confirmation. The import keeps the server's own jar (marked installed, so it is never reinstalled over the world) or downloads a fresh jar through the normal install. Local node only for now. The panel in Docker sees host folders only when mounted: `install.sh --import-dir PATH` mounts them read-only at the same path.

## Networking: built-in proxy (no Velocity needed)

- The panel runs a Minecraft **Java proxy** on `:25565` that routes by the handshake hostname. **Hostnames are free-form per server**, so there is no wildcard requirement.
- **Path to the server is chosen per node.** It is direct (`node-ip:port`) when the node is reachable from the panel, otherwise it goes through an agent data tunnel (outbound, multiplexed, separate from the control WebSocket).
- **PROXY protocol v2** to backends carries the real player IP. It is enabled automatically in the server config where the software supports it.
- **UDP** (Simple Voice Chat and similar): ports come from a configurable pool on the main server and are relayed to the node over the same direct-or-tunnel path. Plugin configs are written for you. Bedrock players go through one central Geyser instead (see "Bedrock players").
- **Plugin web UIs** (BlueMap, Dynmap, Plan, …) get **one port per app** from a pool on the main server. An external reverse proxy (e.g. Nginx Proxy Manager) maps hostnames to those ports. Craterium ships no nginx and does no TLS.
- **Panel TLS:** none built in. Run it behind an external reverse proxy and set `trusted_proxies`.
- **Sleeping:** chosen per server: always on (the default), or sleep: auto-stop after N idle minutes (default **30**) and wake on join. A stopped server that does not sleep answers the server list with an offline MOTD.
- **Wake on join** (decided 2026-11-24), chosen per server:
  - **Limbo (default):** the proxy completes the login itself and puts the player in an empty **void world** (spectator, no falling) with a **title** ("Starting Survival") and an **action bar** showing the live status (state, elapsed time, queue position, what happens next). Once the server is up, a Transfer packet makes the client reconnect, and the proxy routes it through. Transfer needs 1.20.5+; older clients fall back to "hold". Per-release data comes from Mojang, not from community tables (minecraft-data stops at 26.1 and its recorded registry lists are stale for some versions): `tools/limbogen` runs every release's data generator for the packet ids (26.3 renumbered the configuration packets) and starts each vanilla server once to record its configuration phase (registries with full data, tags, features), which the limbo replays byte for byte. The few play packets (login, position, titles, action bar, transfer) are hand-encoded and their layouts are checked per release (four variants from 1.20.5 to 26.3; 26.x jars are unobfuscated, so `javap` shows the codecs). The player spawns as a spectator above the build height, so the client needs no chunks. Releases whose play layouts were not checked yet get the **waiting room**: held in the configuration phase, with a "Starting …" dialog on 1.21.6+. Releases missing from the generated table at all (newer than the panel) are held.
  - **Hold:** keep the login waiting up to ~25 s, then forward; if the server is not up yet, disconnect with "starting, rejoin in a few seconds".
  - **Kick:** start the server and disconnect at once with a message.
- **Backends listen on 127.0.0.1** on the local node while the proxy is enabled (server-ip is managed), so nobody can bypass bans or forge a PROXY header by connecting to the internal port.
- **Panel in Docker** (decided 2026-11-29). The panel container drives sibling server containers through the host's Docker socket.
  - Server containers join `craterium`, a bridge network with inter-container traffic off (`enable_icc=false`): they reach the internet (Mojang login, plugin downloads) but not each other, so no server can send a forged PROXY header to another.
  - Behind the proxy, game ports are published on the **host's** 127.0.0.1 and the proxy dials them there. Inside a bridge-networked panel container 127.0.0.1 is the container's own loopback, so the shipped compose file runs the panel with **`network_mode: host`** (as Pterodactyl's Wings does). Isolation is then the same as for a native panel. The cost: no port remapping in compose (use `server.addr` / `proxy.addr`), and Docker Desktop has limited host networking.
  - Fallback for a panel container on a bridge network (Docker Desktop, or users who drop host networking): the panel creates and joins `craterium-panel`, a normal bridge network, puts its servers there and dials each container's IP on it (read from `inspect` at start and reconnect, with Docker DNS on the container name as a backup). Nothing is published while the proxy is on, so host port clashes cannot happen. The downside is that servers can reach each other and the panel's ports. The panel logs a warning.
  - Rejected: publishing on the Docker bridge gateway (every container can reach it); one network per server (Docker's default address pools run out after about 30 networks).
  - Bind mounts are resolved on the host. The panel finds its own container (`/proc/self/mountinfo`, falling back to the hostname), inspects it and maps its data dir through the matching mount, so `./data:/data`, the same path inside and outside, named volumes and the image's anonymous volume all work. `local_node.docker_data_dir` overrides this. If the data dir is on no mount, the Docker runtime is turned off with an error, because servers would otherwise get an empty folder created on the host.
  - The image runs as root (distroless default) and hands server folders to UID 10001. Running it unprivileged (`user:` plus `group_add:` with the socket's group) also works, and servers then run as that user. Socket access is root-equivalent either way.
  - `trusted_proxies` must name the reverse proxy's own address, never a whole Docker range: game containers live there too.
- **IP bans** are enforced at the proxy, network-wide or per server, with an optional expiry and reason.
- **Player counts** (2026-12-01): online = logins the proxy forwards right now; max = `max-players` from `server.properties` (`show-max-players` in `velocity.toml`, `max_players` in a BungeeCord/Waterfall `config.yml`), read through the node runtime's file op, so remote nodes work the same. Cached per server for a minute (15 s after a failed read) and dropped when the file editor or config editor writes. A status ping was rejected: it needs the server up, costs a connection per server and refresh, and would show up as traffic on the backend. The file value takes effect on the next start, so it can be ahead of the running server. Unknown max (`-1`) shows the online count alone.
- **Network page** (`GET /api/v1/network`, every role): every proxy route (each hostname, plus the default server's catch-all for IP/unknown names) with server, node, state, players, wake mode, and a DNS check. The check resolves each hostname on the panel and compares with this machine's interface addresses and what the `public_url` host resolves to. **No third-party IP lookup.** When none of those addresses is public (NAT, localhost URL), a mismatch shows as "cannot tell" instead of "points elsewhere". Known gap: a `public_url` behind a CDN proxy (e.g. Cloudflare orange cloud) resolves to the CDN, so game names pointing at the real IP show "points elsewhere" unless the machine itself has that IP.
- **Dashboard events** (`GET /api/v1/events`, every role) show only server events from the audit log (power, wake/sleep, create/delete/reinstall, backups taken/restored, schedule runs); sign-ins, file edits and console commands stay out.

## Bedrock players (2026-12-02)

One central **Geyser standalone** run by the panel; no Bedrock Dedicated Server, no PocketMine/Nukkit. Code: `internal/geyser`, `internal/gameproxy` (`ServeGeyser`, `ReadProxyHeader`), `internal/httpapi/bedrock.go`, migration 00011 (`servers.bedrock`).

- **Path:** Bedrock client → Geyser on the panel host (Bedrock port, default 19132: RakNet on UDP, NetherNet signaling on TCP; NetherNet media on UDP 19133) → the built-in proxy's **Geyser listener on 127.0.0.1** (port picked once, kept in the settings) → the server, like any Java player. `forward-hostname: true` puts the host the Bedrock client connected to into the Java handshake (Geyser parses the client's `ServerAddress` with Cloudburst's `JoinAddress`: port, `https://` scheme of NetherNet addresses and IPv6 brackets are removed; `RouteHost` strips them again defensively). So hostname routing, the Default server (players who typed an IP), sleep/wake, IP bans, per-IP limits and player tracking work for Bedrock players. Remote-node servers get Bedrock players the same way, through the proxy's agent tunnel.
- **PROXY header trust:** the public listener never reads a PROXY header (a client sending one is not routed). The Geyser listener is separate, bound to 127.0.0.1, refuses non-loopback peers, and **requires** a PROXY header (v2, or v1 text) on every connection (Geyser `advanced.java.use-haproxy-protocol: true`); the header's address is used for bans and limits. Only processes on the panel host (or in the panel container's network namespace) reach it: Geyser, and native servers, which run as the panel's own user anyway (see "Security model"). Docker servers cannot (bridge network, no host loopback). Rejected: trusting PROXY headers from loopback on the public port, because tunnels (frp, playit, a reverse proxy on the host) make every player look like 127.0.0.1.
- **Floodgate data only from Geyser:** a handshake on the public port whose hostname carries Floodgate data (`\0^Floodgate^…`) is refused, so a leaked key (viewers can read server files) cannot be used to log in as a Bedrock player through the proxy. Direct access to a backend port needs a process on the host.
- **Floodgate per server** ("Bedrock players" in server settings, admins): Paper family/Spigot/Folia → `floodgate-spigot.jar`, Velocity → velocity, Waterfall/BungeeCord → bungee, all from GeyserMC's download API (sha256 from the API, checked by the node's `addons.fetch`; `download.geysermc.org` is an allowed host); Fabric/Quilt → Floodgate from Modrinth (sha512) plus Fabric API when missing; NeoForge → Modrinth. The panel's **shared key** (16 random bytes, Floodgate's raw AES key despite the name `key.pem`, made once and stored in the settings, never in an API answer) is written to `plugins/floodgate/key.pem` (`config/floodgate/key.pem` for mods, checked in the Floodgate-Fabric jar) through the node's upload op, so remote nodes work. Turning it off only stops Bedrock players at the proxy; Floodgate stays. The status (jar, newest build, key matches, restart needed) is read on the node; the key is compared on the panel, never sent to the browser.
- **Servers without Floodgate** (vanilla, Forge, or Bedrock off): a Bedrock connection gets "<name> does not accept Bedrock players" from the proxy before anything is woken. Geyser has no per-server auth type, so the proxy decides.
- **Wake:** Bedrock players are never sent to the limbo. Geyser does not follow a Java Transfer packet (it disconnects with `disconnect.transfer` unless an extension sets a Bedrock address, and the Java address would be wrong); the limbo's dialogs are pointless too. Limbo becomes **hold** for them, kick stays kick.
- **Server list:** Geyser's MOTD and player-count passthrough pings the Geyser listener; the proxy answers itself (the MOTD from Settings or the panel name, `&` codes, online = players on Bedrock servers, max = their summed max players). No server is pinged or woken.
- **Where Geyser runs:** through `pkg/serverrt` like a server (own manager in `<data>/geyser`, Kind `geyser`, stop command `geyser stop`, pidfile, console log, reconnection after a panel restart, `keep_servers_running` applies). Panel in a container (the shipped compose file) → a Geyser container from the Java 21 image on the host network, or in the panel container's network namespace when the panel is on a bridge (then publish the Bedrock ports on the panel container). Native panel → native Java 21+ (Geyser 2.12 is built for 21), else a host-network container. The container is hardened like servers (read-only root, no capabilities, own UID).
- **Supervision:** restarted after a crash or an unexpected exit with backoff (5 s doubling to 5 min, reset after 5 minutes up). The config (`config.yml`, written on every start) and key are fingerprinted; a change in settings, key, jar or runtime restarts Geyser, a panel restart with nothing changed keeps it running.
- **Updates:** Geyser comes from GeyserMC's download API with the published sha256 checked; the card shows installed and newest build (looked up every 6 hours) and updates with one click (restart included). Floodgate updates through "Update Floodgate" on the server.
- **Geyser config choices:** `transport: both` by default (NetherNet plus RakNet for older clients and tools; NetherNet only is a setting), Bedrock-side PROXY protocol off (direct and transferred-in clients send none), `log-player-ip-addresses: false`, `enable-metrics: false` (privacy), STUN discovery left on.
- **BedrockConnect** (consoles): it transfers players to the address they typed (or a custom server's address), as a hostname unless its `fetch_ips` is on; the client then reports that host in `ServerAddress`, so routing works as for a direct join. `GET /bedrock/bedrockconnect.json` (admins, operators) exports a `custom_servers` file (name, hostname, Bedrock port, the panel icon only for a public https panel URL).
- **Roles:** everyone sees the Bedrock endpoint (`GET /bedrock`) and a server's Bedrock state; admins change Geyser (`/settings/geyser`, audited `geyser.settings`, `geyser.update`, `geyser.restart`) and a server's Bedrock players (`server.bedrock`).

## Files and databases

- **SFTP is built into the panel** (decided 2026-12-04, replacing "log in as `user.server` with the panel password"): SFTP only, no plain FTP or FTPS. One port (`[sftp] addr`, default `:2022`), ed25519 host key in the data dir, fingerprint shown in the UI.
  - **Opt-in per server, with separate credentials:** turning on "SFTP access" (Files tab) creates a username `<name-slug>.<id prefix>` and a generated password (shown once, argon2id hash stored, "New password" replaces it); SSH public keys can be added. Off ends open sessions at once.
  - **Who:** the per-server right `sftp` (follows `files.write`: admins always, operators on Docker servers only, as a native server's files are code execution as the panel's user; grants count on Docker servers only). A login also stops working when the user who turned it on (or last changed it) loses that right, or the server is deleted.
  - **Jail:** `pkg/sftpd` serves only the sftp subsystem through `os.Root` with the file manager's rules (`.craterium` hidden, the folder itself untouchable); no links, no chown, permission bits only; the Floodgate key cannot be read (also through links). No shell, exec or forwarding.
  - **Limits:** login throttling per address and username (`auth.Limiter`), 8 sessions per server, 15 minutes idle, 16 GB per file, 64 open files per session; logins and failures go to the audit log (no passwords).
  - **Remote nodes:** the panel keeps SSH and the login and passes each session to the agent as a stream (`nodeapi.StreamSFTP`), which serves it with `pkg/sftpd`. Nodes still need no open port. Agents announce it with `AgentHello.Features` (`"sftp"`); the UI says when an agent is too old.
- **MariaDB:** one container per node, with a database and user per server on demand.
  - Remote access is toggled per database (port pool and IP allowlist).
  - There is no DB web UI; the panel shows credentials, reset-password and download-dump.

## Backups and schedules

Decided 2026-11-29 (built in `internal/backup`, `internal/schedule`, `pkg/backupfs`, `pkg/s3`). Remote nodes since 2026-11-30.

- **Format:** tar.zst (`klauspost/compress`, BSD-3-Clause/Apache-2.0/MIT parts, AGPL-compatible), streamed: memory does not grow with the server. Stored **on the server's node** at `<data>/backups/<server id>/<UTC timestamp>-<backup id>.tar.zst` (the panel's data dir for the local node, the agent's `data_dir` for a remote one), folder and files `0700`/`0600`, outside every server folder. Modes and mtimes are kept, owners are not (a restore gives the files the owner of the replaced folder when the panel runs as root). A SHA-256 is stored per backup and checked on restore.
- **What is archived:** the server folder through `os.Root` (a symlink swapped in cannot make the panel read outside it), without `.craterium` and without the per-server ignore list (a small .gitignore subset: names anywhere, `dir/`, anchored paths, `*?[]`; no `!` or `**`). Symlinks are stored as links, never followed; links that point outside the folder are left out with a warning. FIFOs, sockets and devices are skipped.
- **Consistent snapshot:** while a game server runs: `save-off`, `save-all flush`, wait for `: Saved the game` (or `world`, older versions) on the console for up to 2 minutes, archive, then `save-on` always. If the line never comes, the backup is taken anyway with a warning. Servers that cannot receive commands (reconnected on Windows) are archived with a warning. Proxies are archived directly. A starting or stopping server is waited for (up to 3 minutes); installing servers are refused.
- **One task per server:** a backup, a restore and a scheduled restart never overlap on one server. API requests fail at once (409) when the server is busy; scheduled runs wait for their turn. Runs of one server's schedules go one after another and a schedule never overlaps itself.
- **Restore:** refused while installing. Holds the server (Start, Restart, reinstall, delete and file writes are refused), stops it and waits, takes a **safety backup** (if that fails nothing is restored), extracts into `<data>/servers/.restore-<id>` (same file system), checks the checksum, swaps folders by rename (`.replaced-<id>` until done), moves a legacy `.craterium` along, and starts the server again if it was running. The extractor refuses absolute paths, `..`, `.craterium`, links that escape and entries below links; links are created last. A crash mid-swap is rolled back on the next start.
- **Retention:** per schedule "keep the newest N" (0 = all); the newest 3 safety backups; the newest 5 failed rows; and a global **max backups per server** (0 = no limit, the default). Over the limit the oldest scheduled and safety backups go first; **manual backups are only deleted by hand**, so a manual backup is refused when the manual ones alone reach the limit.
- **S3 (optional):** own small SigV4 client (`pkg/s3`: put with multipart above 64 MB, get, delete, a write/read/delete test) instead of minio-go: minio-go is Apache-2.0 and would be allowed, but it pulls a large dependency tree for four requests. Path-style addressing is a switch (MinIO, Garage, SeaweedFS need it). Uploads happen after the local archive is written; "keep a local copy" can be turned off. A failed upload leaves the backup local with a warning. Restores and downloads of S3-only backups stream from S3.
- **Secrets:** the S3 settings live in the settings table like the rest; the secret key is write-only through the API (`secret_set`), stored in plain text like TOTP secrets. Encrypting settings at rest is a separate, panel-wide task.
- **Schedules:** 5-field cron (own parser, Vixie day-of-month/day-of-week semantics, `@daily` and friends) in one panel-wide **schedule time zone** (an IANA name in Settings; empty = the host's zone; `time/tzdata` is embedded). A time that does not exist on a DST change is skipped, a repeated time runs once. Kinds: backup (with keep N), restart (optional in-game `say` countdown up to 30 minutes, then graceful stop and start; skipped when the server is not running), console commands (one per line; skipped when not running).
- **Missed runs** (panel down): a run late by less than one interval of its schedule runs once at start; older ones are skipped and recorded as skipped.
- **Roles:** everyone sees backups and schedules. Admins and operators take, download and restore backups, edit the ignore list and manage schedules (operators already control power, console and files). Only admins delete backups and change the limit, the time zone and the S3 target. Viewers cannot download backups (they can still download files; see "Viewers can read every file" in NEXT.md).
- **Deleting a server** deletes its backups too (on its node and in S3). For a remote server this is best effort: if the agent cannot delete the folder, the panel logs it and removes the records anyway.
- **Remote nodes (user's choice, 2026-11-30): backups stay on the node.** No backup bytes cross the panel, except when a user downloads one (streamed from the agent over a `backup.download` stream, or from S3 by the panel). The split: `internal/backup` keeps everything that needs the database or decides something (records, one task per server, settle, save-off/flush/save-on through console commands and events, notes, retention, safety backups, stop/hold/start around restores, the S3 settings); `pkg/backupfs.Disk` does the file work on the node (archive via `.partial` and rename, S3 upload, remove, open, extract-and-swap, crash recovery). The local node runs `Disk` in-process (`nodes.Local`); the agent answers `backup.archive`, `backup.s3upload`, `backup.remove`, `backup.replace` with the same code. Archives, uploads and restores are calls without the 30 s timeout (bounded at 12 h; they end at once when the agent disconnects).
  - **S3 from the node:** the panel sends the S3 settings with each call that needs them (upload, restore of an S3-only backup); the agent never writes them to disk. The node must reach the S3 endpoint itself ("Test connection" in Settings checks it from the panel only). S3 **deletes** and downloads of S3-only backups run in the panel, so they work while the node is offline. The secret travels over the agent connection, which is TLS in any real setup.
  - **Hold on remote servers:** the panel holds the server (Start, Restart, reinstall, delete and file writes refused through the panel), and the agent holds its own runtime during `backup.replace` and refuses unless the server is stopped, so nothing on the node (its autostart after an agent restart) can start the server while its folder is swapped. The agent rolls back an interrupted swap and removes partial archives at start, before it starts any server.
  - **Offline nodes:** a backup, restore, download from the node or delete of a node file answers 409 "the node is offline"; a schedule of such a server is recorded as failed with that message, and other servers' schedules run as usual. Retention that cannot delete a file on an offline node keeps the record and tries again after the next backup.

## Config and editor

- **Config tab:** choose a config file or plugin and get a form.
  - Parsing and saving happen in Go on the agent, using comment-preserving node APIs that change only the edited keys.
  - Forms come from curated JSON schemas (`schemas/`) where they exist, with a generic form generated from the file structure as the fallback.
  - Plugins with custom widgets (e.g. BlueMap) are tagged **Enhanced**.
- **Raw file editor:** Monaco. **Console:** xterm.js.
- **Code of Conduct** (Minecraft 1.21.9+): a dedicated, polished editor with multiple languages and a preview.

## Stats

- uPlot for charts, styled flat to the brand: no glow, no gradients.
- Collected:
  - Server resources: CPU, RAM, disk, network.
  - Node host stats.
  - Game metrics, via **Spark** for now (a Craterium companion plugin comes later).
- Storage: the panel DB with rollups (10 s for 24 h, 1 min for 7 d, 1 h for 1 y), plus an optional `/metrics` endpoint.
- **Per-server metrics (2026-12-01):** every 10 s the panel samples each running server: CPU in percent of one core (like `top`; 200% = two cores), memory used and its limit (Docker: the container limit, without page cache like `docker stats`; native: resident memory against the heap `-Xmx`, as native servers have no hard limit), and players as counted by the built-in proxy. CPU and memory are measured on the server's node by `serverrt.Manager.SampleUsage` (`/proc` for native servers, Linux only; one-shot Docker stats requests, four at a time); remote agents send the same samples with their `metrics` notification (`nodeapi.Metrics.Servers`, optional, so older agents chart players only). One transaction per round; 1 min and 1 h rollups (average plus peak) are recomputed every minute over the last minutes; stopped servers write nothing, so charts show gaps. API: `GET /servers/{id}/metrics?range=1h|24h|7d|30d|1y` (raw, raw, 1 min, 1 h, 1 h) and `range=now` for the live strip on the console.
- **RAM slider** with recommendations per software and modpack, and an overview showing how RAM is distributed across servers per node. The same for storage.

## v1 features

- Servers: console, files and config.
- Backups and schedules. Backups go to the node disk, optionally to S3-compatible storage.
- Players: whitelist, ops, bans, online list.
- Plugin and mod installer: Modrinth and Hangar.
- Modpacks: Modrinth `.mrpack` and CurseForge server zips (uploaded).
- Permissions: per-server permission sets, with presets and individual rights (done 2026-12-04, see "Per-server permissions").
- Notifications: in-panel, Discord webhook, generic webhook / ntfy.

After v1: MCP server, companion plugin/mod, CurseForge API.

## Per-server permissions (2026-12-04)

Decided with the user: the global roles stay exactly as they were; an admin can **add** rights for one user on one server. Grants never remove anything. Code: `internal/httpapi/access.go` (`roleHas`, `s.can`, `s.need`), `internal/store/access.go`, migration **00012**, UI `AccessSettings.svelte`, `web/src/lib/access.ts`.

- **Rights** (stable ids): `view`, `console`, `power`, `files.read`, `files.write`, `config` (config editor and Code of Conduct), `players`, `plugins`, `backups` (take, download, restore, ignore list), `schedules`, `settings` (name, hostname, autostart, sleep), `sftp`, `database`.
- **Roles:** admin = every right. Operator = everything except `settings`; `files.write`, `plugins` and `sftp` only on Docker servers. Viewer = `view`, `files.read`.
- **Always admin-only** (no right covers them): create, delete, reinstall and import servers, memory, runtime and Docker limits, the default server, Bedrock per server, deleting backups, reading the Floodgate key, the Access list itself.
- **Native servers:** `files.write`, `plugins` and `sftp` cannot be granted there (422 with the reason; see "Security model"). A grant made while the server ran in Docker stays stored but does not count while it runs natively.
- **One check:** every per-server route uses `s.need(right)` or `s.can(r, server, right)`; the console socket re-checks with `s.userCan` before commands and every 30 s, so a changed grant closes it and the client reconnects with the new rights.
- **Storage:** the `server_members` table from 00001 (never written before) holds the grants, `permissions` = comma-separated right ids; rows cascade with their server and user.
- **API:** `GET /servers/{id}/access`, `PUT|DELETE /servers/{id}/access/{user}` (admins, audited `server.access`); `rights` in every server JSON (the UI hides actions with it); `grants` per user in `GET /users`.
- **UI presets:** Moderator (view, console, players), Operator (+ power, config, backups, schedules, files.read), Manager (+ files.write, plugins, settings, sftp, database). Rights the user's role already gives are not stored.

## Privacy (GDPR)

- **No player IPs are stored**, only salted hashes. IP bans are the exception: they hold exactly what an admin enters (an IP or CIDR), or a keyed hash when banning "this player's IP".
- Panel login sessions keep a truncated IP (/24, /48).
- Retention settings with automatic purging, player data export (Art. 15) and erasure (Art. 17), and imprint and privacy links.

## Design

- **Pixel-brutalist and Minecraft-like**, from the Craterium brand: flat surfaces, chunky 2px borders, hard offset shadows, pixel icons, stepped animations. No hairlines, glows, gradients, blur or glassmorphism.
- Light and dark mode follow the system, with a manual toggle.
- Icons: [Craterium/icons](https://github.com/Craterium/icons) as a git submodule at `web/icons`.

## Development

- `make dev` / `make craterium` start with a seeded admin, `dev` / `craterium-dev`, with onboarding skipped and a `local` node. This only happens with `-dev`, and the panel refuses to start that way when `public_url` is not localhost.
- `make dev-fresh` starts from an empty database to test onboarding.

## Releases and CI

Set up 2026-11-29, mirroring the Craterium API repo (`.github/workflows`, `.goreleaser.yaml`, `tools/notices`).

- **CI** (`.github/workflows/ci.yml`, on push to main and on pull requests): gofmt, `go mod tidy -diff`, `go vet` (also for Windows and macOS), `go test -race`; svelte-check, the web build, the binary with the UI embedded plus a start-up smoke test; a multi-arch Docker build (no push) and a smoke test of the amd64 image. staticcheck and govulncheck are not run, like in the API repo.
- **Releases** (`release.yml`, on `v*` tags) run CI first, then:
  - **Binaries** via GoReleaser for linux/amd64, linux/arm64, windows/amd64 and darwin/arm64 (no Intel Mac, no Windows on ARM, no 32-bit ARM). Archives carry LICENSE, README.md and THIRD_PARTY_NOTICES.txt. `checksums.txt` is signed keyless with cosign (`checksums.txt.sigstore.json`); there is no SBOM for the archives, like in the API repo.
  - **Image** `ghcr.io/craterium/craterium` for linux/amd64 and linux/arm64, with BuildKit SBOM and provenance (`mode=max`) attestations, signed keyless with cosign by digest, and a Trivy scan uploaded to code scanning (report only). Tags: `1.2.3`, `1.2`, `1` (not for 0.x) and `latest`; pre-releases only get their own tag.
- **Action pins** are full commit SHAs with the version in a comment, taken from the API and images repos or checked with `git ls-remote`. Dependabot updates them weekly, together with Go modules, npm (TypeScript majors ignored), the icons submodule and Docker base images.
- **Third-party notices and license check** (`tools/notices`, `make notices`): `THIRD_PARTY_NOTICES.txt` lists the license of every Go module compiled into the binary (all release platforms), every npm package bundled into the web UI, and the fonts and icons. CI fails when it is stale and when any license is not on the AGPL-3.0-compatible allow list (MIT, BSD, ISC, 0BSD, Apache-2.0, MPL-2.0, public domain, OFL-1.1 for fonts, CC-BY/CC-BY-SA-4.0 for icons and data) or not recognised. Which npm packages are bundled is checked against a source-mapped build, so a package that slips into the bundle without being listed fails CI too.

## Security model (review of 2026-11-29)

The full review is in `/home/user/craterium-security-review.md` (not in the repo); fixes are tracked in NEXT.md.

- **Anything in a server folder is attacker-controlled** (plugins, mods, an exploit in the game). The panel keeps its own per-server state in `<data>/run/<id>` (0700): console log, pidfile, stdin FIFO. Every panel read or write inside a server folder goes through `os.Root`, so symlinks cannot lead it outside. An old `<server>/.craterium` is migrated once (regular files and a real FIFO only) and removed.
- **Native runtime = the panel's own OS user.** A jar in a native server's folder can read the database and use the Docker socket. So on native servers only **admins** change files (upload, editor, archive actions); operators keep power, console, the config editor (fixed keys only), Code of Conduct, backups and schedules. Docker is the default runtime in the wizard wherever it is available, and operators manage files there. Native servers get a minimal environment (no panel secrets). User's choice; per-server OS users on Linux are a possible later step.
- **Downloads** of server software must be https (http only from loopback, for a local Craterium API), also after redirects.
- **The database file** is 0600 (sessions, TOTP secrets, S3 key).

## Remote nodes and the agent (2026-11-30)

- **One runtime, two hosts.** The server runtime and its helpers live in `pkg/` (`serverrt`, `files`, `dockerapi`, `hostinfo`, `configedit`, `craterapi`, `s3`). The panel runs them in-process for its local node; the agent (`github.com/Craterium/Agent`, a separate repo, public) runs the same code on a node and imports this module. `serverrt` takes its own `Server` type and reports install results through a small `Store` interface (the panel's store, or the agent's link to the panel).
- **Transport:** the agent dials the panel (outbound only) at `/api/agent/v1/connect` with its node token. On top of the WebSocket, `pkg/protocol.Peer` carries calls with replies and ordered notifications; `pkg/nodeapi` lists the messages. After the handshake the panel sends `servers.restore` with the node's servers; later restores (after a panel restart) only add servers the agent does not track, so running servers are never adopted twice.
- **The panel mirrors remote servers** (`agentlink.Remote`): state, console history and install steps come from the agent's events, so status and console never wait on the network. While the agent is away, states read `unknown` and actions fail with "the node is offline". `internal/nodes.Registry` picks the local manager or a remote for every server; the HTTP API and the game proxy only see that interface.
- **Game traffic: tunnel only (user's choice).** Players connect to the panel's proxy as before. For a remote server the proxy asks the agent for a stream (`stream.open` with a one-time token); the agent connects the server's port to a new WebSocket to `/api/agent/v1/stream`. One stream per player: a slow or lossy player never stalls the others, which a single multiplexed connection would. Costs: one extra round trip when a player joins (measured 4 to 10 ms on loopback, about 100 ms for the first stream), and every byte crosses the panel host twice, so the panel's bandwidth bounds the player count across all nodes. Sleep and wake work unchanged because the proxy sees every connection.
- **Files, config editor and Code of Conduct** run as `pkg/fileops` operations: in-process for the local node, through the agent (`files.op`) for remote ones, with uploads and downloads as streams. The HTTP layer keeps permissions, limits and the audit log.
- **Backups and schedules** of remote servers: archives stay on the node and go to S3 from the node; the scheduler runs for servers on every node. See "Backups and schedules" above.

## Updates (2026-11-30)

- **One click, never automatic** (user's choice). The panel checks GitHub every 6 hours and on "Check now"; Settings, Updates shows the panel's and each agent's version and the newest release. One button updates the agents that are behind, then the panel. Release candidates only when "Offer release candidates" is on.
- **Trust: our own ed25519 release key** (user's choice, over Sigstore keyless or plain checksums). The release workflows sign `release.json` (project, version, sha256 of `checksums.txt`, image digest) with the `RELEASE_SIGNING_KEY` secret; the panel and the agent ship the public key (`pkg/selfupdate.TrustedKeys`) and refuse anything else: wrong key, other project, other version, changed checksums or archive. A build without a key says it cannot update itself. Key handling: `go run ./tools/releasesign -genkey`; the private key lives only in the GitHub secret. To rotate, add the new public key next to the old one for one release, then drop the old one.
- **Binary installs** replace the binary next to the running one (keeping `.old`) and re-exec in place: same pid, so systemd sees nothing, and game servers keep running and are reconnected, also when `keep_servers_running` is off. The process needs write access to its binary's folder; otherwise the card says why.
- **Docker installs** pull the new image by its signed digest and start a helper container from it with the Docker socket. The helper stops the old container, creates a new one with the same settings (settings that only repeat the old image's defaults are dropped, so the new image's entrypoint, environment and health check apply), waits for it to be healthy, and removes the old one; on any failure the old container comes back under its name. A container without the Docker socket cannot update itself.
- **Agents** get `agent.update` from the panel and run the same updater against `Craterium/Agent` releases. They answer first, then restart; servers keep running.
- **Forks and mirrors:** `CRATERIUM_UPDATE_API` / `CRATERIUM_UPDATE_KEYS` (panel) and `CRATERIUM_AGENT_UPDATE_API` / `_KEYS` (agent) point the updater at another release source and trust extra keys.
