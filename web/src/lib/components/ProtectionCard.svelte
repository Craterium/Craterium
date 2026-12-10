<script lang="ts">
  // The Network page's bot protection card: "under attack" mode (state, why,
  // switch), refusals in the last hour, and the settings dialog for admins.
  import { get, post, message, ApiError } from '#lib/api.ts';
  import { ago } from '#lib/format.ts';
  import { session } from '#lib/session.svelte.ts';
  import { REASONS, refusedLogins, type ProtectionView } from '#lib/protection.ts';
  import Icon from './Icon.svelte';
  import Status from './Status.svelte';
  import Modal from './Modal.svelte';
  import ProtectionSettings from './ProtectionSettings.svelte';

  let { servers = [], tick = 0 }: { servers?: { id: string; name: string }[]; tick?: number } = $props();

  let view = $state<ProtectionView | null>(null);
  let off = $state(false); // the proxy is off
  let error = $state('');
  let busy = $state(false);
  let confirmOpen = $state(false);
  let settingsOpen = $state(false);

  async function load() {
    try {
      view = await get<ProtectionView>('/network/protection');
      error = '';
    } catch (e) {
      if (e instanceof ApiError && e.status === 409) off = true;
      else error = message(e);
    }
  }
  // reload with the page (tick changes every refresh)
  $effect(() => {
    void tick;
    load();
  });

  async function toggle(on: boolean) {
    busy = true;
    error = '';
    try {
      view = await post<ProtectionView>('/network/protection', { on });
      confirmOpen = false;
    } catch (e) {
      error = message(e);
    } finally {
      busy = false;
    }
  }

  const refused = $derived(view ? refusedLogins(view) : 0);
  const overrides = $derived(view ? Object.entries(view.config.servers ?? {}) : []);
  const nameOf = (id: string) => servers.find((s) => s.id === id)?.name ?? 'a deleted server';
</script>

{#if !off}
  <section class="card protection" class:attack={view?.state.on}>
    <div class="top">
      <h2><Icon name="shield" /> Bot protection</h2>
      <span class="spacer"></span>
      {#if view?.can_switch}
        {#if view.state.on}
          <button class="btn btn--secondary" disabled={busy} onclick={() => toggle(false)}><Icon name="unlock" /> Let everyone in</button>
        {:else}
          <button class="btn btn--danger" disabled={busy} onclick={() => (confirmOpen = true)}><Icon name="lock" /> Known players only</button>
        {/if}
      {/if}
      {#if session.isAdmin}
        <button class="btn btn--ghost" onclick={() => (settingsOpen = true)}><Icon name="settings" /> Settings</button>
      {/if}
    </div>

    {#if error}<p class="error" role="alert"><Icon name="alert" size={24} /> {error}</p>{/if}

    {#if view}
      <div class="state">
        {#if view.state.on}
          <Status state="error" label="Under attack: known players only" />
          <p class="small">
            {#if view.state.auto}
              Switched on automatically {ago(view.state.since)}: {view.state.reason} It switches off after {view.config.quiet_minutes} quiet minutes.
            {:else}
              Switched on {view.state.by ? `by ${view.state.by} ` : ''}{ago(view.state.since)}. It stays on until someone switches it off.
            {/if}
          </p>
          <p class="small muted">Players who joined before get in. Everyone else sees "This server only lets in known players right now. Try again later."</p>
        {:else}
          <Status state="running" label="Normal: everyone can join" />
          <p class="small muted">
            {#if view.config.auto}
              Switches to known players only at {view.threshold} suspicious logins within {view.window} seconds (now: {view.suspicious}).
            {:else}
              Automatic switching is off.
            {/if}
            {#if view.state.since && view.state.reason}Last change {ago(view.state.since)}: {view.state.reason}{/if}
          </p>
        {/if}
      </div>

      <div class="counts">
        <div class="stat">
          <span class="k">Logins, last hour</span>
          <span class="v num">{view.logins}</span>
        </div>
        <div class="stat">
          <span class="k">Refused, last hour</span>
          <span class="v num">{refused}</span>
        </div>
      </div>
      {#if refused > 0 || view.refused.pings > 0}
        <ul class="reasons small">
          {#each REASONS as r (r.id)}
            {#if view.refused[r.id] > 0}
              <li><span>{r.label}</span><span class="num-s">{view.refused[r.id]}</span></li>
            {/if}
          {/each}
        </ul>
      {/if}
      {#if overrides.length}
        <p class="small muted">
          Per server:
          {#each overrides as [id, o], i (id)}{i > 0 ? ', ' : ''}{nameOf(id)} ({o === 'always' ? 'known players only' : 'never limited'}){/each}.
        </p>
      {/if}
    {:else if !error}
      <p class="muted">Loading…</p>
    {/if}
  </section>
{/if}

<Modal bind:open={confirmOpen} title="Let only known players in?" icon="shield">
  <p>
    Every server then takes only players who joined through the proxy before{view?.config.allow_whitelisted ? ', or who are on its whitelist or ops list' : ''}.
    New players are turned away until you switch it off.
  </p>
  {#snippet actions()}
    <span class="spacer"></span>
    <button type="button" class="btn btn--ghost" onclick={() => (confirmOpen = false)}>Cancel</button>
    <button type="button" class="btn btn--danger" disabled={busy} onclick={() => toggle(true)}><Icon name="lock" /> Known players only</button>
  {/snippet}
</Modal>

<Modal bind:open={settingsOpen} title="Bot protection" icon="shield" wide>
  <ProtectionSettings {servers} formId="protection-form" onsaved={(v) => (view = v)} />
  {#snippet actions()}
    <span class="spacer"></span>
    <button type="button" class="btn btn--ghost" onclick={() => (settingsOpen = false)}>Close</button>
    <button form="protection-form" class="btn btn--primary"><Icon name="save" /> Save</button>
  {/snippet}
</Modal>

<style>
  .protection {
    margin-bottom: var(--crt-space-5);
  }
  .protection.attack {
    border-color: var(--crt-status-error);
  }
  .top {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: var(--crt-space-2);
  }
  .top h2 {
    display: flex;
    align-items: center;
    gap: var(--crt-space-2);
    margin: 0;
  }
  .state {
    display: grid;
    gap: 4px;
    justify-items: start;
  }
  .state p {
    margin: 0;
  }
  .counts {
    display: grid;
    grid-template-columns: repeat(auto-fit, minmax(150px, 1fr));
    gap: var(--crt-space-3);
  }
  .stat {
    display: grid;
    gap: 4px;
    padding: var(--crt-space-2) var(--crt-space-3);
    background: var(--crt-surface-2);
    border: 2px solid var(--crt-border);
    border-radius: var(--crt-radius-md);
  }
  .k {
    font-size: var(--crt-type-label-size);
    color: var(--crt-text-3);
    text-transform: uppercase;
    letter-spacing: 0.04em;
  }
  .num {
    font-family: var(--crt-font-mono);
    font-size: 24px;
    line-height: 28px;
  }
  .reasons {
    list-style: none;
    margin: 0;
    padding: 0;
    display: grid;
    gap: 2px;
  }
  .reasons li {
    display: flex;
    justify-content: space-between;
    gap: var(--crt-space-3);
  }
  .num-s {
    font-family: var(--crt-font-mono);
  }
</style>
