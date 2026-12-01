<script lang="ts">
  // The chunks around one player: what view-distance sends and what
  // simulation-distance ticks. Square radii, as the server counts them.
  let { view, sim }: { view: number; sim: number } = $props();

  const ok = (n: number) => Number.isFinite(n) && n >= 0 && n <= 64;
  const v = $derived(ok(view) ? Math.round(view) : 0);
  const s = $derived(ok(sim) ? Math.round(sim) : 0);
  const r = $derived(Math.max(v, s, 1));
  const n = $derived(2 * r + 1);
  // whole pixels per chunk keep the grid crisp
  const cell = $derived(Math.max(3, Math.floor(232 / n)));
  const size = $derived(cell * n);
  const square = (radius: number) => {
    const off = (r - radius) * cell;
    return { x: off, y: off, w: (2 * radius + 1) * cell };
  };
  const vs = $derived(square(v));
  const ss = $derived(square(s));
  const grid = $derived.by(() => {
    if (cell < 6) return '';
    let d = '';
    for (let i = 1; i < n; i++) d += `M${i * cell} 0V${size}M0 ${i * cell}H${size}`;
    return d;
  });
  const count = (radius: number) => (2 * radius + 1) ** 2;
</script>

<figure class="chunks">
  <svg width={size} height={size} viewBox="0 0 {size} {size}" shape-rendering="crispEdges" role="img" aria-label="Chunks around a player: view distance {v}, simulation distance {s}">
    <rect class="out" x="0" y="0" width={size} height={size} />
    {#if v}<rect class="view" x={vs.x} y={vs.y} width={vs.w} height={vs.w} />{/if}
    {#if s}<rect class="sim" x={ss.x} y={ss.y} width={ss.w} height={ss.w} />{/if}
    {#if grid}<path class="grid" d={grid} />{/if}
    <rect class="player" x={r * cell} y={r * cell} width={cell} height={cell} />
  </svg>
  <figcaption>
    <span class="lg"><i class="sw view"></i><span><strong>View</strong> {v} chunks · {2 * v + 1}×{2 * v + 1} = {count(v).toLocaleString()} chunks, {(v * 16).toLocaleString()} blocks out</span></span>
    <span class="lg"><i class="sw sim"></i><span><strong>Simulation</strong> {s} chunks · {count(s).toLocaleString()} chunks tick</span></span>
    <span class="lg"><i class="sw player"></i><span>The player's chunk</span></span>
    {#if s > v}
      <span class="warn small">Simulation is larger than view distance: the outer ticking chunks are out of sight.</span>
    {/if}
    <span class="hint">Per player. Players far apart each load their own area.</span>
  </figcaption>
</figure>

<style>
  .chunks {
    display: flex;
    flex-wrap: wrap;
    gap: var(--crt-space-4);
    align-items: center;
    margin: 0;
  }
  svg {
    flex: none;
    display: block;
    border: 2px solid var(--crt-border-strong);
    box-shadow: var(--crt-shadow-pop);
    box-sizing: content-box;
  }
  .out {
    fill: var(--crt-surface-2);
  }
  .view,
  .sw.view {
    fill: color-mix(in srgb, var(--crt-status-info) 40%, var(--crt-surface-2));
    background: color-mix(in srgb, var(--crt-status-info) 40%, var(--crt-surface-2));
  }
  .sim,
  .sw.sim {
    fill: var(--crt-accent);
    background: var(--crt-accent);
  }
  .player,
  .sw.player {
    fill: var(--crt-secondary);
    background: var(--crt-secondary);
  }
  .grid {
    stroke: var(--crt-bg);
    stroke-width: 1;
    opacity: 0.45;
  }
  figcaption {
    flex: 1 1 220px;
    display: grid;
    gap: 6px;
    font-size: var(--crt-type-small-size);
    line-height: var(--crt-type-small-line);
    color: var(--crt-text-2);
  }
  .lg {
    display: flex;
    gap: 8px;
    align-items: flex-start;
  }
  .sw {
    flex: none;
    width: 12px;
    height: 12px;
    margin-top: 4px;
    border: 2px solid var(--crt-border-strong);
  }
  strong {
    color: var(--crt-text);
    font-weight: 600;
  }
  .warn {
    color: var(--crt-status-starting);
  }
</style>
