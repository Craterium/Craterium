<script lang="ts">
  import { onMount, untrack } from 'svelte';
  import { get, message, type ServerState } from '#lib/api.ts';
  import { session } from '#lib/session.svelte.ts';
  import { has, type Right } from '#lib/access.ts';
  import { ago } from '#lib/format.ts';
  import {
    changePlayers,
    setPlayerSkins,
    validName,
    durations,
    expiresAt,
    levelNames,
    type OnlineList,
    type PlayersOverview,
    type PlayerChange,
    type PlayerResult,
  } from '#lib/players.ts';
  import Icon from '#lib/components/Icon.svelte';
  import Status from '#lib/components/Status.svelte';
  import Modal from '#lib/components/Modal.svelte';
  import PlayerHead from '#lib/components/PlayerHead.svelte';
  import PlayerSearch from '#lib/components/PlayerSearch.svelte';
  import { profileHref } from '#lib/profile.ts';

  let {
    serverID,
    serverState,
    kind,
    rights = [],
    bedrock = false,
  }: { serverID: string; serverState: ServerState; kind: string; rights?: readonly Right[]; /** Bedrock players (Floodgate) are on */ bedrock?: boolean } = $props();
  // Floodgate's names: a punctuation prefix (default ".") and the gamertag, spaces as _
  const bedrockName = (s: string) => /^[!-/:-@[-^`{-~]{1,3}[A-Za-z0-9_]{1,16}$/.test(s);

  let ov = $state<PlayersOverview | null>(null);
  let online = $state<OnlineList | null>(null);
  let error = $state('');
  let busy = $state(false);
  let done = $state<{ text: string; via: PlayerResult['via'] } | null>(null);
  type Section = 'whitelist' | 'ops' | 'bans' | 'ips';
  let section = $state<Section>('whitelist');

  const canChange = $derived(has(rights, 'players') && !!ov?.supported && ov.apply !== '');
  const running = $derived(ov?.apply === 'console');
  const files = $derived(ov?.apply === 'file');

  async function loadOverview() {
    try {
      ov = await get<PlayersOverview>(`/servers/${serverID}/players`);
      error = '';
    } catch (e) {
      error = message(e);
    }
  }
  async function loadOnline() {
    try {
      online = await get<OnlineList>(`/servers/${serverID}/players/online`);
    } catch {
      // the overview shows the error
    }
  }

  onMount(() => {
    loadOverview();
    loadOnline();
    const a = setInterval(loadOnline, 5000);
    const b = setInterval(loadOverview, 20000);
    return () => (clearInterval(a), clearInterval(b));
  });
  // the server started or stopped: changes now apply another way
  $effect(() => {
    const st = serverState;
    untrack(() => {
      if (ov && ov.state !== st) {
        loadOverview();
        loadOnline();
      }
    });
  });

  async function apply(c: PlayerChange, after?: () => void): Promise<boolean> {
    busy = true;
    error = '';
    done = null;
    try {
      const r = await changePlayers(serverID, c);
      ov = r.players;
      const text = r.result.reply || (r.result.via === 'file' ? 'Saved. The server reads it on its next start.' : 'Sent to the console.');
      done = { text, via: r.result.via };
      after?.();
      if (c.action === 'kick' || c.action === 'ban.add') setTimeout(loadOnline, 800);
      return true;
    } catch (e) {
      error = message(e);
      return false;
    } finally {
      busy = false;
    }
  }

  // ---- forms ----
  let wlName = $state('');
  let opName = $state('');
  let opLevel = $state(0);
  let opBypass = $state(false);

  let banOpen = $state(false);
  let banIP = $state(false);
  let banTarget = $state('');
  let banReason = $state('');
  let banDur = $state<number | 'custom'>(0);
  let banCustom = $state('');
  let banError = $state('');

  let kickOpen = $state(false);
  let kickName = $state('');
  let kickReason = $state('');

  function openBan(ip: boolean, target = '') {
    banIP = ip;
    banTarget = target;
    banReason = '';
    banDur = 0;
    banCustom = '';
    banError = '';
    banOpen = true;
  }

  async function submitBan(e: SubmitEvent) {
    e.preventDefault();
    banError = '';
    const target = banTarget.trim();
    if (!banIP && !validName(target)) {
      banError = 'Player names are 3 to 16 letters, digits or underscores.';
      return;
    }
    if (banDur === 'custom' && !banCustom) {
      banError = 'Pick when the ban ends.';
      return;
    }
    const c: PlayerChange = banIP
      ? { action: 'ipban.add', ip: target, reason: banReason, expires_at: expiresAt(banDur, banCustom) }
      : { action: 'ban.add', name: target, reason: banReason, expires_at: expiresAt(banDur, banCustom) };
    const ok = await apply(c);
    if (ok) banOpen = false;
    else ((banError = error), (error = ''));
  }

  async function submitKick(e: SubmitEvent) {
    e.preventDefault();
    if (await apply({ action: 'kick', name: kickName, reason: kickReason })) kickOpen = false;
  }

  async function addWhitelist(e: SubmitEvent) {
    e.preventDefault();
    // a gamertag may be typed with spaces; Floodgate's Java name has underscores
    const name = wlName.trim().replace(/ /g, '_');
    if (!validName(name) && !(bedrock && bedrockName(name))) {
      error = bedrock
        ? 'Java names are 3 to 16 letters, digits or underscores. Bedrock players: Floodgate\'s prefix and the gamertag, like .Steve Builder.'
        : 'Player names are 3 to 16 letters, digits or underscores.';
      return;
    }
    await apply({ action: 'whitelist.add', name }, () => (wlName = ''));
  }
  async function addOp(e: SubmitEvent) {
    e.preventDefault();
    if (!validName(opName.trim())) {
      error = 'Player names are 3 to 16 letters, digits or underscores.';
      return;
    }
    await apply({ action: 'op.add', name: opName.trim(), level: running ? 0 : opLevel, bypasses_player_limit: !running && opBypass }, () => ((opName = ''), (opBypass = false)));
  }

  function expiry(iso: string | null) {
    if (!iso) return 'Permanent';
    const t = new Date(iso);
    if (t.getTime() < Date.now()) return 'Expired';
    return `Ends ${ago(iso)}`;
  }
  const isWhitelisted = (n: string) => !!ov?.whitelist.some((p) => p.name.toLowerCase() === n.toLowerCase());
  const isOp = (n: string) => !!ov?.ops.some((p) => p.name.toLowerCase() === n.toLowerCase());

  const sourceText = $derived(
    online?.source === 'proxy'
      ? 'Seen by the panel’s proxy as they joined.'
      : online?.source === 'console'
        ? 'From the console’s list command (the built-in proxy is off).'
        : online?.note || '',
  );
  const up = $derived(serverState === 'running' || serverState === 'stopping');
</script>

<section class="card">
  <header class="row head">
    <h2><Icon name="users" /> Online now</h2>
    {#if online && up && online.source !== 'none'}
      <span class="count mono">{online.players.length}{online.max || ov?.properties.max_players ? ` / ${online.max || ov?.properties.max_players}` : ''}</span>
    {/if}
  </header>
  {#if !up}
    <p class="muted small">The server is not running, so nobody is online.</p>
  {:else if online?.source === 'none'}
    <p class="note"><Icon name="info" size={24} /> {online.note}</p>
  {:else if online && online.players.length === 0}
    <div class="empty slim">
      <Icon name="player" size={48} />
      <p><strong>Nobody is online</strong></p>
      <p class="muted small">{sourceText}</p>
    </div>
  {:else if online}
    <ul class="online">
      {#each online.players as p (p.name)}
        <li class="tile">
          <PlayerHead uuid={p.uuid} name={p.name} skins={ov?.skins} size={36} />
          <div class="who">
            <strong class="mono name"><a href={profileHref(p.uuid || p.name)} title="Profile of {p.name}">{p.name}</a>{#if isOp(p.name)}<span class="crown" title="Operator"><Icon name="crown" size={12} label="Operator" /></span>{/if}</strong>
            <span class="muted small" title={p.since ? new Date(p.since).toLocaleString() : ''}>{p.since ? ago(p.since) : 'online'}</span>
          </div>
          {#if has(rights, 'players') && kind !== 'proxy' && running}
            <div class="acts">
              <button class="btn btn--ghost btn--sm" title="Kick" aria-label="Kick {p.name}" onclick={() => ((kickName = p.name), (kickReason = ''), (kickOpen = true))}>
                <Icon name="logout" />
              </button>
              <button class="btn btn--ghost btn--sm" title="Ban" aria-label="Ban {p.name}" onclick={() => openBan(false, p.name)}>
                <Icon name="ban" />
              </button>
            </div>
          {/if}
        </li>
      {/each}
    </ul>
    <p class="muted small">{sourceText}</p>
  {/if}
  {#if session.isAdmin && ov}
    <label class="toggle small skins">
      <input type="checkbox" role="switch" checked={ov.skins} onchange={async (e) => {
        const on = (e.currentTarget as HTMLInputElement).checked;
        try {
          await setPlayerSkins(on);
          if (ov) ov.skins = on;
        } catch (err) {
          error = message(err);
        }
      }} />
      <span>Show skins <span class="hint">(the panel fetches them from Mojang; off draws a face from the UUID)</span></span>
    </label>
  {/if}
</section>

<section class="card find">
  <PlayerSearch compact />
</section>

{#if kind === 'proxy'}
  <p class="note"><Icon name="info" size={24} /> Velocity has no whitelist, operators or bans of its own. Manage them on the servers behind it.</p>
{:else if ov}
  {#if ov.apply === 'console'}
    <p class="mode"><Status state="running" label="Running" /> <span>Changes are sent as console commands and apply at once.</span></p>
  {:else if ov.apply === 'file'}
    <p class="mode"><Status state="stopped" label="Stopped" /> <span>Changes are written to the server’s files and apply on its next start.</span></p>
  {:else}
    <p class="mode"><Status state="starting" label="Busy" /> <span>{ov.apply_note || 'Wait until the server is running or stopped to make changes.'}</span></p>
  {/if}

  {#if error}<p class="error" role="alert"><Icon name="alert" size={24} /> {error}</p>{/if}
  {#if done}
    <p class="done" role="status"><Icon name={done.via === 'console' ? 'console' : 'save'} size={24} /> <span>{#if done.via === 'console'}Server: {/if}{done.text}</span></p>
  {/if}
  {#each ov.problems as p (p)}
    <p class="note"><Icon name="alert" size={24} /> Could not read {p}</p>
  {/each}

  <section class="card">
    <div class="seg" role="tablist" aria-label="Lists">
      <button role="tab" aria-selected={section === 'whitelist'} class:on={section === 'whitelist'} onclick={() => (section = 'whitelist')}>Whitelist {ov.whitelist.length}</button>
      <button role="tab" aria-selected={section === 'ops'} class:on={section === 'ops'} onclick={() => (section = 'ops')}>Operators {ov.ops.length}</button>
      <button role="tab" aria-selected={section === 'bans'} class:on={section === 'bans'} onclick={() => (section = 'bans')}>Bans {ov.bans.length}</button>
      <button role="tab" aria-selected={section === 'ips'} class:on={section === 'ips'} onclick={() => (section = 'ips')}>IP bans {ov.ip_ban_count}</button>
    </div>

    {#if section === 'whitelist'}
      <div class="switches">
        <label class="toggle">
          <input type="checkbox" role="switch" checked={ov.properties.whitelist} disabled={!canChange || busy}
            onchange={(e) => apply({ action: 'whitelist.toggle', enabled: (e.currentTarget as HTMLInputElement).checked })} />
          <span>
            <strong>Whitelist</strong>
            <span class="hint block">Only players on the list can join.</span>
          </span>
        </label>
        <label class="toggle">
          <input type="checkbox" role="switch" checked={ov.properties.enforce_whitelist} disabled={!canChange || busy || running}
            onchange={(e) => apply({ action: 'whitelist.toggle', enforce: (e.currentTarget as HTMLInputElement).checked })} />
          <span>
            <strong>Enforce</strong>
            <span class="hint block">Kick online players who are not on the list when it changes.{running ? ' Can only be changed while the server is stopped.' : ''}</span>
          </span>
        </label>
      </div>
      {#if canChange}
        <form class="add" onsubmit={addWhitelist}>
          <label class="field grow">
            <span>Player name</span>
            <input bind:value={wlName} maxlength={bedrock ? 20 : 16} spellcheck="false" autocomplete="off" placeholder={bedrock ? 'Steve, or .Gamertag for Bedrock' : 'Steve'} />
          </label>
          <button class="btn btn--primary" disabled={busy || !wlName.trim()}><Icon name="player-add" /> Add</button>
        </form>
        {#if files && ov.uuid_mode !== 'offline'}<p class="hint">The panel looks the UUID up at Mojang (online mode).</p>{/if}
        {#if bedrock}
          <p class="hint">
            Bedrock players: their gamertag with Floodgate's prefix, usually a dot (<code>.Steve Builder</code>). The panel finds
            them through GeyserMC, which knows a gamertag once its player has joined any server through Geyser.
          </p>
        {/if}
      {/if}
      {#if ov.whitelist.length === 0}
        <p class="muted small">Nobody is on the whitelist.</p>
      {:else}
        <ul class="list">
          {#each ov.whitelist as p (p.uuid + p.name)}
            <li>
              <PlayerHead uuid={p.uuid} name={p.name} skins={ov.skins} size={24} />
              <span class="who"><strong class="mono"><a href={profileHref(p.uuid || p.name)}>{p.name}</a></strong><span class="uuid">{p.uuid}</span></span>
              {#if canChange}
                <button class="btn btn--ghost btn--sm" disabled={busy} aria-label="Remove {p.name}" title="Remove" onclick={() => apply({ action: 'whitelist.remove', name: p.name })}>
                  <Icon name="player-remove" />
                </button>
              {/if}
            </li>
          {/each}
        </ul>
      {/if}
    {:else if section === 'ops'}
      {#if canChange}
        <form class="add" onsubmit={addOp}>
          <label class="field grow">
            <span>Player name</span>
            <input bind:value={opName} maxlength="16" spellcheck="false" autocomplete="off" placeholder="Alex" />
          </label>
          {#if !running}
            <label class="field">
              <span>Level</span>
              <select bind:value={opLevel}>
                <option value={0}>Server default ({ov.properties.op_permission_level})</option>
                {#each [1, 2, 3, 4] as l (l)}<option value={l}>{l}: {levelNames[l]}</option>{/each}
              </select>
            </label>
          {/if}
          <button class="btn btn--primary" disabled={busy || !opName.trim()}><Icon name="crown" /> Make operator</button>
        </form>
        {#if running}
          <p class="hint">While the server runs, new operators get level {ov.properties.op_permission_level} (op-permission-level). Stop it to choose another level or let operators join a full server.</p>
        {:else}
          <label class="toggle small">
            <input type="checkbox" role="switch" bind:checked={opBypass} />
            <span>Can join when the server is full</span>
          </label>
        {/if}
      {/if}
      {#if ov.ops.length === 0}
        <p class="muted small">No operators.</p>
      {:else}
        <ul class="list">
          {#each ov.ops as p (p.uuid + p.name)}
            <li>
              <PlayerHead uuid={p.uuid} name={p.name} skins={ov.skins} size={24} />
              <span class="who">
                <strong class="mono"><a href={profileHref(p.uuid || p.name)}>{p.name}</a></strong>
                <span class="uuid">{p.uuid}</span>
              </span>
              {#if canChange && files}
                <select class="lvl" aria-label="Level of {p.name}" value={p.level} disabled={busy}
                  onchange={(e) => apply({ action: 'op.add', name: p.name, level: +(e.currentTarget as HTMLSelectElement).value, bypasses_player_limit: p.bypasses_player_limit })}>
                  {#each [1, 2, 3, 4] as l (l)}<option value={l}>Level {l}</option>{/each}
                </select>
              {:else}
                <span class="tag" title={levelNames[p.level]}>Level {p.level}</span>
              {/if}
              {#if p.bypasses_player_limit}<span class="tag bypass">joins when full</span>{/if}
              {#if canChange}
                <button class="btn btn--ghost btn--sm" disabled={busy} aria-label="Remove operator {p.name}" title="Remove operator" onclick={() => apply({ action: 'op.remove', name: p.name })}>
                  <Icon name="player-remove" />
                </button>
              {/if}
            </li>
          {/each}
        </ul>
      {/if}
    {:else if section === 'bans'}
      {#if canChange}
        <div class="row"><button class="btn btn--secondary" onclick={() => openBan(false)}><Icon name="ban" /> Ban a player</button></div>
      {/if}
      {#if ov.bans.length === 0}
        <p class="muted small">Nobody is banned.</p>
      {:else}
        <ul class="list">
          {#each ov.bans as b (b.uuid + b.name)}
            <li>
              <PlayerHead uuid={b.uuid} name={b.name} skins={ov.skins} size={24} />
              <span class="who">
                <strong class="mono"><a href={profileHref(b.uuid || b.name)}>{b.name}</a></strong>
                <span class="small">{b.reason || 'No reason'}</span>
                <span class="muted small">
                  {expiry(b.expires)}{b.lifted_by_panel ? ' (the panel lifts it)' : ''}{b.source ? ` · by ${b.source}` : ''}{b.created ? ` · ${ago(b.created)}` : ''}
                </span>
              </span>
              {#if canChange}
                <button class="btn btn--ghost btn--sm" disabled={busy} title="Pardon" aria-label="Pardon {b.name}" onclick={() => apply({ action: 'ban.remove', name: b.name })}>
                  <Icon name="unlock" />
                </button>
              {/if}
            </li>
          {/each}
        </ul>
      {/if}
    {:else}
      <p class="hint">
        Bans of the server itself (banned-ips.json).{#if session.isAdmin}
          To ban addresses before they reach any server, use <a href="/bans">IP bans</a> of the panel’s proxy.{/if}
      </p>
      {#if canChange}
        <div class="row"><button class="btn btn--secondary" onclick={() => openBan(true)}><Icon name="ban" /> Ban an address</button></div>
      {/if}
      {#if !ov.ip_bans}
        <p class="muted small">{ov.ip_ban_count} {ov.ip_ban_count === 1 ? 'address is' : 'addresses are'} banned. Only admins and operators see them.</p>
      {:else if ov.ip_bans.length === 0}
        <p class="muted small">No addresses are banned.</p>
      {:else}
        <ul class="list">
          {#each ov.ip_bans as b (b.ip)}
            <li>
              <span class="ipicon"><Icon name="network" /></span>
              <span class="who">
                <strong class="mono">{b.ip}</strong>
                <span class="small">{b.reason || 'No reason'}</span>
                <span class="muted small">{expiry(b.expires)}{b.lifted_by_panel ? ' (the panel lifts it)' : ''}{b.source ? ` · by ${b.source}` : ''}</span>
              </span>
              {#if canChange}
                <button class="btn btn--ghost btn--sm" disabled={busy} title="Lift ban" aria-label="Lift ban of {b.ip}" onclick={() => apply({ action: 'ipban.remove', ip: b.ip })}>
                  <Icon name="unlock" />
                </button>
              {/if}
            </li>
          {/each}
        </ul>
      {/if}
    {/if}
  </section>
{:else if error}
  <p class="error" role="alert"><Icon name="alert" size={24} /> {error}</p>
{/if}

<Modal bind:open={banOpen} title={banIP ? 'Ban an address' : `Ban ${banTarget || 'a player'}`} icon="ban">
  <form id="ban-form" class="stack" onsubmit={submitBan}>
    <label class="field">
      <span>{banIP ? 'IP address' : 'Player name'}</span>
      <input bind:value={banTarget} maxlength={banIP ? 45 : 16} spellcheck="false" autocomplete="off" placeholder={banIP ? '203.0.113.7' : 'Steve'} />
    </label>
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
    {#if banDur !== 0 && running}
      <p class="hint">Minecraft’s ban command has no end date: the server bans permanently and the panel lifts the ban when it ends.</p>
    {/if}
  </form>
  {#if banError}<p class="error"><Icon name="alert" size={24} /> {banError}</p>{/if}
  {#snippet actions()}
    <button class="btn btn--ghost" onclick={() => (banOpen = false)}>Cancel</button>
    <button form="ban-form" class="btn btn--danger" disabled={busy || !banTarget.trim()}><Icon name="ban" /> Ban</button>
  {/snippet}
</Modal>

<Modal bind:open={kickOpen} title="Kick {kickName}" icon="logout">
  <form id="kick-form" onsubmit={submitKick}>
    <label class="field">
      <span>Reason (optional)</span>
      <input bind:value={kickReason} maxlength="256" placeholder="Server restart in 5 minutes" />
    </label>
  </form>
  <p class="small muted">{kickName} can join again right away{isWhitelisted(kickName) ? ' (they are on the whitelist)' : ''}. Ban them to keep them out.</p>
  {#snippet actions()}
    <button class="btn btn--ghost" onclick={() => (kickOpen = false)}>Cancel</button>
    <button form="kick-form" class="btn btn--danger" disabled={busy}><Icon name="logout" /> Kick</button>
  {/snippet}
</Modal>

<style>
  h2 {
    display: flex;
    align-items: center;
    gap: 8px;
    margin: 0;
  }
  .head {
    justify-content: space-between;
  }
  .card > p {
    margin: 0;
  }
  .mono {
    font-family: var(--crt-font-mono);
  }
  .count {
    font-size: var(--crt-type-h3-size);
    padding: 2px 10px;
    border: 2px solid var(--crt-border-strong);
    background: var(--crt-surface-2);
  }
  .empty.slim {
    padding: var(--crt-space-5);
  }
  .online {
    list-style: none;
    margin: 0;
    padding: 0;
    display: grid;
    grid-template-columns: repeat(auto-fill, minmax(280px, 1fr));
    gap: var(--crt-space-3);
  }
  .tile {
    display: flex;
    align-items: center;
    gap: var(--crt-space-3);
    padding: 8px 10px;
    background: var(--crt-surface-2);
    border: 2px solid var(--crt-border-strong);
    box-shadow: var(--crt-shadow-pop);
    min-width: 0;
  }
  .who {
    display: grid;
    min-width: 0;
    flex: 1;
  }
  .who > * {
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }
  .name {
    font-size: var(--crt-type-body-size);
  }
  .who a {
    color: inherit;
    text-decoration-color: var(--crt-border-strong);
  }
  .find {
    padding: var(--crt-space-3) var(--crt-space-4);
  }
  .acts {
    display: flex;
    gap: 2px;
  }
  .acts .btn {
    padding-inline: 6px;
  }
  .crown {
    margin-left: 6px;
    color: var(--crt-status-starting);
  }
  .tag {
    display: inline-flex;
    align-items: center;
    gap: 4px;
    margin-left: 6px;
    font-size: var(--crt-type-label-size);
    padding: 0 6px;
    border: 2px solid var(--crt-border);
    color: var(--crt-text-2);
    white-space: nowrap;
  }
  .list .tag {
    margin-left: 0;
  }
  .skins {
    padding-top: var(--crt-space-3);
    border-top: 2px solid var(--crt-border);
  }
  .mode {
    display: flex;
    gap: 12px;
    align-items: center;
    flex-wrap: wrap;
    margin: 0;
    padding: 8px 12px;
    border: 2px solid var(--crt-border);
    background: var(--crt-surface-1);
    font-size: var(--crt-type-small-size);
  }
  .done {
    display: flex;
    gap: 8px;
    align-items: center;
    margin: 0;
    padding: 8px 12px;
    border: 2px solid var(--crt-status-running);
    font-size: var(--crt-type-small-size);
    overflow-wrap: anywhere;
  }
  .switches {
    display: grid;
    grid-template-columns: repeat(auto-fit, minmax(240px, 1fr));
    gap: var(--crt-space-4);
  }
  .add {
    display: flex;
    gap: var(--crt-space-3);
    align-items: flex-end;
    flex-wrap: wrap;
  }
  .add .grow {
    flex: 1;
    min-width: 160px;
  }
  .add select {
    max-width: 320px;
  }
  .list {
    list-style: none;
    margin: 0;
    padding: 0;
    display: grid;
  }
  .list li {
    display: flex;
    align-items: center;
    gap: var(--crt-space-3);
    padding: 8px 0;
    border-top: 2px solid var(--crt-border);
    min-width: 0;
  }
  .uuid {
    font-family: var(--crt-font-mono);
    font-size: var(--crt-type-label-size);
    color: var(--crt-text-3);
  }
  .lvl {
    width: auto;
    min-height: 36px;
    padding: 4px 8px;
  }
  .ipicon {
    display: inline-grid;
    place-items: center;
    width: 28px;
    height: 28px;
    border: 2px solid var(--crt-border-strong);
    color: var(--crt-text-2);
  }
  @media (max-width: 640px) {
    .uuid {
      display: none;
    }
    .list li .tag.bypass {
      display: none;
    }
  }
</style>
