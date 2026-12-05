<script lang="ts">
  // Files tab, "SFTP access": opt-in per server, with a login of its own.
  // Admins for every server, operators for Docker servers; viewers never see it.
  import { get, post, put, message } from '#lib/api.ts';
  import { sftpCommand, sftpURL, type ServerSftp } from '#lib/sftp.ts';
  import Icon from '#lib/components/Icon.svelte';
  import Status from '#lib/components/Status.svelte';
  import CopyText from '#lib/components/CopyText.svelte';
  import CopyBlock from '#lib/components/CopyBlock.svelte';
  import Modal from '#lib/components/Modal.svelte';

  let { serverID }: { serverID: string } = $props();

  let s = $state<ServerSftp | null>(null);
  let error = $state('');
  let busy = $state(false);
  let password = $state(''); // shown once, until dismissed
  let keysText = $state('');
  let keysError = $state('');
  let keysSaved = $state(false);
  let resetOpen = $state(false);
  let loadedFor = '';

  async function load() {
    try {
      s = await get<ServerSftp>(`/servers/${serverID}/sftp`);
      keysText = s.authorized_keys;
      error = '';
    } catch (e) {
      error = message(e);
    }
  }
  $effect(() => {
    if (loadedFor === serverID) return;
    loadedFor = serverID;
    password = '';
    load();
  });

  async function run(f: () => Promise<ServerSftp>) {
    busy = true;
    error = '';
    try {
      s = await f();
      keysText = s.authorized_keys;
      if (s.password) password = s.password;
      if (!s.enabled) password = '';
    } catch (e) {
      error = message(e);
    } finally {
      busy = false;
    }
  }

  const setEnabled = (enabled: boolean) => run(() => put<ServerSftp>(`/servers/${serverID}/sftp`, { enabled }));
  const resetPassword = () => ((resetOpen = false), run(() => post<ServerSftp>(`/servers/${serverID}/sftp/password`)));

  async function saveKeys(e: SubmitEvent) {
    e.preventDefault();
    busy = true;
    keysError = '';
    keysSaved = false;
    try {
      s = await put<ServerSftp>(`/servers/${serverID}/sftp/keys`, { authorized_keys: keysText });
      keysText = s.authorized_keys;
      keysSaved = true;
    } catch (e) {
      keysError = message(e);
    } finally {
      busy = false;
    }
  }

  const keysDirty = $derived(!!s && keysText.trim() !== s.authorized_keys.trim());
  const ready = $derived(!!s && s.enabled && !!s.username && !!s.host && !!s.port);
</script>

{#if s && (s.can_manage || s.reason)}
  <section class="card sftp" aria-labelledby="sftp-title">
    <h2 id="sftp-title"><Icon name="transfer" /> SFTP access</h2>
    {#if !s.can_manage}
      <p class="note small"><Icon name="lock" /> {s.reason}</p>
    {:else if !s.available}
      <p class="note small"><Icon name="info" /> The panel's SFTP server is turned off (<code>[sftp] enabled = false</code> in the config).</p>
    {:else}
      <label class="toggle">
        <input type="checkbox" role="switch" checked={s.enabled} disabled={busy || (!s.enabled && !s.node_supported)} onchange={(e) => setEnabled(e.currentTarget.checked)} />
        <span>
          <strong>Allow SFTP for this server</strong>
          <span class="hint block">
            Upload worlds, plugins and mods with FileZilla, WinSCP or <code>sftp</code>. The login is this server's own, not a panel account, and
            only reaches this server's folder. Turning it off ends open sessions at once.
          </span>
        </span>
      </label>
      {#if !s.node_supported && s.node_note}<p class="note small"><Icon name="info" /> {s.node_note}</p>{/if}

      {#if password}
        <div class="secret" role="status">
          <p class="small"><Icon name="key" /> <strong>New password.</strong> Copy it now: the panel only keeps a hash and cannot show it again.</p>
          <div class="pw"><CopyText text={password} /></div>
          <button class="btn btn--ghost btn--sm" onclick={() => (password = '')}><Icon name="check" /> I saved it</button>
        </div>
      {/if}

      {#if s.enabled}
        <dl class="facts">
          <dt>Host</dt>
          <dd>{#if s.host}<CopyText text={s.host} />{:else}<span class="muted">the panel's address</span>{/if}</dd>
          <dt>Port</dt>
          <dd><span class="mono">{s.port}</span> <span class="muted small">(SFTP, not FTP)</span></dd>
          <dt>Username</dt>
          <dd>{#if s.username}<CopyText text={s.username} />{/if}</dd>
          <dt>Password</dt>
          <dd>
            <span class="muted">{s.has_password ? 'set, shown only once' : 'none'}</span>
            <button class="btn btn--secondary btn--sm" disabled={busy} onclick={() => (resetOpen = true)}><Icon name="refresh" /> New password</button>
          </dd>
          <dt>Host key</dt>
          <dd><span class="mono fp">{s.fingerprint}</span></dd>
          <dt>Sessions</dt>
          <dd>{#if s.sessions > 0}<Status state="running" label="{s.sessions} open" />{:else}<span class="muted">none open</span>{/if}</dd>
        </dl>
        <details class="help">
          <summary>FileZilla keeps saying "Connecting…"?</summary>
          <ul class="small">
            <li>Pick <strong>SFTP</strong> as the protocol (or type <code>sftp://</code> before the host). Plain FTP does not work on this port.</li>
            <li>Open <code>{s.port}/tcp</code> in the firewall of the machine the panel runs on (and the router or provider firewall, if any).</li>
            {#if !s.host_set}
              <li>
                If <code>{s.host || "the panel's address"}</code> goes through Cloudflare's proxy (orange cloud) or a tunnel, only web traffic gets through.
                Connect to the server's IP or a DNS-only name instead, and set <code>public_host</code> under <code>[sftp]</code> in the config
                (<code>CRATERIUM_SFTP_PUBLIC_HOST</code> in Docker) so this card shows it.
              </li>
            {/if}
          </ul>
        </details>
        {#if ready}
          <CopyBlock label="Terminal" text={sftpCommand(s)} />
          <p class="hint">
            <strong>FileZilla:</strong> File, Site Manager, protocol <em>SFTP</em>, host <span class="mono">{s.host}</span>, port
            <span class="mono">{s.port}</span>, logon type <em>Normal</em>. Or paste <span class="mono">{sftpURL(s)}</span> into Quickconnect's host field.
            On the first connection, compare the host key with the one above.
          </p>
        {/if}
      {/if}

      <details class="keys" open={s.keys.length > 0}>
        <summary><Icon name="key" /> SSH keys {#if s.keys.length}<span class="muted small">({s.keys.length})</span>{/if}</summary>
        {#if s.keys.length}
          <ul class="keylist">
            {#each s.keys as k (k.fingerprint)}
              <li><span class="mono">{k.type}</span> <span class="mono fp">{k.fingerprint}</span> {#if k.comment}<span class="muted">{k.comment}</span>{/if}</li>
            {/each}
          </ul>
        {/if}
        <form class="stack" onsubmit={saveKeys}>
          <label class="field">
            <span>Public keys, one per line</span>
            <textarea bind:value={keysText} rows="4" spellcheck="false" placeholder="ssh-ed25519 AAAAC3Nza… me@laptop"></textarea>
            <span class="hint">These keys log in as {s.username ?? 'this server'} while SFTP is on, besides the password. Paste the <code>.pub</code> file, never the private key.</span>
          </label>
          {#if keysError}<p class="error"><Icon name="alert" size={24} /> {keysError}</p>{/if}
          <div class="row">
            <button class="btn btn--secondary" disabled={busy || !keysDirty}><Icon name="save" /> Save keys</button>
            {#if keysSaved && !keysDirty}<Status state="running" label="Saved" />{/if}
          </div>
        </form>
      </details>
    {/if}
    {#if error}<p class="error"><Icon name="alert" size={24} /> {error}</p>{/if}
  </section>

  <Modal bind:open={resetOpen} title="New SFTP password?" icon="key">
    <p>The current password stops working and open SFTP sessions are closed. SSH keys keep working.</p>
    {#snippet actions()}
      <button class="btn btn--ghost" onclick={() => (resetOpen = false)}>Cancel</button>
      <button class="btn btn--primary" disabled={busy} onclick={resetPassword}><Icon name="refresh" /> New password</button>
    {/snippet}
  </Modal>
{/if}

<style>
  .sftp {
    display: grid;
    gap: var(--crt-space-4);
    min-width: 0;
  }
  .sftp h2 {
    display: flex;
    gap: 8px;
    align-items: center;
    margin: 0;
  }
  .facts {
    display: grid;
    grid-template-columns: max-content minmax(0, 1fr);
    gap: 8px var(--crt-space-4);
    margin: 0;
    align-items: center;
  }
  .facts dt {
    color: var(--crt-text-3);
  }
  .facts dd {
    margin: 0;
    display: flex;
    gap: 8px;
    flex-wrap: wrap;
    align-items: center;
    min-width: 0;
    overflow-wrap: anywhere;
  }
  .mono,
  .pw {
    font-family: var(--crt-font-mono);
    font-size: var(--crt-type-code-size);
  }
  .fp {
    overflow-wrap: anywhere;
  }
  .secret {
    display: grid;
    gap: var(--crt-space-2);
    justify-items: start;
    padding: var(--crt-space-3);
    border: 2px solid var(--crt-accent);
    box-shadow: 4px 4px 0 var(--crt-accent);
    background: var(--crt-surface-2);
  }
  .secret p {
    margin: 0;
  }
  .secret p :global(.icon) {
    vertical-align: middle;
    margin-right: 4px;
  }
  .pw {
    max-width: 100%;
    padding: 6px 10px;
    border: 2px solid var(--crt-border-strong);
    background: var(--crt-surface-1);
    user-select: all;
    overflow-wrap: anywhere;
    min-width: 0;
  }
  .keys summary {
    display: flex;
    gap: 8px;
    align-items: center;
    cursor: pointer;
    font-weight: 600;
  }
  .keys[open] summary {
    margin-bottom: var(--crt-space-3);
  }
  .keylist {
    list-style: none;
    margin: 0 0 var(--crt-space-3);
    padding: 0;
    display: grid;
    gap: 6px;
  }
  .keylist li {
    display: flex;
    flex-wrap: wrap;
    gap: 8px;
    padding: 6px 10px;
    border: 2px solid var(--crt-border);
    min-width: 0;
  }
  textarea {
    font-family: var(--crt-font-mono);
    font-size: var(--crt-type-code-size);
    resize: vertical;
  }
  .help {
    margin: var(--crt-space-2) 0;
  }
  .help ul {
    margin: 4px 0 0;
    padding-left: 20px;
    display: grid;
    gap: 4px;
  }
</style>
