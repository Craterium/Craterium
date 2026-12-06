<script lang="ts">
  // Add or edit a notification channel. Secrets are never shown again after
  // saving: their fields stay empty, and only typing replaces them.
  import { post, patch, del, message, type Server } from '#lib/api.ts';
  import {
    blankInput,
    channelTypes,
    cleanInput,
    groupEvents,
    toInput,
    typeInfo,
    type Channel,
    type ChannelInput,
    type ChannelType,
    type EventInfo,
  } from '#lib/notifications.ts';
  import Icon from './Icon.svelte';
  import Modal from './Modal.svelte';

  let {
    open = $bindable(false),
    channel,
    events,
    servers,
    hasPanel,
    onsaved,
  }: {
    open?: boolean;
    channel: Channel | null;
    events: EventInfo[];
    servers: Server[];
    hasPanel: boolean;
    onsaved: (c: Channel | null, id: string) => void;
  } = $props();

  let type = $state<ChannelType>('discord');
  let f = $state<ChannelInput>(blankInput('discord', []));
  let someServers = $state(false);
  let busy = $state(false);
  let error = $state('');
  let confirmDelete = $state(false);

  const groups = $derived(groupEvents(events));
  const secrets = $derived(channel?.secrets ?? {});

  // reset the form each time the dialog opens
  let wasOpen = false;
  $effect(() => {
    if (open && !wasOpen) {
      error = '';
      confirmDelete = false;
      if (channel) {
        type = channel.type;
        f = toInput(channel);
      } else {
        type = 'discord';
        f = blankInput(type, events);
      }
      someServers = f.servers.length > 0;
    }
    wasOpen = open;
  });

  function pickType(t: ChannelType) {
    type = t;
    const keep = { events: f.events, servers: f.servers };
    f = { ...blankInput(t, events), ...keep };
  }

  function toggleEvent(t: string, on: boolean) {
    f.events = on ? [...f.events, t] : f.events.filter((x) => x !== t);
  }

  function toggleServer(id: string, on: boolean) {
    f.servers = on ? [...f.servers, id] : f.servers.filter((x) => x !== id);
  }

  function generateSecret() {
    const b = new Uint8Array(24);
    crypto.getRandomValues(b);
    f.secrets.hmac = Array.from(b, (x) => x.toString(16).padStart(2, '0')).join('');
    f.clear_secrets = f.clear_secrets.filter((k) => k !== 'hmac');
  }

  function clearSecret(k: string) {
    f.secrets[k] = '';
    if (!f.clear_secrets.includes(k)) f.clear_secrets = [...f.clear_secrets, k];
  }

  function placeholder(k: string, fallback = '') {
    if (f.clear_secrets.includes(k)) return 'Removed on save';
    const s = secrets[k];
    if (!s?.set) return fallback;
    return s.hint ? `Saved (${s.hint}); paste to replace` : 'Saved; type to replace';
  }

  async function save(e: SubmitEvent) {
    e.preventDefault();
    busy = true;
    error = '';
    const body = cleanInput({ ...f, servers: someServers ? f.servers : [] });
    try {
      let c: Channel;
      if (channel) {
        delete body.type;
        c = await patch<Channel>(`/notifications/channels/${channel.id}`, body);
      } else {
        c = await post<Channel>('/notifications/channels', { ...body, type });
      }
      onsaved(c, c.id);
      open = false;
    } catch (err) {
      error = message(err);
    } finally {
      busy = false;
    }
  }

  async function remove() {
    if (!channel) return;
    if (!confirmDelete) {
      confirmDelete = true;
      return;
    }
    busy = true;
    try {
      await del(`/notifications/channels/${channel.id}`);
      onsaved(null, channel.id);
      open = false;
    } catch (err) {
      error = message(err);
    } finally {
      busy = false;
    }
  }
</script>

<Modal bind:open title={channel ? `Edit ${channel.name}` : 'Add a notification channel'} icon={typeInfo(type).icon} wide>
  <form id="channel-form" class="form" onsubmit={save}>
    {#if !channel}
      <fieldset class="types">
        <legend class="label">Type</legend>
        {#each channelTypes as t (t.type)}
          {@const taken = t.type === 'panel' && hasPanel}
          <label class="type" class:on={type === t.type} class:taken>
            <input type="radio" name="type" value={t.type} checked={type === t.type} disabled={taken} onchange={() => pickType(t.type)} />
            <Icon name={t.icon} size={24} />
            <span>
              <strong>{t.label}</strong>
              <span class="small muted">{taken ? 'Already set up' : t.blurb}</span>
            </span>
          </label>
        {/each}
      </fieldset>
    {/if}

    <div class="grid2">
      <label class="field">
        <span>Name</span>
        <input bind:value={f.name} maxlength="64" required />
      </label>
      <label class="toggle on-off">
        <input type="checkbox" role="switch" bind:checked={f.enabled} />
        <span>Enabled</span>
      </label>
    </div>

    {#if type === 'panel'}
      <label class="field">
        <span>Who sees them</span>
        <select bind:value={f.config.audience}>
          <option value="all">Every user</option>
          <option value="admins">Admins only</option>
        </select>
        <span class="hint">Security and update alerts go to admins in any case.</span>
      </label>
    {:else if type === 'discord'}
      <label class="field">
        <span>Webhook URL</span>
        <input type="url" bind:value={f.secrets.url} placeholder={placeholder('url', 'https://discord.com/api/webhooks/…')} required={!secrets.url?.set} autocomplete="off" spellcheck="false" />
        <span class="hint">Discord: channel settings, Integrations, Webhooks, New Webhook, Copy Webhook URL.</span>
      </label>
      <label class="field">
        <span>Bot name <span class="hint">(optional)</span></span>
        <input bind:value={f.config.username} placeholder="Craterium" maxlength="80" />
      </label>
    {:else if type === 'ntfy'}
      <div class="grid2">
        <label class="field">
          <span>Server</span>
          <input type="url" bind:value={f.config.server} placeholder="https://ntfy.sh" spellcheck="false" />
        </label>
        <label class="field">
          <span>Topic</span>
          <input bind:value={f.secrets.topic} placeholder={placeholder('topic', 'craterium-alerts')} required={!secrets.topic?.set} autocomplete="off" spellcheck="false" />
        </label>
      </div>
      <label class="field">
        <span>Access token <span class="hint">(optional)</span></span>
        <span class="with-btn">
          <input type="password" bind:value={f.secrets.token} placeholder={placeholder('token', 'tk_…')} autocomplete="new-password" />
          {#if secrets.token?.set}<button type="button" class="btn btn--ghost btn--sm" onclick={() => clearSecret('token')}>Remove</button>{/if}
        </span>
        <span class="hint">On ntfy.sh anyone who knows the topic can read it: pick a long, random one, or use a token on your own server.</span>
      </label>
    {:else if type === 'pushover'}
      <div class="grid2">
        <label class="field">
          <span>User or group key</span>
          <input bind:value={f.secrets.user} placeholder={placeholder('user', '30 letters and digits')} required={!secrets.user?.set} autocomplete="off" spellcheck="false" />
        </label>
        <label class="field">
          <span>Application API token</span>
          <input type="password" bind:value={f.secrets.token} placeholder={placeholder('token', '30 letters and digits')} required={!secrets.token?.set} autocomplete="new-password" />
        </label>
      </div>
      <span class="hint">
        The user key is on your Pushover dashboard. For the token, create an application there (Your Applications, Create an Application). Errors arrive with high
        priority, warnings normal, the rest quietly. Pushover is a hosted service; ntfy is the self-hosted alternative.
      </span>
      <label class="field">
        <span>Devices <span class="hint">(optional)</span></span>
        <input bind:value={f.config.device} placeholder="All devices" spellcheck="false" />
        <span class="hint">Device names, separated by commas.</span>
      </label>
    {:else if type === 'webhook'}
      <label class="field">
        <span>URL</span>
        <input type="url" bind:value={f.secrets.url} placeholder={placeholder('url', 'https://example.com/hooks/craterium')} required={!secrets.url?.set} autocomplete="off" spellcheck="false" />
        <span class="hint">Gets a JSON POST per notification (version, type, severity, title, message, server, node, link, count, at).</span>
      </label>
      <label class="field">
        <span>Signing secret <span class="hint">(optional)</span></span>
        <span class="with-btn">
          <input type="password" bind:value={f.secrets.hmac} placeholder={placeholder('hmac', 'At least 16 characters')} autocomplete="new-password" />
          <button type="button" class="btn btn--ghost btn--sm" onclick={generateSecret}>Generate</button>
          {#if secrets.hmac?.set}<button type="button" class="btn btn--ghost btn--sm" onclick={() => clearSecret('hmac')}>Remove</button>{/if}
        </span>
        <span class="hint">
          Adds <code>X-Craterium-Signature: sha256=…</code>, the HMAC-SHA256 of <code>&lt;X-Craterium-Timestamp&gt;.&lt;body&gt;</code>. Copy a generated secret now; it is not shown
          again.
        </span>
      </label>
    {:else if type === 'email'}
      <div class="grid3">
        <label class="field wide">
          <span>SMTP server</span>
          <input bind:value={f.config.host} placeholder="smtp.example.com" required spellcheck="false" />
        </label>
        <label class="field">
          <span>Security</span>
          <select bind:value={f.config.security}>
            <option value="starttls">STARTTLS</option>
            <option value="tls">TLS</option>
            <option value="none" disabled={!f.allow_private}>None (LAN only)</option>
          </select>
        </label>
        <label class="field">
          <span>Port</span>
          <input type="number" bind:value={f.config.port} min="1" max="65535" placeholder={f.config.security === 'tls' ? '465' : f.config.security === 'none' ? '25' : '587'} />
        </label>
      </div>
      <div class="grid2">
        <label class="field">
          <span>User name <span class="hint">(optional)</span></span>
          <input bind:value={f.config.username} autocomplete="off" spellcheck="false" />
        </label>
        <label class="field">
          <span>Password</span>
          <span class="with-btn">
            <input type="password" bind:value={f.secrets.password} placeholder={placeholder('password')} autocomplete="new-password" />
            {#if secrets.password?.set}<button type="button" class="btn btn--ghost btn--sm" onclick={() => clearSecret('password')}>Remove</button>{/if}
          </span>
        </label>
      </div>
      <div class="grid2">
        <label class="field">
          <span>From</span>
          <input bind:value={f.config.from} placeholder="Craterium &lt;panel@example.com&gt;" required spellcheck="false" />
        </label>
        <label class="field">
          <span>To</span>
          <input bind:value={f.config.to} placeholder="ops@example.com, alex@example.com" required spellcheck="false" />
        </label>
      </div>
    {/if}

    {#if type !== 'panel' && type !== 'pushover'}
      <label class="toggle">
        <input type="checkbox" role="switch" bind:checked={f.allow_private} />
        <span>
          Allow private network targets
          <span class="hint block">Lets this channel reach loopback and LAN addresses (and plain http), e.g. a self-hosted ntfy or mail server. Off, such addresses are refused, also after DNS and redirects.</span>
        </span>
      </label>
    {/if}

    <fieldset class="events">
      <legend class="label">Events</legend>
      <div class="quick">
        <button type="button" class="btn btn--ghost btn--sm" onclick={() => (f.events = events.filter((e) => e.default).map((e) => e.type))}>Defaults</button>
        <button type="button" class="btn btn--ghost btn--sm" onclick={() => (f.events = events.map((e) => e.type))}>All</button>
        <button type="button" class="btn btn--ghost btn--sm" onclick={() => (f.events = [])}>None</button>
      </div>
      <div class="groups">
        {#each groups as g (g.group)}
          <div class="group">
            <h4>{g.group}</h4>
            {#each g.events as ev (ev.type)}
              <label class="check">
                <input type="checkbox" checked={f.events.includes(ev.type)} onchange={(e) => toggleEvent(ev.type, e.currentTarget.checked)} />
                <span>{ev.label}</span>
              </label>
            {/each}
          </div>
        {/each}
      </div>
    </fieldset>

    <fieldset class="servers">
      <legend class="label">Servers</legend>
      <div class="seg" role="radiogroup" aria-label="Servers">
        <button type="button" class:on={!someServers} role="radio" aria-checked={!someServers} onclick={() => (someServers = false)}>All servers</button>
        <button type="button" class:on={someServers} role="radio" aria-checked={someServers} onclick={() => (someServers = true)}>Only these</button>
      </div>
      {#if someServers}
        {#if servers.length}
          <div class="pick">
            {#each servers as s (s.id)}
              <label class="check">
                <input type="checkbox" checked={f.servers.includes(s.id)} onchange={(e) => toggleServer(s.id, e.currentTarget.checked)} />
                <span>{s.name} <span class="muted small">{s.node_name}</span></span>
              </label>
            {/each}
          </div>
        {:else}
          <p class="small muted">No servers yet.</p>
        {/if}
      {/if}
      <span class="hint">Applies to server events. Node, panel and security events always go to the channel.</span>
    </fieldset>

    {#if error}<p class="error"><Icon name="alert" size={24} /> {error}</p>{/if}
  </form>

  {#snippet actions()}
    {#if channel}
      <button type="button" class="btn btn--danger" onclick={remove} disabled={busy}>
        <Icon name="trash" size={24} />
        {confirmDelete ? 'Delete for good?' : 'Delete'}
      </button>
      <span class="spacer"></span>
    {/if}
    <button type="button" class="btn btn--ghost" onclick={() => (open = false)}>Cancel</button>
    <button type="submit" form="channel-form" class="btn btn--primary" disabled={busy}>{channel ? 'Save' : 'Add channel'}</button>
  {/snippet}
</Modal>

<style>
  .form {
    display: grid;
    gap: var(--crt-space-4);
  }
  fieldset {
    margin: 0;
    padding: 0;
    border: 0;
    min-width: 0;
    display: grid;
    gap: var(--crt-space-3);
  }
  legend {
    padding: 0;
    margin-bottom: var(--crt-space-2);
  }
  .types {
    grid-template-columns: repeat(auto-fit, minmax(200px, 1fr));
  }
  .types legend {
    grid-column: 1 / -1;
  }
  .type {
    display: grid;
    grid-template-columns: auto minmax(0, 1fr);
    gap: var(--crt-space-3);
    align-items: start;
    padding: var(--crt-space-3);
    border: 2px solid var(--crt-border-strong);
    border-radius: var(--crt-radius-md);
    background: var(--crt-surface-2);
    cursor: pointer;
  }
  .type input {
    position: absolute;
    opacity: 0;
    pointer-events: none;
  }
  .type span {
    display: grid;
    gap: 2px;
  }
  .type.on {
    border-color: var(--crt-accent);
    box-shadow: var(--crt-shadow-pop);
  }
  .type.on :global(.icon) {
    color: var(--crt-accent);
  }
  .type:has(input:focus-visible) {
    outline: 2px solid var(--crt-focus);
    outline-offset: 2px;
  }
  .type.taken {
    opacity: 0.5;
    cursor: not-allowed;
  }
  .grid2 {
    display: grid;
    gap: var(--crt-space-4);
    grid-template-columns: repeat(auto-fit, minmax(220px, 1fr));
    align-items: end;
  }
  .grid3 {
    display: grid;
    gap: var(--crt-space-4);
    grid-template-columns: 2fr 1fr 1fr;
  }
  .on-off {
    min-height: 44px;
  }
  .with-btn {
    display: flex;
    flex-wrap: wrap;
    gap: var(--crt-space-2);
    align-items: center;
  }
  .with-btn input {
    flex: 1 1 200px;
    width: auto;
    min-width: 0;
  }
  .quick {
    display: flex;
    gap: 4px;
    flex-wrap: wrap;
  }
  .groups {
    display: grid;
    gap: var(--crt-space-4);
    grid-template-columns: repeat(auto-fit, minmax(200px, 1fr));
  }
  .group {
    display: grid;
    gap: 6px;
    align-content: start;
  }
  h4 {
    margin: 0;
    font-size: var(--crt-type-label-size);
    color: var(--crt-text-3);
    text-transform: uppercase;
    letter-spacing: 0.06em;
    font-weight: 500;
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
  .pick {
    display: grid;
    gap: 6px;
    max-height: 200px;
    overflow-y: auto;
    padding: var(--crt-space-3);
    border: 2px solid var(--crt-border);
    border-radius: var(--crt-radius-md);
    background: var(--crt-surface-2);
  }
  .seg {
    justify-self: start;
  }
  @media (max-width: 560px) {
    .grid3 {
      grid-template-columns: 1fr 1fr;
    }
    .grid3 .wide {
      grid-column: 1 / -1;
    }
  }
</style>
