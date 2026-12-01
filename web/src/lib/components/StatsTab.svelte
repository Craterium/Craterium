<script lang="ts">
  // A server's CPU, RAM and players. compact: the live strip above the
  // console (current values only); otherwise the Stats tab with charts.
  import { onMount, untrack } from 'svelte';
  import { message } from '#lib/api.ts';
  import { bytes } from '#lib/format.ts';
  import {
    getLiveMetrics,
    getServerMetrics,
    metricsRanges,
    withGaps,
    cpuText,
    type MetricsRange,
    type ServerMetrics,
    type ServerSample,
  } from '#lib/metrics.ts';
  import Icon from '#lib/components/Icon.svelte';
  import Chart from '#lib/components/Chart.svelte';

  let { serverID, running, compact = false }: { serverID: string; running: boolean; compact?: boolean } = $props();

  let range = $state<MetricsRange>('1h');
  let data = $state<ServerMetrics | null>(null);
  let live = $state<ServerSample | null>(null);
  let error = $state('');

  async function load() {
    try {
      if (compact) {
        live = await getLiveMetrics(serverID);
      } else {
        const r = range;
        const d = await getServerMetrics(serverID, r);
        if (r !== range) return; // the range changed meanwhile
        data = d;
        live = d.latest;
      }
      error = '';
    } catch (e) {
      error = message(e);
    }
  }

  function pick(r: MetricsRange) {
    range = r;
    data = null;
    load();
  }

  onMount(() => {
    // raw samples arrive every 10 s
    const t = setInterval(load, 10_000);
    return () => clearInterval(t);
  });

  // load now, and again when the server starts or stops
  $effect(() => {
    void running;
    untrack(load);
  });

  const points = $derived(data ? withGaps(data.points, data.step) : []);
  const times = $derived(points.map((p) => p.t));
  const raw = $derived(data?.resolution === 'raw' && data.step === 10);
  const hasUsage = $derived(points.some((p) => p.cpu != null));
  const hasPlayers = $derived(points.some((p) => p.players_max != null));
  const memLimit = $derived(points.reduce((m, p) => Math.max(m, p.mem_limit ?? 0), 0));
  // RAM ticks in steps of 1 MB, 2 MB, ... 512 MB, 1 GB: round numbers in binary units
  const memIncrs = Array.from({ length: 24 }, (_, i) => 2 ** (i + 20));
  const players = (v: number) => (Number.isInteger(v) ? String(v) : v.toFixed(1));
  const memPct = $derived(live?.mem_used != null && live.mem_limit ? Math.min(100, (live.mem_used / live.mem_limit) * 100) : 0);
</script>

{#snippet now()}
  <div class="live" class:off={!running}>
    <div class="cell">
      <Icon name="cpu" />
      <span class="lbl">CPU</span>
      <span class="num">{running && live?.cpu != null ? cpuText(live.cpu) : '–'}</span>
    </div>
    <div class="cell">
      <Icon name="memory" />
      <span class="lbl">RAM</span>
      <span class="num">
        {running && live?.mem_used != null ? bytes(live.mem_used) : '–'}{#if running && live?.mem_limit}<span class="of">&nbsp;/ {bytes(live.mem_limit)}</span>{/if}
      </span>
      {#if running && live?.mem_limit}
        <span class="bar" role="img" aria-label="{memPct.toFixed(0)}% of the limit"><i style:width="{memPct}%"></i></span>
      {/if}
    </div>
    <div class="cell">
      <Icon name="users" />
      <span class="lbl">Players</span>
      <span class="num">{running && live?.players != null ? live.players : '–'}</span>
    </div>
  </div>
{/snippet}

{#if compact}
  {#if running}{@render now()}{/if}
{:else}
  <section class="card">
    <div class="row">
      <h2>Usage</h2>
      <span class="spacer"></span>
      <div class="seg" role="group" aria-label="Time range">
        {#each metricsRanges as r (r)}
          <button class:on={range === r} aria-pressed={range === r} onclick={() => pick(r)}>{r}</button>
        {/each}
      </div>
    </div>
    {@render now()}
    {#if error}<p class="error"><Icon name="alert" size={24} /> {error}</p>{/if}

    {#if !data}
      <p class="muted">Loading…</p>
    {:else if points.length < 2}
      <div class="empty">
        <Icon name="charts" size={48} />
        <p>
          {running
            ? 'Collecting data. The first points show up after about 20 seconds.'
            : 'No data for this range. Charts fill in while the server runs.'}
        </p>
      </div>
    {:else}
      {#if hasUsage}
        <div class="chart">
          <Chart
            {times}
            series={[
              { label: raw ? 'CPU' : 'CPU, average', color: 'var(--crt-accent)', values: points.map((p) => p.cpu), format: cpuText },
              ...(raw ? [] : [{ label: 'Peak', color: 'var(--crt-secondary)', values: points.map((p) => p.cpu_max), format: cpuText }]),
            ]}
            height={180}
          />
        </div>
        <div class="chart">
          <Chart
            {times}
            series={[
              { label: 'RAM used', color: 'var(--crt-status-info)', values: points.map((p) => p.mem_used), format: (v) => bytes(v) },
              { label: 'Limit', color: 'var(--crt-text-3)', values: points.map((p) => p.mem_limit), format: (v) => bytes(v) },
            ]}
            max={memLimit ? memLimit * 1.1 : undefined}
            incrs={memIncrs}
            height={180}
          />
        </div>
      {:else}
        <p class="note small">
          This server's node does not report CPU and RAM yet. Update its agent to see them.
        </p>
      {/if}
      {#if hasPlayers}
        <div class="chart">
          <Chart
            {times}
            series={[
              {
                label: raw ? 'Players' : 'Players, peak',
                color: 'var(--crt-moon)',
                values: points.map((p) => p.players_max),
                format: players,
              },
            ]}
            incrs={[1, 2, 5, 10, 20, 50, 100, 200, 500, 1000]}
            height={140}
          />
        </div>
      {:else}
        <p class="note small">Player counts come from the built-in proxy, which is turned off.</p>
      {/if}
      <p class="small muted">
        CPU is in percent of one core: 200% means two cores are busy. {data.step >= 60
          ? `Each point is ${data.step >= 3600 ? data.step / 3600 + ' h' : data.step / 60 + ' min'}.`
          : ''}
      </p>
    {/if}
  </section>
{/if}

<style>
  .live {
    display: grid;
    grid-template-columns: repeat(3, minmax(0, 1fr));
    border: 2px solid var(--crt-border);
    border-radius: var(--crt-radius-md);
    background: var(--crt-surface-1);
  }
  .live.off {
    color: var(--crt-text-3);
  }
  .cell {
    display: grid;
    grid-template-columns: auto 1fr;
    grid-template-areas: 'icon lbl' 'num num' 'bar bar';
    align-items: center;
    align-content: start;
    column-gap: 8px;
    padding: 10px 14px;
    min-width: 0;
  }
  .cell + .cell {
    border-left: 2px solid var(--crt-border);
  }
  .cell :global(.icon) {
    grid-area: icon;
    color: var(--crt-text-3);
  }
  .lbl {
    grid-area: lbl;
    font-size: var(--crt-type-label-size);
    color: var(--crt-text-3);
  }
  .num {
    grid-area: num;
    font-family: var(--crt-font-mono);
    font-size: 20px;
    line-height: 28px;
    white-space: nowrap;
    overflow: hidden;
    text-overflow: ellipsis;
  }
  .of {
    font-size: var(--crt-type-code-size);
    color: var(--crt-text-3);
  }
  .bar {
    grid-area: bar;
    display: block;
    height: 8px;
    margin-top: 4px;
    background: var(--crt-surface-2);
    border: 2px solid var(--crt-border);
    border-radius: var(--crt-radius-sm);
    overflow: hidden;
  }
  .bar i {
    display: block;
    height: 100%;
    background: var(--crt-status-info);
  }
  .chart {
    padding-top: var(--crt-space-3);
    border-top: 2px solid var(--crt-border);
  }
  @media (max-width: 560px) {
    .cell {
      padding: 8px 10px;
    }
    .num {
      font-size: 16px;
      line-height: 24px;
    }
    .of {
      display: none;
    }
  }
</style>
