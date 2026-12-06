<script lang="ts">
  import { onMount } from 'svelte';
  import { get, message, type NodeListItem, type Server } from '#lib/api.ts';
  import { session } from '#lib/session.svelte.ts';
  import { ago, bytes } from '#lib/format.ts';
  import { stateInfo, isUp, mb } from '#lib/servers.ts';
  import Icon from '#lib/components/Icon.svelte';
  import Status from '#lib/components/Status.svelte';
  import Meter from '#lib/components/Meter.svelte';
  import Sparkline from '#lib/components/Sparkline.svelte';
  import AddNodeDialog from '#lib/components/AddNodeDialog.svelte';

  let nodes = $state<NodeListItem[]>([]);
  let servers = $state<Server[]>([]);
  let error = $state('');
  let loaded = $state(false);
  let addOpen = $state(false);

  async function load() {
    try {
      [nodes, servers] = await Promise.all([get<NodeListItem[]>('/nodes'), get<Server[]>('/servers')]);
      error = '';
    } catch (e) {
      error = message(e);
    } finally {
      loaded = true;
    }
  }
  onMount(() => {
    load();
    const t = setInterval(load, 10_000);
    return () => clearInterval(t);
  });

  const MB = 1024 * 1024;
  const pct = (v: number) => `${v.toFixed(0)}%`;
  const order: Record<string, number> = { running: 0, starting: 1, stopping: 1, crashed: 2, install_failed: 2, installing: 3, stopped: 4, unknown: 5 };

  function serversOf(id: string) {
    return servers.filter((s) => s.node_id === id).sort((a, b) => (order[a.state] ?? 9) - (order[b.state] ?? 9) || a.name.localeCompare(b.name));
  }
  function playersOf(n: NodeListItem, s: Server): number {
    if (s.players >= 0) return s.players;
    return n.server_usage[s.id]?.players ?? -1;
  }

  // the whole fleet, for the tiles on top
  const totals = $derived.by(() => {
    const online = nodes.filter((n) => n.online);
    const up = servers.filter((s) => isUp(s.state));
    let players = 0;
    let counted = false;
    for (const s of servers) {
      const n = nodes.find((x) => x.id === s.node_id);
      const p = n ? playersOf(n, s) : s.players;
      if (p >= 0) {
        players += p;
        counted = true;
      }
    }
    const sum = (f: (n: NodeListItem) => number) => online.reduce((a, n) => a + f(n), 0);
    return {
      online: online.length,
      up: up.length,
      players: counted ? players : -1,
      cores: sum((n) => n.info.cpus ?? 0),
      memUsed: sum((n) => n.usage?.mem_used ?? 0),
      memTotal: sum((n) => n.usage?.mem_total || n.info.memory_bytes || 0),
      diskUsed: sum((n) => n.usage?.disk_used ?? 0),
      diskTotal: sum((n) => n.usage?.disk_total || n.info.disk_bytes || 0),
    };
  });

  const SHOWN = 8;
</script>

<div class="page-head">
  <div>
    <h1>Nodes</h1>
    <p class="muted">The machines your servers run on, refreshed every 10 seconds.</p>
  </div>
  {#if session.isAdmin}
    <button class="btn btn--primary" onclick={() => (addOpen = true)}><Icon name="plus" /> Add node</button>
  {/if}
</div>

{#if error}<p class="error"><Icon name="alert" size={24} /> {error}</p>{/if}

{#if nodes.length}
  <div class="tiles">
    <div class="tile">
      <span class="k">Nodes online</span>
      <span class="v">{totals.online}</span><small>of {nodes.length}</small>
    </div>
    <div class="tile">
      <span class="k">Servers running</span>
      <span class="v">{totals.up}</span><small>of {servers.length}</small>
    </div>
    <div class="tile">
      <span class="k">Players online</span>
      <span class="v">{totals.players >= 0 ? totals.players : '–'}</span><small>{totals.players >= 0 ? 'through the proxy' : 'proxy off'}</small>
    </div>
    <div class="tile">
      <span class="k">CPU cores</span>
      <span class="v">{totals.cores || '–'}</span><small>in total</small>
    </div>
    <div class="tile">
      <span class="k">RAM in use</span>
      <span class="v">{bytes(totals.memUsed)}</span><small>of {bytes(totals.memTotal)}</small>
    </div>
    <div class="tile">
      <span class="k">Disk in use</span>
      <span class="v">{bytes(totals.diskUsed)}</span><small>of {bytes(totals.diskTotal)}</small>
    </div>
  </div>
{/if}

<div class="grid">
  {#each nodes as n (n.id)}
    {@const list = serversOf(n.id)}
    {@const running = list.filter((s) => isUp(s.state))}
    {@const assigned = list.reduce((a, s) => a + s.memory_mb, 0)}
    {@const assignedUp = running.reduce((a, s) => a + s.memory_mb, 0)}
    {@const memTotal = n.usage?.mem_total || n.info.memory_bytes || 0}
    {@const times = n.history.map((p) => p.t)}
    <section class="node" class:off={!n.online}>
      <a class="top" href="/nodes/{n.id}">
        <Icon name={n.local ? 'home' : 'server'} size={36} duotone />
        <div class="title">
          <strong>{n.name} {#if n.local}<span class="tag">This machine</span>{/if}</strong>
          <span class="small muted">
            {n.info.hostname ?? 'not connected yet'}{#if n.info.os} · {n.info.os}/{n.info.arch}{/if}
          </span>
        </div>
        <div class="state">
          {#if n.online}<Status state="running" label="Online" />{:else}<Status state="stopped" label="Offline" />{/if}
          <span class="small muted">{n.online ? 'connected ' + ago(n.connected_since) : 'last seen ' + ago(n.last_seen_at)}</span>
        </div>
      </a>

      {#if n.usage}
        <div class="meters">
          <Meter label="CPU" used={n.usage.cpu} total={100} detail="{n.info.cpus ?? '–'} cores" />
          <Meter label="RAM" used={n.usage.mem_used} total={n.usage.mem_total} detail="{bytes(n.usage.mem_used)} of {bytes(n.usage.mem_total)}" color="var(--crt-status-info)" />
          <Meter label="Disk" used={n.usage.disk_used} total={n.usage.disk_total} detail="{bytes(n.usage.disk_used)} of {bytes(n.usage.disk_total)}" color="var(--crt-text-3)" />
        </div>
        <div class="sparks">
          <div>
            <span class="small muted">CPU, last hour</span>
            <Sparkline label="CPU" {times} values={n.history.map((p) => p.cpu)} max={100} color="var(--crt-accent)" format={pct} />
          </div>
          <div>
            <span class="small muted">RAM, last hour</span>
            <Sparkline label="RAM" {times} values={n.history.map((p) => p.mem_used)} max={memTotal} color="var(--crt-status-info)" format={(v) => bytes(v)} />
          </div>
        </div>
      {:else}
        <dl class="facts">
          <div><dt>CPU</dt><dd>{n.info.cpus ?? '–'} cores</dd></div>
          <div><dt>RAM</dt><dd>{bytes(n.info.memory_bytes)}</dd></div>
          <div><dt>Disk</dt><dd>{bytes(n.info.disk_bytes)}</dd></div>
        </dl>
        <p class="small muted">{n.online ? 'No usage reported yet; it shows up within a minute.' : 'No current usage: the node is offline.'}</p>
      {/if}

      {#if memTotal && list.length}
        <Meter
          label="RAM assigned to servers"
          used={assigned * MB}
          total={memTotal}
          detail="{mb(assigned)} for {list.length} {list.length === 1 ? 'server' : 'servers'} · {mb(assignedUp)} running"
          color="var(--crt-status-running)"
        />
      {/if}

      <div class="servers">
        <div class="row">
          <h3>Servers</h3>
          <span class="small muted">{running.length} of {list.length} running</span>
        </div>
        {#if list.length}
          <ul>
            {#each list.slice(0, SHOWN) as s (s.id)}
              {@const u = n.server_usage[s.id]}
              {@const p = playersOf(n, s)}
              <li>
                <a href="/servers/{s.id}">
                  <span class="name">
                    <Status state={stateInfo[s.state].status} label="" />
                    <strong>{s.name}</strong>
                    <span class="small muted sw">{s.software} {s.mc_version}</span>
                  </span>
                  <span class="nums small">
                    <span title="Players">{#if isUp(s.state) && p >= 0}<Icon name="player" size={12} /> {p}{#if s.max_players > 0}/{s.max_players}{/if}{/if}</span>
                    <span title="CPU, percent of one core">{u?.cpu != null && isUp(s.state) ? pct(u.cpu) : ''}</span>
                    <span title="RAM in use, of its limit">
                      {#if u?.mem_used != null && isUp(s.state)}{bytes(u.mem_used)}{:else}{mb(s.memory_mb)}{/if}
                    </span>
                    <span class="st">{stateInfo[s.state].label}</span>
                  </span>
                </a>
              </li>
            {/each}
          </ul>
          {#if list.length > SHOWN}
            <a class="small more" href="/servers">and {list.length - SHOWN} more</a>
          {/if}
        {:else}
          <p class="small muted">No servers on this node.</p>
        {/if}
      </div>

      <dl class="foot small">
        <div><dt>Docker</dt><dd>{n.info.docker?.available ? n.info.docker.version : 'no'}</dd></div>
        <div><dt>Java</dt><dd>{n.info.java?.length ? n.info.java.map((j) => j.major).join(', ') : 'none'}</dd></div>
        <div><dt>{n.local ? 'Panel' : 'Agent'}</dt><dd>{n.local ? 'built in' : n.agent_version || '–'}</dd></div>
        <div><dt>Added</dt><dd>{ago(n.created_at)}</dd></div>
      </dl>
    </section>
  {:else}
    {#if loaded}
      <div class="empty">
        <Icon name="nodes" size={96} duotone />
        <h2>No nodes</h2>
        <p>Add a machine to run servers on.</p>
      </div>
    {/if}
  {/each}
</div>

<AddNodeDialog bind:open={addOpen} oncreated={load} />

<style>
  .tiles {
    display: grid;
    grid-template-columns: repeat(auto-fit, minmax(140px, 1fr));
    gap: var(--crt-space-3);
    margin-bottom: var(--crt-space-5);
  }
  .tile {
    display: grid;
    gap: 2px;
    padding: var(--crt-space-3) var(--crt-space-4);
    background: var(--crt-surface-1);
    border: 2px solid var(--crt-border);
    border-radius: var(--crt-radius-lg);
  }
  .tile .k {
    font-size: var(--crt-type-label-size);
    color: var(--crt-text-3);
  }
  .tile .v {
    font-family: var(--crt-font-mono);
    font-size: 1.375rem;
    line-height: 1.2;
    white-space: nowrap;
    overflow: hidden;
    text-overflow: ellipsis;
  }
  .tile small {
    font-size: var(--crt-type-label-size);
    color: var(--crt-text-3);
  }
  .grid {
    display: grid;
    grid-template-columns: repeat(auto-fill, minmax(min(100%, 460px), 1fr));
    gap: var(--crt-space-4);
    align-items: start;
  }
  .node {
    display: grid;
    gap: var(--crt-space-4);
    padding: var(--crt-space-5);
    background: var(--crt-surface-1);
    border: 2px solid var(--crt-border);
    border-radius: var(--crt-radius-lg);
    min-width: 0;
  }
  .node > * {
    min-width: 0;
  }
  .node.off {
    border-style: dashed;
  }
  .top {
    display: grid;
    grid-template-columns: auto minmax(0, 1fr) auto;
    gap: var(--crt-space-3);
    align-items: center;
    color: var(--crt-text);
    text-decoration: none;
  }
  .top:hover strong {
    text-decoration: underline;
  }
  .title,
  .state {
    display: grid;
    min-width: 0;
  }
  .state {
    justify-items: end;
    text-align: right;
  }
  .title span {
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }
  .tag {
    font-size: var(--crt-type-label-size);
    font-weight: 500;
    color: var(--crt-text-3);
  }
  .meters {
    display: grid;
    grid-template-columns: repeat(3, minmax(0, 1fr));
    gap: var(--crt-space-4);
  }
  .sparks {
    display: grid;
    grid-template-columns: repeat(2, minmax(0, 1fr));
    gap: var(--crt-space-4);
  }
  .sparks > div {
    display: grid;
    gap: 4px;
  }
  .facts {
    margin: 0;
    display: grid;
    grid-template-columns: repeat(3, 1fr);
    gap: var(--crt-space-2);
  }
  .facts div {
    padding: 8px;
    background: var(--crt-surface-2);
    border-radius: var(--crt-radius-md);
  }
  dt {
    font-size: var(--crt-type-label-size);
    color: var(--crt-text-3);
  }
  dd {
    margin: 0;
    font-family: var(--crt-font-mono);
    font-size: var(--crt-type-code-size);
    white-space: nowrap;
    overflow: hidden;
    text-overflow: ellipsis;
  }
  .servers {
    display: grid;
    gap: var(--crt-space-2);
  }
  .servers .row {
    display: flex;
    align-items: baseline;
    gap: var(--crt-space-2);
  }
  .servers h3 {
    margin: 0;
    font-size: var(--crt-type-label-size);
    text-transform: uppercase;
    letter-spacing: 0.04em;
    color: var(--crt-text-2);
  }
  .servers ul {
    list-style: none;
    margin: 0;
    padding: 0;
    display: grid;
    gap: 2px;
  }
  .servers li a {
    display: flex;
    align-items: center;
    gap: var(--crt-space-3);
    padding: 6px 8px;
    border-radius: var(--crt-radius-md);
    color: var(--crt-text);
    text-decoration: none;
  }
  .servers li a:hover {
    background: var(--crt-surface-2);
  }
  .name {
    display: flex;
    align-items: center;
    gap: var(--crt-space-2);
    min-width: 0;
    flex: 1;
  }
  .name strong {
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }
  .sw {
    white-space: nowrap;
    overflow: hidden;
    text-overflow: ellipsis;
  }
  .nums {
    display: grid;
    grid-template-columns: 4.5rem 3rem 4.5rem 5.5rem;
    gap: var(--crt-space-2);
    font-family: var(--crt-font-mono);
    text-align: right;
    flex-shrink: 0;
  }
  .nums .st {
    font-family: inherit;
    color: var(--crt-text-3);
  }
  .more {
    padding-left: 8px;
  }
  .foot {
    margin: 0;
    display: grid;
    grid-template-columns: repeat(4, minmax(0, 1fr));
    gap: var(--crt-space-2);
    padding-top: var(--crt-space-3);
    border-top: 2px solid var(--crt-border);
  }
  @media (max-width: 640px) {
    .node {
      padding: var(--crt-space-4);
    }
    .servers li a {
      padding: 6px 4px;
    }
    .sw {
      display: none;
    }
    .meters {
      grid-template-columns: 1fr;
    }
    .sparks {
      grid-template-columns: 1fr;
    }
    .nums {
      grid-template-columns: 3.5rem 4.5rem;
    }
    .nums span:nth-child(2),
    .nums .st {
      display: none;
    }
    .foot {
      grid-template-columns: repeat(2, minmax(0, 1fr));
    }
  }
</style>
