<script lang="ts">
  // A few choices as buttons. Native radios underneath, so arrow keys and
  // screen readers work as with any radio group.
  import type { ConfigOption } from '#lib/files.ts';
  import Icon from '../Icon.svelte';

  let {
    id,
    label,
    options,
    value = $bindable(),
    disabled = false,
  }: { id: string; label: string; options: ConfigOption[]; value: unknown; disabled?: boolean } = $props();

  // "level-2" draws a 3-bar strength meter with two bars filled
  const level = (icon?: string) => (icon?.startsWith('level-') ? Number(icon.slice(6)) : -1);
</script>

<div class="segm" class:tiles={options.some((o) => o.icon)} style:--n={options.length} role="radiogroup" aria-label={label} {id}>
  {#each options as o (o.value)}
    {@const lv = level(o.icon)}
    <label class:on={value === o.value} class:disabled>
      <input type="radio" name={id} value={o.value} checked={value === o.value} {disabled} onchange={() => (value = o.value)} />
      {#if lv >= 0}
        <svg class="lvl" width="24" height="24" viewBox="0 0 12 12" shape-rendering="crispEdges" aria-hidden="true">
          {#each [0, 1, 2] as i}
            <rect x={1 + i * 4} y={8 - i * 3} width="2" height={3 + i * 3} class:full={i < lv} />
          {/each}
        </svg>
      {:else if o.icon}
        <Icon name={o.icon} />
      {/if}
      <span>{o.label}</span>
    </label>
  {/each}
</div>

<style>
  .segm {
    display: flex;
    flex-wrap: wrap;
    gap: 2px;
    padding: 2px;
    background: var(--crt-surface-2);
    border: 2px solid var(--crt-border);
    border-radius: var(--crt-radius-md);
    width: fit-content;
    max-width: 100%;
  }
  /* with icons: equal tiles, icon above the label, so four fit a half-width column */
  .segm.tiles {
    display: grid;
    grid-template-columns: repeat(var(--n), minmax(0, 1fr));
    width: 100%;
    box-sizing: border-box;
  }
  .tiles label {
    flex-direction: column;
    gap: 2px;
    padding: 6px 2px;
    font-size: var(--crt-type-label-size);
    text-align: center;
  }
  .tiles label span {
    max-width: 100%;
    line-height: 16px;
  }
  label {
    position: relative;
    flex: 1 1 auto;
    display: inline-flex;
    align-items: center;
    justify-content: center;
    gap: 6px;
    min-height: 40px;
    padding: 4px 12px;
    font-size: var(--crt-type-small-size);
    font-weight: 500;
    color: var(--crt-text-2);
    border: 2px solid transparent;
    border-radius: var(--crt-radius-sm);
    cursor: pointer;
    user-select: none;
  }
  label:hover:not(.disabled) {
    color: var(--crt-text);
    background: var(--crt-surface-3);
  }
  label.on {
    color: var(--crt-on-accent);
    background: var(--crt-accent);
    box-shadow: 2px 2px 0 0 var(--crt-border-strong);
  }
  label.on:hover:not(.disabled) {
    color: var(--crt-on-accent);
    background: var(--crt-accent-hover);
  }
  label.disabled {
    cursor: not-allowed;
    opacity: 0.7;
  }
  label:has(input:focus-visible) {
    outline: 2px solid var(--crt-focus);
    outline-offset: 1px;
  }
  input {
    position: absolute;
    opacity: 0;
    width: 1px;
    height: 1px;
    margin: 0;
    pointer-events: none;
  }
  .lvl rect {
    fill: none;
    stroke: currentColor;
    stroke-width: 1;
    opacity: 0.55;
  }
  .lvl rect.full {
    fill: currentColor;
    opacity: 1;
  }
</style>
