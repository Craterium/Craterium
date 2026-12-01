<script lang="ts">
  // Numbers: a slider when the schema has a range for it, a number box with its
  // unit, named special values as chips (0 = "Never") and a readable duration.
  import type { ConfigField } from '#lib/files.ts';
  import { fieldError, humanDuration, optionFor } from '#lib/configform.ts';

  let {
    f,
    id,
    value = $bindable(),
    disabled = false,
    warning = '',
    describedby,
  }: { f: ConfigField; id: string; value: unknown; disabled?: boolean; warning?: string; describedby?: string } = $props();

  const slider = $derived(f.widget === 'slider' && f.min !== undefined && f.max !== undefined);
  const top = $derived(f.slider_max ?? f.max ?? 0);
  const step = $derived(f.step ?? (f.type === 'int' ? 1 : 0.1));
  const pct = $derived.by(() => {
    const n = Number(value);
    if (!slider || !Number.isFinite(n)) return 0;
    return Math.min(100, Math.max(0, ((n - f.min!) / (top - f.min!)) * 100));
  });
  const named = $derived(optionFor(f, value));
  const err = $derived(fieldError(f, value));
  const readout = $derived.by(() => {
    if (err) return '';
    if (named) return named.label;
    if (f.widget === 'duration' && f.unit) return humanDuration(Number(value), f.unit);
    return '';
  });
  // a port widget is wider than a count: 65535 needs room
  const wideBox = $derived(f.widget === 'port' || (f.max ?? 0) >= 100_000);
</script>

<div class="numf">
  <div class="line">
    {#if slider}
      <input
        class="range"
        type="range"
        min={f.min}
        max={top}
        {step}
        value={Number(value) > top ? top : value}
        oninput={(e) => (value = Number(e.currentTarget.value))}
        {disabled}
        aria-label="{f.label} slider"
        style:--p="{pct}%"
      />
    {/if}
    <span class="box" class:bad={!!err} class:wide={wideBox}>
      <input
        {id}
        type="number"
        inputmode={f.type === 'int' ? 'numeric' : 'decimal'}
        min={f.min}
        max={f.max}
        step={f.step ?? (f.type === 'int' ? 1 : 'any')}
        bind:value
        {disabled}
        aria-invalid={err ? 'true' : undefined}
        aria-describedby={describedby}
      />
      {#if f.unit}<span class="unit">{f.unit}</span>{/if}
    </span>
  </div>
  {#if (f.options?.length && !disabled) || readout}
    <div class="extras">
      {#if readout}<span class="readout" aria-live="polite">{f.widget === 'duration' && !named ? '= ' : ''}{readout}</span>{/if}
      {#if !disabled}
        {#each f.options ?? [] as o (o.value)}
          {#if named?.value !== o.value}
            <button type="button" class="chip" onclick={() => (value = Number(o.value))}>{o.label}</button>
          {/if}
        {/each}
      {/if}
    </div>
  {/if}
  {#if err}
    <span class="msg err" role="alert">{err}</span>
  {:else if warning}
    <span class="msg warn">{warning}</span>
  {/if}
</div>

<style>
  .numf {
    display: grid;
    gap: 6px;
    min-width: 0;
  }
  .line {
    display: flex;
    gap: var(--crt-space-3);
    align-items: center;
    min-width: 0;
  }
  .box {
    display: inline-flex;
    align-items: stretch;
    flex: none;
    background: var(--crt-surface-1);
    border: 2px solid var(--crt-border-strong);
    border-radius: var(--crt-radius-md);
  }
  .box:focus-within {
    border-color: var(--crt-accent);
  }
  .box.bad {
    border-color: var(--crt-status-error);
  }
  .box input {
    width: 88px;
    min-height: 40px;
    padding: 6px 8px 6px 10px;
    font-family: var(--crt-font-mono);
    font-size: var(--crt-type-code-size);
    text-align: right;
    border: 0;
    background: none;
    border-radius: 0;
  }
  .box.wide input {
    width: 120px;
  }
  .box input:focus {
    outline: 0;
  }
  .box input:disabled {
    cursor: not-allowed;
  }
  .unit {
    display: inline-flex;
    align-items: center;
    padding: 0 10px;
    font-size: var(--crt-type-label-size);
    color: var(--crt-text-2);
    background: var(--crt-surface-2);
    border-left: 2px solid var(--crt-border);
    white-space: nowrap;
  }
  /* slider: a hard color stop on the track, no blending */
  .range {
    flex: 1;
    min-width: 80px;
    height: 12px;
    margin: 0;
    appearance: none;
    background: linear-gradient(to right, var(--crt-accent) var(--p), var(--crt-surface-3) var(--p));
    border: 2px solid var(--crt-border-strong);
    border-radius: 0;
    cursor: pointer;
  }
  .range:disabled {
    cursor: not-allowed;
    opacity: 0.6;
  }
  .range:focus-visible {
    outline: 2px solid var(--crt-focus);
    outline-offset: 3px;
  }
  .range::-webkit-slider-thumb {
    appearance: none;
    width: 14px;
    height: 24px;
    background: var(--crt-text);
    border: 2px solid var(--crt-bg);
    border-radius: 0;
    box-shadow: 2px 2px 0 0 var(--crt-border-strong);
  }
  .range::-moz-range-thumb {
    width: 12px;
    height: 22px;
    background: var(--crt-text);
    border: 2px solid var(--crt-bg);
    border-radius: 0;
    box-shadow: 2px 2px 0 0 var(--crt-border-strong);
  }
  .extras {
    display: flex;
    flex-wrap: wrap;
    gap: 6px;
    align-items: center;
  }
  .readout {
    font-family: var(--crt-font-mono);
    font-size: var(--crt-type-code-size);
    color: var(--crt-accent);
    padding-right: 4px;
  }
  .chip {
    font: inherit;
    font-size: var(--crt-type-label-size);
    line-height: 18px;
    padding: 2px 8px;
    color: var(--crt-text-2);
    background: var(--crt-surface-2);
    border: 2px solid var(--crt-border);
    border-radius: var(--crt-radius-sm);
    cursor: pointer;
  }
  .chip:hover {
    color: var(--crt-text);
    border-color: var(--crt-border-strong);
  }
  .msg {
    font-size: var(--crt-type-small-size);
    line-height: var(--crt-type-small-line);
  }
  .err {
    color: var(--crt-status-error);
  }
  .warn {
    color: var(--crt-status-starting);
  }
</style>
