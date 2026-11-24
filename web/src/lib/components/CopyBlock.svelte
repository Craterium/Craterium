<script lang="ts">
  import Icon from './Icon.svelte';

  let { text, label }: { text: string; label?: string } = $props();
  let copied = $state(false);
  let timer: ReturnType<typeof setTimeout>;

  async function copy() {
    await navigator.clipboard.writeText(text);
    copied = true;
    clearTimeout(timer);
    timer = setTimeout(() => (copied = false), 1600);
  }
</script>

<div class="copy">
  <div class="bar">
    <span class="label">{label ?? ''}</span>
    <button type="button" class="btn btn--secondary btn--sm" onclick={copy} aria-live="polite">
      <Icon name={copied ? 'check' : 'copy'} size={24} />
      {copied ? 'Copied' : 'Copy'}
    </button>
  </div>
  <pre><code>{text}</code></pre>
</div>

<style>
  /* min-width: 0 everywhere so long commands scroll inside instead of
     stretching dialogs and grid cells */
  .copy {
    display: grid;
    grid-template-columns: minmax(0, 1fr);
    min-width: 0;
    max-width: 100%;
    border: 2px solid var(--crt-border);
    border-radius: var(--crt-radius-lg);
    background: var(--crt-surface-1);
    overflow: hidden;
  }
  .bar {
    display: flex;
    align-items: center;
    gap: var(--crt-space-3);
    padding: 6px 6px 6px 14px;
    background: var(--crt-surface-2);
    border-bottom: 2px solid var(--crt-border);
  }
  .bar .label {
    flex: 1;
  }
  pre {
    min-width: 0;
    max-width: 100%;
    overflow-x: auto;
    white-space: pre;
    border: 0;
    border-radius: 0;
    background: none;
  }
  pre code {
    background: none;
    border: 0;
    padding: 0;
    font-size: inherit;
    overflow-wrap: normal;
  }
</style>
