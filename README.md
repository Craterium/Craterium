<p align="center">
  <img src="docs/readme/banner.png" alt="craterium" width="1280">
</p>

<p align="center">
  A self-hosted panel for running Minecraft servers on your own hardware.<br>
  One Go binary, SQLite, no cloud account, no CDNs.
</p>

<p align="center">
  <a href="#install">Install</a> ·
  <a href="#what-it-does">Features</a> ·
  <a href="#screenshots">Screenshots</a> ·
  <a href="https://github.com/Craterium/agent">Agent</a> ·
  <a href="https://craterium.app">Website</a>
</p>

<picture><source media="(prefers-color-scheme: dark)" srcset="docs/readme/servers-dark.png"><img src="docs/readme/servers-light.png" alt="The server list with categories, state and quick actions"></picture>

## Why Craterium

- **Players join by name, not by port.** A proxy built into the panel routes `survival.example.net` and `creative.example.net` to the right server, on any machine. No Velocity setup, no port list to hand out.
- **Servers sleep when nobody plays.** An idle server stops and players land in a small waiting world until it is back up, so RAM goes to the servers that are in use.
- **One panel, many machines.** The panel host is a node out of the box. Other machines run the [agent](https://github.com/Craterium/agent), which dials out to the panel, so they need no open ports.
- **Java and Bedrock on the same servers.** The panel runs one Geyser for everything and installs Floodgate where you turn Bedrock on.
- **Safe defaults.** A one-time setup code, passkeys and authenticator apps, per-server rights, secrets hidden from people who don't need them, and no third-party requests from the browser.

## What it does

| Area | What you get |
| --- | --- |
| **Servers** | Paper, Purpur, Folia, Fabric, Quilt, Forge, NeoForge, vanilla, Velocity and more from the [Craterium API](https://github.com/Craterium/API) (public instance or your own). Native Java or Docker. Categories, search, and start, stop, restart or a command on many servers at once. |
| **Console and chat** | Live console, in-game chat from the browser, logs shared to mclo.gs (or your own instance), CPU, RAM, TPS and MSPT with lag alerts. |
| **Restarts and crashes** | Players are warned in game before a restart or stop (now, 1, 5 or 15 minutes, cancellable). Crashed servers restart on their own, up to a limit you set, and the panel reads the newest crash report for a likely cause. |
| **Players** | Whitelist, operators, bans and IP bans per server, and one profile per player across all your servers with play time and sessions. |
| **Files and config** | File manager and editor, built-in SFTP, forms for `server.properties`, Paper, Purpur, Spigot and popular plugins, plugin and mod installs from Modrinth and Hangar, world manager, version upgrades with a backup first. |
| **Backups** | Schedules, retention, S3, upload and restore. Browse any backup, preview files and restore single files or folders. |
| **Copies and moves** | Clone a server (with or without worlds) to try an update, keep a test copy you refresh from the live server, optionally with players anonymised, or move a server to another node. |
| **Network** | The built-in proxy with DNS checks, a default server for joins by IP, bot protection (join rate limits and a known-players-only mode), extra ports per server, and hosted resource packs. |
| **People** | Users with roles or fine-grained rights per server, sign-in with OIDC (Authentik, Authelia, Keycloak) or LDAP, an activity log per server, and servers shared with another Craterium panel through a one-time code. |
| **Notifications** | In the panel, Discord, webhooks, ntfy, Pushover and email. |
| **Automation** | Scheduled tasks, personal API tokens, an MCP server for AI assistants, and Prometheus metrics. |
| **Privacy** | Data retention with automatic purging, player data export and erase, account export. |

Moving from Crafty Controller or another panel? **Servers, Import** copies existing servers in, without touching the originals. See [Install](#install).

## Screenshots

<table>
  <tr>
    <td width="50%"><picture><source media="(prefers-color-scheme: dark)" srcset="docs/readme/console-dark.png"><img src="docs/readme/console-light.png" alt="Server console with CPU, RAM, TPS and MSPT"></picture><br><sub>Console, with live CPU, RAM, TPS and MSPT</sub></td>
    <td width="50%"><picture><source media="(prefers-color-scheme: dark)" srcset="docs/readme/dashboard-dark.png"><img src="docs/readme/dashboard-light.png" alt="Dashboard with servers, nodes and recent events"></picture><br><sub>Dashboard</sub></td>
  </tr>
  <tr>
    <td><picture><source media="(prefers-color-scheme: dark)" srcset="docs/readme/player-dark.png"><img src="docs/readme/player-light.png" alt="Player profile across servers"></picture><br><sub>One profile per player across all servers</sub></td>
    <td><picture><source media="(prefers-color-scheme: dark)" srcset="docs/readme/backups-dark.png"><img src="docs/readme/backups-light.png" alt="Browsing the files inside a backup"></picture><br><sub>Browse a backup and restore single files</sub></td>
  </tr>
  <tr>
    <td><picture><source media="(prefers-color-scheme: dark)" srcset="docs/readme/network-dark.png"><img src="docs/readme/network-light.png" alt="Network page with bot protection and routes"></picture><br><sub>Built-in proxy, routes and bot protection</sub></td>
    <td><picture><source media="(prefers-color-scheme: dark)" srcset="docs/readme/usage-dark.png"><img src="docs/readme/usage-light.png" alt="Usage graphs for a server"></picture><br><sub>Usage history</sub></td>
  </tr>
</table>

## Install

On a Linux server with Docker, one line that asks for the ports:

```bash
sudo sh -c "$(curl -fsSL https://raw.githubusercontent.com/Craterium/Craterium/main/install.sh)"
```

Or download it, read it, and pass the options yourself:

```bash
curl -fsSL https://raw.githubusercontent.com/Craterium/Craterium/main/install.sh -o install.sh
```

```bash
less install.sh
```

```bash
sudo sh install.sh --port 8420 --game-port 25565
```

The script writes `/opt/craterium/docker-compose.yml`, starts the panel and prints the web address and a one-time setup code. Open the address, enter the code, and the onboarding walks you through your account, a passkey or authenticator app, the server software source and your nodes.

Then:

1. **Put a reverse proxy in front** (Caddy, Traefik, Nginx Proxy Manager) for TLS, and add its address to `server.trusted_proxies`.
2. **Let players in.** Players join on the game port. Mark one server as **Default server** so they can connect by IP, or give servers hostnames and point those names at the panel host. The **Network** page checks the DNS for you.
3. **Add more machines** under **Nodes, Add node**, which shows the install command for the [agent](https://github.com/Craterium/agent).

<details>
<summary><b>Installer options, piping, and installing by hand</b></summary>

Options: `--port` (web interface), `--game-port` (Minecraft), `--url https://panel.example.com`, `--dir`, `--version`, `--import-dir` (see below), `--uninstall`. Re-running the script changes the ports and keeps your data.

Why not `curl … | sudo sh`: sudo cannot pass your answers to a script that arrives through a pipe (depending on the sudo version it hangs at the first question or takes every default). With options instead of questions a pipe works: `curl … | sudo sh -s -- --port 8420 --game-port 25565`.

By hand: download `docker-compose.yml` into a folder, set `CRATERIUM_SERVER_PUBLIC_URL`, run `docker compose up -d`, and read the setup code with `docker compose logs craterium`.

</details>

<details>
<summary><b>Importing from Crafty Controller or another panel</b></summary>

**Servers, Import** finds Crafty installs, lists their servers (software, version, size, port, memory) and copies one into Craterium. It also takes any server folder on the panel host, or a zip upload. The original is only read.

The panel in Docker sees only its own `./data`, so mount the folder with your servers read-only at the same path:

```bash
sudo sh install.sh --import-dir /var/opt/minecraft/crafty
```

`--import-dir` can be repeated (Crafty's Docker image uses `/crafty`, or wherever its compose folder is). Re-running the installer keeps the folders; `--import-dir none` removes them. By hand: add `- /var/opt/minecraft/crafty:/var/opt/minecraft/crafty:ro` under `volumes:` and set `CRATERIUM_IMPORT_DIRS: "/var/opt/minecraft/crafty"` so the panel looks there first. A zip upload needs no mount. Stop a server in Crafty before importing it: the panel refuses a server whose world is still locked.

</details>

## Ports

| Port | What for |
| --- | --- |
| `8420/tcp` | Web interface (put your reverse proxy in front) |
| `25565/tcp` | Minecraft, through the built-in proxy |
| `2022/tcp` | SFTP, only once you turn it on for a server |
| `19132/tcp+udp`, `19133/udp` | Bedrock, only with Geyser turned on |

Remote nodes need no inbound port: the agent connects out to the panel.

## Reference

<details>
<summary><b>SFTP</b></summary>

The panel has an SFTP server built in (no plain FTP), on port **2022/tcp** (`[sftp] addr` in the config, `CRATERIUM_SFTP_ADDR` in Docker). Nothing can log in until SFTP is turned on for a server: open the server's **Files** tab, turn on **Allow SFTP for this server**, and copy the generated password (it is shown once; **New password** makes another). Each server has its own login, such as `survival.k3j9ab`, which only reaches that server's folder; SSH public keys can be added too. Connect with FileZilla or WinSCP (protocol SFTP, the panel's host, port 2022) or `sftp -P 2022 survival.k3j9ab@panel.example.com`, and compare the host key fingerprint with the one the panel shows. Open `2022/tcp` in the firewall if you use it. If the panel's domain goes through Cloudflare's proxy or a tunnel, SFTP cannot pass: connect to the server's IP or a DNS-only name, and set `[sftp] public_host` (`CRATERIUM_SFTP_PUBLIC_HOST`) so the Files tab shows it.

Admins can turn SFTP on for every server, operators for servers in Docker (a file uploaded to a native server runs as the panel's own user); an admin can also give a user the **SFTP** right on one Docker server. Servers on remote nodes need an agent with SFTP support.

</details>

<details>
<summary><b>Bedrock players</b></summary>

Bedrock players (phones, tablets, consoles, Windows) join the same servers through one [Geyser](https://geysermc.org) the panel runs: turn it on in **Settings, Bedrock (Geyser)**, then turn on **Bedrock players** in a server's settings (Paper and its forks, Spigot, Velocity, BungeeCord, Fabric, NeoForge; the panel installs Floodgate with a shared key). Players type the server's hostname, port 19132. Open `19132/tcp+udp` and `19133/udp` (NetherNet) in the firewall; with the shipped compose file Geyser runs in its own container on the host network, so nothing needs mapping.

**Consoles** cannot add servers. Point the console's DNS at a [BedrockConnect](https://github.com/Pugmatt/BedrockConnect) instance, open a featured server, choose **Connect to a Server** and enter the hostname and port 19132. If you run BedrockConnect yourself, list your servers in it: download **BedrockConnect server list** (Network page or Settings, Bedrock; admins and operators) and start BedrockConnect with it:

```bash
java -jar BedrockConnect.jar custom_servers=craterium-bedrockconnect.json
```

The file lists every server with a hostname and Bedrock players on (name, hostname, Bedrock port, and the panel icon when the panel has a public https URL). Keep BedrockConnect's `fetch_ips` off (the default): it would transfer players to an IP, which lands on the Default server instead of the server they chose.

</details>

<details>
<summary><b>API tokens and MCP</b></summary>

Create a personal API token under **Account, API tokens** (read-only or with your rights, optionally for some servers only, with an expiry) and send it as `Authorization: Bearer crt_…` to the API under `/api/v1`. A token never has more rights than its user, and cannot change passwords, passkeys, users, tokens or panel settings.

The panel is also an MCP server for AI assistants at `https://panel.example.com/api/v1/mcp` (Streamable HTTP). Add it to an MCP client with a token:

```json
{ "mcpServers": { "craterium": { "type": "http", "url": "https://panel.example.com/api/v1/mcp", "headers": { "Authorization": "Bearer crt_…" } } } }
```

It offers tools to list servers and see their status, logs, players, backups and config files, and with a full token to start, stop and restart servers, send console commands, manage players, take backups and change config values, with the same rights as in the panel.

</details>

<details>
<summary><b>Configuration</b></summary>

On first start the panel writes a commented `config.toml` (see [internal/config/default.toml](internal/config/default.toml)). Every key can be set as an environment variable, `CRATERIUM_<SECTION>_<KEY>`, for example `CRATERIUM_SERVER_PUBLIC_URL`. Secrets can be read from files with the `_FILE` suffix. Most settings can also be changed in the panel; values from the config win.

</details>

## Development

Needs Go 1.26+, Node 22.12+ and GNU make. The icons live in a submodule:

```sh
git submodule update --init   # or: make icons
make dev                      # panel :8420 + UI dev server :5173
```

`make dev` seeds a test admin, **dev / craterium-dev**, and skips onboarding. Open <http://localhost:5173/api/v1/dev/login> to be signed in directly. Dev mode refuses to start with a non-localhost `public_url`.

| Target | |
| --- | --- |
| `make dev` (`make craterium`) | panel + UI with hot reload, signed in as the dev user |
| `make dev-fresh` | same, with an empty database |
| `make dev-onboarding` | a fresh panel without the dev user, to click through onboarding |
| `make api` / `make website` | run the sibling `../API` (:8080) or `../Website` (:4321) |
| `make dev-all` | website, API, panel and UI together; the panel uses the local API |
| `make build` | `bin/craterium` with the UI embedded |
| `make check` | go vet, Go tests, third-party notices check, svelte-check |
| `make notices` | regenerate `THIRD_PARTY_NOTICES.txt` after changing dependencies |
| `make docker` | local image |

Layout: `cmd/craterium` (entry point), `internal/` (HTTP API, auth, store, agent hub, local node), `pkg/protocol` (panel to agent messages, imported by the agent), `web/` (SvelteKit UI).

Design decisions and their reasons are in [docs/decisions.md](docs/decisions.md); open work is in [NEXT.md](NEXT.md). The README banner comes from `python3 docs/readme/banner.py`.

## License

Craterium is licensed under the [GNU Affero General Public License v3.0](LICENSE).

The license covers the code, not the name or logo. You are free to run a
modified hosted fork under the terms of the AGPL, as long as it does not use the
Craterium name or branding. "Craterium" and the Craterium logo are not licensed
under the AGPL.

---

Not an official Minecraft product. Not approved by or associated with Mojang
or Microsoft. Server JARs belong to their respective projects and are subject
to their own licenses.
