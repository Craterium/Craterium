<script lang="ts">
  // The server header's note on a restart or stop that warns players first
  // (internal/countdown): the time left, who started it, and Cancel.
  import { del, message, type Server } from '#lib/api.ts';
  import { has } from '#lib/access.ts';
  import { countdownLabel, leftNow } from '#lib/countdown.ts';
  import Icon from './Icon.svelte';

  let { server, onchange, onerror }: { server: Server; onchange?: (s: Server) => void; onerror?: (msg: string) => void } = $props();

  const c = $derived(server.countdown ?? null);
  // the browser counts down from when it read the server, so its own clock does not matter
  let readAt = $state(Date.now());
  let now = $state(Date.now());
  $effect(() => {
    if (!c) return;
    void c.left;
    readAt = Date.now();
    now = readAt;
    const t = setInterval(() => (now = Date.now()), 1000);
    return () => clearInterval(t);
  });
  const left = $derived(c ? leftNow(c, readAt, now) : 0);
  let busy = $state(false);

  async function cancel() {
    busy = true;
    try {
      onchange?.(await del<Server>(`/servers/${server.id}/countdown`));
    } catch (e) {
      onerror?.(message(e));
    } finally {
      busy = false;
    }
  }
</script>

{#if c}
  <span class="chip" role="status" title={c.by ? `Started by ${c.by}` : ''}>
    <Icon name={c.action === 'stop' ? 'stop' : 'restart'} size={12} />
    <span class="time">{countdownLabel(c, left)}</span>
    {#if has(server, 'power')}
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
  .time {
    font-variant-numeric: tabular-nums;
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
