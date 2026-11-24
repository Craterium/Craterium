<script lang="ts">
  // Native <dialog>: focus trap, Escape and top layer for free.
  import type { Snippet } from 'svelte';
  import Icon from './Icon.svelte';

  let {
    open = $bindable(false),
    title,
    icon,
    wide = false,
    onclose,
    children,
    actions,
  }: {
    open?: boolean;
    title: string;
    icon?: string;
    wide?: boolean;
    onclose?: () => void;
    children: Snippet;
    actions?: Snippet;
  } = $props();

  let dialog = $state<HTMLDialogElement>();

  $effect(() => {
    if (!dialog) return;
    if (open && !dialog.open) dialog.showModal();
    if (!open && dialog.open) dialog.close();
  });

  function closed() {
    open = false;
    onclose?.();
  }
</script>

<dialog bind:this={dialog} class:wide onclose={closed} aria-labelledby="modal-title">
  {#if open}
    <header>
      {#if icon}<Icon name={icon} size={24} duotone />{/if}
      <h2 id="modal-title">{title}</h2>
      <button type="button" class="btn btn--ghost close" onclick={() => (open = false)} aria-label="Close">
        <Icon name="close" size={24} />
      </button>
    </header>
    <div class="body">
      {@render children()}
    </div>
    {#if actions}
      <footer>{@render actions()}</footer>
    {/if}
  {/if}
</dialog>

<style>
  dialog {
    width: min(520px, calc(100vw - 32px));
    max-height: calc(100vh - 48px);
    padding: 0;
    border: 2px solid var(--crt-border-strong);
    border-radius: var(--crt-radius-lg);
    background: var(--crt-surface-1);
    color: var(--crt-text);
    box-shadow: 8px 8px 0 0 rgba(0, 0, 0, 0.6);
    overflow: hidden;
  }
  dialog[open] {
    display: flex;
    flex-direction: column;
  }
  dialog.wide {
    width: min(760px, calc(100vw - 32px));
  }
  dialog::backdrop {
    background: rgba(8, 10, 9, 0.72);
  }
  header {
    display: flex;
    align-items: center;
    gap: var(--crt-space-3);
    padding: var(--crt-space-4) var(--crt-space-4) var(--crt-space-4) var(--crt-space-5);
    background: var(--crt-surface-2);
    border-bottom: 2px solid var(--crt-border);
  }
  header h2 {
    flex: 1;
    font-size: var(--crt-type-h3-size);
    line-height: var(--crt-type-h3-line);
  }
  .close {
    min-height: 40px;
    padding: 4px 8px;
  }
  .body {
    display: grid;
    gap: var(--crt-space-4);
    padding: var(--crt-space-5);
    overflow-y: auto;
    min-width: 0;
  }
  .body > :global(*) {
    min-width: 0;
  }
  footer {
    display: flex;
    gap: var(--crt-space-3);
    justify-content: flex-end;
    flex-wrap: wrap;
    padding: var(--crt-space-4) var(--crt-space-5);
    border-top: 2px solid var(--crt-border);
    background: var(--crt-surface-2);
  }
</style>
