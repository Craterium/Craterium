<script lang="ts">
  // How full something is: a label, the numbers and a bar. From 80 % it turns
  // to the warning status and from 90 % to the error status, always with a
  // word next to it, never by color alone.
  import Icon from './Icon.svelte';

  let {
    label,
    used,
    total,
    detail,
    color = 'var(--crt-accent)',
  }: { label: string; used: number; total: number; detail: string; color?: string } = $props();

  const pct = $derived(total > 0 ? Math.min(100, (used / total) * 100) : 0);
  const level = $derived(pct >= 90 ? 'error' : pct >= 80 ? 'warning' : '');
</script>

<div class="meter">
  <div class="head">
    <span class="label">{label}</span>
    {#if level}
      <span class="flag" style:--c="var(--crt-status-{level})">
        <Icon name={level === 'error' ? 'alert' : 'info'} size={12} />{level === 'error' ? 'Almost full' : 'High'}
      </span>
    {/if}
    <span class="pct">{total > 0 ? `${pct.toFixed(0)}%` : '–'}</span>
  </div>
  <div
    class="bar"
    role="meter"
    aria-label={label}
    aria-valuemin="0"
    aria-valuemax="100"
    aria-valuenow={Math.round(pct)}
    aria-valuetext="{pct.toFixed(0)}%, {detail}"
  >
    {#if pct > 0}<span style:width="{Math.max(pct, 1.5)}%" style:background={level ? `var(--crt-status-${level})` : color}></span>{/if}
  </div>
  <span class="detail small muted">{detail}</span>
</div>

<style>
  .meter {
    display: grid;
    gap: 4px;
    min-width: 0;
  }
  .head {
    display: flex;
    align-items: baseline;
    gap: var(--crt-space-2);
  }
  .label {
    font-size: var(--crt-type-label-size);
    color: var(--crt-text-2);
    font-weight: 500;
  }
  .pct {
    margin-left: auto;
    font-family: var(--crt-font-mono);
    font-size: var(--crt-type-code-size);
  }
  .flag {
    display: inline-flex;
    align-items: center;
    gap: 4px;
    font-size: var(--crt-type-label-size);
    color: var(--crt-text);
  }
  .flag :global(.icon) {
    color: var(--c);
  }
  .bar {
    height: 8px;
    background: var(--crt-surface-3);
    border-radius: 4px;
    overflow: hidden;
  }
  .bar span {
    display: block;
    height: 100%;
    border-radius: 4px;
  }
  .detail {
    font-family: var(--crt-font-mono);
    white-space: nowrap;
    overflow: hidden;
    text-overflow: ellipsis;
  }
</style>
