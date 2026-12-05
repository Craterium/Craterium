<script lang="ts">
  // Personal API tokens and the MCP endpoint (account page). Admins also see
  // and revoke everyone's tokens.
  import { onMount } from 'svelte';
  import { get, post, del, message, type ApiToken, type Server } from '#lib/api.ts';
  import { session } from '#lib/session.svelte.ts';
  import { ago } from '#lib/format.ts';
  import Icon from './Icon.svelte';
  import Modal from './Modal.svelte';
  import CopyBlock from './CopyBlock.svelte';

  let tokens = $state<ApiToken[]>([]);
  let all = $state<ApiToken[]>([]);
  let servers = $state<Server[]>([]);
  let error = $state('');
  let createOpen = $state(false);
  let secretOpen = $state(false);
  let secret = $state('');
  let busy = $state(false);
  let dialogError = $state('');
  let revoking = $state('');

  let form = $state({ name: '', scope: 'read' as 'read' | 'full', expires_days: 90, someServers: false, servers: [] as string[] });

  const isAdmin = $derived(session.me?.user.role === 'admin');
  const endpoint = $derived(location.origin + '/api/v1/mcp');
  const clientConfig = $derived(
    JSON.stringify(
      {
        mcpServers: {
          craterium: {
            type: 'http',
            url: endpoint,
            headers: { Authorization: 'Bearer crt_…' },
          },
        },
      },
      null,
      2,
    ),
  );
  const names = $derived(new Map(servers.map((s) => [s.id, s.name])));

  async function load() {
    try {
      tokens = await get<ApiToken[]>('/account/tokens');
      if (isAdmin) all = await get<ApiToken[]>('/tokens');
    } catch (e) {
      error = message(e);
    }
  }

  onMount(async () => {
    await load();
    try {
      servers = await get<Server[]>('/servers');
    } catch {
      // the token form then offers every server only
    }
  });

  function openCreate() {
    form = { name: '', scope: 'read', expires_days: 90, someServers: false, servers: [] };
    dialogError = '';
    createOpen = true;
  }

  async function create(e: SubmitEvent) {
    e.preventDefault();
    busy = true;
    dialogError = '';
    try {
      const out = await post<{ token: ApiToken; secret: string }>('/account/tokens', {
        name: form.name,
        scope: form.scope,
        expires_days: form.expires_days,
        servers: form.someServers ? form.servers : [],
      });
      createOpen = false;
      secret = out.secret;
      secretOpen = true;
      await load();
    } catch (err) {
      dialogError = message(err);
    } finally {
      busy = false;
    }
  }

  async function revoke(t: ApiToken, admin: boolean) {
    if (revoking !== t.id) {
      revoking = t.id; // second click confirms
      return;
    }
    revoking = '';
    try {
      await del((admin ? '/tokens/' : '/account/tokens/') + t.id);
      await load();
    } catch (e) {
      error = message(e);
    }
  }

  function toggleServer(id: string, on: boolean) {
    form.servers = on ? [...form.servers, id] : form.servers.filter((s) => s !== id);
  }

  function describe(t: ApiToken): string {
    const parts = [t.scope === 'full' ? 'full access' : 'read-only'];
    if (t.servers.length) parts.push(t.servers.map((id) => names.get(id) ?? id).join(', '));
    parts.push('created ' + ago(t.created_at));
    parts.push(t.last_used_at ? 'last used ' + ago(t.last_used_at) : 'never used');
    if (t.expired) parts.push('expired');
    else if (t.expires_at) parts.push('expires ' + new Date(t.expires_at).toLocaleDateString());
    return parts.join(' · ');
  }
</script>

<section class="card">
  <header class="row">
    <Icon name="code" size={36} duotone />
    <div class="grow">
      <h2>API tokens</h2>
      <p class="small muted">For scripts and AI assistants. A token acts as you, with at most your rights.</p>
    </div>
    <button class="btn btn--secondary btn--sm" onclick={openCreate}><Icon name="plus" /> Create</button>
  </header>
  {#if error}<p class="error"><Icon name="alert" size={24} /> {error}</p>{/if}
  {#if tokens.length}
    <ul class="list">
      {#each tokens as t (t.id)}
        <li class:expired={t.expired}>
          <Icon name="key" />
          <div class="grow">
            <strong>{t.name} <code class="small">{t.prefix}…</code></strong>
            <span class="small muted">{describe(t)}</span>
          </div>
          <button class="btn btn--ghost btn--sm" onclick={() => revoke(t, false)} aria-label="Revoke {t.name}">
            <Icon name="trash" />{revoking === t.id ? ' Revoke?' : ''}
          </button>
        </li>
      {/each}
    </ul>
  {:else}
    <p class="small muted">No API tokens yet.</p>
  {/if}
  <p class="small muted">
    Tokens cannot change your password, passkeys, authenticator app or tokens, manage users, change panel settings or update the panel. Sign in for
    that.
  </p>

  <div class="mcp">
    <h3 class="row"><Icon name="robot" /> MCP for AI assistants</h3>
    <p class="small">
      The panel is an MCP server (Model Context Protocol, Streamable HTTP). Add it to an MCP client with this address and one of your tokens. A read-only
      token offers the reading tools only.
    </p>
    <CopyBlock label="Endpoint" text={endpoint} />
    <CopyBlock label="Example client config" text={clientConfig} />
    <p class="small muted">
      Tools: list_servers, server_status, get_recent_logs, list_players, list_backups, list_config_files, read_config_file; with a full token also
      start, stop and restart, console commands, player actions, backups and config changes, each with the same rights as in the panel.
    </p>
  </div>
</section>

{#if isAdmin}
  <section class="card">
    <header class="row">
      <Icon name="users" size={36} duotone />
      <div class="grow">
        <h2>All API tokens</h2>
        <p class="small muted">Every user's tokens. Revoking one stops it at once.</p>
      </div>
    </header>
    {#if all.length}
      <ul class="list">
        {#each all as t (t.id)}
          <li class:expired={t.expired}>
            <Icon name="user" />
            <div class="grow">
              <strong>{t.username} · {t.name} <code class="small">{t.prefix}…</code></strong>
              <span class="small muted">{describe(t)}</span>
            </div>
            <button class="btn btn--ghost btn--sm" onclick={() => revoke(t, true)} aria-label="Revoke {t.name} of {t.username}">
              <Icon name="trash" />{revoking === t.id ? ' Revoke?' : ''}
            </button>
          </li>
        {/each}
      </ul>
    {:else}
      <p class="small muted">Nobody has an API token.</p>
    {/if}
  </section>
{/if}

<Modal bind:open={createOpen} title="Create API token" icon="code">
  <form id="token-form" class="stack" onsubmit={create}>
    <label class="field">
      <span>Name</span>
      <input bind:value={form.name} maxlength="64" required placeholder="e.g. Backup script" autocomplete="off" />
    </label>
    <fieldset class="stack tight">
      <legend class="label">Access</legend>
      <div class="seg" role="radiogroup" aria-label="Access">
        <button type="button" class:on={form.scope === 'read'} role="radio" aria-checked={form.scope === 'read'} onclick={() => (form.scope = 'read')}
          >Read-only</button
        >
        <button type="button" class:on={form.scope === 'full'} role="radio" aria-checked={form.scope === 'full'} onclick={() => (form.scope = 'full')}
          >Full (your rights)</button
        >
      </div>
      <span class="hint">
        {form.scope === 'read'
          ? 'Sees servers, logs, players, backups and files, changes nothing.'
          : 'Can do what you can on servers: power, console, players, backups, config.'}
      </span>
    </fieldset>
    <fieldset class="stack tight">
      <legend class="label">Servers</legend>
      <div class="seg" role="radiogroup" aria-label="Servers">
        <button type="button" class:on={!form.someServers} role="radio" aria-checked={!form.someServers} onclick={() => (form.someServers = false)}
          >All servers</button
        >
        <button type="button" class:on={form.someServers} role="radio" aria-checked={form.someServers} onclick={() => (form.someServers = true)}
          >Only these</button
        >
      </div>
      {#if form.someServers}
        <div class="pick">
          {#each servers as s (s.id)}
            <label class="check">
              <input type="checkbox" checked={form.servers.includes(s.id)} onchange={(e) => toggleServer(s.id, e.currentTarget.checked)} />
              <span>{s.name} <span class="muted small">{s.node_name}</span></span>
            </label>
          {:else}
            <p class="small muted">No servers yet.</p>
          {/each}
        </div>
      {/if}
    </fieldset>
    <label class="field">
      <span>Expires</span>
      <select bind:value={form.expires_days}>
        <option value={30}>In 30 days</option>
        <option value={90}>In 90 days</option>
        <option value={365}>In a year</option>
        <option value={0}>Never</option>
      </select>
    </label>
  </form>
  {#if dialogError}<p class="error"><Icon name="alert" size={24} /> {dialogError}</p>{/if}
  {#snippet actions()}
    <button class="btn btn--ghost" onclick={() => (createOpen = false)}>Cancel</button>
    <button
      form="token-form"
      class="btn btn--primary"
      disabled={busy || !form.name.trim() || (form.someServers && !form.servers.length)}>Create token</button
    >
  {/snippet}
</Modal>

<Modal bind:open={secretOpen} title="Your new API token" icon="key" onclose={() => (secret = '')}>
  <div class="stack">
    <p>Copy it now. The panel stores only a hash and cannot show it again.</p>
    <CopyBlock label="Token" text={secret} />
    <p class="small muted">Send it as <code>Authorization: Bearer {secret.slice(0, 10)}…</code></p>
  </div>
  {#snippet actions()}
    <button class="btn btn--primary" onclick={() => (secretOpen = false)}>Done</button>
  {/snippet}
</Modal>

<style>
  .grow {
    flex: 1;
    display: grid;
    min-width: 0;
  }
  .list {
    list-style: none;
    margin: 0;
    padding: 0;
    display: grid;
    gap: var(--crt-space-2);
  }
  .list li {
    display: flex;
    gap: var(--crt-space-3);
    align-items: center;
    padding: 8px 8px 8px 12px;
    background: var(--crt-surface-2);
    border-radius: var(--crt-radius-md);
  }
  .list li.expired {
    opacity: 0.6;
  }
  .mcp {
    display: grid;
    gap: var(--crt-space-3);
    margin-top: var(--crt-space-4);
    padding-top: var(--crt-space-4);
    border-top: 2px solid var(--crt-border);
    min-width: 0;
  }
  .mcp h3 {
    margin: 0;
    gap: var(--crt-space-2);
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
  .pick {
    display: grid;
    gap: 6px;
    max-height: 200px;
    overflow-y: auto;
  }
  .check {
    display: flex;
    gap: 10px;
    align-items: center;
    cursor: pointer;
  }
  .check input {
    width: 18px;
    height: 18px;
    margin: 0;
    accent-color: var(--crt-accent);
    flex: none;
  }
</style>
