<script lang="ts">
  // One player across the servers the user can see (GET /players/profile).
  // Changes go through the players tab's API, one server at a time.
  import { page } from '$app/state';
  import { get, message } from '#lib/api.ts';
  import { session } from '#lib/session.svelte.ts';
  import { ago } from '#lib/format.ts';
  import { routeState } from '#lib/network.ts';
  import { changePlayers, durations, expiresAt, levelNames, type PlayerChange } from '#lib/players.ts';
  import { actionsFor, duration, profileAPI, sessionLength, type PlayerProfile, type ProfileServer } from '#lib/profile.ts';
  import Icon from '#lib/components/Icon.svelte';
  import Status from '#lib/components/Status.svelte';
  import Modal from '#lib/components/Modal.svelte';
  import PlayerHead from '#lib/components/PlayerHead.svelte';
  import PlayerSearch from '#lib/components/PlayerSearch.svelte';
  import CopyText from '#lib/components/CopyText.svelte';

  const query = $derived(page.params.player ?? '');
  let p = $state<PlayerProfile | null>(null);
  let error = $state('');
  let loading = $state(false);
  let busy = $state(''); // server id of a running change
  let done = $state<{ server: string; text: string } | null>(null);
  let actError = $state<{ server: string; text: string } | null>(null);

  async function load() {
    loading = true;
    try {
      p = await get<PlayerProfile>(profileAPI(query));
      error = '';
    } catch (e) {
      error = message(e);
      p = null;
    } finally {
      loading = false;
    }
  }
  $effect(() => {
    void query;
    p = null;
    done = actError = null;
    load();
  });

  async function apply(s: ProfileServer, c: PlayerChange): Promise<boolean> {
    busy = s.server_id;
    done = actError = null;
    try {
      const r = await changePlayers(s.server_id, c);
      const text = r.result.reply || (r.result.via === 'file' ? 'Saved. The server reads it on its next start.' : 'Sent to the console.');
      done = { server: s.server_id, text };
      await load();
      return true;
    } catch (e) {
      actError = { server: s.server_id, text: message(e) };
      return false;
    } finally {
      busy = '';
    }
  }

  // ban and kick dialogs
  let banFor = $state<ProfileServer | null>(null);
  let banOpen = $state(false);
  let banReason = $state('');
  let banDur = $state<number | 'custom'>(0);
  let banCustom = $state('');
  let kickFor = $state<ProfileServer | null>(null);
  let kickOpen = $state(false);
  let kickReason = $state('');

  function openBan(s: ProfileServer) {
    banFor = s;
    banReason = '';
    banDur = 0;
    banCustom = '';
    banOpen = true;
  }
  async function submitBan(e: SubmitEvent) {
    e.preventDefault();
    if (!banFor || (banDur === 'custom' && !banCustom)) return;
    if (await apply(banFor, { action: 'ban.add', name: banFor.name, reason: banReason, expires_at: expiresAt(banDur, banCustom) })) banOpen = false;
  }
  async function submitKick(e: SubmitEvent) {
    e.preventDefault();
    if (kickFor && (await apply(kickFor, { action: 'kick', name: kickFor.name, reason: kickReason }))) kickOpen = false;
  }

  function when(iso: string | null | undefined) {
    return iso ? new Date(iso).toLocaleString() : '';
  }
  function banEnd(iso: string | null) {
    if (!iso) return 'permanent';
    return new Date(iso).getTime() < Date.now() ? 'expired' : `ends ${ago(iso)}`;
  }
  const otherNames = $derived(p ? p.names.filter((n) => n.toLowerCase() !== p!.name.toLowerCase()) : []);
  const privacyHref = $derived(p ? '/privacy?player=' + encodeURIComponent(p.found && p.name ? p.name : p.query) : '/privacy');
</script>

<div class="page-head">
  <div>
    <a class="small back" href="/players"><Icon name="arrow-left" size={12} /> Players</a>
  </div>
  <div class="search"><PlayerSearch compact /></div>
</div>

{#if error}
  <p class="error" role="alert"><Icon name="alert" size={24} /> {error}</p>
{:else if !p}
  <p class="muted">{loading ? 'Reading the servers…' : ''}</p>
{:else}
  <section class="card who">
    <div class="ident">
      <PlayerHead uuid={p.uuid} name={p.name} skins={p.skins} size={48} />
      <div class="names">
        <h1 class="mono">{p.name || p.query}</h1>
        <div class="row tags">
          <span class="chip">{p.edition === 'bedrock' ? 'Bedrock' : 'Java'}</span>
          {#if p.online.length}
            <Status state="running" label="Online" />
          {:else if p.proxy_online && p.found}
            <Status state="stopped" label="Offline" />
          {/if}
        </div>
      </div>
      <div class="acts">
        <button class="btn btn--ghost btn--sm" onclick={load} disabled={loading} title="Read again"><Icon name="refresh" /> <span class="hide-sm">Refresh</span></button>
        {#if session.isAdmin}
          <a class="btn btn--secondary btn--sm" href={privacyHref}><Icon name="shield" /> Export or erase this player's data</a>
        {/if}
      </div>
    </div>
    {#if p.uuid}
      <p class="small uuid">UUID <CopyText text={p.uuid} /></p>
    {/if}
    {#if otherNames.length}
      <p class="small muted">Also known as {otherNames.join(', ')}.</p>
    {/if}
    {#if p.online.length}
      <ul class="online small">
        {#each p.online as o (o.server_id)}
          <li><Icon name="signal" size={12} /> On <a href="/servers/{o.server_id}#players">{o.server_name}</a> since {ago(o.since)}</li>
        {/each}
      </ul>
    {:else if !p.proxy_online}
      <p class="small muted">The built-in proxy is off, so the panel does not know who is online.</p>
    {/if}
    {#if p.from_mojang}
      <p class="small muted">
        No server you can see knows this name; the UUID comes from Mojang.{#if p.servers.length} The servers below know this account under another name.{/if}
      </p>
    {/if}
  </section>

  {#each p.unreadable as u (u.server_id)}
    <p class="note"><Icon name="alert" size={24} /> <span>Could not read <a href="/servers/{u.server_id}">{u.server_name}</a>: {u.error}</span></p>
  {/each}

  {#if !p.found}
    <div class="empty">
      <Icon name="player" size={48} />
      <p><strong>No server you can see knows {p.query}</strong></p>
      <p class="small">
        {#if p.unreadable.length}Some servers could not be read; try again when their nodes are online.{:else}They are on no whitelist, operator or ban list, not in a name cache, and the panel's proxy never saw them join.{/if}
      </p>
      {#if p.mojang_error}<p class="small">Mojang: {p.mojang_error}</p>{/if}
    </div>
  {:else}
    <h2 class="section"><Icon name="server" /> Servers</h2>
    <ul class="servers">
      {#each p.servers as s (s.server_id)}
        {@const st = routeState(s.state, false)}
        {@const can = actionsFor(s)}
        <li class="card srv">
          <header class="row">
            <a class="sname" href="/servers/{s.server_id}#players">{s.server_name}</a>
            <span class="spacer"></span>
            <Status state={st.status} label={st.label} />
          </header>
          {#if s.name && p && s.name.toLowerCase() !== p.name.toLowerCase()}
            <p class="small muted">Known here as <span class="mono">{s.name}</span>.</p>
          {/if}
          <dl class="facts small">
            {#if s.online_since}
              <dt>Online</dt>
              <dd>since {ago(s.online_since)}</dd>
            {/if}
            {#if s.supported && !s.error}
              <dt>Whitelist</dt>
              <dd>{s.whitelisted ? 'On the whitelist' : 'Not on it'}</dd>
              <dt>Operator</dt>
              <dd>{#if s.op}<span title={levelNames[s.op.level]}>Level {s.op.level}</span>{#if s.op.bypasses_player_limit}, joins when full{/if}{:else}No{/if}</dd>
              <dt>Ban</dt>
              <dd>
                {#if s.ban}
                  <strong class="banned">Banned</strong>, {banEnd(s.ban.expires)}{s.ban.lifted_by_panel ? ' (the panel lifts it)' : ''}.
                  {s.ban.reason || 'No reason'}{s.ban.source ? ` · by ${s.ban.source}` : ''}{s.ban.created ? ` · ${ago(s.ban.created)}` : ''}
                {:else}Not banned{/if}
              </dd>
            {:else if s.kind === 'proxy'}
              <dt>Lists</dt>
              <dd>Velocity has none; see the servers behind it.</dd>
            {/if}
            <dt>Seen</dt>
            <dd>
              {#if s.first_seen}
                first {ago(s.first_seen)}, last {ago(s.last_seen)}
              {:else if s.in_name_cache}
                in the server's name cache, no joins through the panel's proxy
              {:else}
                no joins through the panel's proxy
              {/if}
            </dd>
            {#if s.sessions}
              <dt>Played</dt>
              <dd>{duration(s.played_seconds)} in {s.sessions} {s.sessions === 1 ? 'session' : 'sessions'}</dd>
            {/if}
          </dl>
          {#if s.error}<p class="small error-text"><Icon name="alert" size={12} /> {s.error}</p>{/if}
          {#if s.can_manage}
            <div class="row acts">
              {#if can.whitelist}
                {#if s.whitelisted}
                  <button class="btn btn--ghost btn--sm" disabled={!!busy} onclick={() => apply(s, { action: 'whitelist.remove', name: s.name })}><Icon name="player-remove" /> Remove from whitelist</button>
                {:else}
                  <button class="btn btn--ghost btn--sm" disabled={!!busy} onclick={() => apply(s, { action: 'whitelist.add', name: s.name })}><Icon name="whitelist" /> Whitelist</button>
                {/if}
              {/if}
              {#if can.op}
                {#if s.op}
                  <button class="btn btn--ghost btn--sm" disabled={!!busy} onclick={() => apply(s, { action: 'op.remove', name: s.name })}><Icon name="player-remove" /> Remove operator</button>
                {:else}
                  <button class="btn btn--ghost btn--sm" disabled={!!busy} onclick={() => apply(s, { action: 'op.add', name: s.name })}><Icon name="crown" /> Make operator</button>
                {/if}
              {/if}
              {#if can.ban}
                {#if s.ban}
                  <button class="btn btn--ghost btn--sm" disabled={!!busy} onclick={() => apply(s, { action: 'ban.remove', name: s.name })}><Icon name="unlock" /> Pardon</button>
                {:else}
                  <button class="btn btn--ghost btn--sm" disabled={!!busy} onclick={() => openBan(s)}><Icon name="ban" /> Ban</button>
                {/if}
              {/if}
              {#if can.kick}
                <button class="btn btn--ghost btn--sm" disabled={!!busy} onclick={() => ((kickFor = s), (kickReason = ''), (kickOpen = true))}><Icon name="logout" /> Kick</button>
              {/if}
              {#if can.why}<span class="small muted">{can.why}</span>{/if}
            </div>
          {/if}
          {#if busy === s.server_id}<p class="small muted" role="status">Working…</p>{/if}
          {#if done?.server === s.server_id}<p class="small ok" role="status"><Icon name="check" size={12} /> {done.text}</p>{/if}
          {#if actError?.server === s.server_id}<p class="small error-text" role="alert"><Icon name="alert" size={12} /> {actError.text}</p>{/if}
        </li>
      {/each}
    </ul>

    <section class="card">
      <h2><Icon name="clock" /> Sessions</h2>
      {#if p.sessions.length === 0}
        <p class="small muted">No sessions recorded.</p>
      {:else}
        <div class="scroll">
          <table class="table">
            <thead><tr><th>Server</th><th>Joined</th><th>Length</th></tr></thead>
            <tbody>
              {#each p.sessions as x, i (i)}
                <tr>
                  <td><a href="/servers/{x.server_id}">{x.server_name}</a></td>
                  <td title={when(x.start)}>{when(x.start)}</td>
                  <td class="nowrap">{sessionLength(x.start, x.end)}</td>
                </tr>
              {/each}
            </tbody>
          </table>
        </div>
      {/if}
      <p class="small muted">Joins through the panel's built-in proxy only, kept as long as the privacy settings say. A session counts once the player stayed 20 seconds.</p>
    </section>
  {/if}

  <section class="card">
    <h2><Icon name="network" /> Addresses</h2>
    <p class="small muted">
      The panel keeps no player IP addresses, so it cannot show this player's addresses or tell which IP bans hit them. IP bans hold only what an admin
      entered.
      {#if session.isAdmin}See <a href="/bans">IP bans</a> for the proxy's bans and each server's Players tab for its own.{/if}
    </p>
  </section>
{/if}

<Modal bind:open={banOpen} title="Ban {banFor?.name ?? ''} on {banFor?.server_name ?? ''}" icon="ban">
  <form id="pban-form" class="stack" onsubmit={submitBan}>
    <label class="field">
      <span>Reason (optional)</span>
      <input bind:value={banReason} maxlength="256" placeholder="Griefing" />
      <span class="hint">Shown to the player when they try to join.</span>
    </label>
    <label class="field">
      <span>Duration</span>
      <select bind:value={banDur}>
        {#each durations as d (d.hours)}<option value={d.hours}>{d.label}</option>{/each}
        <option value="custom">Until…</option>
      </select>
    </label>
    {#if banDur === 'custom'}
      <label class="field">
        <span>Ends</span>
        <input type="datetime-local" bind:value={banCustom} />
      </label>
    {/if}
  </form>
  {#if actError && banFor && actError.server === banFor.server_id}<p class="error"><Icon name="alert" size={24} /> {actError.text}</p>{/if}
  {#snippet actions()}
    <button class="btn btn--ghost" onclick={() => (banOpen = false)}>Cancel</button>
    <button form="pban-form" class="btn btn--danger" disabled={!!busy || (banDur === 'custom' && !banCustom)}><Icon name="ban" /> Ban</button>
  {/snippet}
</Modal>

<Modal bind:open={kickOpen} title="Kick {kickFor?.name ?? ''}" icon="logout">
  <form id="pkick-form" onsubmit={submitKick}>
    <label class="field">
      <span>Reason (optional)</span>
      <input bind:value={kickReason} maxlength="256" placeholder="Server restart in 5 minutes" />
    </label>
  </form>
  <p class="small muted">They can join again right away. Ban them to keep them out.</p>
  {#snippet actions()}
    <button class="btn btn--ghost" onclick={() => (kickOpen = false)}>Cancel</button>
    <button form="pkick-form" class="btn btn--danger" disabled={!!busy}><Icon name="logout" /> Kick</button>
  {/snippet}
</Modal>

<style>
  .page-head {
    align-items: center;
  }
  .back {
    display: inline-flex;
    gap: 6px;
    align-items: center;
  }
  .search {
    flex: 1;
    min-width: 240px;
    max-width: 480px;
  }
  h1,
  h2 {
    margin: 0;
  }
  h2 {
    display: flex;
    align-items: center;
    gap: 8px;
  }
  .section {
    margin: var(--crt-space-6) 0 var(--crt-space-3);
  }
  .mono {
    font-family: var(--crt-font-mono);
  }
  .who {
    margin-bottom: var(--crt-space-4);
  }
  .card + .card {
    margin-top: var(--crt-space-4);
  }
  .note {
    margin: 0 0 var(--crt-space-3);
  }
  .who p {
    margin: 0;
  }
  .ident {
    display: flex;
    gap: var(--crt-space-4);
    align-items: center;
    flex-wrap: wrap;
  }
  .names {
    display: grid;
    gap: 6px;
    flex: 1;
    min-width: 0;
  }
  .names h1 {
    overflow-wrap: anywhere;
  }
  .tags {
    gap: var(--crt-space-3);
  }
  .chip {
    display: inline-flex;
    align-items: center;
    padding: 0 8px;
    border: 2px solid var(--crt-border-strong);
    font-size: var(--crt-type-label-size);
    color: var(--crt-text-2);
  }
  .ident > .acts {
    display: flex;
    gap: var(--crt-space-2);
    flex-wrap: wrap;
  }
  .uuid {
    color: var(--crt-text-2);
    overflow-wrap: anywhere;
  }
  .online {
    list-style: none;
    margin: 0;
    padding: 0;
    display: grid;
    gap: 4px;
  }
  .servers {
    list-style: none;
    margin: 0 0 var(--crt-space-6);
    padding: 0;
    display: grid;
    grid-template-columns: repeat(auto-fill, minmax(320px, 1fr));
    gap: var(--crt-space-4);
  }
  /* grid items: no stacking margin between cards */
  .servers > li.card {
    margin: 0;
  }
  .srv p {
    margin: 0;
  }
  .sname {
    font-weight: 600;
    overflow-wrap: anywhere;
  }
  .facts {
    display: grid;
    grid-template-columns: max-content 1fr;
    gap: 4px var(--crt-space-3);
    margin: 0;
  }
  .facts dt {
    color: var(--crt-text-3);
  }
  .facts dd {
    margin: 0;
    min-width: 0;
    overflow-wrap: anywhere;
  }
  .banned {
    color: var(--crt-status-error);
  }
  .srv .acts {
    gap: 4px;
    padding-top: var(--crt-space-3);
    border-top: 2px solid var(--crt-border);
  }
  .ok {
    color: var(--crt-text);
    overflow-wrap: anywhere;
  }
  .error-text {
    color: var(--crt-status-error);
    overflow-wrap: anywhere;
  }
  .nowrap {
    white-space: nowrap;
  }
  .scroll {
    overflow-x: auto;
  }
  .note a {
    color: inherit;
  }
  @media (max-width: 640px) {
    .servers {
      grid-template-columns: 1fr;
    }
    .hide-sm {
      display: none;
    }
  }
</style>
