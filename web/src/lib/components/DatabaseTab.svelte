<script lang="ts">
  import { onMount } from 'svelte';
  import { api, get, post, put, message } from '#lib/api.ts';
  import { dbState, viaText, openSignon, type ServerDatabase, type PhpMyAdminToken } from '#lib/database.ts';
  import Icon from '#lib/components/Icon.svelte';
  import Status from '#lib/components/Status.svelte';
  import Modal from '#lib/components/Modal.svelte';
  import CopyText from '#lib/components/CopyText.svelte';
  import CopyBlock from '#lib/components/CopyBlock.svelte';

  let { serverID, serverName }: { serverID: string; serverName: string } = $props();
  const base = $derived(`/servers/${serverID}/database`);

  let d = $state<ServerDatabase | null>(null);
  let error = $state('');
  let busy = $state('');
  let showPassword = $state(false);
  let memory = $state(512);
  let backup = $state(true);
  let offOpen = $state(false);
  let deleteOpen = $state(false);
  let confirmName = $state('');
  let dialogError = $state('');
  let log = $state<string | null>(null);

  const st = $derived(d ? dbState(d) : null);
  const dirty = $derived(!!d && (memory !== d.memory_mb || backup !== d.backup));

  async function load() {
    try {
      const fresh = await get<ServerDatabase>(base);
      if (!d || !dirty) {
        memory = fresh.memory_mb;
        backup = fresh.backup;
      }
      d = fresh;
      error = '';
    } catch (e) {
      error = message(e);
    }
  }

  onMount(() => {
    load();
    const t = setInterval(load, 10000);
    return () => clearInterval(t);
  });

  async function run(what: string, fn: () => Promise<unknown>) {
    busy = what;
    error = '';
    dialogError = '';
    try {
      await fn();
      await load();
      return true;
    } catch (e) {
      if (offOpen || deleteOpen) dialogError = message(e);
      else error = message(e);
      return false;
    } finally {
      busy = '';
    }
  }

  const turnOn = () => run('on', () => put(base, { enabled: true, memory_mb: memory, backup }));
  const saveSettings = () => run('save', () => put(base, { enabled: true, memory_mb: memory, backup }));
  async function turnOff() {
    if (await run('off', () => put(base, { enabled: false }))) offOpen = false;
  }
  async function deleteData() {
    if (await run('delete', () => api('DELETE', base, { confirm: confirmName }))) deleteOpen = false;
  }
  const restart = () => run('restart', () => post(base + '/restart'));
  async function showLog() {
    if (log !== null) {
      log = null;
      return;
    }
    await run('log', async () => (log = (await get<{ text: string }>(base + '/logs?lines=200')).text));
  }
  async function openPMA() {
    busy = 'pma';
    error = '';
    try {
      await openSignon(() => post<PhpMyAdminToken>(base + '/phpmyadmin'));
    } catch (e) {
      error = message(e);
    } finally {
      busy = '';
    }
  }
</script>

<section class="card">
  <header class="row head">
    <h2><Icon name="database" /> Database</h2>
    {#if st}<Status state={st.state} label={st.label} />{/if}
  </header>
  <p class="small muted">
    An optional MariaDB for this server's plugins (LuckPerms, CoreProtect, economy plugins). It runs in its own container, starts before the server, and only this
    server can reach it. Its data lives outside the server's files.
  </p>

  {#if error}<p class="error" role="alert"><Icon name="alert" size={24} /> {error}</p>{/if}

  {#if d}
    {#if !d.supported}
      <p class="note small"><Icon name="info" /> {d.reason}</p>
    {:else if d.status_error}
      <p class="note small"><Icon name="info" /> {d.status_error}</p>
    {/if}

    {#if !d.enabled}
      {#if d.can_manage}
        <div class="row">
          <button class="btn btn--primary" disabled={!d.supported || !!busy} onclick={turnOn}>
            <Icon name="power" />
            {busy === 'on' ? 'Starting the database…' : d.exists ? 'Turn the database on again' : 'Turn the database on'}
          </button>
          {#if d.exists}<span class="small muted">The data from before is still there.</span>{/if}
        </div>
        {#if busy === 'on'}<p class="small muted">The first start downloads MariaDB and sets it up; this can take a minute.</p>{/if}
      {:else}
        <p class="small muted">This server has no database. Someone with the settings right on this server can turn one on.</p>
      {/if}
    {:else}
      {#if d.connection}
        {@const c = d.connection}
        <div class="conn">
          <div><span class="small muted">Host</span><CopyText text={c.host} /></div>
          <div><span class="small muted">Port</span><CopyText text={String(c.port)} /></div>
          <div><span class="small muted">Database</span><CopyText text={c.database} /></div>
          <div><span class="small muted">User</span><CopyText text={c.user} /></div>
          <div class="pw">
            <span class="small muted">Password</span>
            <span class="row tight">
              {#if showPassword}<CopyText text={c.password} />{:else}<span class="mono">••••••••••••</span>{/if}
              <button type="button" class="btn btn--ghost btn--sm" onclick={() => (showPassword = !showPassword)} aria-label={showPassword ? 'Hide the password' : 'Show the password'}>
                <Icon name={showPassword ? 'eye-off' : 'eye'} size={12} />
              </button>
            </span>
          </div>
        </div>
        <CopyBlock label="JDBC URL" text={c.jdbc_url} />
        <p class="small muted"><Icon name="network" size={12} /> {viaText(c)}{#if c.via !== 'native'} On the node itself: <span class="mono">127.0.0.1:{c.host_port}</span>.{/if}</p>
      {:else}
        <p class="note small"><Icon name="lock" /> The credentials are shown to users with the database right on this server.</p>
      {/if}

      {#if d.can_view}
        <div class="row">
          <button class="btn btn--primary" disabled={!d.phpmyadmin.available || !!busy} onclick={openPMA} title={d.phpmyadmin.reason ?? ''}>
            <Icon name="external-link" /> Open phpMyAdmin
          </button>
          <button class="btn btn--secondary" disabled={!!busy} onclick={restart}><Icon name="restart" /> {busy === 'restart' ? 'Restarting…' : 'Restart'}</button>
          <button class="btn btn--ghost" disabled={busy === 'log'} onclick={showLog}><Icon name="logs" /> {log === null ? 'Show log' : 'Hide log'}</button>
        </div>
        {#if !d.phpmyadmin.available && d.phpmyadmin.reason}<p class="small muted">{d.phpmyadmin.reason}</p>{/if}
        {#if log !== null}<pre class="log">{log || 'Nothing logged yet.'}</pre>{/if}
      {/if}

      <div class="facts small">
        <div><span class="muted">Image</span><strong class="mono">{d.image}</strong></div>
        {#if d.image_digest}<div class="digest"><span class="muted">Digest</span><span class="mono">{d.image_digest.split('@').pop()}</span></div>{/if}
        {#if d.created_at}<div><span class="muted">Created</span><span>{new Date(d.created_at).toLocaleDateString()}</span></div>{/if}
      </div>

      {#if d.can_manage}
        <form class="settings" onsubmit={(e) => (e.preventDefault(), saveSettings())}>
          <label class="field">
            <span>Memory</span>
            <div class="row tight"><input type="number" bind:value={memory} min="256" max="16384" step="128" class="num" required /><span class="muted">MB</span></div>
            <span class="hint">512 MB suits most servers. Changing it restarts the database.</span>
          </label>
          <label class="toggle">
            <input type="checkbox" role="switch" bind:checked={backup} />
            <span>
              <strong>Include in backups</strong>
              <span class="hint block">Backups add a dump of the database (mariadb-dump) and a restore loads it again.</span>
            </span>
          </label>
          <div class="row">
            <button class="btn btn--primary" disabled={!dirty || !!busy}>{busy === 'save' ? 'Saving…' : 'Save'}</button>
            <span class="spacer"></span>
            <button type="button" class="btn btn--ghost" disabled={!!busy} onclick={() => ((dialogError = ''), (offOpen = true))}><Icon name="stop" /> Turn off</button>
          </div>
        </form>
      {/if}
    {/if}

    {#if d.can_manage && d.exists}
      <div class="danger">
        <div>
          <strong>Delete the database</strong>
          <p class="small muted">Removes the container and every table. Backups that include a dump keep their copy.</p>
        </div>
        <button class="btn btn--danger" disabled={!!busy} onclick={() => ((confirmName = ''), (dialogError = ''), (deleteOpen = true))}><Icon name="trash" /> Delete data</button>
      </div>
    {/if}
  {:else if !error}
    <Status state="starting" label="Loading" />
  {/if}
</section>

<Modal bind:open={offOpen} title="Turn the database off?" icon="stop">
  <p>The database container stops and is removed. The data stays: turning it on again brings every table back with the same password.</p>
  <p class="small muted">Plugins that use it lose their connection until then.</p>
  {#if dialogError}<p class="error"><Icon name="alert" size={24} /> {dialogError}</p>{/if}
  {#snippet actions()}
    <button class="btn btn--ghost" onclick={() => (offOpen = false)}>Cancel</button>
    <button class="btn btn--primary" disabled={!!busy} onclick={turnOff}>Turn off</button>
  {/snippet}
</Modal>

<Modal bind:open={deleteOpen} title="Delete the database?" icon="trash">
  <p>This deletes every table of <strong>{serverName}</strong>'s database. There is no undo, except a backup that includes a dump.</p>
  <label class="field">
    <span>Type <strong>{serverName}</strong> to confirm</span>
    <input bind:value={confirmName} autocomplete="off" />
  </label>
  {#if dialogError}<p class="error"><Icon name="alert" size={24} /> {dialogError}</p>{/if}
  {#snippet actions()}
    <button class="btn btn--ghost" onclick={() => (deleteOpen = false)}>Cancel</button>
    <button class="btn btn--danger" disabled={!!busy || confirmName !== serverName} onclick={deleteData}>Delete forever</button>
  {/snippet}
</Modal>

<style>
  .head {
    justify-content: space-between;
  }
  .head h2 {
    display: flex;
    gap: var(--crt-space-2);
    align-items: center;
    margin: 0;
  }
  .conn {
    display: grid;
    grid-template-columns: repeat(auto-fit, minmax(180px, 1fr));
    gap: var(--crt-space-3);
    padding: var(--crt-space-3);
    background: var(--crt-surface-2);
    border: 2px solid var(--crt-border);
    border-radius: var(--crt-radius-md);
    min-width: 0;
  }
  .conn > div,
  .facts > div {
    display: flex;
    flex-direction: column;
    gap: 2px;
    min-width: 0;
  }
  .conn :global(.txt),
  .mono {
    font-family: var(--crt-font-mono);
  }
  .tight {
    gap: var(--crt-space-1, 4px);
    flex-wrap: nowrap;
  }
  .facts {
    display: flex;
    gap: var(--crt-space-5);
    flex-wrap: wrap;
  }
  .digest span.mono {
    overflow-wrap: anywhere;
  }
  .settings {
    display: grid;
    gap: var(--crt-space-4);
    padding-top: var(--crt-space-4);
    border-top: 2px solid var(--crt-border);
  }
  .num {
    max-width: 120px;
  }
  .danger {
    display: flex;
    gap: var(--crt-space-3);
    align-items: center;
    justify-content: space-between;
    flex-wrap: wrap;
    padding: var(--crt-space-3);
    border: 2px solid var(--crt-status-error);
    border-radius: var(--crt-radius-md);
  }
  .danger p {
    margin: 2px 0 0;
  }
  .log {
    margin: 0;
    max-height: 320px;
    overflow: auto;
    padding: var(--crt-space-3);
    font-family: var(--crt-font-mono);
    font-size: var(--crt-type-code-size);
    white-space: pre-wrap;
    overflow-wrap: anywhere;
    background: var(--crt-surface-2);
    border: 2px solid var(--crt-border);
    border-radius: var(--crt-radius-md);
  }
</style>
