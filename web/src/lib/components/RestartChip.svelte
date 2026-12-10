<script lang="ts">
  // The server header's note on an automatic restart after a crash: the
  // countdown with Cancel, or that the panel gave up (internal/crashwatch).
  import { post, message, type Server } from '#lib/api.ts';
  import { has } from '#lib/access.ts';
  import { clock, restartLabel } from '#lib/crash.ts';
  import Icon from './Icon.svelte';

  let { server, onchange, onerror }: { server: Server; onchange?: (s: Server) => void; onerror?: (msg: string) => void } = $props();

  const r = $derived(server.auto_restart);
  let now = $state(Date.now());
  $effect(() => {
    if (r?.state !== 'scheduled') return;
    now = Date.now();
    const t = setInterval(() => (now = Date.now()), 1000);
    return () => clearInterval(t);
  });
  let busy = $state(false);

  async function cancel() {
    busy = true;
    try {
      // Stop on a crashed server cancels its pending restart
      onchange?.(await post<Server>(`/servers/${server.id}/power`, { action: 'stop' }));
    } catch (e) {
      onerror?.(message(e));
    } finally {
      busy = false;
    }
  }
</script>

{#if r}
  <span class="chip" class:bad={r.state === 'gave_up'} role="status" title={r.reason ?? ''}>
    <Icon name={r.state === 'gave_up' ? 'alert' : 'restart'} size={12} />
    <span>{restartLabel(r, now)}{r.state === 'gave_up' ? ` at ${clock(r.at)}` : ''}</span>
    {#if r.state !== 'gave_up' && has(server, 'power')}
      <button type="button" class="link" onclick={cancel} disabled={busy}>Cancel</button>
    {/if}
  </span>
{/if}

<style>
  .chip {
    display: inline-flex;
    align-items: center;
    gap: 6px;
    padding: 0 8px;
    border: 2px solid var(--crt-status-warning);
    border-radius: var(--crt-radius-sm);
    font-size: var(--crt-type-label-size);
    line-height: var(--crt-type-label-line);
    color: var(--crt-text);
    white-space: nowrap;
  }
  .chip :global(.icon) {
    color: var(--crt-status-warning);
  }
  .chip.bad {
    border-color: var(--crt-status-error);
  }
  .chip.bad :global(.icon) {
    color: var(--crt-status-error);
  }
  .link {
    background: none;
    border: 0;
    padding: 0;
    font: inherit;
    color: var(--crt-accent);
    text-decoration: underline;
    cursor: pointer;
  }
  .link:disabled {
    opacity: 0.6;
    cursor: default;
  }
</style>
