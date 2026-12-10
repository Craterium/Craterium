<script lang="ts">
  import { onMount } from 'svelte';
  import { get, put, message } from '#lib/api.ts';
  import { session } from '#lib/session.svelte.ts';
  import { routeState, wakeLabel, dnsInfo, type NetworkView, type NetworkRoute } from '#lib/network.ts';
  import Icon from '#lib/components/Icon.svelte';
  import Status from '#lib/components/Status.svelte';
  import CopyText from '#lib/components/CopyText.svelte';
  import Players from '#lib/components/Players.svelte';
  import BedrockBadge from '#lib/components/BedrockBadge.svelte';
  import NetworkBedrock from '#lib/components/NetworkBedrock.svelte';
  import { acceptsBedrock } from '#lib/bedrock.ts';
  import Modal from '#lib/components/Modal.svelte';
  import ProtectionCard from '#lib/components/ProtectionCard.svelte';

  let net = $state<NetworkView | null>(null);
  let error = $state('');
  let busy = $state(false);
  let tick = $state(0); // reloads the protection card with the page

  // the proxy's port (admins)
  let portOpen = $state(false);
  let portValue = $state(25565);
  let portBusy = $state(false);
  let portError = $state('');
  function openPort() {
    portValue = net?.port ?? 25565;
    portError = '';
    portOpen = true;
  }
  async function savePort(e: SubmitEvent) {
    e.preventDefault();
    portBusy = true;
    portError = '';
    try {
      await put('/settings/proxy-port', { port: Number(portValue) });
      portOpen = false;
      await load();
    } catch (err) {
      portError = message(err);
    } finally {
      portBusy = false;
    }
  }

  async function load() {
    busy = true;
    try {
      net = await get<NetworkView>('/network');
      error = '';
      tick++;
    } catch (e) {
      error = message(e);
    } finally {
      busy = false;
    }
  }
  onMount(() => {
    load();
    const t = setInterval(load, 10_000);
    return () => clearInterval(t);
  });

  const isUp = (r: NetworkRoute) => r.server.state === 'running' || r.server.state === 'starting' || r.server.state === 'stopping';
  const problems = $derived(net ? net.routes.filter((r) => r.dns && (r.dns.status === 'other' || r.dns.status === 'unresolved')).length : 0);
  // every server once, for the protection card's per-server settings
  const allServers = $derived(
    net ? [...new Map([...net.routes.map((r) => r.server), ...net.unrouted].map((s) => [s.id, { id: s.id, name: s.name }])).values()] : [],
  );
  const panelIPs = $derived(net ? [...new Set([...net.panel.public_host_ips, ...net.panel.local_ips])] : []);
</script>

<div class="page-head">
  <div>
    <h1>Network</h1>
    <p class="muted">Every address the built-in proxy answers, and the server players end up on.</p>
  </div>
  <button class="btn btn--secondary" onclick={load} disabled={busy}><Icon name="refresh" /> Refresh</button>
</div>

{#if error}<p class="error" role="alert"><Icon name="alert" size={24} /> {error}</p>{/if}

{#if net}
  <section class="strip" aria-label="Summary">
    <div class="stat">
      <span class="k">Proxy</span>
      {#if net.proxy_enabled}
        <span class="v"><Status state="running" label="Listening" /></span>
        <span class="ips">
          {net.listen}
          {#if session.isAdmin}<button class="linkish small" onclick={openPort}>Change port</button>{/if}
        </span>
      {:else}
        <span class="v"><Status state="stopped" label="Off" /></span>
        <span class="small muted">proxy.enabled = false</span>
      {/if}
    </div>
    <div class="stat">
      <span class="k">Players online</span>
      <span class="v num">{net.players >= 0 ? net.players : '–'}</span>
    </div>
    <div class="stat">
      <span class="k">Routes</span>
      <span class="v num">{net.routes.length}</span>
    </div>
    <div class="stat">
      <span class="k">DNS</span>
      {#if net.routes.every((r) => !r.dns)}
        <span class="v muted small">no hostnames</span>
      {:else if problems > 0}
        <span class="v"><Status state="error" label="{problems} {problems === 1 ? 'name needs' : 'names need'} a look" /></span>
      {:else}
        <span class="v"><Status state="running" label="No problems found" /></span>
      {/if}
    </div>
  </section>

  {#if net.port_warning}
    <p class="error" role="alert"><Icon name="alert" size={24} /> {net.port_warning}</p>
  {/if}

  {#if !net.proxy_enabled}
    <p class="note"><Icon name="info" size={24} /> The built-in proxy is off, so these routes are not served. Players connect to each server's own port.</p>
  {/if}

  {#if net.proxy_enabled}<ProtectionCard servers={allServers} {tick} />{/if}

  <section class="card flush">
    <div class="head">
      <h2>Routes</h2>
      <span class="small muted">The proxy matches the address players typed. Anything else goes to the default server.</span>
    </div>
    {#if net.routes.length === 0}
      <div class="none">
        <Icon name="network" size={48} duotone />
        <p>No routes yet. Give a server a hostname, or make one the default server, in its settings.</p>
      </div>
    {:else}
      <table class="table routes">
        <thead>
          <tr>
            <th>Players type</th>
            <th>Server</th>
            <th>State</th>
            <th>Players</th>
            <th>Wake</th>
            <th>DNS</th>
          </tr>
        </thead>
        <tbody>
          {#each net.routes as r (r.hostname + r.server.id)}
            {@const st = routeState(r.server.state, r.server.sleep, r.server.installed)}
            <tr>
              <td data-label="Players type">
                <div class="addr">
                  {#if r.hostname}
                    <CopyText text={r.address} />
                  {:else if r.address}
                    <CopyText text={r.address} />
                    <span class="small muted">or any other address</span>
                  {:else}
                    <span class="muted">the panel's IP address</span>
                  {/if}
                  {#if r.default}<span class="tag"><Icon name="star" size={12} /> Default</span>{/if}
                  {#if acceptsBedrock(r.server)}<BedrockBadge />{/if}
                </div>
              </td>
              <td data-label="Server">
                <a class="srv" href="/servers/{r.server.id}">
                  <Icon name={r.server.kind === 'proxy' ? 'network' : 'server'} size={24} />
                  <span>
                    <strong>{r.server.name}</strong>
                    <span class="small muted block">{r.server.node_name || 'unknown node'}</span>
                  </span>
                </a>
              </td>
              <td data-label="State"><Status state={st.status} label={st.label} /></td>
              <td data-label="Players">
                {#if r.server.players >= 0}
                  <Players players={r.server.players} max={r.server.max_players} dim={!isUp(r)} />
                {:else}<span class="muted">–</span>{/if}
              </td>
              <td data-label="Wake">
                {#if r.server.kind === 'proxy'}<span class="muted">–</span>
                {:else if r.server.sleep}<span class="wake"><Icon name="moon" size={12} /> {wakeLabel[r.server.wake_mode]}</span>
                {:else}<span class="muted">Always on</span>{/if}
              </td>
              <td data-label="DNS">
                {#if r.dns}
                  {@const d = dnsInfo[r.dns.status]}
                  <div class="dns">
                    <Status state={d.status} label={d.label} />
                    {#if r.dns.ips.length}
                      <span class="ips">{r.dns.ips.join(', ')}</span>
                    {:else if r.dns.error}
                      <span class="small muted">{r.dns.error}</span>
                    {/if}
                  </div>
                {:else}
                  <span class="small muted">by IP: no DNS needed</span>
                {/if}
              </td>
            </tr>
          {/each}
        </tbody>
      </table>
    {/if}
  </section>

  <NetworkBedrock routes={net.routes} />

  <div class="cols">
    <section class="card">
      <h2>This panel's addresses</h2>
      <p class="small muted">
        Hostnames should point here. Each one is looked up from the panel and compared with this machine's addresses and with what
        the panel's public URL resolves to. No outside service is asked for the public IP.
      </p>
      <dl class="kv">
        <dt>Public URL host</dt>
        <dd>
          {#if net.panel.public_host}
            <code>{net.panel.public_host}</code>
            {#if net.panel.public_host_ips.length}<span class="small muted">→ {net.panel.public_host_ips.join(', ')}</span>{/if}
          {:else}<span class="muted">localhost or not set</span>{/if}
        </dd>
        <dt>Machine addresses</dt>
        <dd>{#if net.panel.local_ips.length}<span class="ips">{net.panel.local_ips.join(', ')}</span>{:else}<span class="muted">none found</span>{/if}</dd>
        <dt>Public IP</dt>
        <dd>
          {#if net.panel.known}
            <Status state="running" label="Known" />
          {:else}
            <Status state="info" label="Unknown" />
            <span class="small muted block">
              None of the addresses above is public (the panel is probably behind NAT, or the public URL is localhost). DNS results show as
              "Cannot tell"; compare them with your router's public IP yourself.
            </span>
          {/if}
        </dd>
      </dl>
      {#if panelIPs.length === 0}
        <p class="small muted">No addresses to compare with.</p>
      {/if}
    </section>

    <section class="card">
      <h2>Not reachable</h2>
      {#if net.unrouted.length}
        <p class="small muted">These servers have no hostname and are not the default server, so the proxy sends nobody there.</p>
        <ul class="plain">
          {#each net.unrouted as s (s.id)}
            {@const st = routeState(s.state, s.sleep, s.installed)}
            <li>
              <a href="/servers/{s.id}">{s.name}</a>
              <span class="small muted">{s.node_name}</span>
              <span class="spacer"></span>
              <Status state={st.status} label={st.label} />
            </li>
          {/each}
        </ul>
        {#if session.isAdmin}<p class="small muted">Set a hostname in the server's Settings tab.</p>{/if}
      {:else}
        <p class="small muted">Every server can be reached through the proxy.</p>
      {/if}
    </section>
  </div>
{:else if !error}
  <p class="muted">Loading…</p>
{/if}

<Modal bind:open={portOpen} title="Minecraft port" icon="network">
  <form id="port-form" class="stack" onsubmit={savePort}>
    <label class="field">
      <span>Port players connect to (TCP)</span>
      <input type="number" min="1" max="65535" bind:value={portValue} required />
      <span class="hint">
        The proxy switches at once; players already online stay connected. Open the new port in your firewall and router
        (port forwarding). Players type the address with <code>:port</code> unless it is 25565.
        {#if net && net.default_port}The default from the config file is {net.default_port}.{/if}
      </span>
    </label>
  </form>
  {#if portError}<p class="error" role="alert"><Icon name="alert" size={24} /> {portError}</p>{/if}
  {#snippet actions()}
    {#if net && net.default_port && net.port !== net.default_port}
      <button type="button" class="btn btn--ghost" onclick={() => (portValue = net!.default_port)}>Use {net.default_port}</button>
    {/if}
    <span class="spacer"></span>
    <button type="button" class="btn btn--ghost" onclick={() => (portOpen = false)}>Cancel</button>
    <button form="port-form" class="btn btn--primary" disabled={portBusy}>Save</button>
  {/snippet}
</Modal>

<style>
  .linkish {
    margin-left: 6px;
    background: none;
    border: 0;
    padding: 0;
    color: var(--crt-accent);
    text-decoration: underline;
    cursor: pointer;
    font: inherit;
  }
  .strip {
    display: grid;
    grid-template-columns: repeat(auto-fit, minmax(170px, 1fr));
    gap: var(--crt-space-3);
    margin-bottom: var(--crt-space-5);
  }
  .stat {
    display: grid;
    gap: 4px;
    align-content: start;
    padding: var(--crt-space-3) var(--crt-space-4);
    background: var(--crt-surface-1);
    border: 2px solid var(--crt-border);
    border-radius: var(--crt-radius-md);
  }
  .k {
    font-size: var(--crt-type-label-size);
    color: var(--crt-text-3);
    text-transform: uppercase;
    letter-spacing: 0.04em;
  }
  .num {
    font-family: var(--crt-font-mono);
    font-size: 28px;
    line-height: 32px;
  }
  .note {
    display: flex;
    gap: var(--crt-space-2);
    align-items: center;
    margin-bottom: var(--crt-space-5);
  }
  .card.flush {
    padding: 0;
    gap: 0;
    margin-bottom: var(--crt-space-5);
  }
  .head {
    display: flex;
    flex-wrap: wrap;
    align-items: baseline;
    gap: var(--crt-space-2) var(--crt-space-4);
    padding: var(--crt-space-4) var(--crt-space-5);
    border-bottom: 2px solid var(--crt-border);
  }
  .none {
    display: grid;
    justify-items: center;
    gap: var(--crt-space-2);
    padding: var(--crt-space-6);
    color: var(--crt-text-2);
    text-align: center;
  }
  .routes th:first-child,
  .routes td:first-child {
    padding-left: var(--crt-space-5);
  }
  .routes td {
    vertical-align: top;
  }
  .addr {
    display: grid;
    gap: 4px;
    justify-items: start;
    font-family: var(--crt-font-mono);
    font-size: var(--crt-type-code-size);
  }
  .addr .small {
    font-family: var(--crt-font-ui);
  }
  .tag {
    display: inline-flex;
    align-items: center;
    gap: 4px;
    padding: 0 6px;
    font-family: var(--crt-font-ui);
    font-size: var(--crt-type-label-size);
    font-weight: 600;
    color: var(--crt-on-secondary);
    background: var(--crt-secondary);
    border-radius: var(--crt-radius-sm);
  }
  .srv {
    display: flex;
    gap: var(--crt-space-2);
    align-items: flex-start;
    color: var(--crt-text);
    text-decoration: none;
  }
  .srv:hover strong {
    text-decoration: underline;
    text-decoration-thickness: 2px;
  }
  .wake {
    display: inline-flex;
    align-items: center;
    gap: 6px;
  }
  .dns {
    display: grid;
    gap: 2px;
  }
  .ips {
    font-family: var(--crt-font-mono);
    font-size: var(--crt-type-code-size);
    line-height: var(--crt-type-code-line);
    overflow-wrap: anywhere;
  }
  .cols {
    display: grid;
    grid-template-columns: minmax(0, 1.4fr) minmax(0, 1fr);
    gap: var(--crt-space-5);
  }
  .kv {
    display: grid;
    grid-template-columns: max-content minmax(0, 1fr);
    gap: var(--crt-space-2) var(--crt-space-4);
    margin: 0;
    font-size: var(--crt-type-small-size);
  }
  .kv dt {
    color: var(--crt-text-3);
  }
  .kv dd {
    margin: 0;
    overflow-wrap: anywhere;
  }
  .plain {
    list-style: none;
    margin: 0;
    padding: 0;
    display: grid;
    gap: var(--crt-space-2);
  }
  .plain li {
    display: flex;
    align-items: center;
    gap: var(--crt-space-2);
    padding: 8px 12px;
    background: var(--crt-surface-2);
    border: 2px solid var(--crt-border);
    border-radius: var(--crt-radius-md);
  }
  .plain a {
    font-weight: 600;
    color: var(--crt-text);
  }
  @media (max-width: 1100px) {
    .cols {
      grid-template-columns: minmax(0, 1fr);
    }
  }
  /* phones: each route becomes a stacked block with labels */
  @media (max-width: 760px) {
    .routes thead {
      display: none;
    }
    .routes,
    .routes tbody,
    .routes tr,
    .routes td {
      display: block;
    }
    .routes tr {
      padding: var(--crt-space-3) var(--crt-space-4);
      border-bottom: 2px solid var(--crt-border);
    }
    .routes tr:last-child {
      border-bottom: 0;
    }
    .routes td,
    .routes td:first-child {
      display: grid;
      grid-template-columns: 96px minmax(0, 1fr);
      gap: var(--crt-space-3);
      padding: 4px 0;
      border: 0;
    }
    .routes td::before {
      content: attr(data-label);
      color: var(--crt-text-3);
      font-size: var(--crt-type-label-size);
    }
    .head {
      padding: var(--crt-space-3) var(--crt-space-4);
    }
    .kv {
      grid-template-columns: minmax(0, 1fr);
      gap: 2px;
    }
    .kv dd {
      margin-bottom: var(--crt-space-2);
    }
  }
</style>
