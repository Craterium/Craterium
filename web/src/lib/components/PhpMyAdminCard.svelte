<script lang="ts">
  import { onMount } from 'svelte';
  import { get, put, message } from '#lib/api.ts';
  import type { PhpMyAdminView } from '#lib/database.ts';
  import Icon from '#lib/components/Icon.svelte';
  import Status from '#lib/components/Status.svelte';

  let v = $state<PhpMyAdminView | null>(null);
  let unavailable = $state('');
  let error = $state('');
  let busy = $state(false);
  let saved = $state(false);
  let enabled = $state(false);
  let port = $state(0);
  let publicURL = $state('');

  const dirty = $derived(!!v && (enabled !== v.enabled || port !== v.port || publicURL !== v.public_url));
  const shown = $derived.by(() => {
    const s = v?.status;
    if (!s || !s.enabled) return { state: 'stopped' as const, label: 'Off' };
    if (s.error) return { state: 'error' as const, label: 'Problem' };
    if (s.running && s.health !== 'unhealthy') return { state: 'running' as const, label: 'Running' };
    return { state: 'starting' as const, label: 'Starting' };
  });

  function take(x: PhpMyAdminView) {
    v = x;
    enabled = x.enabled;
    port = x.port;
    publicURL = x.public_url;
  }

  onMount(async () => {
    try {
      take(await get<PhpMyAdminView>('/settings/phpmyadmin'));
    } catch (e) {
      unavailable = message(e);
    }
  });

  async function save(e: SubmitEvent) {
    e.preventDefault();
    busy = true;
    error = '';
    try {
      take(await put<PhpMyAdminView>('/settings/phpmyadmin', { enabled, port: Number(port) || 0, public_url: publicURL.trim() }));
      saved = true;
      setTimeout(() => (saved = false), 2000);
    } catch (err) {
      error = message(err);
    } finally {
      busy = false;
    }
  }
</script>

<form class="card" onsubmit={save}>
  <header class="row"><Icon name="database" size={36} duotone /><h2>Database (phpMyAdmin)</h2></header>
  <p class="small muted">
    Servers can have their own MariaDB (server page, Database). phpMyAdmin lets users with the database right browse it: the panel signs them in with that one
    server's database user for a short session.
  </p>

  {#if unavailable}
    <p class="note small"><Icon name="info" /> {unavailable}</p>
  {:else if v}
    <div class="facts">
      <div><span class="small muted">State</span><Status state={shown.state} label={shown.label} /></div>
      <div><span class="small muted">Image</span><strong class="mono">{v.status.image}</strong></div>
      {#if v.status.url}<div><span class="small muted">Address</span><strong class="mono">{v.status.url}</strong></div>{/if}
    </div>
    {#if v.status.error}<p class="error"><Icon name="alert" size={24} /> {v.status.error}</p>{/if}
    {#if !v.status.docker}<p class="note small"><Icon name="info" /> phpMyAdmin runs in Docker, and Docker is not available on the panel host.</p>{/if}

    <label class="toggle">
      <input type="checkbox" role="switch" bind:checked={enabled} />
      <span>
        <strong>Run phpMyAdmin</strong>
        <span class="hint block">One container on this host ({v.status.image}). It opens only from a server's Database card, never with a password.</span>
      </span>
    </label>

    <fieldset disabled={!enabled}>
      <div class="grid2">
        <label class="field">
          <span>Port</span>
          <input type="number" bind:value={port} min="0" max="65535" class="num" />
          <span class="hint">0 = the panel's port + 1 ({v.effective_port}). phpMyAdmin is never served on the panel's own port.</span>
        </label>
        <label class="field">
          <span>Public URL</span>
          <input type="url" bind:value={publicURL} placeholder="https://db.example.com" />
          <span class="hint">Empty = the panel's host name with the port above.</span>
        </label>
      </div>
      <div class="how small">
        <p><Icon name="shield" size={12} /> <strong>Own origin on purpose.</strong> phpMyAdmin's pages must not run on the panel's address, or their scripts could act with your panel session.</p>
        <p>
          Behind a reverse proxy (Nginx Proxy Manager, Caddy, Traefik): give it its own host name, e.g. <span class="mono">db.example.com</span>, forwarding to port
          <span class="mono">{port || v.effective_port}</span> of this host, and enter that address as the public URL. A host name of its own also keeps the panel's
          cookies away from it.
        </p>
      </div>
    </fieldset>

    {#if error}<p class="error"><Icon name="alert" size={24} /> {error}</p>{/if}
    <div class="row">
      <button class="btn btn--primary" disabled={busy || !dirty}>{busy ? 'Applying…' : 'Save'}</button>
      {#if saved}<Status state="running" label="Saved" />{/if}
    </div>
  {:else}
    <Status state="starting" label="Loading" />
  {/if}
</form>

<style>
  .facts {
    display: flex;
    gap: 32px;
    flex-wrap: wrap;
  }
  .facts div {
    display: flex;
    flex-direction: column;
    gap: 2px;
    min-width: 0;
  }
  .mono {
    font-family: var(--crt-font-mono);
    overflow-wrap: anywhere;
  }
  .grid2 {
    display: grid;
    gap: var(--crt-space-4);
    grid-template-columns: repeat(auto-fit, minmax(200px, 1fr));
  }
  .num {
    max-width: 120px;
  }
  fieldset {
    display: grid;
    gap: var(--crt-space-4);
    margin: 0;
    padding: 0;
    border: 0;
    min-width: 0;
  }
  fieldset:disabled {
    opacity: 0.5;
  }
  .how {
    display: grid;
    gap: var(--crt-space-2);
    padding: var(--crt-space-3);
    background: var(--crt-surface-2);
    border: 2px solid var(--crt-border);
    border-radius: var(--crt-radius-md);
  }
  .how p {
    margin: 0;
  }
</style>
