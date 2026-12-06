<script lang="ts">
  // A small line of one series over time, for cards: no axes, a hover
  // crosshair with the point's time and value. One series, so no legend; the
  // card names it.
  let {
    times,
    values,
    max,
    color,
    format,
    label,
    height = 48,
  }: {
    times: number[];
    values: number[];
    max?: number;
    color: string;
    format: (v: number) => string;
    label: string;
    height?: number;
  } = $props();

  const W = 300; // viewBox width; the SVG stretches to its box
  const top = $derived(Math.max(max ?? 0, ...values, 1e-9));
  const t0 = $derived(times[0] ?? 0);
  const span = $derived(Math.max(1, (times.at(-1) ?? 0) - t0));
  const x = (t: number) => ((t - t0) / span) * W;
  const y = (v: number) => height - 2 - (Math.min(v, top) / top) * (height - 4);
  const path = $derived(values.map((v, i) => `${i ? 'L' : 'M'}${x(times[i]).toFixed(1)},${y(v).toFixed(1)}`).join(''));
  const clock = new Intl.DateTimeFormat(undefined, { hour: 'numeric', minute: '2-digit' });

  let hover = $state<number | null>(null);
  let box = $state<HTMLDivElement>();

  function move(e: PointerEvent) {
    if (!box || times.length === 0) return;
    const r = box.getBoundingClientRect();
    const t = t0 + ((e.clientX - r.left) / r.width) * span;
    let best = 0;
    for (let i = 1; i < times.length; i++) if (Math.abs(times[i] - t) < Math.abs(times[best] - t)) best = i;
    hover = best;
  }
</script>

<div
  class="spark"
  bind:this={box}
  style:height="{height}px"
  role="img"
  aria-label="{label}, last hour{values.length ? `: now ${format(values.at(-1)!)}` : ''}"
  onpointermove={move}
  onpointerleave={() => (hover = null)}
>
  {#if values.length > 1}
    <svg viewBox="0 0 {W} {height}" preserveAspectRatio="none" aria-hidden="true">
      <line x1="0" x2={W} y1={height - 1} y2={height - 1} class="base" />
      <path d={path} style:stroke={color} />
      {#if hover !== null}
        <line x1={x(times[hover])} x2={x(times[hover])} y1="0" y2={height} class="cross" />
      {/if}
    </svg>
    {#if hover !== null}
      {@const left = (x(times[hover]) / W) * 100}
      <span class="tip small" style:left="{left}%" class:flip={left > 60}>
        {clock.format(times[hover] * 1000)} · <strong>{format(values[hover])}</strong>
      </span>
    {/if}
  {:else}
    <span class="none small muted">No data in the last hour yet</span>
  {/if}
</div>

<style>
  .spark {
    position: relative;
    width: 100%;
  }
  svg {
    display: block;
    width: 100%;
    height: 100%;
    overflow: visible;
  }
  path {
    fill: none;
    stroke-width: 2px;
    vector-effect: non-scaling-stroke;
    stroke-linejoin: round;
  }
  .base {
    stroke: var(--crt-surface-3);
    stroke-width: 1px;
    vector-effect: non-scaling-stroke;
  }
  .cross {
    stroke: var(--crt-text-3);
    stroke-width: 1px;
    vector-effect: non-scaling-stroke;
  }
  .tip {
    position: absolute;
    bottom: calc(100% + 4px);
    transform: translateX(-10%);
    padding: 2px 8px;
    background: var(--crt-surface-3);
    color: var(--crt-text);
    border-radius: var(--crt-radius-sm, 4px);
    white-space: nowrap;
    pointer-events: none;
    z-index: 2;
  }
  .tip.flip {
    transform: translateX(-90%);
  }
  .none {
    display: flex;
    align-items: center;
    height: 100%;
  }
</style>
