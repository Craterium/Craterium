<script lang="ts">
  // Memory slider over the node's RAM: the right end shows what the system and
  // the other servers on the node take, each in its own color. The slider can go
  // into that part, with a warning.
  import Icon from './Icon.svelte';
  import RamAdvisor from './RamAdvisor.svelte';
  import { mb } from '#lib/servers.ts';
  import { fit, heapFitting, overheadMB, segments, type Neighbor } from '#lib/ram.ts';

  let {
    value = $bindable(4096),
    nodeMB = 0,
    nodeName = 'this node',
    neighbors = [],
    advice,
    proxy = false,
    modded = false,
    serverID,
    label = 'Memory',
  }: {
    value?: number;
    /** the node's RAM; 0 when unknown */
    nodeMB?: number;
    nodeName?: string;
    /** the other servers on the node */
    neighbors?: Neighbor[];
    advice?: { min: number; rec: number; why: string };
    proxy?: boolean;
    modded?: boolean;
    /** an installed server: the questionnaire looks at its files */
    serverID?: string;
    label?: string;
  } = $props();

  const MIN = 512;
  const segs = $derived(nodeMB ? segments(neighbors) : []);
  const max = $derived(Math.max(4096, Math.floor((nodeMB || 16384) / 512) * 512, value));
  const pct = (x: number) => (Math.min(Math.max(x, MIN), max) - MIN) / (max - MIN) * 100;

  // segments stack from the right end: the system and running servers at the
  // far right, stopped servers next to the free part. Moving right, the slider
  // first reaches memory that is only promised (stopped servers), then memory in use.
  const placed = $derived.by(() => {
    let end = max;
    const out: { seg: (typeof segs)[number]; from: number; to: number }[] = [];
    for (const s of segs) {
      out.push({ seg: s, from: end - s.mb, to: end });
      end -= s.mb;
    }
    return out;
  });
  const takenAll = $derived(segs.reduce((a, s) => a + s.mb, 0));
  const takenRunning = $derived(segs.filter((s) => s.running).reduce((a, s) => a + s.mb, 0));
  const freeEnd = $derived(max - takenAll);
  const stoppedEnd = $derived(max - takenRunning);
  // the largest heap that fits next to everything, Java's overhead included
  const freeHeap = $derived(nodeMB ? heapFitting(freeEnd) : 0);
  const fitState = $derived(nodeMB ? fit(value, max, segs) : 'ok');
  // this server's footprint: heap plus Java's overhead
  const foot = $derived(nodeMB ? value + overheadMB(value) : value);
  const span = (from: number, to: number) => ({ left: pct(from), width: Math.max(0, pct(to) - pct(from)) });
  const zones = $derived(
    nodeMB
      ? [
          { cls: 'ok', ...span(0, Math.min(foot, freeEnd)) },
          { cls: 'soft', ...span(freeEnd, Math.min(foot, stoppedEnd)) },
          { cls: 'bad', ...span(stoppedEnd, foot) },
        ]
      : [{ cls: 'ok', ...span(0, value) }],
  );
  let advisor = $state(false);
</script>

<div class="ram">
  <div class="head">
    <span class="label">{label}</span>
    <strong class="val">{mb(value)}</strong>
    {#if advice && value === advice.rec}<span class="tag good">Recommended</span>
    {:else if advice && value < advice.min}<span class="tag warn">Low</span>{/if}
    <button type="button" class="btn btn--ghost btn--sm ask" onclick={() => (advisor = true)}>
      <Icon name="help" /> How much RAM?
    </button>
  </div>

  <div class="slider">
    {#if nodeMB}
      <div class="map" aria-hidden="true">
        {#each placed as p (p.seg.id + p.seg.label)}
          <div
            class="seg"
            class:stopped={!p.seg.running}
            style:left="{pct(p.from)}%"
            style:width="{Math.max(0, pct(p.to) - pct(p.from))}%"
            style:--c={p.seg.color}
            title="{p.seg.label}: {mb(p.seg.mb)}{p.seg.running ? '' : ' (stopped)'}"
          ></div>
        {/each}
      </div>
    {/if}
    <div class="track" aria-hidden="true">
      {#each zones as z (z.cls)}
        <div class="zone {z.cls}" style:left="{z.left}%" style:width="{z.width}%"></div>
      {/each}
      {#if nodeMB}
        <div class="java" style:left="{pct(value)}%" style:width="{Math.max(0, pct(foot) - pct(value))}%"></div>
      {/if}
    </div>
    <input type="range" min={MIN} {max} step="512" bind:value aria-label="{label} in MB" />
  </div>
  <div class="marks small muted">
    <span>{mb(MIN)}</span>
    {#if nodeMB}<span>{mb(freeHeap)} free next to everything else</span>{/if}
    <span>{mb(max)}</span>
  </div>

  {#if nodeMB && segs.length}
    <ul class="legend small">
      <li><span class="sw" style:--c="var(--crt-accent)"></span>This server {mb(value)} + {mb(overheadMB(value))} for Java</li>
      {#each segs as s (s.id + s.label)}
        <li class:muted={!s.running}>
          <span class="sw" class:stopped={!s.running} style:--c={s.color}></span>{s.label} {mb(s.mb)}{s.running ? '' : ' · stopped'}
        </li>
      {/each}
    </ul>
  {/if}

  {#if fitState === 'over'}
    <p class="error small"><Icon name="alert" /> More than {nodeName} has free with the running servers. Java or the system may run out of memory and a server gets killed.</p>
  {:else if fitState === 'stopped'}
    <p class="note small"><Icon name="info" /> Fits while some stopped servers stay off. With everything running, {nodeName} runs out of memory. Not recommended unless they sleep most of the time.</p>
  {/if}
  {#if advice?.why}<p class="small muted">{advice.why}</p>{/if}
  {#if advice && value !== advice.rec}
    <button type="button" class="linkish small" onclick={() => (value = advice.rec)}>Use recommended: {mb(advice.rec)}</button>
  {/if}
</div>

<RamAdvisor bind:open={advisor} {serverID} {proxy} {modded} {max} onpick={(v) => (value = v)} />

<style>
  .ram {
    display: grid;
    gap: var(--crt-space-2);
  }
  .head {
    display: flex;
    align-items: baseline;
    flex-wrap: wrap;
    gap: var(--crt-space-3);
  }
  .val {
    font-family: var(--crt-font-mono);
    font-size: 28px;
    line-height: 36px;
    font-weight: 400;
  }
  .ask {
    margin-left: auto;
    align-self: center;
  }
  .tag {
    font-size: var(--crt-type-label-size);
    padding: 0 6px;
    border: 2px solid var(--crt-border);
  }
  .tag.good {
    border-color: var(--crt-accent);
    color: var(--crt-accent);
  }
  .tag.warn {
    border-color: var(--crt-status-warning);
    color: var(--crt-status-warning);
  }
  .slider {
    position: relative;
    height: 40px;
  }
  /* bars sit half a thumb in from each side, where the thumb's center travels */
  .map,
  .track {
    position: absolute;
    left: 12px;
    right: 12px;
    overflow: hidden;
  }
  .map {
    top: 0;
    height: 10px;
  }
  .track {
    top: 16px;
    height: 14px;
    background: var(--crt-surface-3);
    border: 2px solid var(--crt-border-strong);
    border-radius: var(--crt-radius-sm);
  }
  .map > div,
  .track > div {
    position: absolute;
    top: 0;
    bottom: 0;
  }
  .seg {
    background: var(--c);
    border-left: 2px solid var(--crt-bg);
  }
  .seg.stopped {
    background: repeating-linear-gradient(135deg, var(--c) 0 4px, transparent 4px 7px);
  }
  .zone.ok {
    background: var(--crt-accent);
  }
  .zone.soft {
    background: var(--crt-status-warning);
  }
  .zone.bad {
    background: var(--crt-status-error);
  }
  /* Java's overhead: the same colors, lighter */
  .java {
    background: repeating-linear-gradient(90deg, rgba(255, 255, 255, 0.45) 0 2px, transparent 2px 4px);
  }
  input[type='range'] {
    -webkit-appearance: none;
    appearance: none;
    position: absolute;
    left: 0;
    right: 0;
    top: 11px;
    width: 100%;
    height: 24px;
    margin: 0;
    background: transparent;
    cursor: pointer;
  }
  input[type='range']::-webkit-slider-runnable-track {
    background: transparent;
    height: 24px;
  }
  input[type='range']::-moz-range-track {
    background: transparent;
  }
  input[type='range']::-webkit-slider-thumb {
    -webkit-appearance: none;
    width: 24px;
    height: 24px;
    margin-top: 0;
    background: var(--crt-text);
    border: 2px solid var(--crt-bg);
    border-radius: var(--crt-radius-sm);
    box-shadow: 2px 2px 0 0 rgba(0, 0, 0, 0.5);
  }
  input[type='range']::-moz-range-thumb {
    width: 20px;
    height: 20px;
    background: var(--crt-text);
    border: 2px solid var(--crt-bg);
    border-radius: var(--crt-radius-sm);
  }
  input[type='range']:focus-visible::-webkit-slider-thumb {
    outline: 3px solid var(--crt-focus);
  }
  .marks {
    display: flex;
    justify-content: space-between;
    gap: var(--crt-space-2);
  }
  .legend {
    list-style: none;
    margin: 0;
    padding: 0;
    display: flex;
    flex-wrap: wrap;
    gap: 4px 16px;
  }
  .legend li {
    display: inline-flex;
    align-items: center;
    gap: 6px;
  }
  .sw {
    width: 12px;
    height: 12px;
    background: var(--c);
    border: 1px solid var(--crt-border-strong);
  }
  .sw.stopped {
    background: repeating-linear-gradient(135deg, var(--c) 0 3px, transparent 3px 6px);
  }
  .note,
  .error {
    display: flex;
    gap: 6px;
    align-items: flex-start;
    margin: 0;
  }
  .note {
    color: var(--crt-status-warning);
  }
  .linkish {
    justify-self: start;
    background: none;
    border: 0;
    padding: 0;
    color: var(--crt-accent);
    text-decoration: underline;
    text-decoration-thickness: 2px;
    cursor: pointer;
    font: inherit;
  }
</style>
