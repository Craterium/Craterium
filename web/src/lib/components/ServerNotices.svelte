<script lang="ts">
  // Short warnings about how open a server is (GET /servers/{id}/notices).
  // Each can be hidden for this server in this browser.
  import { get, post, message } from '#lib/api.ts';
  import { has } from '#lib/access.ts';
  import type { Server } from '#lib/api.ts';
  import Icon from '#lib/components/Icon.svelte';

  interface Notice {
    id: string;
    level: 'warning' | 'info';
    text: string;
    fix?: string;
  }

  let { server }: { server: Server } = $props();
  const KEY = 'crt.notices.hidden';

  let notices = $state<Notice[]>([]);
  let hidden = $state<string[]>(load());
  let busy = $state('');
  let error = $state('');

  function load(): string[] {
    try {
      return JSON.parse(localStorage.getItem(KEY) ?? '[]');
    } catch {
      return [];
    }
  }
  function hide(id: string) {
    hidden = [...hidden, `${server.id}:${id}`].slice(-500);
    try {
      localStorage.setItem(KEY, JSON.stringify(hidden));
    } catch {
      /* private mode: hidden for this visit only */
    }
  }

  async function refresh() {
    try {
      notices = await get<Notice[]>(`/servers/${server.id}/notices`);
    } catch {
      notices = []; // a warning is not worth an error box
    }
  }
  // again when the server is installed or comes back up (properties may have changed)
  // (a derived string, so a new server object from polling does not refetch)
  const key = $derived(`${server.id}|${server.install_state}|${server.state === 'running'}`);
  $effect(() => {
    void key;
    refresh();
  });

  async function fix(n: Notice) {
    busy = n.id;
    error = '';
    try {
      if (n.fix === 'whitelist.on') await post(`/servers/${server.id}/players`, { action: 'whitelist.toggle', enabled: true });
      await refresh();
    } catch (e) {
      error = message(e);
    } finally {
      busy = '';
    }
  }

  const shown = $derived(notices.filter((n) => !hidden.includes(`${server.id}:${n.id}`)));
</script>

{#each shown as n (n.id)}
  <p class="notice" role="status">
    <Icon name="shield" />
    <span class="grow">{n.text}</span>
    {#if n.fix === 'whitelist.on' && has(server, 'players')}
      <button class="btn btn--secondary btn--sm" disabled={busy === n.id} onclick={() => fix(n)}>Turn on whitelist</button>
    {/if}
    <button class="btn btn--ghost btn--sm" title="Hide for this server" aria-label="Hide this warning" onclick={() => hide(n.id)}><Icon name="close" /></button>
  </p>
{/each}
{#if error}<p class="error"><Icon name="alert" size={24} /> {error}</p>{/if}

<style>
  .notice {
    display: flex;
    align-items: center;
    gap: var(--crt-space-3);
    margin: 0 0 var(--crt-space-2);
    padding: 6px 8px 6px 12px;
    border: var(--crt-border-width) solid var(--crt-status-warning);
    border-radius: var(--crt-radius-md);
    background: var(--crt-surface-1);
    font-size: var(--crt-type-small-size);
    line-height: var(--crt-type-small-line);
  }
  .grow {
    flex: 1;
  }
</style>
