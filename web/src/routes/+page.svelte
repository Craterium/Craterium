<script lang="ts">
  import { onMount } from 'svelte';
  import { get, message, type Node, type NodeMetric, type Server } from '#lib/api.ts';
  import { sounds } from '#lib/sounds.svelte.ts';
  import { session } from '#lib/session.svelte.ts';
  import { routeState, eventLabel, eventIcon, eventTypes, eventsQuery, mergeEvents, type PanelEvent, type EventPage } from '#lib/network.ts';
  import { isUp } from '#lib/servers.ts';
  import { ago, bytes } from '#lib/format.ts';
  import Icon from '#lib/components/Icon.svelte';
  import Status from '#lib/components/Status.svelte';
  import Players from '#lib/components/Players.svelte';
  import PowerButtons from '#lib/components/PowerButtons.svelte';

  let nodes = $state<Node[]>([]);
  let servers = $state<Server[]>([]);
  let events = $state<PanelEvent[]>([]);
  let metrics = $state<Record<string, NodeMetric | undefined>>({});
  let error = $state('');
  let loaded = $state(false);
  // events: filters, and the cursor of the next older page
  const pageSize = 12;
  let evServer = $state('');
  let evType = $state('');
  let evNext = $state('');
  let evMore = $state(false);
  let evError = $state('');

  async function loadEvents(reset = false) {
    const filter = { server: evServer, type: evType };
    const r = await get<EventPage>(eventsQuery({ ...filter, limit: pageSize }));
    if (filter.server !== evServer || filter.type !== evType) return; // changed meanwhile
    if (reset || events.length <= pageSize) {
      events = r.events;
      evNext = r.next;
    } else {
      events = mergeEvents(r.events, events); // keep the older pages the user opened
    }
  }
  async function moreEvents() {
    evMore = true;
    evError = '';
    try {
      const r = await get<EventPage>(eventsQuery({ server: evServer, type: evType, before: evNext, limit: 25 }));
      events = [...events, ...r.events];
      evNext = r.next;
    } catch (e) {
      evError = message(e);
    } finally {
      evMore = false;
    }
  }
  function filterEvents() {
    evError = '';
    loadEvents(true).catch((e) => (evError = message(e)));
  }

  async function loadServers() {
    try {
      servers = await get<Server[]>('/servers');
      sounds.observe(servers);
      error = '';
    } catch (e) {
      error = message(e);
    }
  }
  async function loadSlow() {
    try {
      const [n] = await Promise.all([get<Node[]>('/nodes'), loadEvents()]);
      nodes = n;
      // latest sample per node; offline nodes keep their last one
      const res = await Promise.all(
        n.map((x) =>
          get<{ points: NodeMetric[] }>(`/nodes/${x.id}/metrics?range=15m`)
            .then((r) => [x.id, r.points.at(-1)] as const)
            .catch(() => [x.id, undefined] as const),
        ),
      );
      metrics = Object.fromEntries(res);
    } catch (e) {
      error = message(e);
    }
  }
  onMount(() => {
    Promise.all([loadServers(), loadSlow()]).finally(() => (loaded = true));
    const fast = setInterval(loadServers, 5000);
    const slow = setInterval(loadSlow, 15_000);
    return () => {
      clearInterval(fast);
      clearInterval(slow);
    };
  });

  function replace(s: Server) {
    servers = servers.map((x) => (x.id === s.id ? s : x));
  }

  const proxyOn = $derived(servers.some((s) => s.players >= 0));
  const players = $derived(servers.reduce((a, s) => a + Math.max(0, s.players), 0));
  const running = $derived(servers.filter((s) => s.state === 'running').length);
  const nodesOnline = $derived(nodes.filter((n) => n.online).length);
  const totalRAM = $derived(nodes.reduce((a, n) => a + (n.info.memory_bytes ?? 0), 0));
  const assignedRAM = $derived(servers.reduce((a, s) => a + s.memory_mb * 1024 * 1024, 0));
  const serversOn = (nodeID: string) => servers.filter((s) => s.node_id === nodeID);

  const pct = (used: number, total: number) => (total > 0 ? Math.min(100, (used / total) * 100) : 0);
  const level = (p: number) => (p >= 90 ? 'high' : p >= 75 ? 'mid' : 'ok');
</script>

<div class="page-head">
  <div>
    <h1>Dashboard</h1>
    <p class="muted">{session.instance?.name}: {servers.length} {servers.length === 1 ? 'server' : 'servers'} on {nodes.length} {nodes.length === 1 ? 'node' : 'nodes'}.</p>
  </div>
</div>

{#if error}<p class="error" role="alert"><Icon name="alert" size={24} /> {error}</p>{/if}

<section class="strip" aria-label="Summary">
  <a class="stat" href="/network">
    <span class="k"><Icon name="player" size={12} /> Players online</span>
    <span class="num">{proxyOn ? players : '–'}</span>
    {#if !proxyOn}<span class="small muted">proxy off</span>{/if}
  </a>
  <a class="stat" href="/servers">
    <span class="k"><Icon name="server" size={12} /> Servers running</span>
    <span class="num">{running}<span class="of">/{servers.length}</span></span>
  </a>
  <a class="stat" href="/nodes">
    <span class="k"><Icon name="nodes" size={12} /> Nodes online</span>
    <span class="num">{nodesOnline}<span class="of">/{nodes.length}</span></span>
  </a>
  <div class="stat">
    <span class="k"><Icon name="memory" size={12} /> RAM assigned</span>
    <span class="num">{bytes(assignedRAM)}</span>
    <span class="small muted">of {bytes(totalRAM)} on all nodes</span>
  </div>
</section>

<div class="cols">
  <section class="card flush">
    <div class="head">
      <h2>Servers</h2>
      <span class="spacer"></span>
      <a class="small" href="/servers">All servers</a>
    </div>
    {#if loaded && servers.length === 0}
      <div class="none">
        <Icon name="server" size={48} duotone />
        <p>No servers yet.</p>
        {#if session.isAdmin}<a class="btn btn--primary" href="/servers/new"><Icon name="plus" /> New server</a>{/if}
      </div>
    {:else}
      <ul class="servers">
        {#each servers as s (s.id)}
          {@const st = routeState(s.state, s.sleep, s.install_state === 'installed')}
          <li data-state={s.state}>
            <a class="name" href="/servers/{s.id}">
              <strong>{s.name}</strong>
              <span class="small muted">{s.address || s.hostname || 'no hostname'} · {s.node_name}</span>
            </a>
            <span class="st"><Status state={st.status} label={st.label} /></span>
            <span class="pl"><Players players={s.players} max={s.max_players} dim={!isUp(s.state)} /></span>
            <span class="act">
              {#if s.state !== 'unknown'}<PowerButtons server={s} compact onchange={replace} onerror={(m) => (error = m)} />{/if}
            </span>
          </li>
        {/each}
      </ul>
    {/if}
  </section>

  <div class="side">
    <section class="card">
      <div class="row">
        <h2>Nodes</h2>
        <span class="spacer"></span>
        <a class="small" href="/nodes">Details</a>
      </div>
      {#each nodes as n (n.id)}
        {@const m = metrics[n.id]}
        <div class="node">
          <div class="row">
            <a class="nname" href="/nodes/{n.id}"><Icon name={n.local ? 'home' : 'server'} size={24} /> {n.name}</a>
            <span class="spacer"></span>
            {#if n.online}<Status state="running" label="Online" />{:else}<Status state="stopped" label="Offline" />{/if}
          </div>
          {#if m}
            {@const cpu = m.cpu}
            {@const ram = pct(m.mem_used, m.mem_total)}
            {@const disk = pct(m.disk_used, m.disk_total)}
            <div class="meters" class:stale={!n.online}>
              <span class="ml">CPU</span>
              <span class="bar" data-level={level(cpu)}><i style:width="{Math.min(100, cpu)}%"></i></span>
              <span class="mv">{cpu.toFixed(0)}%</span>
              <span class="ml">RAM</span>
              <span class="bar" data-level={level(ram)}><i style:width="{ram}%"></i></span>
              <span class="mv">{bytes(m.mem_used)} / {bytes(m.mem_total)}</span>
              <span class="ml">Disk</span>
              <span class="bar" data-level={level(disk)}><i style:width="{disk}%"></i></span>
              <span class="mv">{bytes(m.disk_used)} / {bytes(m.disk_total)}</span>
            </div>
          {:else}
            <p class="small muted">{n.online ? 'No samples yet.' : 'No recent samples.'}</p>
          {/if}
          <p class="small muted">
            {serversOn(n.id).filter((s) => s.state === 'running').length} of {serversOn(n.id).length} servers running{!n.online ? ` · last seen ${ago(n.last_seen_at)}` : ''}
          </p>
        </div>
      {/each}
    </section>

    <section class="card">
      <h2>Recent events</h2>
      <div class="evfilters">
        <select aria-label="Server" bind:value={evServer} onchange={filterEvents}>
          <option value="">All servers</option>
          {#each servers as s (s.id)}<option value={s.id}>{s.name}</option>{/each}
        </select>
        <select aria-label="Kind of event" bind:value={evType} onchange={filterEvents}>
          {#each eventTypes as t (t.value)}<option value={t.value}>{t.label}</option>{/each}
        </select>
      </div>
      {#if evError}<p class="error small" role="alert"><Icon name="alert" size={24} /> {evError}</p>{/if}
      {#if events.length}
        <ul class="events">
          {#each events as e (e.cursor)}
            <li>
              <Icon name={eventIcon(e.action)} size={12} />
              <span class="what">
                {#if e.server_name && e.action !== 'server.deleted'}<a href="/servers/{e.server_id}">{e.server_name}</a>{:else}<strong>{e.server_name || 'a deleted server'}</strong>{/if}
                {eventLabel(e.action)}
                <span class="muted">{e.user_name ? `by ${e.user_name}` : e.detail ? `(${e.detail})` : ''}</span>
              </span>
              <time class="small muted" datetime={e.at} title={new Date(e.at).toLocaleString()}>{ago(e.at)}</time>
            </li>
          {/each}
        </ul>
        {#if evNext}
          <button class="btn btn--ghost btn--sm more" disabled={evMore} onclick={moreEvents}><Icon name="chevron-down" /> Show more</button>
        {/if}
      {:else if loaded && (evServer || evType)}
        <p class="small muted">No events match these filters.</p>
      {:else if loaded}
        <p class="small muted">Nothing yet. Starts, stops, wake-ups, backups and schedule runs show up here.</p>
      {/if}
    </section>
  </div>
</div>

<style>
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
    color: var(--crt-text);
    text-decoration: none;
  }
  a.stat:hover {
    color: var(--crt-text);
    border-color: var(--crt-border-strong);
    transform: translate(-2px, -2px);
    box-shadow: var(--crt-shadow-pop);
  }
  .k {
    display: inline-flex;
    align-items: center;
    gap: 6px;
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
  .of {
    color: var(--crt-text-3);
    font-size: 18px;
  }
  .cols {
    display: grid;
    grid-template-columns: minmax(0, 1.6fr) minmax(0, 1fr);
    gap: var(--crt-space-5);
    align-items: start;
  }
  .side {
    display: grid;
    gap: var(--crt-space-5);
  }
  .card.flush {
    padding: 0;
    gap: 0;
  }
  .head {
    display: flex;
    align-items: center;
    gap: var(--crt-space-3);
    padding: var(--crt-space-4) var(--crt-space-5);
    border-bottom: 2px solid var(--crt-border);
  }
  .none {
    display: grid;
    justify-items: center;
    gap: var(--crt-space-2);
    padding: var(--crt-space-6);
    color: var(--crt-text-2);
  }
  .servers {
    list-style: none;
    margin: 0;
    padding: 0;
  }
  .servers li {
    display: grid;
    grid-template-columns: minmax(0, 1fr) 128px 88px 112px;
    align-items: center;
    gap: var(--crt-space-3);
    padding: 10px var(--crt-space-5) 10px calc(var(--crt-space-5) - 4px);
    border-bottom: 2px solid var(--crt-border);
    border-left: 4px solid transparent;
  }
  .servers li:last-child {
    border-bottom: 0;
  }
  .servers li[data-state='running'] {
    border-left-color: var(--crt-status-running);
  }
  .servers li[data-state='starting'],
  .servers li[data-state='stopping'],
  .servers li[data-state='installing'] {
    border-left-color: var(--crt-status-starting);
  }
  .servers li[data-state='crashed'],
  .servers li[data-state='install_failed'] {
    border-left-color: var(--crt-status-error);
  }
  .name {
    display: grid;
    min-width: 0;
    color: var(--crt-text);
    text-decoration: none;
  }
  .name:hover strong {
    text-decoration: underline;
    text-decoration-thickness: 2px;
  }
  .name span,
  .name strong {
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }
  .act {
    display: flex;
    justify-content: flex-end;
  }
  .node {
    display: grid;
    gap: var(--crt-space-2);
    padding-top: var(--crt-space-3);
    border-top: 2px solid var(--crt-border);
  }
  .nname {
    display: inline-flex;
    align-items: center;
    gap: 8px;
    font-weight: 600;
    color: var(--crt-text);
    text-decoration: none;
  }
  .meters {
    display: grid;
    grid-template-columns: 40px minmax(0, 1fr) max-content;
    align-items: center;
    gap: 6px var(--crt-space-3);
    font-size: var(--crt-type-small-size);
  }
  .meters.stale {
    opacity: 0.6;
  }
  .ml {
    color: var(--crt-text-3);
    font-size: var(--crt-type-label-size);
  }
  .mv {
    font-family: var(--crt-font-mono);
    font-size: var(--crt-type-code-size);
    text-align: right;
  }
  .bar {
    display: block;
    height: 14px;
    background: var(--crt-surface-3);
    border: 2px solid var(--crt-border-strong);
    border-radius: var(--crt-radius-sm);
    overflow: hidden;
  }
  .bar i {
    display: block;
    height: 100%;
    background: var(--crt-accent);
  }
  .bar[data-level='mid'] i {
    background: var(--crt-status-starting);
  }
  .bar[data-level='high'] i {
    background: var(--crt-status-error);
  }
  .evfilters {
    display: flex;
    flex-wrap: wrap;
    gap: var(--crt-space-2);
  }
  .evfilters select {
    flex: 1 1 140px;
    min-width: 0;
    min-height: 36px;
    padding: 4px 8px;
    font-size: var(--crt-type-small-size);
  }
  .more {
    justify-self: start;
  }
  .events {
    list-style: none;
    margin: 0;
    padding: 0;
    display: grid;
  }
  .events li {
    display: grid;
    grid-template-columns: 12px minmax(0, 1fr) max-content;
    align-items: baseline;
    gap: var(--crt-space-2);
    padding: 6px 0;
    border-bottom: 2px solid var(--crt-border);
    font-size: var(--crt-type-small-size);
    line-height: var(--crt-type-small-line);
  }
  .events li:last-child {
    border-bottom: 0;
  }
  .events li :global(.icon) {
    color: var(--crt-text-3);
    align-self: center;
  }
  .what a {
    font-weight: 600;
    color: var(--crt-text);
  }
  @media (max-width: 1100px) {
    .cols {
      grid-template-columns: minmax(0, 1fr);
    }
  }
  @media (max-width: 640px) {
    .servers li {
      grid-template-columns: minmax(0, 1fr) auto;
      grid-template-areas: 'name act' 'st pl';
      row-gap: 4px;
      padding-inline: var(--crt-space-4);
    }
    .name {
      grid-area: name;
    }
    .st {
      grid-area: st;
    }
    .pl {
      grid-area: pl;
      justify-self: end;
    }
    .act {
      grid-area: act;
    }
    .head {
      padding: var(--crt-space-3) var(--crt-space-4);
    }
  }
</style>
