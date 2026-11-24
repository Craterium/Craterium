<script lang="ts">
  import { onMount } from 'svelte';
  import { get, message, type Node, type Server } from '#lib/api.ts';
  import { session } from '#lib/session.svelte.ts';
  import { NodeStats } from '#lib/nodestats.svelte.ts';
  import { bytes } from '#lib/format.ts';
  import Icon from '#lib/components/Icon.svelte';
  import Status from '#lib/components/Status.svelte';
  import Chart from '#lib/components/Chart.svelte';
  import UsageBar from '#lib/components/UsageBar.svelte';

  let nodes = $state<Node[]>([]);
  let servers = $state<Server[]>([]);
  let error = $state('');
  let stats = $state<NodeStats | null>(null);

  onMount(() => {
    let stop: (() => void) | undefined;
    (async () => {
      try {
        [nodes, servers] = await Promise.all([get<Node[]>('/nodes'), get<Server[]>('/servers')]);
        const local = nodes.find((n) => n.local) ?? nodes.find((n) => n.online);
        if (local) {
          stats = new NodeStats(local.id);
          stop = stats.start();
        }
      } catch (e) {
        error = message(e);
      }
    })();
    return () => stop?.();
  });

  const online = $derived(nodes.filter((n) => n.online).length);
  const totalRAM = $derived(nodes.reduce((a, n) => a + (n.info.memory_bytes ?? 0), 0));
  const assignedRAM = $derived(servers.reduce((a, s) => a + s.memory_mb * 1024 * 1024, 0));
  const name = $derived(session.me?.user.display_name || session.me?.user.username);
  const pct = (v: number) => `${v.toFixed(0)}%`;
</script>

<div class="page-head">
  <div>
    <h1>Hi {name}</h1>
    <p class="muted">Here is what's happening on {session.instance?.name}.</p>
  </div>
</div>

{#if error}<p class="error"><Icon name="alert" size={24} /> {error}</p>{/if}

<section class="tiles">
  <a class="tile" href="/servers">
    <Icon name="server" size={36} duotone />
    <span class="num">{servers.length}</span>
    <span class="label">Servers</span>
  </a>
  <a class="tile" href="/nodes">
    <Icon name="nodes" size={36} duotone />
    <span class="num">{online}<span class="of">/{nodes.length}</span></span>
    <span class="label">Nodes online</span>
  </a>
  <div class="tile">
    <Icon name="cpu" size={36} duotone />
    <span class="num">{stats?.latest ? pct(stats.latest.cpu) : '–'}</span>
    <span class="label">CPU, panel host</span>
  </div>
  <div class="tile">
    <Icon name="memory" size={36} duotone />
    <span class="num">{stats?.latest ? bytes(stats.latest.mem_used) : '–'}</span>
    <span class="label">RAM used of {stats?.latest ? bytes(stats.latest.mem_total) : '–'}</span>
  </div>
</section>

<div class="cols">
  <section class="card">
    <div class="row">
      <h2>Panel host</h2>
      <span class="spacer"></span>
      {#if stats}
        <div class="seg" role="group" aria-label="Time range">
          {#each ['15m', '1h', '6h', '24h'] as const as r (r)}
            <button class:on={stats.range === r} onclick={() => ((stats!.range = r), stats!.load())}>{r}</button>
          {/each}
        </div>
      {/if}
    </div>
    {#if stats && stats.points.length > 1}
      <Chart times={stats.times} series={[{ label: 'CPU', color: 'var(--crt-accent)', values: stats.cpu, format: pct }]} max={100} height={180} />
      <Chart
        times={stats.times}
        series={[{ label: 'RAM', color: 'var(--crt-status-info)', values: stats.mem, format: (v) => bytes(v) }]}
        max={stats.latest?.mem_total}
        height={180}
      />
    {:else}
      <p class="muted">Collecting data. The first points show up after about 20 seconds.</p>
    {/if}
  </section>

  <section class="card">
    <h2>RAM across nodes</h2>
    <p class="small muted">How much memory your servers are allowed to use, compared to what your machines have.</p>
    <UsageBar
      total={totalRAM}
      segments={[{ label: 'Assigned to servers', value: assignedRAM, color: 'var(--crt-accent)' }]}
      format={(v) => bytes(v)}
    />
    <h2>Nodes</h2>
    <ul class="nodes">
      {#each nodes as n (n.id)}
        <li>
          <a href="/nodes/{n.id}">{n.name}</a>
          {#if n.online}<Status state="running" label="Online" />{:else}<Status state="stopped" label="Offline" />{/if}
        </li>
      {/each}
    </ul>
  </section>
</div>

<style>
  .tiles {
    display: grid;
    grid-template-columns: repeat(auto-fit, minmax(200px, 1fr));
    gap: var(--crt-space-4);
    margin-bottom: var(--crt-space-5);
  }
  .tile {
    display: grid;
    gap: var(--crt-space-2);
    padding: var(--crt-space-5);
    background: var(--crt-surface-1);
    border: 2px solid var(--crt-border);
    border-radius: var(--crt-radius-lg);
    color: var(--crt-text);
    text-decoration: none;
  }
  a.tile:hover {
    color: var(--crt-text);
    border-color: var(--crt-border-strong);
    transform: translate(-2px, -2px);
    box-shadow: var(--crt-shadow-pop);
  }
  .num {
    font-family: var(--crt-font-mono);
    font-size: 36px;
    line-height: 44px;
  }
  .of {
    color: var(--crt-text-3);
    font-size: 24px;
  }
  .label {
    color: var(--crt-text-2);
    font-size: var(--crt-type-small-size);
  }
  .cols {
    display: grid;
    grid-template-columns: minmax(0, 2fr) minmax(0, 1fr);
    gap: var(--crt-space-5);
  }
  @media (max-width: 1100px) {
    .cols {
      grid-template-columns: minmax(0, 1fr);
    }
  }
  .nodes {
    list-style: none;
    margin: 0;
    padding: 0;
    display: grid;
    gap: var(--crt-space-2);
  }
  .nodes li {
    display: flex;
    justify-content: space-between;
    align-items: center;
    padding: 8px 12px;
    background: var(--crt-surface-2);
    border-radius: var(--crt-radius-md);
  }
  .nodes a {
    font-weight: 600;
    color: var(--crt-text);
    text-decoration: none;
  }
</style>
