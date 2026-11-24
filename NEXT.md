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

**Next, in order:**

1. HTTP tests for /bans and the sleep fields (none yet), and a panelsrc test.
2. UI: a "Sleep" card in the server Settings tab (toggle, wake mode limbo/hold/kick, idle minutes default 30, offline MOTD with the MOTD preview from ConfigTab), show `address` and `players` on the server page, an admin Bans page.
3. **Limbo**, in two parts (`LimboFunc` in gameproxy is the hook; hs.Protocol >= 766 only):
   - *Waiting room* (fallback): Login Success (766-767 add a strictErrorHandling bool), wait for Login Acknowledged, then in configuration: keep-alive every 10 s, Show Dialog (NBT notice) on 771+, Transfer(host, port from the handshake) when ready, disconnect (NBT text) on failure or after 3 min. Config packet ids are the same from 766 to 775: disconnect 0x02, keep_alive 0x04 (both ways), transfer 0x0B, clear_dialog 0x11, show_dialog 0x12.
   - *Void world* (the default): data generated per version from minecraft-data (`protocol.json` layouts + `loginPacket.dimensionCodec` registries) by a script under `tools/`, packets encoded from those layouts; spectator in an empty world, title "Starting <name>", action bar with status/elapsed/what happens next, then Transfer. Verify every version with the `minecraft-protocol` npm client; the user checks once with a real client.
4. End-to-end with a real Paper server once the environment allows fill.papermc.io, fill-data.papermc.io, piston-meta.mojang.com and piston-data.mojang.com (run the sibling API repo locally with `make api`; api.craterium.app is probably blocked too).

## After that (priority order)

1. **Proxy for remote nodes**: per node, game traffic goes direct or through an agent tunnel (needs the agent).
2. **Docker runtime** (own `ghcr.io/craterium/java:<distro>-<major>` images, limits). Needs Docker running on the dev machine; it was not running when this was written, and the wizard shows Docker disabled.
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
- **Version-control rules:** commits use `git commit -s` and carry no `Co-Authored-By` trailer.
