<script lang="ts">
  import { post, message, type Server } from '#lib/api.ts';
  import { has } from '#lib/access.ts';
  import { isUp } from '#lib/servers.ts';
  import { WARN_CHOICES, canWarn, clockLeft, confirmLabel, defaultWarn, leftNow, loadWarn, saveWarn, warnLabel } from '#lib/countdown.ts';
  import Icon from './Icon.svelte';
  import Modal from './Modal.svelte';

  let {
    server,
    compact = false,
    onchange,
    onerror,
    onnotice,
  }: {
    server: Server;
    compact?: boolean;
    onchange?: (s: Server) => void;
    onerror?: (msg: string) => void;
    /** a power answer that did something else than asked (nobody was online) */
    onnotice?: (msg: string) => void;
  } = $props();

  let busy = $state(false);
  const canPower = $derived(has(server, 'power'));
  const up = $derived(isUp(server.state));
  const ready = $derived(server.install_state === 'installed');

  // Restart and Stop on a running server ask how long to warn players first
  let ask = $state<'restart' | 'stop' | null>(null);
  let askOpen = $state(false);
  let warn = $state(0);
  const counting = $derived(server.countdown ?? null);
  // when the server (and its countdown) was read: the time left counts from there
  let readAt = Date.now();
  $effect(() => {
    void counting;
    readAt = Date.now();
  });
  let leftAtOpen = $state(0);

  function press(action: 'restart' | 'stop') {
    if (!canWarn(server)) {
      act(action, 0);
      return;
    }
    warn = counting ? 0 : defaultWarn(server.players, loadWarn());
    leftAtOpen = counting ? leftNow(counting, readAt, Date.now()) : 0;
    ask = action;
    askOpen = true;
  }

  function choose(n: number) {
    warn = n;
    saveWarn(n);
  }

  async function confirm(e: SubmitEvent) {
    e.preventDefault();
    const action = ask;
    askOpen = false;
    if (action) await act(action, counting ? 0 : warn);
  }

  async function act(action: string, warnSeconds: number) {
    busy = true;
    try {
      const s = await post<Server>(`/servers/${server.id}/power`, warnSeconds > 0 ? { action, warn_seconds: warnSeconds } : { action });
      onchange?.(s);
      if (s.notice) onnotice?.(s.notice);
    } catch (e) {
      onerror?.(message(e));
    } finally {
      busy = false;
    }
  }

  const players = $derived(server.players);
</script>

{#if canPower && server.install_state === 'installed' && server.state !== 'installing'}
  <div class="power" class:compact>
    {#if !up}
      <button class="btn btn--primary" class:btn--sm={compact} disabled={busy || !ready} onclick={() => act('start', 0)}>
        <Icon name="play" /> {compact ? '' : 'Start'}
      </button>
    {:else}
      <button class="btn btn--secondary" class:btn--sm={compact} disabled={busy || server.state === 'stopping'} onclick={() => press('restart')} title="Restart">
        <Icon name="restart" /> {compact ? '' : 'Restart'}
      </button>
      {#if server.state === 'stopping'}
        <button class="btn btn--danger" class:btn--sm={compact} disabled={busy} onclick={() => act('kill', 0)} title="Kill">
          <Icon name="close" /> {compact ? '' : 'Kill'}
        </button>
      {:else}
        <button class="btn btn--danger" class:btn--sm={compact} disabled={busy} onclick={() => press('stop')} title="Stop">
          <Icon name="stop" /> {compact ? '' : 'Stop'}
        </button>
      {/if}
    {/if}
  </div>
{/if}

<Modal bind:open={askOpen} title={`${ask === 'stop' ? 'Stop' : 'Restart'} ${server.name}`} icon={ask === 'stop' ? 'stop' : 'restart'}>
  <form id="power-{server.id}" class="stack" onsubmit={confirm}>
    {#if counting}
      <p class="note">
        <Icon name="clock" />
        <span>
          A {counting.action} is counting down ({clockLeft(leftAtOpen)} left).
          {ask === 'stop' ? 'This stops' : 'This restarts'} the server now instead.
        </span>
      </p>
    {:else}
      <fieldset class="stack tight">
        <legend class="label">Warn players first</legend>
        <div class="seg" role="radiogroup" aria-label="Warn players first">
          {#each WARN_CHOICES as n (n)}
            <button type="button" class:on={warn === n} role="radio" aria-checked={warn === n} onclick={() => choose(n)}>{warnLabel(n)}</button>
          {/each}
        </div>
        <span class="hint">
          {#if players === 0}
            Nobody is online, so it happens now.
          {:else if warn === 0}
            Players are disconnected without a warning.
          {:else}
            {players > 0 ? `${players} ${players === 1 ? 'player is' : 'players are'} online. ` : ''}They see a message in chat, and the last
            10 seconds above the hotbar. If everyone leaves, it happens early.
          {/if}
        </span>
      </fieldset>
    {/if}
  </form>
  {#snippet actions()}
    <button type="button" class="btn btn--ghost" onclick={() => (askOpen = false)}>Cancel</button>
    <button form="power-{server.id}" class={ask === 'stop' ? 'btn btn--danger' : 'btn btn--primary'} disabled={busy}>
      <Icon name={ask === 'stop' ? 'stop' : 'restart'} />
      {confirmLabel(ask ?? 'restart', counting ? 0 : warn)}
    </button>
  {/snippet}
</Modal>

<style>
  .power {
    display: flex;
    gap: var(--crt-space-2);
  }
  .compact :global(.btn) {
    padding-inline: 8px;
  }
  fieldset {
    border: 0;
    margin: 0;
    padding: 0;
    min-width: 0;
  }
  .tight {
    gap: var(--crt-space-2);
  }
  .seg {
    justify-self: start;
  }
</style>
