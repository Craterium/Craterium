# Where to continue

State as of 2026-11-24 (evening). Read [docs/decisions.md](docs/decisions.md) first: it records every design decision made with the maintainer, so nothing below needs to be re-asked.

## What works today

Run `make dev`, then open <http://localhost:5173/api/v1/dev/login> (user `dev`, password `craterium-dev`).

- **Accounts and security:** setup code printed at first start, onboarding wizard, password + TOTP + passkeys, roles (admin, operator, viewer), sessions, CSRF checks, login throttling.
- **Nodes:** the panel host is a node by default (`local`, in-process, with CPU/RAM/disk charts). Remote nodes have the WebSocket handshake and tokens, but no agent exists yet.
- **Servers on the local node (native Java):** create wizard, install with live step progress (lookup, Java, download, checksum, installer, configure), start/stop/restart/kill, live console (xterm.js), settings, reinstall, delete. Servers survive a panel crash or restart and are reconnected (`pkg/serverrt`).
- **Craterium API client:** software list, versions, builds, verified downloads, read-only catalog passthrough (`/api/v1/catalog/*`).
- **Error pages** in the SPA and from the Go server, Dockerfile, compose file, Makefile.

## Files, config and Code of Conduct: done

Backend (`pkg/files`, `pkg/configedit`, `internal/httpapi/files.go`) and UI (`FileManager`, `ConfigTab`, `CodeOfConduct`, `CodeEditor` in `web/src/lib/components`) are done and tested (Go tests plus a Playwright pass on a seeded server).

- YAML and TOML edits replace only the bytes of the edited value and are refused if anything else would change (`checkOnlyChanged`). The re-encoding risk noted here before is gone.
- Monaco 0.57.0 is lazy-loaded via `#lib/monaco.ts`; only the contributions in `monaco-contribs.ts` and YAML/JSON/INI/shell plus a small TOML grammar are bundled. In 0.57 the package uses subpath exports (`monaco-editor/editor/editor.api`, `languages/definitions/*`); CSS files cannot be imported through them, use `features/codicon/register`.
- Monocraft 4.2 (OFL) is in `web/static/fonts` for in-game previews.
- `Start` re-applies `server-port`, since the raw editor can change it.

**Config tab, 2026-12-01:** two-column form with search, a "changed" filter, per-field undo and a sticky save bar (Ctrl+S). Schemas carry optional hints (`widget`: slider, duration, port, seed, segmented; `unit`, `slider_max`, `wide`, numeric `options` for special values, option `icon`, section `preview`: server-list, chunks, spawn), checked when `pkg/configedit` loads. server.properties shows a server-list entry with icon upload (cropped to 64×64 PNG in the browser, saved as `server-icon.png` through the files API), a chunk diagram and a spawn/border sketch.

**Still open here:**

- **Remote nodes build the config form on the agent** (`fileops.OpConfigDoc`), so the new hints, previews and ranges only show there once the agent is rebuilt against this `pkg/configedit`. An older agent sends plain fields; the UI falls back to plain controls.
- ~~**Code of Conduct format is unverified**~~ checked by the user on a real server 2026-12-10: fine.
- ~~**Viewers can read every file**~~ **fixed 2026-12-10:** viewers get files only through a grant, and secret files and values stay hidden without the new `secrets` right (docs/decisions.md, "Secrets in server files").
- A symlink inside a server folder that points at `.craterium` would expose it to the file API. Only the server process can create one today (native runtime = same user anyway); the Docker runtime should close this.

## SFTP: done 2026-12-04

Decisions are in docs/decisions.md ("Files and databases"). Code: `pkg/sftpd` (jailed SFTP subsystem), `internal/sftpserver` (SSH, logins, limits, sessions), `internal/httpapi/sftp.go`, store migration **00013**, `nodes/sftp.go` and `agentlink/sftp.go` (remote: `stream.open` kind `sftp`), `SftpCard` in the Files tab. Tested: Go tests with a real `x/crypto/ssh` + `pkg/sftp` client (password, key, wrong password, rate limit, jail escapes, `.craterium`, Floodgate key, disabled, new password, roles, session cap, idle timeout, held folder, remote session through a fake agent), and by hand with OpenSSH `sftp` against the built binary (put/get/ls/rm/mkdir/rmdir, jail tries, exec refused, key login, off).

**Still open here:**

- **The agent** must serve stream kind `sftp` and announce `Features: ["sftp"]` in its hello (see `nodeapi.StreamSFTP`); until then remote servers show "update the agent". Not tested against a real agent.
- No FileZilla/WinSCP check by hand (OpenSSH `sftp` and the Go client only).
- The host shown is the public URL's host; a panel behind a reverse proxy on another machine needs SFTP's port forwarded there (or a config key for the SFTP host, not built).
- A restore closes open SFTP sessions within 30 s (writes fail at once).
- Changes are not quota-checked (no free-space check), like uploads in the file manager.

## Backups and schedules: done

Decisions are in docs/decisions.md ("Backups and schedules"). Code: `internal/backup` (archive, extractor, service, restore), `internal/schedule` (cron parser, scheduler), `pkg/s3` (SigV4 client), `internal/httpapi/backups.go`, store migration 00007, `serverrt/hold.go` (Hold, Note, WaitStopped). UI: `BackupsTab`, `SchedulesTab`, the Backups section in Settings.

Tested: Go tests (archive round trip, traversal and symlink rejection, retention, S3 upload/restore against a fake server, SigV4 known answer, cron math incl. DST, missed runs, restart countdown, API roles), and by hand on a real Paper 1.21.11 server in Docker: live backup (save-off, "Saved the game", save-on; 253 MB in 3 s), restore while running (stop, safety backup, swap, start), scheduled restart with countdown.

**Still open here:**

- **S3 against a real server** (MinIO, Garage, AWS, R2) is untested: only the AWS SigV4 test vector and a fake server. Run "Test connection" in Settings and one backup/restore against Garage or MinIO.
- **Remote nodes: done 2026-11-30.** Archives stay on the node (`pkg/backupfs`, run by the agent), S3 uploads and S3-only restores run on the node, schedules run for every node. Checked end to end with a real Paper 26.3 on a second node (agent on the same host): live backup with save-off/flush/save-on, download (sha256 matches), restore while running (safety backup, swap, restart), S3 upload from the node with keep-local off and a restore from that S3-only backup (against a small in-memory S3 stand-in, not a real S3), delete on node and in S3, a cron command and a cron restart with countdown, and the offline answers (409, schedule "node offline"). Still open there:
  - ~~**Orphaned archives**~~ **done 2026-12-04:** Settings, Backups lists archives no record names (per node, older than an hour) and deletes them; optional grace period for automatic deletion. Remote nodes need an agent with a `backup.list` handler (see docs/decisions.md); older agents show as "too old".
  - **Deleting a remote server** removes its backups folder through `backup.remove` (tested with a fake agent, not end to end).
  - The node must reach S3 itself; "Test connection" runs from the panel only. A per-node S3 test would need a call.
  - An agent older than these calls answers them with an unknown-call error; the panel does not check the agent version first.
- ~~No per-file restore~~ **done 2026-12-10**, see "Single files from a backup" below. ~~Progress percentage~~ **done 2026-12-10** (docs/decisions.md "Progress of long jobs"); older agents send no progress (indeterminate). Not checked end to end: a real remote agent (progress notifications, `backup.store`), Docker pull progress against a daemon, S3 against a real server.
- ~~**Free-space check**~~ **done 2026-12-04** before backups, restores, imports and zip uploads (estimates in docs/decisions.md). Remote folder sizes need an agent built against this `pkg/fileops` (`disk.usage`); older agents are estimated from the newest backup.
- **Backups dir is fixed** to `<data>/backups` (panel and agent); a config key for another disk would be easy (the restore temp folder must stay next to the server folders).
- A **download of an S3-only backup** is streamed through the panel (no presigned URL). Restores of S3-only backups download it on the server's node (the panel host for local servers).
- The S3 secret is stored in plain text in the database, like TOTP secrets.
- ~~Notifications on failed backups or schedules~~ done with notifications (2026-12-04).

## Single files from a backup: done 2026-12-10

Browse a finished backup, preview text files, restore files and folders into `restored/<date>/` or in place, download them as a zip. Decisions in docs/decisions.md ("Single files from a backup"). Code: `pkg/backupfs` (`index.go`, `browse.go`, frames in `archive.go`), `pkg/nodeapi/browse.go` (handlers the agent and the tests share), `internal/agentlink/backupbrowse.go`, `internal/backup/paths.go`, `internal/httpapi/backupfiles.go`, `BackupBrowser.svelte`; agent branch `wt/filerestore` (feature `backup.browse`). Tested with Go tests (framed archive round trip, index built from an old archive, 120,000-entry archive, traversal/absolute/`.craterium`/escaping links refused, side folder and in place, folder replace removes newer files, symlinks, S3-only with and without range support, zip, API rights and masking, audit, fake remote agent, old agent refused) and in a browser on the built binary (browse, preview, side-folder and in-place restore with safety backup, phone width).

**Still open here:**

- Not tried with a real remote agent or a real S3 (range requests are only checked against a stand-in), nor on a backup of many GB (the 120,000-entry test is synthetic).
- In place takes a safety backup of the **whole** server; one of just the replaced paths would be faster for big servers but needs a "partial" flag on backups (a full restore of a partial one would wipe the server).
- `restored/` is part of the server folder, so later backups include it until the user deletes it. No cleanup or warning yet.
- Older agents (no `backup.browse`) are refused with "update the agent"; the agent's go.mod must move to a panel release with `pkg/nodeapi/browse.go` (build with a go.work until then).
- The file list of an S3-only backup is built by streaming the whole object once from the node; with "keep a local copy" off the list built at backup time is removed with the local archive.

## Bot protection in the proxy: done 2026-12-10

Decisions in docs/decisions.md ("Bot protection in the proxy"). Tested with Go tests (limiter math, automatic switching, known-player matching, names per address, whitelist path, API roles, metrics, privacy retention/export/erase) and fake clients against the real proxy (a flood from 150 addresses is refused and trips the mode, a known player still gets in, a restart burst of 50 passes, a refused login does not wake a sleeping server), plus a flood against the built binary from loopback and the Network card in a browser.

**Still open here:**

- **No real client yet:** check that the disconnect texts show in a 1.21/26.x client, and that a known Bedrock player (through Geyser) is recognised on a second join.
- Existing installs start with **no known players**: until players have joined once after the update, "under attack" mode lets in only whitelisted players and operators. Seeding from `usercache.json` was not built (it holds everyone the server ever saw, bots included).
- The existing **16 connections per address** cap (from the security review) still applies to loopback, so a tunnel with more than 16 players connecting at the same moment drops the rest silently; the new login limits skip loopback, that cap does not.
- The settings sit in a dialog on the Network page; `ProtectionSettings.svelte` is self-contained and can be dropped into Settings (`<ProtectionSettings servers={...} />`) once that page's rework is merged.
- Counters for the last hour are in memory; a panel restart clears them (the Prometheus totals too).

## Single sign-on: done 2026-12-10

Decisions in docs/decisions.md ("Single sign-on"). Tested with Go tests against an in-process OIDC provider (`internal/sso/ssotest`: discovery, JWKS, token endpoint with PKCE; bad signature, wrong audience, azp, expired, nonce, issuer, state mismatch, other browser, replay, key rotation, userinfo groups) and an in-memory LDAP directory behind the connection interface (filter evaluation, injection, direct bind, groups, service account errors), an LDAPS handshake test with a custom CA, and a Playwright pass against a fake provider (settings, login button, sign-in, Account, Users).

**Still open here:**

- **Not tried against a real Authentik, Authelia, Keycloak, OpenLDAP, lldap or Active Directory.** StartTLS and the real LDAP wire protocol are only covered by go-ldap itself. objectGUID as hex and AD's `memberOf` are untested.
- No back-channel or front-channel logout: disabling a user at the identity server ends nothing in the panel until the session expires (or an admin deletes the user / signs them out).
- One OIDC provider and one directory. No nested AD groups (`LDAP_MATCHING_RULE_IN_CHAIN`).
- Invitations for OIDC match a verified email only; a provider that does not send `email_verified` needs auto-create or linking from Account.
- `public_url` should be set before enabling OIDC; the redirect URL otherwise follows the request host.

## Copies, test copies and moves: done 2026-12-10

Clone (optionally without worlds or plugins, to any node), one-way refresh of a test copy (everything, or configs and plugins; optional anonymising) and moving a server to another node. See docs/decisions.md. Open:

- Scheduled refreshes (e.g. nightly) as a schedule kind: not built. It needs the job to run without a request (the schedules runner has no admin actor) and a way to stop the test copy first.
- Copying or moving a server's MariaDB database (dump and load through the agent). Today: never copied; moving is refused while the database is on.
- Two servers on the same remote node copy through the panel (archive down, then up). An agent-side "copy archive to another server" call would keep it on the node.
- Anonymising names and UUIDs inside player .dat files (NBT) and common plugin data files (Essentials userdata, LuckPerms YAML storage).
- Not tried against a real agent with `backup.store` or a real Minecraft server: only the fake runtimes in `internal/httpapi/transfer_test.go` and the panel's own node in a browser.

## Warnings before restarts and stops: done 2026-12-10

Decisions in docs/decisions.md ("Warnings before restarts and stops"). Tested with Go tests (fake runtime, fast tick: marks, tellraw/action bar/say, skip when empty, early restart when everyone leaves, cancel, now during a countdown, the task lock against backups and copies, crash during a stop, texts), HTTP tests with a fake server process (power, bulk, schedules, settings, the share route), and in a browser on the built binary with a fake server jar (dialog, header chip and Cancel, bulk dialog, settings; desktop and phone width).

**Still open here:**

- **No real client yet:** check the chat and action bar messages on a real 1.21.x / 26.x server and that 1.12 gets `say`. Paper, Fabric and Forge all take vanilla `tellraw`; a server with a plugin that replaces `tellraw` or `title` is not covered.
- A countdown does not survive a panel restart (it ends without acting).
- The MCP `restart_server`/`stop_server` tools still act at once (no warning option).
- On a phone the server list hides the state column, so its countdown note does not show there; the server page does.
- Schedules have no "stop" kind; if one is added it should call `countdown.Run` with `countdown.Stop`.

## Player profile: done 2026-12-10

`/players/<name>`, see docs/decisions.md ("Player profile"). Tested with Go tests (aggregation across servers, renamed player via UUID and Mojang, Bedrock prefix matching, restricted user and hidden players, a failing and a hanging server with the concurrency bound, API rights for admin, viewer, restricted operator; sessions retention, export, erase; the proxy's session hook) and in a browser on a seeded panel (desktop and phone width, an action, the Players tab link, Privacy prefill). Open:

- **Sessions are not checked with real clients** through the proxy; only the hook's unit test and seeded rows.
- **IP bans cannot be tied to a player** (no player link on hash bans, nothing creates them). If wanted: a "ban this player's IP" action for online players that stores the hash with the player's UUID, then the profile can list it.
- Online now needs the built-in proxy; with it off the profile does not ask each console for "list".
- The profile has no cache: each load reads four files per visible server (bounded, rate-limited). A short per-server cache would help panels with hundreds of servers.

## In progress: built-in proxy (started 2026-11-24)

Decisions are in docs/decisions.md ("Networking"). Done and pushed:

- `internal/gameproxy`: handshake routing, PROXY v2, bans, offline/sleeping MOTD, wake (hold, kick, limbo hook), idle stop, per-IP cap. Tests in `proxy_test.go`.
- `internal/gameproxy/panelsrc`: adapter to store + runtime; `cmd/craterium/proxy.go` starts it (`[proxy]` in config, default `:25565`).
- `serverrt/network.go`: behind the proxy, servers bind 127.0.0.1; PROXY protocol is set in paper-global.yml / velocity.toml and recorded in the pidfile.
- Store: migration 00004 (sleep, wake_mode, idle_minutes, offline_motd; ip_bans). API: PATCH /servers/{id} sleep fields, /bans CRUD.

**Done since:** real Paper end-to-end (26.3 and 1.21.11: routing, status, PROXY v2, wake hold/kick/limbo, idle stop, bans); JDK discovery scans every install folder; paper-global.yml seeded before the first start; tests for bans/sleep/panelsrc; UI: Sleep card, address/players, admin IP bans page; **limbo waiting room** (`internal/gameproxy/limbo`, ids from `tools/limbogen`).

**Next, in order:**

1. **The user checks the limbo once with a real client** (void world on 1.21.11 or 26.x, waiting room by lowering `maxVerifiedWorld`). Tested so far with the minecraft-protocol client (strict parser) for 1.20.6, 1.21.1, 1.21.4, 1.21.11 and 26.1 against a real Paper wake; 26.2/26.3 layouts checked with `javap` only.
2. After every Minecraft release: `go run ./tools/limbogen -java <java25>` (ids and recordings, ~5 min), then compare the play-packet layouts (ClientboundLoginPacket, CommonPlayerSpawnInfo, ClientboundPlayerPositionPacket/PositionMoveRotation, titles, transfer) with `javap -c -p` against the previous release and raise `maxVerifiedWorld` in `limbo/world.go`.
3. **Limbo worlds (room, custom structure):** chunk layouts are unit-tested against recorded vanilla chunks for all 12 protocols, but no real client has joined them yet. Check in game (1.20.5/1.20.6, 1.21.1, 1.21.4, 1.21.5, 1.21.6+, 26.1, 26.3): the loading screen closes, the player stands on the floor (not falling, not stuck), blocks and lighting look right, the windows show sky, and the transfer still works. If a version breaks, return false from `worldsSupported` in `limbo/worlds.go` for it (falls back to the void).
4. ~~Serve the limbo data from the Craterium API~~: skipped for now (user, 2026-11-25); the data stays compiled in, one panel release per Minecraft version.

## Now (user, 2026-11-29): the road to a first usable release, in this order

The user asked for multiple agents. Plan: I do 1 and 2 on main myself; 3 to 6 run as parallel agents in git worktrees (I merge their commits onto main, no pushed branches); 7 last.

1. ~~**Operator text**~~ **done** (`web/src/routes/users/+page.svelte`): it says operators manage "the servers they are added to", but operators can start/stop, use the console, and edit files/config/CoC of **every** server (see `internal/httpapi/server.go` routes). Fix the text now; per-server permissions come later.
2. ~~**Auto-start on boot**~~ **done** (`serverrt/autostart.go`, "Start with the panel" in server settings; one server at a time, proxies first, waits up to 90 s for each to reach running; verified with a real Paper 26.3): per-server flag (migration **00006**), start flagged servers on panel start when they are not running (after `Restore`), staggered; UI toggle in Settings.
3. ~~**Backups and schedules**~~ **done 2026-11-29** (migration 00007, see "Backups and schedules: done" below).
4. ~~**CI and releases**~~ **done 2026-11-29** (see "Releases and CI" in docs/decisions.md and "Before the first release" below).
5. ~~**Panel in Docker**~~ **done 2026-11-29** (see "Panel in Docker: status" below) (agent): build the image, run compose with the host Docker socket, create a Docker server, check `docker_data_dir`, fix what breaks. Sandbox: containers have no internet; `docker build --network host` with the HTTPS proxy build args may be needed.
6. ~~**Security review**~~ **done 2026-11-29**, fixes in (see "Security review: status" below).
7. **The agent**, in progress (2026-11-30): runtime in `pkg/`, RPC and node registry in the panel, agent repo with connect, restore, install, power, console, metrics and game streams, tested end to end with a real Paper 26.3 on a second node (see docs/decisions.md "Remote nodes and the agent"). Packaging (install script, systemd, image, releases) is being built in the agent repo. Files, config and Code of Conduct of remote servers work too (20 MB upload and download checked end to end). **Backups and schedules on remote nodes: done 2026-11-30** (see "Backups and schedules: done" below).

### Panel in Docker: status (2026-11-29)

Verified end to end in the sandbox with the image built from `Dockerfile` and `docker-compose.yml`: build; compose with the host socket; data dir mapped automatically (different path `./data:/data`, same path inside and outside, explicit `docker_data_dir`, anonymous volume); hostinfo sees Docker inside the container; Paper 1.21.11 in Docker created through the API, installed (falls back to `eclipse-temurin:21-jre` because `ghcr.io/craterium/java` is not published), started, status ping through the panel's proxy with PROXY v2 (a direct connection without the header is refused), console commands, graceful stop, re-adoption after `docker restart` and after recreating the panel container (log appended, console reattached), delete of a running server (container and folder gone). The panel was tested as root (folders chowned to 10001) and as `user: 1000:1000` + `group_add` (servers run as 1000). Both networking modes were tested: host networking with the isolated `craterium` network (another container on it cannot reach a server), and the bridge fallback with `craterium-panel`. Design: docs/decisions.md, "Panel in Docker".

How to run: `docker compose up -d` with the shipped compose file (host networking; set `CRATERIUM_SERVER_PUBLIC_URL`). Sandbox build: Docker Hub rate-limits anonymous pulls (pull `node:24-alpine` from `mirror.gcr.io/library/...` and tag it), and TLS goes through the sandbox's intercepting proxy, so build local base images with the CA appended and pass `--network host --build-arg GO_VERSION=<tag> --build-arg NODE_VERSION=<tag>`. The panel container also needs a relay to the host-loopback HTTPS proxy to reach the Craterium API.

Still open:
- Not verified here: a real player login through the proxy (no client), Docker Desktop (macOS/Windows), rootless Docker and Podman (the self-detection skips daemons that do not know the container), SELinux hosts (bind mounts may need `:z`).
- When Docker is turned off because the data dir is on no mount, the API still says "Docker is not available on this node. Install Docker …": surface the real reason (the log has it).
- The bridge fallback cannot see host ports, so with the proxy **off** a port clash only shows on start.
- ~~Every start tries to pull `ghcr.io/craterium/java` first and falls back~~: the images are published (user, 2026-12-10).
- A server container can still reach the panel's own ports on the host (as with a native panel); bind the panel to 127.0.0.1 behind a reverse proxy if that matters.

### Security review: status (2026-11-29)

The report (`/home/user/craterium-security-review.md`, outside the repo) found 1 critical, 1 high, 3 medium, 10 low. Fixed on main, with tests:

- **C1** container escape through symlinks/forged pidfile in `<server>/.craterium`: state moved to `<data>/run/<id>` (0700), all panel file access in server folders via `os.Root`, legacy folder migrated safely, pidfile kind must match the runtime.
- **H1** native runtime = panel user: file writes on native servers are admin-only (user's choice), Docker is the wizard default, native servers get a minimal environment.
- **M1** dev mode: loopback only (listen address and Host header), open redirect fixed. **M2** console sockets re-check session and role. **M3** proxy: IPv6 /64 limit, global cap, lazy packet allocation, limbo read limits and deadline.
- **L1** login limits per account+address plus a large per-account budget, 4 concurrent argon2 checks, failed TOTP audited. **L2** passkey store capped and rate-limited. **L3/L4** done by the panel-in-Docker work (host networking, ICC off on the server network, no broad trusted_proxies). **L5** catalog escapes refused. **L6** `.craterium` case-insensitive. **L7** DB 0600, minimal JVM env, login-plugin commands redacted in the audit log. **L8** https-only downloads (loopback http allowed). **L9** image ref path-escaped.

Still open:
- ~~**L8 rest**~~ **done 2026-12-04:** a jar without a sha256 needs an admin's confirmation per install (create, reinstall, fresh-jar import). Agents enforce it once built against this `pkg/serverrt`; the panel checks first either way.
- ~~**L10**~~ **done 2026-12-04:** turning TOTP off needs a current code; admins reset lost phones in Users (audited, the user is told after the next sign-in); `craterium -reset-totp <user>` for the last admin.
- HSTS only behind a trusted proxy; Host header is not validated against `public_url` outside dev mode (cookies are host-bound, so rebinding gets no session; setup still needs the setup code).
- govulncheck runs in CI (not run in the sandbox: running a downloaded tool was not permitted here). Not assessed: Windows/macOS behavior, load tests of the proxy, the agent (not written).

## Bedrock players (Geyser + Floodgate): done 2026-12-02

Decisions in docs/decisions.md ("Bedrock players"). Code: `internal/geyser` (settings, config.yml, key, GeyserMC download client, runner with backoff), `internal/gameproxy` (Geyser listener with PROXY v1/v2, Floodgate-data refusal on the public port, "does not accept Bedrock players", hold instead of limbo, Geyser status answers), `internal/httpapi/bedrock.go`, `pkg/serverrt` (Kind `geyser`, `DockerNetwork`), migration **00011**, UI `GeyserCard`, `BedrockSettings`, `NetworkBedrock`, `BedrockBadge`, `web/src/lib/bedrock.ts`.

Checked end to end in the dev panel (panel 8611, proxy 25611, Bedrock 19611/19612) with Geyser 2.12.1-b1317, Floodgate 2.2.5-b141 and Paper 26.3: Geyser downloaded (sha256), started natively on Java 21, RakNet unconnected ping answers with the panel's MOTD and counts (`MCPE;§aCraterium E2E;2225;26.66;0;20;…;§7Bedrock;…`), Floodgate installed on the server with the same key, Geyser reconnected after a panel restart (same pid, no restart), restarted 5 s after `kill -9`. A gophertunnel v1.63.0 client (protocol 2225) joined over RakNet: the panel's Geyser refuses its self-signed login ("Please log into Xbox"), as it must; a second Geyser with the same generated config and key but `validate-bedrock-login: false` routed `survival.craterium.test` to Paper (proxy log `host=survival.craterium.test bedrock=true`, Paper saw the client's address through both PROXY hops), Floodgate decrypted the data with the shared key and then failed on the empty XUID (validation off drops it; a real client has one); `vanilla.craterium.test` got "Vanilla does not accept Bedrock players"; a sleeping server with wake mode limbo was woken and the Bedrock player held and forwarded (10.7 s).

Still open:
- **A real Bedrock client join** (Xbox account) was not possible here: nothing verifies a full spawn with Floodgate, skins, or the NetherNet path. NetherNet signaling answered gophertunnel with 401 (it needs an Xbox token); only RakNet was exercised. Check with a phone: `<hostname>` port 19132, and a console through BedrockConnect.
- **BedrockConnect** was read from source (transfer carries the typed hostname unless `fetch_ips`; `custom_servers` JSON format), not run.
- **Docker Geyser** (panel in a container: host network or `container:<panel>`) is covered by unit tests only; the sandbox had no Docker daemon in this run. In the bridge fallback the panel container must publish the Bedrock ports itself, and a recreated panel container changes the namespace (the fingerprint restarts Geyser on the next panel start).
- **Remote nodes:** Floodgate installs need an agent built against this `pkg/fileops` (the allowed hosts list now has `download.geysermc.org`); older agents refuse the download.
- Floodgate on **Folia**, **Velocity** behind-proxy setups, **Fabric/NeoForge** (Modrinth path) are untested with real servers; the Fabric API auto-install is untested end to end.
- Floodgate's own config (username prefix `.`, linking) is left at its defaults; no UI for it. The key in the server folder is admin-only in the file API; the proxy refuses Floodgate data on the public port so it cannot be used through the proxy.
- Geyser's STUN discovery for NetherNet asks public STUN servers (Geyser default); an "advertise address" setting may be needed behind NAT.
- Restarting Geyser drops every Bedrock player (all servers share it); updates restart it at once, no countdown.

## Dashboard, Network page, player counts: done 2026-12-01

Decisions in docs/decisions.md ("Networking", player counts / network page / dashboard events). Code: `internal/httpapi/network.go` (+ tests), `internal/store/audit.go`, `web/src/lib/network.ts`, `Players.svelte`, `routes/network`, `routes/+page.svelte`. Checked in the dev panel with a real Paper 1.21.11 and three offline-mode bots through the proxy (3/40), an offline remote node, and real DNS (a name pointing elsewhere, a missing record).

Still open: the "points here" DNS result was only covered by unit tests (no name in the sandbox resolves to it); no SRV record check (`_minecraft._tcp`) for proxies on a port other than 25565; events paging and filters (server, type) and max players in the Details card: done 2026-12-04.

## Features of 2026-12-01 (six parallel agents, merged on main)

- **Limbo fix:** since 26.2 (protocol 776) `login_finished` carries a session UUID; the limbo did not send it, so 26.2/26.3 clients were kicked ("Failed to decode packet login_finished"). Fixed and checked with the 26.3 jar's own codecs, together with every play packet the limbo writes; `tools/limbogen` now fails when the layout changes. Still no real-client run.
- **Config tab:** two columns, filter, sticky save bar, sliders/segmented/duration/port/seed controls from schema hints (`pkg/configedit` Field: unit, slider_max, wide, widget; Section: preview; `checkSchema` panics on bad schemas), server-list preview with icon upload (64×64 PNG made in the browser), chunk and spawn sketches. **MOTD rich text editor** (`config/MotdEditor.svelte`, `lib/motd.ts`, tests via `npm test`): colors/formats, symbols, two-line limit, wraps at 267 px (ServerSelectionList row 305 − 4 − 32 − 2, checked in the 26.3 client) with ASCII widths checked against `ascii.png`. Remote nodes get the hints only with an agent built against this `pkg/configedit`.
- **Players tab** (`internal/players`, migration 00010): online list from the proxy (Login Start, no IPs), `list` fallback, whitelist/ops/bans/IP bans/kick via console when running and JSON files when stopped, timed bans lifted by the panel, skin heads fetched by the panel (setting, on by default). Operators may edit these lists on native servers too (structured edits, not files). Not verified: kick of a real player, a remote node.
- **Stats tab** (migration 00008, `internal/servermetrics`, `serverrt.SampleUsage`): CPU, RAM, players with 10 s/1 min/1 h rollups. The agent reports per-server usage since agent commit 6fc1ec8.
- **Plugins/Mods tab** (migration 00009, `internal/addons`, `fileops` addons.*): Modrinth and Hangar search, install with hash checks on the server's node, installed list with updates, toggle, remove, dependencies; images through the panel's proxy. The agent supports it since agent commit 4e6085d. Not verified: real mod loaders, a remote node.
- **Import** (`pkg/importer`, `/servers/import`): Crafty Controller 4 (DB read from a copy), a folder, or a zip; copy only, running servers refused; `install.sh --import-dir PATH` mounts the folder read-only. Crafty's schema comes from its source, not a real install. Remote nodes (2026-12-04): fresh jar only, files streamed through the agent's upload path; tested with a fake runtime, not against a real agent.
- Migrations 00008–00010 came from three branches: a dev database that got 00010 before 00008/00009 fails with goose's "missing (out-of-order) migrations"; real installs (at 00007) are fine.

## Bedrock players: done 2026-12-02

Design in docs/decisions.md ("Bedrock players"): one Geyser per panel host (`internal/geyser`, run through `pkg/serverrt`), a loopback-only PROXY listener in the proxy for it, Floodgate per server (migration 00011), BedrockConnect list export. Checked: unit tests; a native Geyser with a RakNet ping and a gophertunnel join (with Xbox validation off) routed by hostname; **Docker mode** with the panel in a container (host network, like install.sh): Geyser container on the host network answers the ping with the panel's MOTD.

Fixed after the merge: Geyser that gives up at startup ("Unable to set up encryption" when Microsoft's servers are unreachable) keeps its JVM running; the panel now ends such a run, shows Geyser's last error and restarts it with backoff; a start that never prints Done is ended after 3 minutes (also after the panel reattaches to a Geyser left starting). The Floodgate key (`plugins|config/floodgate/key.pem`) is admins-only in the file API, and folders containing it cannot be downloaded by others.

Fixed 2026-12-02 after the user's first real join failed ("Door", Transport NetherNet:2225): (1) Docker mounts a tmpfs **noexec** unless `exec` is named, so every container's /tmp was noexec; Geyser's NetherNet could not load its WebRTC library (and Netty/SQLite natives in servers fell back or failed); now `rw,exec,nosuid,nodev`. (2) A root panel rewrote Geyser's `key.pem`/`config.yml` on every reconcile as new root-owned 0600 files, which the Geyser container (UID 10001) could not read ("Error while reading Floodgate key file"); unchanged files are left alone and new ones get the folder's owner. Checked in Docker: NetherNet starts ("Built-in signaling started on http://0.0.0.0:<port>, with NetherNet on UDP port <port+1>"), STUN runs, the key is read. NetherNet needs TCP <bedrock port> (signaling) and UDP <bedrock port + 1> open/forwarded.

Still open: no real Xbox-authenticated join; BedrockConnect only read in its source; Folia/Velocity/Fabric/NeoForge Floodgate paths untested with real servers.

## Databases (MariaDB per server, phpMyAdmin): done 2026-12-04

Design in docs/decisions.md ("Files and databases"). Code: `pkg/serverdb`, `pkg/dockerapi/exec.go`, `pkg/serverrt/database.go`, `pkg/backupfs` (dump entry), `pkg/nodeapi/database.go`, `internal/agentlink/databases.go`, `internal/nodes/databases.go`, `internal/phpmyadmin`, `internal/httpapi/database.go`, migration **00015**, UI `DatabaseTab`, `PhpMyAdminCard`, `web/src/lib/database.ts`.

Checked end to end (panel 8661, proxy 25661, phpMyAdmin 8662, real Docker): database on for a native Paper 26.3 server (12 s, healthy), `mysql` from the host to 127.0.0.1 with the app user, root over TCP refused, a backup with the dump inside, a restore that brought the rows back and dropped a table made later, the database started by the server's Start after `docker stop`, phpMyAdmin opened from the Database tab showing only that database, a reused token refused (403), the gate refusing requests without a session and the signon script (404, also directly on the container without the secret).

Still open:
- **The agent** needs: `db := serverdb.New(dataDir, rt.Docker, log)`, `rt.SetBeforeStart(db.BeforeStart)`, `backupfs.Disk{..., DB: db}`, `nodeapi.HandleDatabases(peer, db, l.known)`; then rebuild against this module. Not tested on a remote node.
- phpMyAdmin reaches databases on the panel's own node only.
- No password reset, no image update button (the tag is re-pulled only when missing), no download of a dump outside backups.
- Docker servers checked by unit tests and the network design only (no Docker game server was started against its database here); the bridge-fallback panel container path is untested.
- Credentials are stored in plain text like the other panel secrets.

## After that (priority order)

1. **Proxy for remote nodes**: per node, game traffic goes direct or through an agent tunnel (needs the agent).
2. ~~Docker runtime~~ **done 2026-11-29** (`pkg/dockerapi`, `serverrt/docker.go`; images in the separate repo Craterium/images, built weekly by CI). Open: publish the images once (run the workflow, make the `java` package public); ~~re-pull images that are older than N days on start~~ (done 2026-12-04, in the background, `local_node.image_refresh_days`); Bedrock/UDP ports; Docker on remote nodes comes with the agent.
3. ~~Agent~~ started 2026-11-30, see item 7 above.
4. ~~Backups and schedules~~ done 2026-11-29, remote nodes 2026-11-30.
5. **Players** (whitelist, ops, bans, online list), **plugin and mod installer** (Modrinth, Hangar), **modpacks** (`.mrpack` and CurseForge server zips).
6. ~~Per-server metrics~~ CPU, RAM and players with rollups **done 2026-12-01** (see docs/decisions.md, Stats; the agent must call `SampleUsage` to report usage of remote servers; open: TPS via Spark, disk and network per server, node metrics still have no rollups), ~~per-server permissions~~ **done 2026-12-04** (docs/decisions.md, "Per-server permissions"), ~~notifications~~ **done 2026-12-04** (see "Notifications" in docs/decisions.md and below), ~~SFTP~~ **done 2026-12-04**, ~~MariaDB~~ **database per server and phpMyAdmin done 2026-12-04** (see "Databases" below), **GDPR tools** (retention, export, erasure, privacy links), RAM and storage overview pages.
8. ~~Release work~~ **done 2026-11-29**: CI, GoReleaser, signed images, `THIRD_PARTY_NOTICES.txt` and the AGPL license check.

## Updates: what the user must do once

1. Make the release key: `go run github.com/Craterium/Craterium/tools/releasesign@latest -genkey` (on any machine with Go).
2. Put the **private** key into a GitHub Actions secret `RELEASE_SIGNING_KEY` (organization secret for Craterium/Craterium and Craterium/Agent, or the same secret in both repos). Keep it nowhere else.
3. ~~Public key~~ added to `pkg/selfupdate.TrustedKeys` on 2026-11-30 (and the agent bumped).
4. The release workflows then attach `release.json` and `release.json.sig` to every release; panels and agents from that release on update with one click.

## Before the first release (on GitHub, by the user)

CI and releases are in `.github/` but have never run: nothing could be tested on GitHub from the sandbox. On `Craterium/Craterium`:

1. **Actions:** Settings, Actions, General: allow actions (all, or GitHub plus the pinned `docker/*`, `sigstore/*`, `goreleaser/*`, `aquasecurity/*`, `github/codeql-action`). Leave "Workflow permissions" at read-only; the workflows ask for `packages: write`, `contents: write` and `id-token: write` themselves.
2. **Dependabot:** Settings, Code security: enable Dependabot version updates (config in `.github/dependabot.yml`) and alerts.
3. **Code scanning** must be available for the Trivy upload (free for public repos); otherwise that step fails after the image is already pushed and signed.
4. **Icons submodule:** `Craterium/icons` must be public, or the checkout in CI fails (the default token cannot read other private repos).
5. **First release:** push a tag (`git tag v0.1.0 && git push origin v0.1.0`). Then in the org's Packages, open `craterium`, Package settings: **change visibility to public** and link it to the repo (so `docker compose pull` works without login).
6. **Branch protection** for `main` (Settings, Rules): block force pushes and deletion; protect `v*` tags against deletion. (Work is committed straight to `main`, so do not require pull requests; require the status checks `go`, `web` and `docker` only if direct pushes stay allowed for maintainers.)
7. Dependabot PRs that change Go or npm dependencies fail the notices check until someone runs `make notices` and commits `THIRD_PARTY_NOTICES.txt` on the PR branch (same as in the API repo).

Run the first release as a pre-release (`v0.1.0-rc.1`) to check the workflow before announcing anything.

## Gotchas learned the hard way

- **SvelteKit 3** has no `svelte.config.js`; config is in `web/vite.config.ts`. `$lib` is replaced by `#lib/...` (package `imports`), and TypeScript needs the **file extension** in those imports (`#lib/api.ts`). The `prepare` script runs `svelte-kit sync`; if `svelte-check` says `$app/tsconfig` is missing, run `npm run check` once.
- **TypeScript is pinned to 6**: `svelte-check` does not support 7 yet.
- **Icons** come from the `web/icons` git submodule (Craterium/icons) through its sprites; run `git submodule update --init` (or `make icons`) after cloning. The five status glyphs are not in that repo, so they live in `web/static/brand/status/`. Render icons at multiples of 12 px only.
- **Design rules:** pixel-brutalist and Minecraft-like. Flat surfaces, 2px borders, hard offset shadows. No hairlines, glows, gradients (except the slider track's hard color stop), blur, or animated logos.
- **Tests:** `make check` runs go vet, Go tests, the third-party notices check and svelte-check. After changing Go or npm dependencies run `make notices` and commit `THIRD_PARTY_NOTICES.txt`; it fails on licenses that are not AGPL-compatible or not recognised (allow list in `tools/notices/main.go`). The end-to-end test in `internal/httpapi/flow_test.go` covers setup, TOTP login, nodes and a fake agent.
- **Windows:** `x/sys` does not wrap `GetSystemTimes`/`GlobalMemoryStatusEx`, so `pkg/hostinfo` calls kernel32 directly. Reconnected servers on Windows cannot receive console commands (no FIFO) and are killed instead of stopped gracefully.
- **A force-killed panel leaves servers running on purpose** (they are reconnected next start). When testing, check `netstat -ano | grep :30000`.
- **Dev mode** (`-dev`, `make dev`) seeds `dev` / `craterium-dev`, refuses non-localhost `public_url`, and exposes `/api/v1/dev/login`. Never expose it.
- **Docker in this cloud sandbox:** start `dockerd` by hand; containers have no internet (the sandbox's HTTPS proxy is on the host loopback), so Paper's first start cannot download the Mojang jar. Copy `cache/`, `libraries/` and `versions/` from a native server of the same version. Other agents may run servers on host ports 30000+ at the same time. For image builds, see "Panel in Docker: status".
- **Version-control rules:** commit messages end with the Co-Authored-By and Claude-Session trailers given by the session (the earlier no-trailer rule was dropped).

## Notifications: done (2026-12-04)

See "Notifications" in docs/decisions.md. Tested with Go tests (bus, watchers, coalescing, retries, Discord/ntfy/webhook against httptest, HMAC, SMTP STARTTLS/TLS/plain against a fake server, SSRF incl. a redirect to a private address, secrets never in answers, roles) and end to end on a dev panel with a real Paper 1.21.11: kill -9 (stopped unexpectedly), SIGTERM (crashed), four quick start failures (one message, then "(3×)"), a failing and a working backup, five wrong passwords, an update available, all into a local fake receiver and the bell.

**Still open here:**

- **Email against a real mail server** and **Discord/ntfy.sh for real** are untested (fake receivers only).
- **Per-server rights:** `notifier.Service.Visible` and the channel server filter are the hooks; users see notifications of every server today.
- **Remote agents** report a kill from the panel as "stopped unexpectedly" until they are rebuilt against this `pkg/serverrt` (Kill now announces "stopping"). Agent updates are only checked every 6 hours when notifications run (the updater asks each agent).
- **Not persisted:** coalescing windows, failed-sign-in counts and the disk-low flag live in memory; a panel restart can repeat a disk alert.
- Player joined/left count forwarded logins at the proxy, not confirmed in-game joins (a refused login still shows as joined and left).
- Secrets are stored in plain text like the S3 key (panel-wide encryption at rest is a separate task).

## Disk quotas: done (2026-12-05)

See "Disk quotas" in docs/decisions.md. Tested with Go tests (`internal/quota`: reservations, concurrent checks sharing a walk, unknown usage, start re-measure, restore sizes, warning/over/stop-after-grace with a fake clock, sweep scheduling and one walk per node, mountinfo parsing; `pkg/files`: extract/compress limits refused before writing, a zip lying about its size; `pkg/sftpd`: the Grow hook; `internal/httpapi`: admin-only quota, uploads, saves, extract, start refused, list view; `internal/backup`: the restore hook) and by hand on a dev panel with a real Paper server (quota 120 MB, world generation took it to 222 MB: `server.disk_over`, saves/uploads/restart refused with 507, stopped gracefully after the 1-minute grace; raised to 240 MB: `server.disk_warning` at 93 %; an archive of 30 MB refused with 17.6 MB left).

**Still open here:**

- **Agents** must be rebuilt against this `pkg/fileops` for extract/compress limits (`ActionParams.MaxBytes`, `ActionResult.Bytes`). Usage on remote nodes needs `disk.usage`, which agents built since the backup space checks have. SFTP on remote nodes and agent-side autostart are not quota-checked.
- **No hard limit:** a running server can write past its quota until it is measured (and stopped, if set). Project quotas are only reported, never configured.
- Usage and notification state live in memory: after a panel restart every folder is walked once (one per node at a time) and a server already over its quota is notified again.
- Walks measure apparent sizes; sparse files and hard links count fully, file system overhead (blocks) not at all.

## Crashes: automatic restart and analysis: done (2026-12-10)

See "Crashes" in docs/decisions.md. Tested with Go tests (`pkg/crashinfo`: 20 hand-written samples of crash reports, hs_err logs and console tails, rule table checks, size bounds, a fuzz target; `internal/crashwatch`: backoff, window, give-up, permanent causes, /stop vs watchdog exits, report selection by time, JVM log and console fallback, held and offline waits, quota, cancel, manual start resets; `internal/httpapi`: a fake `java` that writes a crash report and exits 1, from Start to "gave up" with notifications, console notes, audit and cancel; `pkg/serverrt`: SIGKILL detection; `internal/store`: migration up and down) and in the browser on a dev panel with a small Java program that crashes after 4 s (countdown and Cancel in the header, "Why it crashed" with the culprit and Open in the file manager, the settings card, gave up after 2 crashes, phone width).

**Still open here:**

- **Not tried with real crashes** of Paper, Fabric, Forge or NeoForge servers, nor on a real remote agent. The samples follow the real formats from memory; tune rules with real reports (the Paper watchdog dump format and Fabric's mod-resolution wording change between releases).
- **Agents** report a SIGKILL as "stopped" until rebuilt against this `pkg/serverrt`; such an exit is then only a crash when the console shows a known cause (the out-of-memory killer prints nothing to it).
- Counts, "gave up" and analyses are in memory: a panel restart forgets them (see decisions).
- The servers list, the dashboard and the MCP `server_status` tool do not show a pending or abandoned restart yet (the server JSON has `auto_restart` and `last_crash`).

## Shared servers: done (2026-12-10)

See "Shared servers" in docs/decisions.md. Tested with Go tests that run two panels on real HTTP (`internal/httpapi/share_test.go`: create, claim, replay, expired code, loopback refused without the switch, ceiling enforced on the owner, the credential outside its server and route list, forwarded rights only narrowing, federation version refused, local grants above the ceiling refused, a viewer limited to view, recipient API tokens refused, pause and resume, an open console closed within seconds of a revoke, revoked state, leaving ends the share, brute force rate limited, a future-version owner refused before claiming, unreachable owner with backoff and fail-fast) and in a browser with two dev panels on different ports (owner dialog, code, paste with and without the network switch, server page, files, settings with Access, list badge, pause and revoke banners, phone width).

**Still open here:**

- **Not federated in v1:** backups, schedules, worlds, server settings (RAM, sleep), SFTP, database, uploads (the file manager's upload, which goes through the recipient's own chunked uploads), "Share log", and bulk actions on shared servers. The recipient answers them with a clear 403; the UI hides those tabs.
- **No local audit** of what a recipient's users do on a shared server (the owner audits it with the remote user's name); adding, removing and granting are audited locally.
- The Users page does not list grants on shared servers; the panel inbox gets no events of shared servers (no notifications on the receiving side, by design for offers; server events could come later).
- The owner deleting the server ends the credential, but an open console stays until its runtime subscription ends (it is not cancelled like a revoke).
- Not tested against a real TLS owner across the internet (tests use loopback http with the network switch); the https path uses the same guarded client as notification webhooks.
- Shares cannot be re-shared (a shared server on panel B cannot be shared again from B): by design.
