<script lang="ts">
  import { onMount } from 'svelte';
  import { get, post, message, type Server } from '#lib/api.ts';
  import { sounds } from '#lib/sounds.svelte.ts';
  import type { Right } from '#lib/access.ts';
  import { session } from '#lib/session.svelte.ts';
  import { stateInfo, mb, isUp } from '#lib/servers.ts';
  import { ago } from '#lib/format.ts';
  import Icon from '#lib/components/Icon.svelte';
  import Status from '#lib/components/Status.svelte';
  import PowerButtons from '#lib/components/PowerButtons.svelte';
  import Players from '#lib/components/Players.svelte';
  import BedrockBadge from '#lib/components/BedrockBadge.svelte';
  import Modal from '#lib/components/Modal.svelte';
  import AddSharedServer from '#lib/components/AddSharedServer.svelte';
  import { sharedStatusLabel } from '#lib/sharing.ts';
  import { acceptsBedrock } from '#lib/bedrock.ts';
  import { WARN_CHOICES, clockLeft, confirmLabel, defaultWarn, loadWarn, saveWarn, warnLabel } from '#lib/countdown.ts';
  import {
    filterServers,
    sortServers,
    groupServers,
    loadView,
    saveView,
    type ListView,
    type StateFilter,
    type SortKey,
  } from '#lib/serverlist.ts';

  let servers = $state<Server[]>([]);
  // pasting a share code from another panel (AddSharedServer)
  let addSharedOpen = $state(false);
  let error = $state('');
  let loaded = $state(false);

  let view = $state<ListView>(loadView());
  $effect(() => saveView($state.snapshot(view)));

  async function load() {
    try {
      servers = await get<Server[]>('/servers');
      sounds.observe(servers);
    } catch (e) {
      error = message(e);
    } finally {
      loaded = true;
    }
  }
  onMount(() => {
    load();
    const t = setInterval(load, 4000);
    const key = (e: KeyboardEvent) => {
      // "/" jumps to the search box, like most lists
      const el = e.target as HTMLElement;
      if (e.key === '/' && !['INPUT', 'TEXTAREA', 'SELECT'].includes(el.tagName) && !el.isContentEditable) {
        e.preventDefault();
        searchBox?.focus();
      }
    };
    window.addEventListener('keydown', key);
    return () => {
      clearInterval(t);
      window.removeEventListener('keydown', key);
    };
  });

  function replace(s: Server) {
    servers = servers.map((x) => (x.id === s.id ? s : x));
  }

  let searchBox = $state<HTMLInputElement>();
  const shown = $derived(sortServers(filterServers(servers, view.query, view.state), view.sort));
  const groups = $derived(view.group ? groupServers(shown) : [{ name: '', servers: shown }]);
  const categories = $derived([...new Set(servers.map((s) => s.category).filter(Boolean))].sort((a, b) => a.localeCompare(b)));
  const counts = $derived({
    all: servers.length,
    running: servers.filter((s) => isUp(s.state)).length,
    stopped: servers.filter((s) => s.state === 'stopped').length,
    problem: servers.filter((s) => s.state === 'crashed' || s.state === 'install_failed').length,
  });

  function toggleGroup(name: string) {
    view.collapsed = view.collapsed.includes(name) ? view.collapsed.filter((g) => g !== name) : [...view.collapsed, name];
  }

  // ---- selection and bulk actions ----

  let selected = $state<string[]>([]);
  // servers that went away (deleted, access removed) drop out of the selection
  $effect(() => {
    const ids = new Set(servers.map((s) => s.id));
    if (selected.some((id) => !ids.has(id))) selected = selected.filter((id) => ids.has(id));
  });
  const selectedServers = $derived(servers.filter((s) => selected.includes(s.id)));
  const has = (s: Server, right: Right) => s.rights?.includes(right);

  function toggle(id: string) {
    selected = selected.includes(id) ? selected.filter((x) => x !== id) : [...selected, id];
  }
  function toggleAll(list: Server[]) {
    const ids = list.map((s) => s.id);
    const all = ids.every((id) => selected.includes(id));
    selected = all ? selected.filter((id) => !ids.includes(id)) : [...new Set([...selected, ...ids])];
  }

  type Result = { id: string; name?: string; ok: boolean; error?: string };
  let busy = $state('');
  let results = $state<Result[]>([]);
  let resultsOpen = $state(false);
  let resultsTitle = $state('');

  const actionLabel: Record<string, string> = {
    start: 'Start',
    stop: 'Stop',
    restart: 'Restart',
    command: 'Command',
    category: 'Category',
  };

  // Restart and Stop ask how long to warn players first, like the server page
  let warnAsk = $state<'restart' | 'stop'>('restart');
  let warnOpen = $state(false);
  let bulkWarn = $state(0);
  const warnable = $derived(selectedServers.filter((s) => has(s, 'power') && s.state === 'running' && s.kind !== 'proxy' && !s.shared));
  function askWarn(action: 'restart' | 'stop') {
    if (!warnable.length) {
      run(action);
      return;
    }
    warnAsk = action;
    bulkWarn = warnable.every((s) => s.players === 0) ? 0 : defaultWarn(-1, loadWarn());
    warnOpen = true;
  }
  async function confirmWarn(e: SubmitEvent) {
    e.preventDefault();
    warnOpen = false;
    await run(warnAsk, bulkWarn > 0 ? { warn_seconds: bulkWarn } : {});
  }

  async function run(action: string, extra: Record<string, string | number> = {}) {
    busy = action;
    try {
      const out = await post<{ results: Result[] }>('/servers/bulk', { ids: selected, action, ...extra });
      const failed = out.results.filter((r) => !r.ok);
      if (failed.length) {
        results = failed;
        resultsTitle = `${actionLabel[action]}: ${failed.length} of ${out.results.length} failed`;
        resultsOpen = true;
      }
      await load();
    } catch (e) {
      error = message(e);
    } finally {
      busy = '';
    }
  }

  let commandOpen = $state(false);
  let command = $state('');
  async function sendCommand(e: SubmitEvent) {
    e.preventDefault();
    commandOpen = false;
    await run('command', { command });
    command = '';
  }

  let categoryOpen = $state(false);
  let category = $state('');
  async function setCategory(e: SubmitEvent) {
    e.preventDefault();
    categoryOpen = false;
    await run('category', { category });
  }

  const sortLabels: Record<SortKey, string> = {
    name: 'Name',
    state: 'State',
    players: 'Players',
    memory: 'Memory',
    node: 'Node',
    newest: 'Newest',
  };
  const stateLabels: Record<StateFilter, string> = { all: 'All', running: 'Running', stopped: 'Stopped', problem: 'Problems' };
</script>

<div class="page-head">
  <div>
    <h1>Servers</h1>
    <p class="muted">Every Minecraft server on every node.</p>
  </div>
  {#if session.isAdmin}
    <div class="row">
      <button class="btn btn--secondary" onclick={() => (addSharedOpen = true)}><Icon name="share" /> Add shared server</button>
      <a class="btn btn--secondary" href="/servers/import"><Icon name="download" /> Import</a>
      <a class="btn btn--primary" href="/servers/new"><Icon name="plus" /> New server</a>
    </div>
  {/if}
</div>

{#if error}<p class="error"><Icon name="alert" size={24} /> {error}</p>{/if}

{#if loaded && servers.length === 0}
  <div class="empty">
    <Icon name="server" size={96} duotone />
    <h2>No servers yet</h2>
    <p>Pick a software, a version and some RAM. It takes about a minute.</p>
    {#if session.isAdmin}
      <div class="row">
        <a class="btn btn--primary" href="/servers/new"><Icon name="plus" /> Create your first server</a>
        <button class="btn btn--secondary" onclick={() => (addSharedOpen = true)}><Icon name="share" /> Add shared server</button>
      </div>
    {/if}
  </div>
{:else if loaded}
  <div class="tools">
    <label class="search">
      <Icon name="search" />
      <span class="visually-hidden">Search servers</span>
      <input
        bind:this={searchBox}
        type="search"
        placeholder="Search name, address, software, node, category"
        bind:value={view.query}
        spellcheck="false"
        autocomplete="off"
      />
      <kbd aria-hidden="true">/</kbd>
    </label>
    <div class="seg" role="group" aria-label="Show">
      {#each Object.keys(stateLabels) as k (k)}
        <button
          type="button"
          class:on={view.state === k}
          aria-pressed={view.state === k}
          onclick={() => (view.state = k as StateFilter)}
          >{stateLabels[k as StateFilter]} <span class="n">{counts[k as StateFilter]}</span></button
        >
      {/each}
    </div>
    <label class="sort">
      <Icon name="sort" />
      <span class="visually-hidden">Sort by</span>
      <select bind:value={view.sort}>
        {#each Object.keys(sortLabels) as k (k)}<option value={k}>{sortLabels[k as SortKey]}</option>{/each}
      </select>
    </label>
    <label class="switch">
      <input type="checkbox" bind:checked={view.group} />
      Group by category
    </label>
  </div>

  {#if shown.length === 0}
    <div class="empty small-empty">
      <Icon name="search" size={48} duotone />
      <p><strong>No server matches</strong></p>
      <button type="button" class="btn btn--secondary" onclick={() => ((view.query = ''), (view.state = 'all'))}>Show all servers</button>
    </div>
  {/if}

  {#each groups as g (g.name)}
    {@const collapsed = view.group && view.collapsed.includes(g.name)}
    <section class="group">
      {#if view.group}
        <header class="ghead">
          <button type="button" class="gtoggle" aria-expanded={!collapsed} onclick={() => toggleGroup(g.name)}>
            <Icon name={collapsed ? 'chevron-right' : 'chevron-down'} />
            <span class="gname">{g.name || 'No category'}</span>
            <span class="n">{g.servers.length}</span>
          </button>
          <label class="gall">
            <input
              type="checkbox"
              checked={g.servers.every((s) => selected.includes(s.id))}
              onchange={() => toggleAll(g.servers)}
            />
            <span class="visually-hidden">Select all in {g.name || 'No category'}</span>
          </label>
        </header>
      {/if}
      {#if !collapsed}
        <div class="list">
          {#each g.servers as s (s.id)}
            <article class="srv" data-state={s.state} class:sel={selected.includes(s.id)}>
              <label class="pick">
                <input type="checkbox" checked={selected.includes(s.id)} onchange={() => toggle(s.id)} />
                <span class="visually-hidden">Select {s.name}</span>
              </label>
              <a class="main" href="/servers/{s.id}">
                <Icon name={s.kind === 'proxy' ? 'network' : 'server'} size={36} duotone />
                <div class="title">
                  <strong>{s.name} {#if acceptsBedrock(s)}<BedrockBadge short />{/if}</strong>
                  {#if s.shared}
                    <span class="small muted"><span class="chip shared"><Icon name="share" size={12} /> shared from {s.shared.owner_name}</span></span>
                  {:else}
                    <span class="small muted">{s.hostname || 'no hostname'} · {s.node_name}</span>
                  {/if}
                </div>
              </a>
              <div class="meta">
                <span class="chip">{s.software} {s.mc_version}</span>
                <span class="chip">{mb(s.memory_mb)}</span>
                {#if s.category && !view.group}<span class="chip cat"><Icon name="tag" size={12} /> {s.category}</span>{/if}
              </div>
              <div class="state">
                {#if s.shared && s.shared.status !== 'ok'}
                  <Status state={s.shared.status === 'unreachable' || s.shared.status === 'paused' ? 'info' : 'error'} label={sharedStatusLabel[s.shared.status]} />
                {:else}
                  <Status state={stateInfo[s.state].status} label={stateInfo[s.state].label} />
                {/if}
                <span class="sub">
                  <Players players={s.players} max={s.max_players} dim={!isUp(s.state)} />
                  {#if s.started_at}<span class="small muted">{ago(s.started_at)}</span>{/if}
                  {#if s.countdown}
                    <span class="small countdown" title={s.countdown.by ? `Started by ${s.countdown.by}` : ''}>
                      <Icon name="clock" size={12} />
                      {s.countdown.action === 'stop' ? 'stops' : 'restarts'} in {clockLeft(s.countdown.left)}
                    </span>
                  {/if}
                </span>
              </div>
              <PowerButtons server={s} compact onchange={replace} onerror={(m) => (error = m)} />
            </article>
          {/each}
        </div>
      {/if}
    </section>
  {/each}
{/if}

{#if selected.length}
  <div class="bulk" role="region" aria-label="Actions for the selected servers">
    <strong>{selected.length} selected</strong>
    <div class="bulk__actions">
      <button class="btn btn--secondary btn--sm" disabled={!!busy || !selectedServers.some((s) => has(s, 'power'))} onclick={() => run('start')}>
        <Icon name="play" /> Start
      </button>
      <button class="btn btn--secondary btn--sm" disabled={!!busy || !selectedServers.some((s) => has(s, 'power'))} onclick={() => askWarn('stop')}>
        <Icon name="stop" /> Stop
      </button>
      <button
        class="btn btn--secondary btn--sm"
        disabled={!!busy || !selectedServers.some((s) => has(s, 'power'))}
        onclick={() => askWarn('restart')}
      >
        <Icon name="restart" /> Restart
      </button>
      <button
        class="btn btn--secondary btn--sm"
        disabled={!!busy || !selectedServers.some((s) => has(s, 'console'))}
        onclick={() => (commandOpen = true)}
      >
        <Icon name="terminal" /> Command
      </button>
      <button
        class="btn btn--secondary btn--sm"
        disabled={!!busy || !selectedServers.some((s) => has(s, 'settings'))}
        onclick={() => ((category = selectedServers[0]?.category ?? ''), (categoryOpen = true))}
      >
        <Icon name="tag" /> Category
      </button>
      <button class="btn btn--ghost btn--sm" onclick={() => (selected = [])}>Clear</button>
    </div>
    {#if busy}<span class="small muted" role="status">{actionLabel[busy]}…</span>{/if}
  </div>
{/if}

{#if session.isAdmin}<AddSharedServer bind:open={addSharedOpen} />{/if}

<Modal bind:open={warnOpen} title={`${warnAsk === 'stop' ? 'Stop' : 'Restart'} ${selected.length} ${selected.length === 1 ? 'server' : 'servers'}`} icon={warnAsk === 'stop' ? 'stop' : 'restart'}>
  <form id="bulk-warn" class="stack" onsubmit={confirmWarn}>
    <fieldset class="stack warn">
      <legend class="label">Warn players first</legend>
      <div class="seg" role="radiogroup" aria-label="Warn players first">
        {#each WARN_CHOICES as n (n)}
          <button type="button" class:on={bulkWarn === n} role="radio" aria-checked={bulkWarn === n} onclick={() => ((bulkWarn = n), saveWarn(n))}>{warnLabel(n)}</button>
        {/each}
      </div>
      <span class="hint">
        {#if bulkWarn === 0}
          Players are disconnected without a warning.
        {:else}
          Each running server counts down on its own; where nobody is online, or everyone leaves, it happens early. Proxies cannot warn
          players and are left out: {warnAsk} them on their own.
        {/if}
      </span>
    </fieldset>
  </form>
  {#snippet actions()}
    <button class="btn btn--ghost" onclick={() => (warnOpen = false)}>Cancel</button>
    <button form="bulk-warn" class={warnAsk === 'stop' ? 'btn btn--danger' : 'btn btn--primary'}>
      <Icon name={warnAsk === 'stop' ? 'stop' : 'restart'} /> {confirmLabel(warnAsk, bulkWarn)}
    </button>
  {/snippet}
</Modal>

<Modal bind:open={commandOpen} title="Run a command" icon="terminal">
  <form id="bulk-command" class="stack" onsubmit={sendCommand}>
    <p class="small muted">
      Runs on the {selectedServers.filter((s) => has(s, 'console')).length} selected servers you have console access to. Stopped
      servers are skipped.
    </p>
    <label class="field">
      <span>Command</span>
      <input bind:value={command} maxlength="1024" placeholder="say Restart in 5 minutes" spellcheck="false" autocomplete="off" required />
      <span class="hint">Without the leading slash, as in the console.</span>
    </label>
  </form>
  {#snippet actions()}
    <button class="btn btn--ghost" onclick={() => (commandOpen = false)}>Cancel</button>
    <button form="bulk-command" class="btn btn--primary" disabled={!command.trim()}><Icon name="send" /> Run</button>
  {/snippet}
</Modal>

<Modal bind:open={categoryOpen} title="Set the category" icon="tag">
  <form id="bulk-category" class="stack" onsubmit={setCategory}>
    <label class="field">
      <span>Category</span>
      <input bind:value={category} maxlength="40" list="server-categories" placeholder="Survival" autocomplete="off" />
      <span class="hint">Empty removes the category. Up to 40 characters.</span>
    </label>
    <datalist id="server-categories">
      {#each categories as c (c)}<option value={c}></option>{/each}
    </datalist>
  </form>
  {#snippet actions()}
    <button class="btn btn--ghost" onclick={() => (categoryOpen = false)}>Cancel</button>
    <button form="bulk-category" class="btn btn--primary"><Icon name="save" /> Save</button>
  {/snippet}
</Modal>

<Modal bind:open={resultsOpen} title={resultsTitle} icon="alert">
  <ul class="results">
    {#each results as r (r.id)}
      <li><strong>{r.name || r.id}</strong> <span class="muted">{r.error}</span></li>
    {/each}
  </ul>
  {#snippet actions()}
    <button class="btn btn--primary" onclick={() => (resultsOpen = false)}>OK</button>
  {/snippet}
</Modal>

<style>
  .tools {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: var(--crt-space-3);
    margin-bottom: var(--crt-space-5);
  }
  .search {
    display: flex;
    align-items: center;
    gap: var(--crt-space-2);
    flex: 1 1 280px;
    min-width: 0;
    padding: 0 var(--crt-space-3);
    min-height: 44px;
    background: var(--crt-surface-2);
    border: 2px solid var(--crt-border-strong);
    border-radius: var(--crt-radius-md);
    color: var(--crt-text-3);
  }
  .search:focus-within {
    outline: 2px solid var(--crt-focus);
    outline-offset: 2px;
  }
  .search input {
    flex: 1;
    min-width: 0;
    border: 0;
    background: none;
    color: var(--crt-text);
    font: inherit;
    outline: none;
  }
  kbd {
    font-family: var(--crt-font-mono);
    font-size: var(--crt-type-label-size);
    padding: 0 6px;
    border: 2px solid var(--crt-border);
    border-radius: var(--crt-radius-sm);
  }
  .seg {
    display: inline-flex;
    border: 2px solid var(--crt-border-strong);
    border-radius: var(--crt-radius-md);
    overflow: hidden;
  }
  .seg button {
    min-height: 40px;
    padding: 0 12px;
    border: 0;
    background: var(--crt-surface-1);
    color: var(--crt-text-2);
    font: inherit;
    font-weight: 500;
    cursor: pointer;
  }
  .seg button + button {
    border-left: 2px solid var(--crt-border);
  }
  .seg button.on {
    background: var(--crt-accent);
    color: var(--crt-on-accent);
  }
  .n {
    font-family: var(--crt-font-mono);
    font-size: var(--crt-type-label-size);
    opacity: 0.8;
  }
  .sort {
    display: inline-flex;
    align-items: center;
    gap: var(--crt-space-2);
  }
  .switch {
    display: inline-flex;
    align-items: center;
    gap: var(--crt-space-2);
    font-weight: 500;
  }
  .group + .group {
    margin-top: var(--crt-space-5);
  }
  .ghead {
    display: flex;
    align-items: center;
    justify-content: space-between;
    margin-bottom: var(--crt-space-2);
    padding-right: var(--crt-space-5);
  }
  .gtoggle {
    display: inline-flex;
    align-items: center;
    gap: var(--crt-space-2);
    padding: 4px 0;
    border: 0;
    background: none;
    color: var(--crt-text);
    font: inherit;
    font-size: var(--crt-type-h3-size);
    font-weight: 600;
    cursor: pointer;
  }
  .gtoggle .n {
    font-size: var(--crt-type-small-size);
    color: var(--crt-text-3);
  }
  .list {
    display: grid;
    gap: var(--crt-space-3);
  }
  .srv {
    display: grid;
    grid-template-columns: auto minmax(0, 2fr) minmax(0, 1.4fr) minmax(0, 1fr) auto;
    gap: var(--crt-space-4);
    align-items: center;
    padding: var(--crt-space-4) var(--crt-space-5) var(--crt-space-4) var(--crt-space-4);
    background: var(--crt-surface-1);
    border: 2px solid var(--crt-border);
    border-left-width: 6px;
    border-radius: var(--crt-radius-lg);
  }
  .srv.sel {
    background: var(--crt-surface-2);
    border-color: var(--crt-accent);
  }
  .srv[data-state='running'] {
    border-left-color: var(--crt-status-running);
  }
  .srv[data-state='starting'],
  .srv[data-state='stopping'],
  .srv[data-state='installing'] {
    border-left-color: var(--crt-status-starting);
  }
  .srv[data-state='crashed'],
  .srv[data-state='install_failed'] {
    border-left-color: var(--crt-status-error);
  }
  .pick,
  .gall {
    display: grid;
    place-items: center;
    min-width: 24px;
    min-height: 24px;
    cursor: pointer;
  }
  .main {
    display: flex;
    align-items: center;
    gap: var(--crt-space-3);
    color: var(--crt-text);
    text-decoration: none;
    min-width: 0;
  }
  .main:hover strong {
    text-decoration: underline;
    text-decoration-thickness: 2px;
  }
  .title {
    display: grid;
    min-width: 0;
  }
  .title span {
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }
  .meta {
    display: flex;
    gap: 6px;
    flex-wrap: wrap;
  }
  .chip {
    display: inline-flex;
    align-items: center;
    gap: 4px;
    padding: 2px 8px;
    font-family: var(--crt-font-mono);
    font-size: var(--crt-type-code-size);
    background: var(--crt-surface-2);
    border: 2px solid var(--crt-border);
    border-radius: var(--crt-radius-sm);
  }
  .chip.cat {
    color: var(--crt-secondary);
  }
  .chip.shared {
    font-family: inherit;
    font-size: var(--crt-type-label-size);
    padding: 0 6px;
  }
  .state {
    display: grid;
    gap: 2px;
  }
  .sub {
    display: flex;
    align-items: center;
    gap: var(--crt-space-3);
    flex-wrap: wrap;
  }
  .small-empty {
    padding: var(--crt-space-6);
  }
  .countdown {
    color: var(--crt-status-warning);
    white-space: nowrap;
  }
  .countdown :global(.icon) {
    vertical-align: -1px;
  }
  .warn {
    border: 0;
    margin: 0;
    padding: 0;
    min-width: 0;
    gap: var(--crt-space-2);
  }
  .warn .seg {
    justify-self: start;
  }
  .bulk {
    position: sticky;
    bottom: var(--crt-space-4);
    z-index: 5;
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: var(--crt-space-3) var(--crt-space-5);
    margin-top: var(--crt-space-5);
    padding: var(--crt-space-3) var(--crt-space-4);
    background: var(--crt-surface-2);
    border: 2px solid var(--crt-accent);
    border-radius: var(--crt-radius-lg);
    box-shadow: var(--crt-shadow-pop);
  }
  .bulk__actions {
    display: flex;
    flex-wrap: wrap;
    gap: var(--crt-space-2);
  }
  .results {
    margin: 0;
    padding-left: 1.2em;
    display: grid;
    gap: var(--crt-space-2);
  }
  @media (max-width: 900px) {
    .srv {
      grid-template-columns: auto minmax(0, 1fr) auto;
    }
    .meta,
    .state {
      display: none;
    }
  }
</style>
