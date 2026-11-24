<script lang="ts">
  // Status always shows color, glyph and word together (brand rule).
  import Icon from './Icon.svelte';

  type State = 'running' | 'starting' | 'stopped' | 'error' | 'info';
  const defaults: Record<State, string> = {
    running: 'Running',
    starting: 'Starting',
    stopped: 'Stopped',
    error: 'Crashed',
    info: 'Info',
  };
  let { state, label }: { state: State; label?: string } = $props();
</script>

<span class="status" style:--c="var(--crt-status-{state})">
  <Icon name="status-{state}" size={12} />
  <span>{label ?? defaults[state]}</span>
</span>

<style>
  .status {
    display: inline-flex;
    align-items: center;
    gap: 8px;
    font-size: var(--crt-type-label-size);
    line-height: var(--crt-type-label-line);
    font-weight: 500;
    white-space: nowrap;
  }
  .status :global(.icon) {
    color: var(--c);
  }
</style>
