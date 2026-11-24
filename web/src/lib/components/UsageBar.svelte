<script lang="ts" module>
  export interface Segment {
    label: string;
    value: number;
    color: string;
  }
</script>

<script lang="ts">
  // Segmented bar for "how is this resource split up" (RAM, storage).
  let {
    total,
    segments,
    format,
  }: { total: number; segments: Segment[]; format: (v: number) => string } = $props();

  const used = $derived(segments.reduce((a, s) => a + s.value, 0));
</script>

<div class="usage">
  <div class="bar" role="img" aria-label="{format(used)} of {format(total)} used">
    {#each segments as s (s.label)}
      {#if s.value > 0 && total > 0}
        <span
          style:width="{Math.min(100, (s.value / total) * 100)}%"
          style:background={s.color}
          title="{s.label}: {format(s.value)}"
        ></span>
      {/if}
    {/each}
  </div>
  <ul>
    {#each segments as s (s.label)}
      <li><i style:background={s.color}></i>{s.label} <strong>{format(s.value)}</strong></li>
    {/each}
    <li><i class="free"></i>Free <strong>{format(Math.max(0, total - used))}</strong></li>
  </ul>
</div>

<style>
  .usage {
    display: grid;
    gap: var(--crt-space-3);
  }
  .bar {
    display: flex;
    height: 24px;
    background: var(--crt-surface-3);
    border: 2px solid var(--crt-border-strong);
    border-radius: var(--crt-radius-sm);
    overflow: hidden;
  }
  .bar span {
    height: 100%;
    border-right: 2px solid var(--crt-surface-1);
  }
  ul {
    list-style: none;
    margin: 0;
    padding: 0;
    display: flex;
    flex-wrap: wrap;
    gap: var(--crt-space-2) var(--crt-space-5);
    font-size: var(--crt-type-small-size);
    color: var(--crt-text-2);
  }
  li {
    display: inline-flex;
    align-items: center;
    gap: 8px;
  }
  strong {
    color: var(--crt-text);
    font-family: var(--crt-font-mono);
    font-weight: 400;
  }
  i {
    width: 12px;
    height: 12px;
    display: inline-block;
  }
  i.free {
    background: var(--crt-surface-3);
    border: 2px solid var(--crt-border-strong);
  }
</style>
