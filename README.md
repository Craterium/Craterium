# Craterium

A self-hosted panel for running Minecraft servers on your own hardware.

> In development. The panel, accounts, onboarding and nodes work; servers, the built-in game proxy and the agent are next. See [docs/decisions.md](docs/decisions.md) for the plan.

- **One panel, many machines.** The panel host is a node out of the box. Other machines run a small agent that dials out to the panel, so they need no open ports.
- **No Velocity, no port juggling.** A built-in proxy routes players by hostname (`survival.example.com`) to the right server, on any node. *(planned)*
- **Server software from the [Craterium API](https://github.com/Craterium/API):** Paper, Purpur, Fabric, NeoForge, Velocity and more. Use the public instance or your own.
- **Secure by default.** Setup code on first start, passkeys, authenticator apps, argon2id passwords, CSRF protection, and no third-party requests from the browser.
- **Self-contained.** One Go binary with the web UI embedded, SQLite, no CDNs.

## Run it (Docker)

```sh
mkdir -p /opt/craterium && cd /opt/craterium
curl -fLO https://raw.githubusercontent.com/Craterium/Craterium/main/docker-compose.yml
# set CRATERIUM_SERVER_PUBLIC_URL in docker-compose.yml, then:
docker compose up -d
docker compose logs craterium   # shows the one-time setup code
```

Open the panel and enter the setup code. The onboarding walks you through your account, passkey or authenticator app, the Craterium API, and your nodes.

Put a reverse proxy (Nginx Proxy Manager, Caddy, Traefik) in front for TLS and add its address to `server.trusted_proxies`.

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
