<script lang="ts">
  // A small ring for long jobs where a bar does not fit (buttons, table rows,
  // the server header): filled clockwise with hard edges, a stepped turning
  // quarter when the total is unknown. The tooltip and the screen-reader text
  // carry percent, amount and ETA. Pair: ProgressBar.
  import { detailText, fraction, percentText, type Progress } from '#lib/progress.ts';

  let {
    progress,
    label = '',
    size = 24,
    text = false,
  }: {
    /** null: indeterminate */
    progress: Progress | null | undefined;
    label?: string;
    /** 24 or 36 (icon sizes) */
    size?: 24 | 36;
    /** show the percent next to the ring */
    text?: boolean;
  } = $props();

  const f = $derived(fraction(progress));
  const name = $derived(label || progress?.label || 'Working');
  const info = $derived([f >= 0 ? percentText(progress) : 'size not known yet', detailText(progress)].filter(Boolean).join(', '));
  // the ring sits inside a 2px border: radius to the stroke's middle
  const stroke = $derived(size === 36 ? 6 : 4);
  const r = $derived(size / 2 - 2 - stroke / 2);
  const c = $derived(2 * Math.PI * r);
</script>

<span class="ring" class:indet={f < 0} title="{name}: {info}">
  <svg
    width={size}
    height={size}
    viewBox="0 0 {size} {size}"
    role="progressbar"
    aria-label={name}
    aria-valuemin="0"
    aria-valuemax="100"
    aria-valuenow={f >= 0 ? Math.floor(f * 100) : undefined}
    aria-valuetext={info}
  >
    <circle class="edge" cx={size / 2} cy={size / 2} r={size / 2 - 1} />
    <circle class="track" cx={size / 2} cy={size / 2} {r} stroke-width={stroke} />
    {#if f >= 0}
      <circle
        class="fill"
        cx={size / 2}
        cy={size / 2}
        {r}
        stroke-width={stroke}
        stroke-dasharray="{c * f} {c}"
        transform="rotate(-90 {size / 2} {size / 2})"
      />
    {:else}
      <circle class="spin" cx={size / 2} cy={size / 2} {r} stroke-width={stroke} stroke-dasharray="{c / 4} {c}" />
    {/if}
  </svg>
  {#if text}<span class="pct small">{f >= 0 ? percentText(progress) : '…'}</span>{/if}
</span>

<style>
  .ring {
    display: inline-flex;
    align-items: center;
    gap: var(--crt-space-2);
    vertical-align: middle;
    flex: none;
  }
  svg {
    display: block;
    shape-rendering: crispEdges;
  }
  circle {
    fill: none;
  }
  .edge {
    stroke: var(--crt-border-strong);
    stroke-width: 2px;
    fill: var(--crt-bg);
  }
  .track {
    stroke: var(--crt-surface-3);
  }
  .fill {
    stroke: var(--crt-accent);
    stroke-linecap: butt;
    transition: stroke-dasharray var(--crt-duration-base) var(--crt-ease-pixel);
  }
  .spin {
    stroke: var(--crt-status-starting);
    stroke-linecap: butt;
    transform-origin: center;
    transform-box: fill-box;
    animation: turn 1.2s steps(8, end) infinite;
  }
  @keyframes turn {
    to {
      transform: rotate(360deg);
    }
  }
  .pct {
    font-family: var(--crt-font-mono);
    color: var(--crt-accent);
    min-width: 4ch;
  }
  .indet .pct {
    color: var(--crt-status-starting);
  }
  @media (prefers-reduced-motion: reduce) {
    .fill {
      transition: none;
    }
    .spin {
      animation: none;
    }
  }
</style>
