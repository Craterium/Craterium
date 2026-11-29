# Where to continue

State as of 2026-11-24 (evening). Read [docs/decisions.md](docs/decisions.md) first: it records every design decision made with the maintainer, so nothing below needs to be re-asked.

## What works today

Run `make dev`, then open <http://localhost:5173/api/v1/dev/login> (user `dev`, password `craterium-dev`).

- **Accounts and security:** setup code printed at first start, onboarding wizard, password + TOTP + passkeys, roles (admin, operator, viewer), sessions, CSRF checks, login throttling.
- **Nodes:** the panel host is a node by default (`local`, in-process, with CPU/RAM/disk charts). Remote nodes have the WebSocket handshake and tokens, but no agent exists yet.
- **Servers on the local node (native Java):** create wizard, install with live step progress (lookup, Java, download, checksum, installer, configure), start/stop/restart/kill, live console (xterm.js), settings, reinstall, delete. Servers survive a panel crash or restart and are reconnected (`internal/serverrt`).
- **Craterium API client:** software list, versions, builds, verified downloads, read-only catalog passthrough (`/api/v1/catalog/*`).
- **Error pages** in the SPA and from the Go server, Dockerfile, compose file, Makefile.

## Files, config and Code of Conduct: done

Backend (`internal/files`, `internal/configedit`, `internal/httpapi/files.go`) and UI (`FileManager`, `ConfigTab`, `CodeOfConduct`, `CodeEditor` in `web/src/lib/components`) are done and tested (Go tests plus a Playwright pass on a seeded server).

- YAML and TOML edits replace only the bytes of the edited value and are refused if anything else would change (`checkOnlyChanged`). The re-encoding risk noted here before is gone.
- Monaco 0.57.0 is lazy-loaded via `#lib/monaco.ts`; only the contributions in `monaco-contribs.ts` and YAML/JSON/INI/shell plus a small TOML grammar are bundled. In 0.57 the package uses subpath exports (`monaco-editor/editor/editor.api`, `languages/definitions/*`); CSS files cannot be imported through them, use `features/codicon/register`.
- Monocraft 4.2 (OFL) is in `web/static/fonts` for in-game previews.
- `Start` re-applies `server-port`, since the raw editor can change it.

**Still open here:**

- **Code of Conduct format is unverified** against a real 1.21.9+ server (no Paper download in the environment it was built in). Check `codeofconduct/<lang>.txt`, the fallback order and whether § codes render, then drop "Approximate" from the preview caption if it matches.
- **Viewers can read every file**, including secrets (Velocity forwarding secret, DB passwords in plugin configs). That follows the "viewers read" decision; revisit with per-server permissions.
- A symlink inside a server folder that points at `.craterium` would expose it to the file API. Only the server process can create one today (native runtime = same user anyway); the Docker runtime should close this.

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
3. ~~Serve the limbo data from the Craterium API~~: skipped for now (user, 2026-11-25); the data stays compiled in, one panel release per Minecraft version.

## After that (priority order)

1. **Proxy for remote nodes**: per node, game traffic goes direct or through an agent tunnel (needs the agent).
2. ~~Docker runtime~~ **done 2026-11-29** (`internal/dockerapi`, `serverrt/docker.go`; images in the separate repo Craterium/images, built weekly by CI). Open: publish the images once (run the workflow, make the `java` package public); re-pull images that are older than N days on start (today: only on install); Bedrock/UDP ports; Docker on remote nodes comes with the agent.
3. **Agent** in a separate repo (`github.com/Craterium/Agent`, folder `F:\Zed\craterium\Agent` not created yet). The wire protocol is in `pkg/protocol`; the panel side is `internal/agentlink`. The agent should reuse the logic in `internal/serverrt` (extract it into a shared package first).
4. **Backups and schedules** (node disk plus optional S3, tar.zst via `klauspost/compress`, retention, restore, timed restarts and commands).
5. **Players** (whitelist, ops, bans, online list), **plugin and mod installer** (Modrinth, Hangar), **modpacks** (`.mrpack` and CurseForge server zips).
6. **Per-server metrics** (CPU, RAM, Spark for TPS and players) with rollups (10 s for 24 h, 1 min for 7 d, 1 h for 1 y), **per-server permissions** (presets plus individual rights), **notifications** (in-panel, Discord, generic webhook/ntfy), **SFTP**, **MariaDB per node**, **GDPR tools** (retention, export, erasure, privacy links), RAM and storage overview pages.
7. Auto-start servers on boot (a per-server flag). Today servers are only reconnected, not started.
8. Release work: CI, GoReleaser, signed images (mirror `API/.github`), a license check that all dependencies are AGPL-compatible, `THIRD_PARTY_NOTICES`.

## Gotchas learned the hard way

- **SvelteKit 3** has no `svelte.config.js`; config is in `web/vite.config.ts`. `$lib` is replaced by `#lib/...` (package `imports`), and TypeScript needs the **file extension** in those imports (`#lib/api.ts`). The `prepare` script runs `svelte-kit sync`; if `svelte-check` says `$app/tsconfig` is missing, run `npm run check` once.
- **TypeScript is pinned to 6**: `svelte-check` does not support 7 yet.
- **Icons** come from the `web/icons` git submodule (Craterium/icons) through its sprites; run `git submodule update --init` (or `make icons`) after cloning. The five status glyphs are not in that repo, so they live in `web/static/brand/status/`. Render icons at multiples of 12 px only.
- **Design rules:** pixel-brutalist and Minecraft-like. Flat surfaces, 2px borders, hard offset shadows. No hairlines, glows, gradients (except the slider track's hard color stop), blur, or animated logos.
- **Tests:** `make check` runs go vet, Go tests and svelte-check. The end-to-end test in `internal/httpapi/flow_test.go` covers setup, TOTP login, nodes and a fake agent.
- **Windows:** `x/sys` does not wrap `GetSystemTimes`/`GlobalMemoryStatusEx`, so `internal/hostinfo` calls kernel32 directly. Reconnected servers on Windows cannot receive console commands (no FIFO) and are killed instead of stopped gracefully.
- **A force-killed panel leaves servers running on purpose** (they are reconnected next start). When testing, check `netstat -ano | grep :30000`.
- **Dev mode** (`-dev`, `make dev`) seeds `dev` / `craterium-dev`, refuses non-localhost `public_url`, and exposes `/api/v1/dev/login`. Never expose it.
- **Docker in this cloud sandbox:** start `dockerd` by hand; containers have no internet (the sandbox's HTTPS proxy is on the host loopback), so Paper's first start cannot download the Mojang jar. Copy `cache/` from a native server of the same version.
- **Version-control rules:** commits use `git commit -s` and carry no `Co-Authored-By` trailer.
