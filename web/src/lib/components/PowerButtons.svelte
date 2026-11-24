<script lang="ts">
  import { post, message, type Server } from '#lib/api.ts';
  import { session } from '#lib/session.svelte.ts';
  import { isUp } from '#lib/servers.ts';
  import Icon from './Icon.svelte';

  let {
    server,
    compact = false,
    onchange,
    onerror,
  }: { server: Server; compact?: boolean; onchange?: (s: Server) => void; onerror?: (msg: string) => void } = $props();

  let busy = $state(false);
  const canPower = $derived(session.me?.user.role === 'admin' || session.me?.user.role === 'operator');
  const up = $derived(isUp(server.state));
  const ready = $derived(server.install_state === 'installed');

  async function act(action: string) {
    busy = true;
    try {
      onchange?.(await post<Server>(`/servers/${server.id}/power`, { action }));
    } catch (e) {
      onerror?.(message(e));
    } finally {
      busy = false;
    }
  }
</script>

{#if canPower && server.install_state === 'installed' && server.state !== 'installing'}
  <div class="power" class:compact>
    {#if !up}
      <button class="btn btn--primary" class:btn--sm={compact} disabled={busy || !ready} onclick={() => act('start')}>
        <Icon name="play" /> {compact ? '' : 'Start'}
      </button>
    {:else}
      <button class="btn btn--secondary" class:btn--sm={compact} disabled={busy || server.state === 'stopping'} onclick={() => act('restart')} title="Restart">
        <Icon name="restart" /> {compact ? '' : 'Restart'}
      </button>
      {#if server.state === 'stopping'}
        <button class="btn btn--danger" class:btn--sm={compact} disabled={busy} onclick={() => act('kill')} title="Kill">
          <Icon name="close" /> {compact ? '' : 'Kill'}
        </button>
      {:else}
        <button class="btn btn--danger" class:btn--sm={compact} disabled={busy} onclick={() => act('stop')} title="Stop">
          <Icon name="stop" /> {compact ? '' : 'Stop'}
        </button>
      {/if}
    {/if}
  </div>
{/if}

<style>
  .power {
    display: flex;
    gap: var(--crt-space-2);
  }
  .compact :global(.btn) {
    padding-inline: 8px;
  }
</style>
