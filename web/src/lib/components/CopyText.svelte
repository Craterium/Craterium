<script lang="ts">
  import Icon from './Icon.svelte';

  // inline text with a small copy button, e.g. a server address
  let { text }: { text: string } = $props();
  let copied = $state(false);
  let timer: ReturnType<typeof setTimeout>;

  async function copy() {
    try {
      await navigator.clipboard.writeText(text);
    } catch {
      return; // no clipboard (http, permissions): the text stays selectable
    }
    copied = true;
    clearTimeout(timer);
    timer = setTimeout(() => (copied = false), 1600);
  }
</script>

<span class="ct">
  <span class="txt">{text}</span>
  <button type="button" class="btn btn--ghost btn--sm" onclick={copy} aria-label={copied ? 'Copied' : `Copy ${text}`} title="Copy">
    <Icon name={copied ? 'check' : 'copy'} size={12} />
  </button>
</span>

<style>
  .ct {
    display: inline-flex;
    align-items: center;
    gap: 4px;
    max-width: 100%;
  }
  .txt {
    min-width: 0;
    overflow-wrap: anywhere;
    user-select: all;
  }
  .ct button {
    flex: none;
    padding: 2px 4px;
  }
</style>
