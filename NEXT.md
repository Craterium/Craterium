# Where to continue

State as of 2026-11-24. Read [docs/decisions.md](docs/decisions.md) first: it records every design decision made with the maintainer, so nothing below needs to be re-asked.

## What works today

Run `make dev`, then open <http://localhost:5173/api/v1/dev/login> (user `dev`, password `craterium-dev`).

- **Accounts and security:** setup code printed at first start, onboarding wizard, password + TOTP + passkeys, roles (admin, operator, viewer), sessions, CSRF checks, login throttling.
- **Nodes:** the panel host is a node by default (`local`, in-process, with CPU/RAM/disk charts). Remote nodes have the WebSocket handshake and tokens, but no agent exists yet.
- **Servers on the local node (native Java):** create wizard, install with live step progress (lookup, Java, download, checksum, installer, configure), start/stop/restart/kill, live console (xterm.js), settings, reinstall, delete. Servers survive a panel crash or restart and are reconnected (`internal/serverrt`).
- **Craterium API client:** software list, versions, builds, verified downloads, read-only catalog passthrough (`/api/v1/catalog/*`).
- **Error pages** in the SPA and from the Go server, Dockerfile, compose file, Makefile.

## Where I stopped: files + config tab (backend half done)

Decisions are in `docs/decisions.md` ("Config and editor"). Already written and tested:

- `internal/files`: file operations on `os.Root` (no path escape, no symlink escape): list, read/write text, upload, mkdir, rename, delete, search, extract (zip, tar, tar.gz, tar.zst), compress to zip. **No tests yet**: add some, especially zip-slip and symlink cases.
- `internal/configedit`: comment-preserving edits for `.properties`, YAML (`go.yaml.in/yaml/v3` node API) and TOML (own line-based editor), curated JSON schemas in `internal/configedit/schemas/` (server.properties, bukkit, spigot, paper-global, paper-world-defaults, velocity), `Build` (file to form), `Apply` (validate and write), `Discover`. Tests pass.

**Not written yet:**

1. **HTTP endpoints** in `internal/httpapi` (admin and operator only for writes; viewers read):
   - `GET /servers/{id}/files?path=`, `GET .../files/content`, `PUT .../files/content`, `POST .../files/upload` (streamed, multipart or raw body), `GET .../files/download` (single file, or zip of a selection), `POST .../files/{mkdir,rename,delete,extract,compress}`, `GET .../files/search?q=`.
   - `GET /servers/{id}/config` (list from `configedit.Discover`), `GET .../config/doc?path=`, `PUT .../config/doc` (`configedit.Apply`).
   - Code of Conduct: `GET/PUT .../coc` (see below).
   - Open the root once per request with `os.OpenRoot(rt.Dir(id))`. Audit-log writes. Block edits of the running server's files only where it matters (none for now).
2. **Frontend** (`web/src/routes/servers/[id]/`): add **Files**, **Config** and **Code of Conduct** tabs.
   - Files: table with breadcrumb, shift/ctrl multi-select, drag-and-drop upload with progress, rename/move/delete/extract/compress, search box, download.
   - Monaco editor, **lazy-loaded** with only the YAML, JSON, properties/INI, TOML and shell languages, no CDN, themed from the brand tokens.
   - Config tab: file list (curated first, with an **Enhanced** tag where `enhanced` is true), form renderer for `Doc` (bool, int with optional slider, enum, string; `motd` widget with colour preview; `secret` widget; managed fields read-only), "Other settings" section for the generic fields, raw-editor link.
3. **Libraries approved but not installed yet:** `monaco-editor` (npm) and the **Monocraft** font (OFL, self-hosted woff2, for the CoC preview; keep its license text next to the file like the other fonts in `web/static/fonts`). The Go libraries (`go.yaml.in/yaml/v3`, `klauspost/compress`) are already in `go.mod`.
4. **Code of Conduct editor:** language tabs, text editor, live preview drawn like the in-game screen in the pixel font, on/off toggle (`enable-code-of-conduct` in `server.properties`), starter templates. Per the [Aternos guide](https://support.aternos.org/hc/en-us/articles/31251651371933-Adding-a-server-code-of-conduct-Minecraft-Java-Edition) and the [Minecraft Wiki](https://minecraft.wiki/w/Server.properties), files live in a `codeofconduct/` folder named `<language_code>.txt` (e.g. `en_us.txt`); the client's language is tried first, then `en_us`, then any entry. A [Mojira report](https://mojira.dev/MC-302346) mentions a crash reading `de_de.txt` in a 1.21.9 release candidate. **Verify the exact format against the version you target before relying on this**: these are third-party sources.

**Known risk to check first:** `configedit.SetYAML` re-serialises the whole YAML document. Comments and key order survive (tested), but blank lines between sections and some quoting or wrapping may change. Try it on a real generated `paper-global.yml`. If the diff is noisy, switch YAML to a line-based editor like `SetTOML` (flat scalar edits only).

## After that (priority order)

1. **Built-in hostname proxy** (the core idea): Minecraft handshake routing on `:25565` by hostname, PROXY protocol v2 to backends (auto-enabled in `paper-global.yml` and Velocity where supported), offline MOTD, per-server sleep (always on by default, wake-on-join, auto-stop after N idle minutes), IP bans at the proxy, no stored player IPs (see Privacy in decisions). Per node, game traffic goes direct or through an agent tunnel. Hostnames are already saved on servers.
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
