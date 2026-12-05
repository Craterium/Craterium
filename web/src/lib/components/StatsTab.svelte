<script lang="ts">
  // A server's CPU, RAM, players and tick rate. compact: the live strip above
  // the console (current values only); otherwise the Stats tab with charts.
  import { onMount, untrack } from 'svelte';
  import { message } from '#lib/api.ts';
  import { bytes } from '#lib/format.ts';
  import {
    getLiveMetrics,
    getServerMetrics,
    getTick,
    tickLevel,
    type TickResult,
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
  let tick = $state<TickResult | null>(null);

  // The tick probe sends a console command; only while the page is visible.
  async function loadTick() {
    if (!running || document.hidden) return;
    try {
      tick = await getTick(serverID);
    } catch {
      tick = null;
    }
  }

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
    const t = setInterval(() => {
      load();
      loadTick();
    }, 10_000);
    const vis = () => {
      if (!document.hidden) loadTick();
    };
    document.addEventListener('visibilitychange', vis);
    return () => {
      clearInterval(t);
      document.removeEventListener('visibilitychange', vis);
    };
  });

  // load now, and again when the server starts or stops
  $effect(() => {
    void running;
    untrack(load);
    if (running) untrack(loadTick);
    else tick = null;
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
  const hasTick = $derived(running && !!tick?.supported);
  const tickOK = $derived(!!tick?.stats);
  const level = $derived(tick?.stats ? tickLevel(tick.tps, tick.mspt) : 'good');
  const lagRecent = $derived((tick?.lag ?? []).filter((l) => Date.now() - Date.parse(l.at) < 10 * 60_000).length);
  const ms = (v: number) => (v >= 100 ? v.toFixed(0) : v.toFixed(1));
  const ago = (at: string) => {
    const s = Math.max(0, Math.round((Date.now() - Date.parse(at)) / 1000));
    return s < 60 ? `${s} s ago` : s < 3600 ? `${Math.round(s / 60)} min ago` : `${Math.round(s / 3600)} h ago`;
  };
  const memPct = $derived(live?.mem_used != null && live.mem_limit ? Math.min(100, (live.mem_used / live.mem_limit) * 100) : 0);
</script>

{#snippet now()}
  <div class="live" class:off={!running} class:five={hasTick}>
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
    {#if hasTick}
      <div class="cell {level}" title={tick?.error ?? ''}>
        <Icon name="gauge" />
        <span class="lbl">TPS</span>
        <span class="num">{tickOK ? tick!.tps.toFixed(1) : '–'}</span>
        {#if lagRecent > 0}<span class="sub">fell behind {lagRecent}× in 10 min</span>{/if}
      </div>
      <div class="cell {level}" title={tick?.error ?? ''}>
        <Icon name="clock" />
        <span class="lbl">MSPT</span>
        <span class="num">{tickOK ? ms(tick!.mspt) : '–'}<span class="of">&nbsp;ms</span></span>
      </div>
    {/if}
  </div>
{/snippet}

{#snippet tickDetail()}
  <div class="tick">
    {#if tick?.error && !tick.stats}
      <p class="small muted"><Icon name="alert" size={12} /> {tick.error}</p>
    {/if}
    {#if tick?.stats?.tps?.length}
      <table class="win">
        <thead>
          <tr><th></th>{#each tick.stats.tps as w (w.window)}<th>{w.window}</th>{/each}</tr>
        </thead>
        <tbody>
          <tr><th>TPS</th>{#each tick.stats.tps as w (w.window)}<td>{w.tps.toFixed(1)}</td>{/each}</tr>
        </tbody>
      </table>
    {/if}
    {#if tick?.stats?.mspt?.length}
      <table class="win">
        <thead>
          <tr><th>ms per tick</th><th>avg</th><th>min</th><th>max</th></tr>
        </thead>
        <tbody>
          {#each tick.stats.mspt as w (w.window)}
            <tr><th>{w.window}</th><td>{ms(w.avg)}</td><td>{ms(w.min)}</td><td>{ms(w.max)}</td></tr>
          {/each}
        </tbody>
      </table>
    {/if}
    {#if tick?.stats?.kind === 'tick' && tick.stats.p50_ms != null}
      <p class="small">
        Tick time percentiles (last 100 ticks): P50 {ms(tick.stats.p50_ms)} ms · P95 {ms(tick.stats.p95_ms ?? 0)} ms ·
        P99 {ms(tick.stats.p99_ms ?? 0)} ms{#if tick.stats.status && tick.stats.status !== 'normal'}
          · the game is <strong>{tick.stats.status}</strong>{/if}
      </p>
    {/if}
    {#if tick?.lag.length}
      <details>
        <summary>{tick.lag.length} "Can't keep up!" warning{tick.lag.length === 1 ? '' : 's'} in the last hour</summary>
        <ul class="lags">
          {#each tick.lag.toReversed() as l (l.at)}
            <li>{ago(l.at)}: {(l.behind_ms / 1000).toFixed(1)} s ({l.ticks} ticks) behind</li>
          {/each}
        </ul>
      </details>
    {/if}
    <p class="small muted">
      20 TPS is full speed; a tick must take 50 ms or less for that. The panel asks the server every 10 seconds
      while this page is open; the answers stay out of the console.
    </p>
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
    {#if running && tick && !tick.supported}
      <p class="small muted">
        TPS is not available for this server: proxies, Folia (its tick rate is per region) and Minecraft before
        1.20.3 have no command that reports it.
      </p>
    {:else if hasTick}
      {@render tickDetail()}
    {/if}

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
  .live.five {
    grid-template-columns: repeat(5, minmax(0, 1fr));
  }
  .cell.warn .num {
    color: var(--crt-status-warning);
  }
  .cell.bad .num {
    color: var(--crt-status-error);
  }
  .sub {
    grid-column: 1 / -1;
    font-size: var(--crt-type-label-size);
    color: var(--crt-status-warning);
  }
  .tick {
    display: grid;
    gap: var(--crt-space-2);
  }
  .win {
    border-collapse: collapse;
    font-family: var(--crt-font-mono);
    font-size: var(--crt-type-code-size);
  }
  .win th,
  .win td {
    padding: 2px 12px 2px 0;
    text-align: right;
  }
  .win th:first-child {
    text-align: left;
    color: var(--crt-text-3);
    font-weight: normal;
  }
  .lags {
    margin: 4px 0 0;
    padding-left: 20px;
    font-size: var(--crt-type-label-size);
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
  @media (max-width: 760px) {
    .live.five {
      grid-template-columns: repeat(3, minmax(0, 1fr));
    }
    .live.five .cell:nth-child(4) {
      border-left: 0;
    }
    .live.five .cell:nth-child(n + 4) {
      border-top: 2px solid var(--crt-border);
    }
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
