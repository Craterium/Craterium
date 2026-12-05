# Craterium

A self-hosted panel for running Minecraft servers on your own hardware.

> In development. The panel, accounts, onboarding and nodes work; servers, the built-in game proxy and the agent are next. See [docs/decisions.md](docs/decisions.md) for the plan.

- **One panel, many machines.** The panel host is a node out of the box. Other machines run a small agent that dials out to the panel, so they need no open ports.
- **No Velocity, no port juggling.** A built-in proxy routes players by hostname (`survival.example.com`) to the right server, on any node. *(planned)*
- **Server software from the [Craterium API](https://github.com/Craterium/API):** Paper, Purpur, Fabric, NeoForge, Velocity and more. Use the public instance or your own.
- **Secure by default.** Setup code on first start, passkeys, authenticator apps, argon2id passwords, CSRF protection, and no third-party requests from the browser.
- **Self-contained.** One Go binary with the web UI embedded, SQLite, no CDNs.

## Run it (Docker)

On a Linux server with Docker, one line that asks for the ports:

```bash
sudo sh -c "$(curl -fsSL https://raw.githubusercontent.com/Craterium/Craterium/main/install.sh)"
```

Not `curl … | sudo sh`: sudo cannot pass your answers to a script that arrives through a pipe (depending on the sudo version it hangs at the first question or takes every default). With options instead of questions a pipe works: `curl … | sudo sh -s -- --port 8420 --game-port 25565`.

Or download and read it first, then pass the options:

```bash
curl -fsSL https://raw.githubusercontent.com/Craterium/Craterium/main/install.sh -o install.sh
```

```bash
less install.sh
```

```bash
sudo sh install.sh --port 8420 --game-port 25565
```

The script writes `/opt/craterium/docker-compose.yml`, starts the panel and prints the web address and the one-time setup code. Options: `--port` (web interface), `--game-port` (Minecraft), `--url https://panel.example.com`, `--dir`, `--version`, `--import-dir` (see below), `--uninstall`. Re-running it changes the ports and keeps your data. Players join on the game port: mark one server as **Default server** to let them connect by IP, or give servers hostnames.

**Moving from Crafty Controller or another panel?** **Servers, Import** finds Crafty installs, lists their servers (software, version, size, port, memory) and copies one into Craterium; it also takes any server folder on the panel host or a zip upload. The original is only read. The panel in Docker sees only its own `./data`, so mount the folder with your servers read-only at the same path:

```bash
sudo sh install.sh --import-dir /var/opt/minecraft/crafty
```

`--import-dir` can be repeated (Crafty's Docker image uses `/crafty`, or wherever its compose folder is). Re-running the installer keeps the folders; `--import-dir none` removes them. By hand: add `- /var/opt/minecraft/crafty:/var/opt/minecraft/crafty:ro` under `volumes:` and set `CRATERIUM_IMPORT_DIRS: "/var/opt/minecraft/crafty"` so the panel looks there first. A zip upload needs no mount. Stop a server in Crafty before importing it: the panel refuses a server whose world is still locked.

By hand instead: download `docker-compose.yml` into a folder, set `CRATERIUM_SERVER_PUBLIC_URL`, run `docker compose up -d`, and read the setup code with `docker compose logs craterium`.

Open the panel and enter the setup code. The onboarding walks you through your account, passkey or authenticator app, the Craterium API, and your nodes.

Put a reverse proxy (Nginx Proxy Manager, Caddy, Traefik) in front for TLS and add its address to `server.trusted_proxies`.

## SFTP

The panel has an SFTP server built in (no plain FTP), on port **2022/tcp** (`[sftp] addr` in the config, `CRATERIUM_SFTP_ADDR` in Docker). Nothing can log in until SFTP is turned on for a server: open the server's **Files** tab, turn on **Allow SFTP for this server**, and copy the generated password (it is shown once; **New password** makes another). Each server has its own login, such as `survival.k3j9ab`, which only reaches that server's folder; SSH public keys can be added too. Connect with FileZilla or WinSCP (protocol SFTP, the panel's host, port 2022) or `sftp -P 2022 survival.k3j9ab@panel.example.com`, and compare the host key fingerprint with the one the panel shows. Open `2022/tcp` in the firewall if you use it. If the panel's domain goes through Cloudflare's proxy or a tunnel, SFTP cannot pass: connect to the server's IP or a DNS-only name, and set `[sftp] public_host` (`CRATERIUM_SFTP_PUBLIC_HOST`) so the Files tab shows it.

Admins can turn SFTP on for every server, operators for servers in Docker (a file uploaded to a native server runs as the panel's own user); an admin can also give a user the **SFTP** right on one Docker server. Servers on remote nodes need an agent with SFTP support.

## Bedrock players

Bedrock players (phones, tablets, consoles, Windows) join the same servers through one [Geyser](https://geysermc.org) the panel runs: turn it on in **Settings, Bedrock (Geyser)**, then turn on **Bedrock players** in a server's settings (Paper and its forks, Spigot, Velocity, BungeeCord, Fabric, NeoForge; the panel installs Floodgate with a shared key). Players type the server's hostname, port 19132. Open `19132/tcp+udp` and `19133/udp` (NetherNet) in the firewall; with the shipped compose file Geyser runs in its own container on the host network, so nothing needs mapping.

**Consoles** cannot add servers. Point the console's DNS at a [BedrockConnect](https://github.com/Pugmatt/BedrockConnect) instance, open a featured server, choose **Connect to a Server** and enter the hostname and port 19132. If you run BedrockConnect yourself, list your servers in it: download **BedrockConnect server list** (Network page or Settings, Bedrock; admins and operators) and start BedrockConnect with it:

```bash
java -jar BedrockConnect.jar custom_servers=craterium-bedrockconnect.json
```

The file lists every server with a hostname and Bedrock players on (name, hostname, Bedrock port, and the panel icon when the panel has a public https URL). Keep BedrockConnect's `fetch_ips` off (the default): it would transfer players to an IP, which lands on the Default server instead of the server they chose.

## API tokens and MCP

Create a personal API token under **Account, API tokens** (read-only or with your rights, optionally for some servers only, with an expiry) and send it as `Authorization: Bearer crt_…` to the API under `/api/v1`. A token never has more rights than its user, and cannot change passwords, passkeys, users, tokens or panel settings.

The panel is also an MCP server for AI assistants at `https://panel.example.com/api/v1/mcp` (Streamable HTTP). Add it to an MCP client with a token:

```json
{ "mcpServers": { "craterium": { "type": "http", "url": "https://panel.example.com/api/v1/mcp", "headers": { "Authorization": "Bearer crt_…" } } } }
```

It offers tools to list servers and see their status, logs, players, backups and config files, and with a full token to start, stop and restart servers, send console commands, manage players, take backups and change config values, with the same rights as in the panel.

## Configuration

On first start the panel writes a commented `config.toml` (see [internal/config/default.toml](internal/config/default.toml)). Every key can be set as an environment variable, `CRATERIUM_<SECTION>_<KEY>`, for example `CRATERIUM_SERVER_PUBLIC_URL`. Secrets can be read from files with the `_FILE` suffix. Most settings can also be changed in the panel; values from the config win.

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
