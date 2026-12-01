<script lang="ts" module>
  export interface Series {
    label: string;
    color: string; // CSS color or var(--token)
    values: (number | null)[];
    format?: (v: number) => string;
  }
</script>

<script lang="ts">
  // Time-series chart on uPlot. Flat and stepped to match the pixel brand:
  // 2px lines, no gradients, no smoothing.
  import uPlot from 'uplot';
  import 'uplot/dist/uPlot.min.css';
  import { onDestroy } from 'svelte';

  let {
    times,
    series,
    height = 200,
    max,
    incrs,
  }: { times: number[]; series: Series[]; height?: number; max?: number; incrs?: number[] } = $props();

  const clock = new Intl.DateTimeFormat(undefined, { hour: 'numeric', minute: '2-digit' });
  const day = new Intl.DateTimeFormat(undefined, { month: 'short', day: 'numeric' });
  const dayClock = new Intl.DateTimeFormat(undefined, { month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit' });
  const month = new Intl.DateTimeFormat(undefined, { month: 'short', year: 'numeric' });
  // charts over days or months label the axis with dates instead of times
  const span = $derived(times.length > 1 ? times[times.length - 1] - times[0] : 0);
  const axisFmt = $derived(span > 120 * 86400 ? month : span > 36 * 3600 ? day : clock);
  const hoverFmt = $derived(span > 36 * 3600 ? dayClock : clock);
  let hover = $state<number | null>(null);
  let el = $state<HTMLDivElement>();
  let plot: uPlot | undefined;
  let width = $state(0);

  function css(v: string): string {
    if (!v.startsWith('var(')) return v;
    const name = v.slice(4, -1).trim();
    return getComputedStyle(document.documentElement).getPropertyValue(name).trim() || '#888';
  }

  function build() {
    if (!el || width === 0) return;
    plot?.destroy();
    const axis = css('var(--crt-text-3)');
    const grid = css('var(--crt-surface-3)');
    const font = '12px "Fragment Mono", monospace';
    const fmt = series[0]?.format ?? ((v: number) => String(v));
    plot = new uPlot(
      {
        width,
        height,
        cursor: { points: { size: 8, width: 2 }, drag: { x: false, y: false } },
        legend: { show: false },
        hooks: { setCursor: [(u) => (hover = u.cursor.idx ?? null)] },
        scales: {
          x: { time: true },
          y: { range: (_u, _min, dmax) => [0, max ?? Math.max(dmax * 1.15, 1)] },
        },
        axes: [
          {
            stroke: axis,
            font,
            grid: { stroke: grid, width: 2 },
            ticks: { show: false },
            // room for "12:45 PM" or "Dec 12" between labels
            space: 90,
            values: (_u, vals) => vals.map((v) => axisFmt.format(new Date(v * 1000))),
          },
          {
            stroke: axis,
            font,
            size: 72,
            grid: { stroke: grid, width: 2 },
            // tick steps, e.g. whole numbers for counts or powers of two for bytes
            ...(incrs ? { incrs } : {}),
            ticks: { show: false },
            values: (_u, vals) => vals.map((v) => fmt(v)),
          },
        ],
        series: [
          {},
          ...series.map((s) => ({
            label: s.label,
            stroke: css(s.color),
            width: 2,
            paths: uPlot.paths.stepped!({ align: 1 }),
            points: { show: false },
            value: (_u: uPlot, v: number | null) => (v == null ? '–' : (s.format ?? fmt)(v)),
          })),
        ],
      },
      [times, ...series.map((s) => s.values)] as uPlot.AlignedData,
      el,
    );
  }

  $effect(() => {
    // rebuild on size or data change; uPlot is cheap to recreate at these sizes
    void times;
    void series;
    void width;
    build();
  });

  // re-read token colors when the theme changes
  $effect(() => {
    const mo = new MutationObserver(build);
    mo.observe(document.documentElement, { attributes: true, attributeFilter: ['data-theme'] });
    const mq = matchMedia('(prefers-color-scheme: light)');
    mq.addEventListener('change', build);
    return () => {
      mo.disconnect();
      mq.removeEventListener('change', build);
    };
  });

  onDestroy(() => plot?.destroy());
</script>

<div class="chart" bind:clientWidth={width}>
  <div class="head">
    {#each series as s (s.label)}
      {@const i = hover ?? s.values.length - 1}
      {@const v = s.values[i]}
      <span class="key"><i style:background={s.color}></i>{s.label}</span>
      <span class="val">{v == null ? '–' : (s.format ?? String)(v)}</span>
    {/each}
    {#if hover != null}<span class="at">{hoverFmt.format(new Date(times[hover] * 1000))}</span>{/if}
  </div>
  <div bind:this={el}></div>
</div>

<style>
  .chart {
    min-width: 0;
    width: 100%;
  }
  .head {
    display: flex;
    flex-wrap: wrap;
    align-items: baseline;
    gap: var(--crt-space-2);
    margin-bottom: var(--crt-space-2);
  }
  .key {
    display: inline-flex;
    align-items: center;
    gap: 8px;
    font-size: var(--crt-type-small-size);
    color: var(--crt-text-2);
  }
  .key i {
    width: 12px;
    height: 12px;
  }
  .val {
    font-family: var(--crt-font-mono);
    font-size: 20px;
    margin-right: var(--crt-space-4);
  }
  .at {
    margin-left: auto;
    font-family: var(--crt-font-mono);
    font-size: var(--crt-type-code-size);
    color: var(--crt-text-3);
  }
  .chart :global(.u-cursor-x),
  .chart :global(.u-cursor-y) {
    border-color: var(--crt-text-3) !important;
  }
</style>
