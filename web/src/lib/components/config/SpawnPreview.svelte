<script lang="ts">
  // A top-down sketch around spawn: the protected square and, when it is close
  // enough to show, the world border. Chunk lines every 16 blocks.
  let { protection, border }: { protection: number; border: number } = $props();

  const p = $derived(Number.isFinite(protection) && protection > 0 ? Math.round(protection) : 0);
  const b = $derived(Number.isFinite(border) && border > 0 ? Math.round(border) : 29999984);
  // half the width shown, in blocks
  const extent = $derived(Math.max(24, Math.ceil(p * 1.4), b <= 160 ? b + 6 : 0));
  const showBorder = $derived(b < extent);
  const dot = $derived(Math.max(1, Math.round(extent / 48)));
  const chunkLines = $derived.by(() => {
    let d = '';
    const first = Math.ceil(-extent / 16) * 16;
    for (let x = first; x <= extent; x += 16) d += `M${x} ${-extent}V${extent + 1}M${-extent} ${x}H${extent + 1}`;
    return d;
  });
  const km = (blocks: number) => (blocks >= 10_000 ? `${(blocks / 1000).toLocaleString(undefined, { maximumFractionDigits: 0 })} km` : `${blocks.toLocaleString()} blocks`);
</script>

<figure class="spawn">
  <svg
    width="232"
    height="232"
    viewBox="{-extent} {-extent} {2 * extent + 1} {2 * extent + 1}"
    shape-rendering="crispEdges"
    role="img"
    aria-label="Spawn protection {p} blocks, world border {b} blocks"
  >
    <rect class="land" x={-extent} y={-extent} width={2 * extent + 1} height={2 * extent + 1} />
    {#if showBorder}
      <rect class="void" x={-extent} y={-extent} width={2 * extent + 1} height={2 * extent + 1} />
      <rect class="land" x={-b} y={-b} width={2 * b + 1} height={2 * b + 1} />
    {/if}
    <path class="chunk" d={chunkLines} vector-effect="non-scaling-stroke" />
    {#if p}<rect class="prot" x={-p} y={-p} width={2 * p + 1} height={2 * p + 1} />{/if}
    {#if showBorder}
      <rect class="edge" x={-b} y={-b} width={2 * b + 1} height={2 * b + 1} vector-effect="non-scaling-stroke" />
    {/if}
    <rect class="spawnpt" x={-dot} y={-dot} width={2 * dot + 1} height={2 * dot + 1} />
  </svg>
  <figcaption>
    <span class="lg"><i class="sw prot"></i><span><strong>Spawn protection</strong> {p ? `${2 * p + 1}×${2 * p + 1} blocks around spawn` : 'off'}</span></span>
    <span class="lg"><i class="sw edge"></i><span><strong>World border</strong> {b.toLocaleString()} blocks from 0,0 · the world is {km(2 * b)} wide{showBorder ? '' : ', outside this sketch'}</span></span>
    <span class="lg"><i class="sw spawnpt"></i><span>Spawn, drawn at 0,0. Lines mark chunks (16 blocks).</span></span>
  </figcaption>
</figure>

<style>
  .spawn {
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
  .land {
    fill: color-mix(in srgb, var(--crt-palette-moldavite-deep) 35%, var(--crt-surface-2));
  }
  .void {
    fill: var(--crt-bg);
  }
  .chunk {
    fill: none;
    stroke: var(--crt-bg);
    stroke-width: 1;
    opacity: 0.35;
  }
  .prot,
  .sw.prot {
    fill: color-mix(in srgb, var(--crt-secondary) 55%, var(--crt-surface-2));
    background: color-mix(in srgb, var(--crt-secondary) 55%, var(--crt-surface-2));
  }
  .edge {
    fill: none;
    stroke: var(--crt-status-error);
    stroke-width: 2;
  }
  .sw.edge {
    background: none;
    border-color: var(--crt-status-error);
  }
  .spawnpt,
  .sw.spawnpt {
    fill: var(--crt-text);
    background: var(--crt-text);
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
</style>
