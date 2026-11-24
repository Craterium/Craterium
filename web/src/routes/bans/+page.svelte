<script lang="ts">
  import { onMount } from 'svelte';
  import { get, post, del, message, type IPBan, type Server } from '#lib/api.ts';
  import { ago } from '#lib/format.ts';
  import Icon from '#lib/components/Icon.svelte';
  import Modal from '#lib/components/Modal.svelte';

  let bans = $state<IPBan[]>([]);
  let servers = $state<Server[]>([]);
  let proxyEnabled = $state(true);
  let loaded = $state(false);
  let error = $state('');

  let createOpen = $state(false);
  let form = $state({ cidr: '', server_id: '', reason: '', hours: 0 });
  let removing = $state<IPBan | null>(null);
  let removeOpen = $state(false);
  let busy = $state(false);
  let dialogError = $state('');

  const durations = [
    { hours: 0, label: 'Permanent' },
    { hours: 1, label: '1 hour' },
    { hours: 24, label: '1 day' },
    { hours: 24 * 7, label: '7 days' },
    { hours: 24 * 30, label: '30 days' },
  ];
  const serverName = (id: string) => (id ? (servers.find((s) => s.id === id)?.name ?? 'deleted server') : 'All servers');
  const expired = (b: IPBan) => !!b.expires_at && new Date(b.expires_at) < new Date();

  async function load() {
    try {
      const [b, s] = await Promise.all([get<{ bans: IPBan[]; proxy_enabled: boolean }>('/bans'), get<Server[]>('/servers')]);
      bans = b.bans;
      proxyEnabled = b.proxy_enabled;
      servers = s;
    } catch (e) {
      error = message(e);
    } finally {
      loaded = true;
    }
  }
  onMount(load);

  async function act(fn: () => Promise<void>) {
    busy = true;
    dialogError = '';
    try {
      await fn();
    } catch (e) {
      dialogError = message(e);
    } finally {
      busy = false;
    }
  }
</script>

<div class="page-head">
  <div>
    <h1>IP bans</h1>
    <p class="muted">Blocked at the built-in proxy before a connection reaches any server.</p>
  </div>
  <button class="btn btn--primary" onclick={() => ((form = { cidr: '', server_id: '', reason: '', hours: 0 }), (dialogError = ''), (createOpen = true))}>
    <Icon name="plus" /> Ban an IP
  </button>
</div>

{#if error}<p class="error"><Icon name="alert" size={24} /> {error}</p>{/if}
{#if loaded && !proxyEnabled}
  <p class="note"><Icon name="info" /> The built-in proxy is off, so these bans are not enforced. Turn it on with <code>[proxy] enabled = true</code> in the panel config.</p>
{/if}

<div class="card">
  {#if loaded && bans.length === 0}
    <div class="empty">
      <Icon name="ban" size={48} />
      <p><strong>No IP bans</strong></p>
      <p class="muted small">Ban a single address like 203.0.113.7 or a range like 203.0.113.0/24, for every server or just one.</p>
    </div>
  {:else}
    <div class="scroll">
      <table class="table">
        <thead><tr><th>Address</th><th>Where</th><th>Reason</th><th>Until</th><th>Added</th><th></th></tr></thead>
        <tbody>
          {#each bans as b (b.id)}
            <tr class:gone={expired(b)}>
              <td class="mono">{b.cidr ? b.cidr.replace(/\/(32|128)$/, '') : "a player's IP (hidden)"}</td>
              <td data-label="Where">{serverName(b.server_id)}</td>
              <td data-label="Reason" class="reason">{b.reason || '–'}</td>
              <td data-label="Until">
                {#if !b.expires_at}Permanent{:else if expired(b)}Expired{:else}{new Date(b.expires_at).toLocaleString()}{/if}
              </td>
              <td data-label="Added" class="muted">{ago(b.created_at)}</td>
              <td class="end">
                <button class="btn btn--ghost btn--sm" onclick={() => ((removing = b), (dialogError = ''), (removeOpen = true))} aria-label="Lift the ban on {b.cidr || 'this IP'}">
                  <Icon name="trash" />
                </button>
              </td>
            </tr>
          {/each}
        </tbody>
      </table>
    </div>
  {/if}
</div>

<Modal bind:open={createOpen} title="Ban an IP" icon="ban">
  <form
    id="ban-form"
    class="stack"
    onsubmit={(e) => (
      e.preventDefault(),
      act(async () => {
        await post('/bans', form);
        createOpen = false;
        await load();
      })
    )}
  >
    <label class="field">
      <span>IP address or range</span>
      <input bind:value={form.cidr} placeholder="203.0.113.7 or 203.0.113.0/24" spellcheck="false" autocomplete="off" required />
      <span class="hint">IPv4 ranges up to /8, IPv6 up to /16. Wider ranges would lock out large parts of the internet.</span>
    </label>
    <div class="grid2">
      <label class="field">
        <span>Where</span>
        <select bind:value={form.server_id}>
          <option value="">All servers</option>
          {#each servers as s (s.id)}<option value={s.id}>{s.name}</option>{/each}
        </select>
      </label>
      <label class="field">
        <span>How long</span>
        <select bind:value={form.hours}>
          {#each durations as d (d.hours)}<option value={d.hours}>{d.label}</option>{/each}
        </select>
      </label>
    </div>
    <label class="field">
      <span>Reason</span>
      <input bind:value={form.reason} maxlength="200" placeholder="Shown to the player when they connect" />
    </label>
  </form>
  {#if dialogError}<p class="error"><Icon name="alert" size={24} /> {dialogError}</p>{/if}
  {#snippet actions()}
    <button class="btn btn--ghost" onclick={() => (createOpen = false)}>Cancel</button>
    <button form="ban-form" class="btn btn--danger" disabled={busy}>Ban</button>
  {/snippet}
</Modal>

<Modal bind:open={removeOpen} title="Lift this ban?" icon="ban">
  <p>{removing?.cidr || "This player's IP"} can connect to {removing?.server_id ? serverName(removing.server_id) : 'every server'} again.</p>
  {#if dialogError}<p class="error"><Icon name="alert" size={24} /> {dialogError}</p>{/if}
  {#snippet actions()}
    <button class="btn btn--ghost" onclick={() => (removeOpen = false)}>Cancel</button>
    <button
      class="btn btn--primary"
      disabled={busy}
      onclick={() =>
        act(async () => {
          await del('/bans/' + removing!.id);
          removeOpen = false;
          await load();
        })}
    >
      Lift ban
    </button>
  {/snippet}
</Modal>

<style>
  .scroll {
    overflow-x: auto;
  }
  .mono {
    font-family: var(--crt-font-mono);
    font-size: var(--crt-type-code-size);
    white-space: nowrap;
  }
  .reason {
    max-width: 280px;
    overflow-wrap: break-word;
  }
  /* phones: one stacked block per ban instead of a squeezed table */
  @media (max-width: 640px) {
    .table thead {
      display: none;
    }
    .table tr {
      display: grid;
      grid-template-columns: minmax(0, 1fr) auto;
      gap: 4px var(--crt-space-3);
      padding: var(--crt-space-3) 0;
      border-bottom: 2px solid var(--crt-border);
    }
    .table td {
      display: block;
      grid-column: 1;
      padding: 0;
      border: 0;
      max-width: none;
    }
    .table td[data-label]::before {
      content: attr(data-label) ': ';
      color: var(--crt-text-3);
    }
    .table td.end {
      grid-column: 2;
      grid-row: 1;
    }
  }
  tr.gone td {
    color: var(--crt-text-3);
  }
  .end {
    text-align: right;
  }
  .grid2 {
    display: grid;
    gap: var(--crt-space-4);
    grid-template-columns: repeat(auto-fit, minmax(180px, 1fr));
  }
  .empty {
    display: grid;
    justify-items: center;
    gap: var(--crt-space-2);
    padding: var(--crt-space-6) var(--crt-space-4);
    text-align: center;
    color: var(--crt-text-2);
  }
  .empty p {
    margin: 0;
    max-width: 420px;
  }
  .note {
    display: flex;
    gap: 8px;
    align-items: center;
    padding: 8px 12px;
    border: 2px solid var(--crt-status-warning);
  }
</style>
