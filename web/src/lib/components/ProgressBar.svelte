<script lang="ts">
  // A slim progress bar for long jobs: percent, amount and ETA when known, a
  // stepped running block when not (an older agent, a total not known yet).
  // Pair: ProgressRing for tight spots (buttons, table cells, the header).
  import { detailText, fraction, percentText, type Progress } from '#lib/progress.ts';

  let {
    progress,
    label = '',
    detail = true,
  }: {
    /** null: indeterminate */
    progress: Progress | null | undefined;
    /** what runs; falls back to the progress's own label */
    label?: string;
    /** show amount and ETA under the bar */
    detail?: boolean;
  } = $props();

  const f = $derived(fraction(progress));
  const text = $derived(label || progress?.label || '');
  const info = $derived(detail ? detailText(progress) : '');
</script>

<div class="pbar" class:indet={f < 0}>
  {#if text || f >= 0}
    <div class="top small">
      <span class="label">{text}</span>
      {#if f >= 0}<span class="pct">{percentText(progress)}</span>{/if}
    </div>
  {/if}
  <div
    class="track"
    role="progressbar"
    aria-label={text || 'Progress'}
    aria-valuemin="0"
    aria-valuemax="100"
    aria-valuenow={f >= 0 ? Math.floor(f * 100) : undefined}
    aria-valuetext={f >= 0 ? [percentText(progress), info].filter(Boolean).join(', ') : 'Working, the size is not known'}
  >
    {#if f >= 0}
      <span class="fill" style:width="{f * 100}%"></span>
    {:else}
      <span class="runner"></span>
    {/if}
  </div>
  {#if info}<p class="info small muted">{info}</p>{/if}
</div>

<style>
  .pbar {
    display: grid;
    gap: 4px;
    min-width: 0;
  }
  .top {
    display: flex;
    justify-content: space-between;
    gap: var(--crt-space-3);
    min-width: 0;
  }
  .label {
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }
  .pct {
    font-family: var(--crt-font-mono);
    color: var(--crt-accent);
    flex: none;
  }
  .track {
    position: relative;
    height: 12px;
    padding: 2px;
    background: var(--crt-bg);
    border: 2px solid var(--crt-border-strong);
    border-radius: var(--crt-radius-sm);
    overflow: hidden;
  }
  .fill {
    display: block;
    height: 100%;
    background: var(--crt-accent);
    /* jumps in hard steps, like the XP bar */
    transition: width var(--crt-duration-base) var(--crt-ease-pixel);
  }
  .runner {
    position: absolute;
    top: 2px;
    bottom: 2px;
    left: 2px;
    width: 25%;
    background: var(--crt-status-starting);
    animation: run 1.6s steps(8, end) infinite;
  }
  @keyframes run {
    from {
      transform: translateX(0);
    }
    to {
      transform: translateX(300%);
    }
  }
  .info {
    margin: 0;
    font-family: var(--crt-font-mono);
    font-size: var(--crt-type-code-size);
    overflow-wrap: anywhere;
  }
  @media (prefers-reduced-motion: reduce) {
    .fill {
      transition: none;
    }
    /* no movement: a still block says "working" */
    .runner {
      animation: none;
      left: 37.5%;
    }
  }
</style>
