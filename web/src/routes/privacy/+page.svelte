<script lang="ts">
  import { onMount } from 'svelte';
  import { page } from '$app/state';
  import { get, post, put, message, type Server } from '#lib/api.ts';
  import { bytes } from '#lib/format.ts';
  import Icon from '#lib/components/Icon.svelte';
  import Modal from '#lib/components/Modal.svelte';

  interface Settings {
    signin_days: number;
    audit_days: number;
    log_days: number;
    known_player_days: number;
    session_days: number;
  }
  interface Entry {
    name: string;
    path: string;
    type: string;
    size: number;
  }
  interface ServerReport {
    server_id: string;
    server_name: string;
    running: boolean;
    files: Entry[];
    lists: string[];
    logs: number;
    error?: string;
  }
  interface Report {
    player: { names: string[]; uuids: string[] };
    servers: ServerReport[];
  }
  interface EraseResult {
    server_id: string;
    server_name: string;
    files: number;
    entries: number;
    log_files: number;
    log_lines: number;
    skipped?: string;
    error?: string;
  }

  let set = $state<Settings | null>(null);
  let saved = $state<Settings | null>(null);
  let error = $state('');
  let busy = $state(false);
  let purgeNote = $state('');
  let servers = $state<Server[]>([]);

  // the player tool
  let player = $state('');
  let picked = $state<string[]>([]); // [] = every server
  let report = $state<Report | null>(null);
  let finding = $state(false);
  let playerError = $state('');
  let eraseOpen = $state(false);
  let eraseBans = $state(false);
  let eraseLogs = $state(true);
  let erased = $state<EraseResult[] | null>(null);
  let erasedKnown = $state<{ n: number; sessions: number; error: string } | null>(null);
  let confirm = $state('');

  const changed = $derived(!!set && !!saved && JSON.stringify(set) !== JSON.stringify(saved));
  const holding = $derived(report ? report.servers.filter((s) => s.files.length || s.lists.length) : []);
  const running = $derived(report ? report.servers.filter((s) => s.running && (s.files.length || s.lists.length || s.logs)) : []);
  const label = $derived(report ? report.player.names[0] || report.player.uuids[0] : '');

  onMount(async () => {
    // from a player profile: /privacy?player=<name or UUID>
    const q = page.url.searchParams.get('player');
    if (q) {
      player = q;
      find();
    }
    try {
      [set, servers] = await Promise.all([get<Settings>('/settings/privacy'), get<Server[]>('/servers')]);
      saved = { ...set };
    } catch (e) {
      error = message(e);
    }
  });

  async function save() {
    busy = true;
    error = '';
    try {
      saved = await put<Settings>('/settings/privacy', set);
      set = { ...saved };
    } catch (e) {
      error = message(e);
    } finally {
      busy = false;
    }
  }

  async function purge() {
    busy = true;
    error = '';
    purgeNote = '';
    try {
      const r = await post<{ signins: number; audit: number; log_files: number; known_players: number; sessions: number; skipped: string[] }>('/settings/privacy/purge');
      purgeNote =
        `Removed ${r.signins} sign-in ${r.signins === 1 ? 'entry' : 'entries'}, ${r.audit} other log ${r.audit === 1 ? 'entry' : 'entries'}, ${r.log_files} log ${r.log_files === 1 ? 'file' : 'files'}, ${r.known_players} known ${r.known_players === 1 ? 'player' : 'players'} and ${r.sessions} play ${r.sessions === 1 ? 'session' : 'sessions'}.` +
        (r.skipped.length ? ` Could not check: ${r.skipped.join(', ')}.` : '');
    } catch (e) {
      error = message(e);
    } finally {
      busy = false;
    }
  }

  async function find(e?: Event) {
    e?.preventDefault();
    finding = true;
    playerError = '';
    report = null;
    erased = null;
    erasedKnown = null;
    try {
      report = await post<Report>('/privacy/players/find', { player: player.trim(), servers: picked });
    } catch (err) {
      playerError = message(err);
    } finally {
      finding = false;
    }
  }

  const exportURL = $derived(
    '/api/v1/privacy/players/export?' + new URLSearchParams([['player', player.trim()], ...picked.map((id) => ['server', id])]).toString(),
  );

  async function erase() {
    busy = true;
    playerError = '';
    try {
      const r = await post<{ servers: EraseResult[]; known_players: number; sessions: number; known_players_error: string }>('/privacy/players/erase', {
        player: player.trim(),
        servers: picked,
        bans: eraseBans,
        logs: eraseLogs,
      });
      erased = r.servers;
      erasedKnown = { n: r.known_players, sessions: r.sessions, error: r.known_players_error };
      eraseOpen = false;
      const again = await post<Report>('/privacy/players/find', { player: player.trim(), servers: picked });
      report = again;
    } catch (err) {
      playerError = message(err);
      eraseOpen = false;
    } finally {
      busy = false;
    }
  }

  const listLabel: Record<string, string> = {
    'whitelist.json': 'whitelist',
    'ops.json': 'operators',
    'banned-players.json': 'bans',
    'usercache.json': 'name cache',
  };
</script>

<div class="page-head">
  <div>
    <h1>Privacy</h1>
    <p class="muted">How long the panel keeps personal data, and requests from players for their data (GDPR Art. 15 and 17).</p>
  </div>
</div>

{#if error}<p class="error" role="alert"><Icon name="alert" size={24} /> {error}</p>{/if}

<section class="card stack">
  <h2><Icon name="clock" /> Retention</h2>
  <p class="small muted">Checked every 6 hours. 0 keeps the data. Backups follow their own retention (Settings, Backups) and still hold old logs and player data.</p>
  {#if set}
    <form
      class="grid3"
      onsubmit={(e) => {
        e.preventDefault();
        save();
      }}
    >
      <label class="field">
        <span>Sign-ins (days)</span>
        <input type="number" min="0" max="3650" bind:value={set.signin_days} />
        <span class="hint">Shortened addresses in the audit log; also how far back "sign-in from a new address" looks.</span>
      </label>
      <label class="field">
        <span>Audit log (days)</span>
        <input type="number" min="0" max="3650" bind:value={set.audit_days} />
        <span class="hint">Who did what. Sign-ins never outlive it.</span>
      </label>
      <label class="field">
        <span>Minecraft logs (days)</span>
        <input type="number" min="0" max="3650" bind:value={set.log_days} />
        <span class="hint">Rotated files in each server's logs folder: player names, chat and addresses. latest.log stays.</span>
      </label>
      <label class="field">
        <span>Known players (days)</span>
        <input type="number" min="0" max="3650" bind:value={set.known_player_days} />
        <span class="hint">Name, UUID and join times the proxy keeps, so "under attack" mode can let them in. Counted from the last join.</span>
      </label>
      <label class="field">
        <span>Play sessions (days)</span>
        <input type="number" min="0" max="3650" bind:value={set.session_days} />
        <span class="hint">When each player was on which server, as the proxy saw it; shown on the player profile.</span>
      </label>
    </form>
    <div class="row">
      <button class="btn btn--primary" disabled={busy || !changed} onclick={save}><Icon name="save" /> Save</button>
      <button class="btn btn--secondary" disabled={busy || changed} onclick={purge} title={changed ? 'Save first' : ''}><Icon name="trash" /> Apply now</button>
      {#if purgeNote}<span class="small muted" role="status">{purgeNote}</span>{/if}
    </div>
  {/if}
</section>

<section class="card stack">
  <h2><Icon name="player" /> Player data</h2>
  <p class="small muted">
    Find what servers keep about one player: files named after their UUID (player data, statistics, advancements, plugin data), their entries in the whitelist,
    operators, bans and name cache, and log lines. Export it for them, or erase it. Backups, block data in the worlds (signs, books, pets) and plugin
    databases are not covered.
  </p>
  <form class="find" onsubmit={find}>
    <label class="field grow">
      <span>Minecraft name or UUID</span>
      <input bind:value={player} required autocomplete="off" spellcheck="false" placeholder="Steve" />
    </label>
    <button class="btn btn--primary" disabled={finding || !player.trim()}><Icon name="search" /> {finding ? 'Searching…' : 'Find'}</button>
  </form>
  {#if servers.length > 1}
    <details class="pick">
      <summary class="small">{picked.length ? `${picked.length} of ${servers.length} servers` : 'All servers'}</summary>
      <div class="picker">
        {#each servers as v (v.id)}
          <label>
            <input
              type="checkbox"
              checked={picked.includes(v.id)}
              onchange={(e) => (picked = e.currentTarget.checked ? [...picked, v.id] : picked.filter((x) => x !== v.id))}
            />
            {v.name}
          </label>
        {/each}
      </div>
    </details>
  {/if}
  {#if playerError}<p class="error" role="alert"><Icon name="alert" size={24} /> {playerError}</p>{/if}

  {#if report}
    <div class="who">
      <strong>{report.player.names.join(', ') || 'Unknown name'}</strong>
      <span class="small muted mono">{report.player.uuids.join(' · ')}</span>
    </div>
    {#if report.player.names.length && report.player.uuids.length === 1}
      <p class="small muted">Only the offline-mode UUID: this player is in no list or name cache. Their files are found only on offline-mode servers.</p>
    {/if}
    <ul class="servers">
      {#each report.servers as s (s.server_id)}
        <li>
          <div class="row">
            <strong>{s.server_name}</strong>
            {#if s.running}<span class="tag">running</span>{/if}
            <span class="spacer"></span>
            {#if s.error}
              <span class="small error-text">{s.error}</span>
            {:else}
              <span class="small muted">
                {s.files.length} {s.files.length === 1 ? 'file' : 'files'}{s.lists.length ? ' · ' + s.lists.map((l) => listLabel[l] ?? l).join(', ') : ''} · {s.logs} log
                {s.logs === 1 ? 'file' : 'files'} to search
              </span>
            {/if}
          </div>
          {#if s.files.length}
            <ul class="files small mono">
              {#each s.files as f (f.path)}<li>{f.path}{f.type === 'dir' ? '/' : ''} <span class="muted">{f.type === 'dir' ? '' : bytes(f.size)}</span></li>{/each}
            </ul>
          {/if}
        </li>
      {/each}
    </ul>
    <div class="row">
      <a class="btn btn--secondary" href={exportURL} download><Icon name="download" /> Export (zip)</a>
      <button class="btn btn--danger" onclick={() => ((confirm = ''), (eraseOpen = true))}><Icon name="trash" /> Erase…</button>
      {#if !holding.length}<span class="small muted">No files or list entries; log lines are found on export or erase.</span>{/if}
    </div>
  {/if}

  {#if erased}
    <div class="result" role="status">
      <strong>Erased</strong>
      <ul class="small">
        {#each erased as r (r.server_id)}
          <li>
            <strong>{r.server_name}:</strong>
            {#if r.skipped}<span class="error-text">skipped, {r.skipped}</span>
            {:else if r.error}<span class="error-text">{r.error}</span>
            {:else}{r.files} files, {r.entries} list entries, {r.log_lines} log lines in {r.log_files} files{/if}
          </li>
        {/each}
        {#if erasedKnown}
          <li>
            <strong>Proxy:</strong>
            {#if erasedKnown.error}<span class="error-text">{erasedKnown.error}</span>
            {:else}{erasedKnown.n} known player {erasedKnown.n === 1 ? 'record' : 'records'} and {erasedKnown.sessions} play {erasedKnown.sessions === 1 ? 'session' : 'sessions'} (all servers){/if}
          </li>
        {/if}
      </ul>
    </div>
  {/if}
</section>

<Modal bind:open={eraseOpen} title="Erase the data of {label}?" icon="trash">
  <div class="stack">
    <p>This deletes their files and list entries on the {picked.length || 'all'} selected servers and cannot be undone. Export first if they asked for a copy.</p>
    {#if running.length}
      <p class="note small">
        <Icon name="alert" size={24} />
        <span>
          Running servers are skipped, since they write these files back: {running.map((s) => s.server_name).join(', ')}. Stop them first to include them.
        </span>
      </p>
    {/if}
    <label class="check">
      <input type="checkbox" bind:checked={eraseLogs} />
      <span>Erase them from the log files <span class="hint block">Their name, UUID and the addresses on those lines become [erased] and [ip].</span></span>
    </label>
    <label class="check">
      <input type="checkbox" bind:checked={eraseBans} />
      <span>Also lift their bans <span class="hint block">Keeping a ban can be a legitimate interest; off by default.</span></span>
    </label>
    <label class="field">
      <span>Type {label} to confirm</span>
      <input bind:value={confirm} autocomplete="off" spellcheck="false" />
    </label>
  </div>
  {#snippet actions()}
    <button class="btn btn--ghost" onclick={() => (eraseOpen = false)}>Cancel</button>
    <button class="btn btn--danger" disabled={busy || confirm.trim().toLowerCase() !== label.toLowerCase()} onclick={erase}>
      {busy ? 'Erasing…' : 'Erase'}
    </button>
  {/snippet}
</Modal>

<style>
  .card + .card {
    margin-top: var(--crt-space-5);
  }
  .grid3 {
    display: grid;
    gap: var(--crt-space-4);
    grid-template-columns: repeat(auto-fit, minmax(220px, 1fr));
    align-items: start;
  }
  .hint {
    font-size: var(--crt-text-sm, 0.875rem);
    color: var(--crt-text-2);
  }
  .block {
    display: block;
  }
  .find {
    display: flex;
    gap: var(--crt-space-3);
    align-items: end;
    flex-wrap: wrap;
  }
  .grow {
    flex: 1 1 240px;
  }
  .pick summary {
    cursor: pointer;
  }
  .picker {
    display: grid;
    grid-template-columns: repeat(auto-fill, minmax(180px, 1fr));
    gap: 4px var(--crt-space-3);
    margin-top: var(--crt-space-2);
  }
  .picker label,
  .check {
    display: flex;
    gap: 8px;
    align-items: flex-start;
  }
  input[type='checkbox'] {
    accent-color: var(--crt-accent);
  }
  .who {
    display: flex;
    gap: var(--crt-space-3);
    align-items: baseline;
    flex-wrap: wrap;
  }
  .mono {
    font-family: var(--crt-font-mono);
    overflow-wrap: anywhere;
  }
  .servers {
    list-style: none;
    margin: 0;
    padding: 0;
    border: 2px solid var(--crt-border);
    border-radius: var(--crt-radius-md);
  }
  .servers > li {
    padding: var(--crt-space-3);
  }
  .servers > li + li {
    border-top: 2px solid var(--crt-border);
  }
  .files {
    margin: var(--crt-space-2) 0 0;
    padding-left: var(--crt-space-4);
  }
  .tag {
    font-size: 0.75rem;
    padding: 0 6px;
    border: 2px solid var(--crt-border);
    border-radius: var(--crt-radius-sm);
  }
  .error-text {
    color: var(--crt-status-error, var(--crt-danger));
  }
  .result {
    padding: var(--crt-space-3);
    border: 2px solid var(--crt-accent);
    border-radius: var(--crt-radius-md);
  }
  .result ul {
    margin: var(--crt-space-2) 0 0;
    padding-left: var(--crt-space-4);
  }
</style>
