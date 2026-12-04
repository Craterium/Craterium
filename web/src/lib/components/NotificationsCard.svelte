<script lang="ts">
  // Settings, Notifications: channels (in-panel, Discord, ntfy, webhook,
  // email), which events and servers go where, a test per channel, the last
  // delivery state, and the panel-wide options. Admins only.
  import { onMount } from 'svelte';
  import { get, post, put, message, type Server } from '#lib/api.ts';
  import { ago } from '#lib/format.ts';
  import {
    channelHealth,
    ruleSummary,
    typeInfo,
    type Channel,
    type ChannelList,
    type EventInfo,
    type NotifySettings,
    type TestResult,
  } from '#lib/notifications.ts';
  import Icon from './Icon.svelte';
  import Status from './Status.svelte';
  import ChannelDialog from './ChannelDialog.svelte';

  let channels = $state<Channel[]>([]);
  let events = $state<EventInfo[]>([]);
  let servers = $state<Server[]>([]);
  let loaded = $state(false);
  let error = $state('');
  let tests = $state<Record<string, TestResult | 'busy'>>({});

  let opts = $state<NotifySettings>({ coalesce_minutes: 10, disk_percent: 90, login_threshold: 10 });
  let optsBusy = $state(false);
  let optsSaved = $state(false);

  let dialogOpen = $state(false);
  let editing = $state<Channel | null>(null);

  const serverNames = $derived(Object.fromEntries(servers.map((s) => [s.id, s.name])));

  async function load() {
    try {
      const [l, s, o] = await Promise.all([get<ChannelList>('/notifications/channels'), get<Server[]>('/servers'), get<NotifySettings>('/notifications/settings')]);
      channels = l.channels;
      events = l.events;
      servers = s;
      opts = o;
      error = '';
    } catch (e) {
      error = message(e);
    } finally {
      loaded = true;
    }
  }

  onMount(() => {
    load();
    // the last delivery state changes in the background
    const t = setInterval(async () => {
      try {
        channels = (await get<ChannelList>('/notifications/channels')).channels;
      } catch {
        // keep what is shown
      }
    }, 15000);
    return () => clearInterval(t);
  });

  async function test(c: Channel) {
    tests[c.id] = 'busy';
    try {
      const r = await post<TestResult>(`/notifications/channels/${c.id}/test`, {});
      tests[c.id] = r;
      if (r.channel) channels = channels.map((x) => (x.id === c.id ? r.channel! : x));
    } catch (e) {
      tests[c.id] = { ok: false, error: message(e) };
    }
  }

  function add() {
    editing = null;
    dialogOpen = true;
  }

  function edit(c: Channel) {
    editing = c;
    dialogOpen = true;
  }

  function saved(c: Channel | null, id: string) {
    if (!c) channels = channels.filter((x) => x.id !== id);
    else if (channels.some((x) => x.id === c.id)) channels = channels.map((x) => (x.id === c.id ? c : x));
    else channels = [...channels, c];
    delete tests[id];
  }

  async function saveOpts(e: SubmitEvent) {
    e.preventDefault();
    optsBusy = true;
    error = '';
    try {
      opts = await put<NotifySettings>('/notifications/settings', opts);
      optsSaved = true;
      setTimeout(() => (optsSaved = false), 2000);
    } catch (err) {
      error = message(err);
    } finally {
      optsBusy = false;
    }
  }
</script>

<section class="card" id="notifications">
  <header class="row">
    <Icon name="bell" size={36} duotone />
    <h2>Notifications</h2>
    <span class="spacer"></span>
    <button class="btn btn--secondary btn--sm" onclick={add} disabled={!loaded}><Icon name="plus" size={24} /> Add channel</button>
  </header>
  <p class="small muted">
    Where crashes, failed backups, offline nodes and sign-in alerts go. Each channel picks its events and, optionally, its servers. Bursts are combined: the same event of the same
    server is sent once per window, then summed up.
  </p>

  {#if error}<p class="error"><Icon name="alert" size={24} /> {error}</p>{/if}

  {#if loaded && !channels.length}
    <div class="empty">
      <Icon name="bell" size={48} duotone />
      <p>No channels. Add one to get notified.</p>
    </div>
  {:else}
    <ul class="channels">
      {#each channels as c (c.id)}
        {@const h = channelHealth(c)}
        {@const t = tests[c.id]}
        <li class:off={!c.enabled}>
          <div class="kind" aria-hidden="true"><Icon name={typeInfo(c.type).icon} size={24} /></div>
          <div class="main">
            <div class="name">
              <strong>{c.name}</strong>
              <span class="tag">{typeInfo(c.type).label}</span>
              {#if c.allow_private}<span class="tag warn" title="May send to loopback and private network addresses">private targets</span>{/if}
            </div>
            <span class="small muted">{ruleSummary(c, serverNames)}</span>
            <span class="small state">
              <Status state={h.state} label={h.label} />
              {#if h.state === 'error'}
                <span class="muted">{ago(c.last_error_at)}</span>
              {:else if c.last_success_at}
                <span class="muted">last sent {ago(c.last_success_at)} · {c.sent} sent{#if c.failed} · {c.failed} failed{/if}</span>
              {/if}
            </span>
            {#if h.state === 'error' && c.last_error}<p class="lasterr small">{c.last_error}</p>{/if}
            {#if t && t !== 'busy'}
              {#if t.ok}
                <p class="small"><Status state="running" label="Test sent" /></p>
              {:else}
                <p class="error"><Icon name="alert" size={24} /> Test failed: {t.error}</p>
              {/if}
            {/if}
          </div>
          <div class="actions">
            <button class="btn btn--ghost btn--sm" onclick={() => test(c)} disabled={t === 'busy' || !c.enabled} title={c.enabled ? 'Send a test notification' : 'Turn the channel on to test it'}>
              <Icon name="send" size={24} />
              {t === 'busy' ? 'Sending…' : 'Test'}
            </button>
            <button class="btn btn--secondary btn--sm" onclick={() => edit(c)}><Icon name="edit" size={24} /> Edit</button>
          </div>
        </li>
      {/each}
    </ul>
  {/if}

  <form class="opts" onsubmit={saveOpts}>
    <h3 class="sub"><Icon name="sliders" /> Options</h3>
    <div class="grid3">
      <label class="field">
        <span>Combine repeats for</span>
        <span class="unit"><input type="number" bind:value={opts.coalesce_minutes} min="0" max="1440" /> min</span>
        <span class="hint">0 sends every event.</span>
      </label>
      <label class="field">
        <span>Disk almost full at</span>
        <span class="unit"><input type="number" bind:value={opts.disk_percent} min="0" max="99" /> %</span>
        <span class="hint">Per node; 0 = off.</span>
      </label>
      <label class="field">
        <span>Failed sign-ins alert</span>
        <span class="unit"><input type="number" bind:value={opts.login_threshold} min="0" max="10000" /> in 15 min</span>
        <span class="hint">0 = off.</span>
      </label>
    </div>
    <div class="row">
      <button class="btn btn--primary" disabled={optsBusy}>Save options</button>
      {#if optsSaved}<Status state="running" label="Saved" />{/if}
    </div>
  </form>
</section>

<ChannelDialog bind:open={dialogOpen} channel={editing} {events} {servers} hasPanel={channels.some((c) => c.type === 'panel')} onsaved={saved} />

<style>
  .channels {
    list-style: none;
    margin: 0;
    padding: 0;
    display: grid;
    gap: var(--crt-space-3);
  }
  .channels li {
    display: grid;
    grid-template-columns: auto minmax(0, 1fr) auto;
    gap: var(--crt-space-3);
    align-items: start;
    padding: var(--crt-space-3) var(--crt-space-4);
    border: 2px solid var(--crt-border);
    border-radius: var(--crt-radius-md);
    background: var(--crt-surface-2);
  }
  .channels li.off .main > :not(.name) {
    opacity: 0.7;
  }
  .kind {
    width: 40px;
    height: 40px;
    display: grid;
    place-items: center;
    background: var(--crt-surface-1);
    border: 2px solid var(--crt-border-strong);
    border-radius: var(--crt-radius-sm);
    color: var(--crt-accent);
  }
  .main {
    display: grid;
    gap: 4px;
    min-width: 0;
  }
  .name {
    display: flex;
    flex-wrap: wrap;
    gap: 8px;
    align-items: center;
  }
  .name strong {
    overflow-wrap: anywhere;
  }
  .tag {
    font-family: var(--crt-font-mono);
    font-size: 12px;
    padding: 0 6px;
    border: 2px solid var(--crt-border-strong);
    border-radius: var(--crt-radius-sm);
    color: var(--crt-text-2);
  }
  .tag.warn {
    border-color: var(--crt-status-starting);
    color: var(--crt-text);
  }
  .state {
    display: flex;
    flex-wrap: wrap;
    gap: 8px;
    align-items: center;
  }
  .lasterr {
    font-family: var(--crt-font-mono);
    font-size: 12px;
    padding: 4px 8px;
    border-left: 4px solid var(--crt-status-error);
    background: var(--crt-surface-1);
    overflow-wrap: anywhere;
  }
  .actions {
    display: flex;
    gap: var(--crt-space-2);
    flex-wrap: wrap;
    justify-content: flex-end;
  }
  .opts {
    display: grid;
    gap: var(--crt-space-4);
    padding-top: var(--crt-space-4);
    border-top: 2px solid var(--crt-border);
  }
  .sub {
    display: flex;
    align-items: center;
    gap: 8px;
  }
  .grid3 {
    display: grid;
    gap: var(--crt-space-4);
    grid-template-columns: repeat(auto-fit, minmax(170px, 1fr));
  }
  .unit {
    display: flex;
    align-items: center;
    gap: 8px;
    color: var(--crt-text-2);
    font-size: var(--crt-type-small-size);
    white-space: nowrap;
  }
  .unit input {
    width: 96px;
  }
  @media (max-width: 560px) {
    .channels li {
      grid-template-columns: auto minmax(0, 1fr);
    }
    .actions {
      grid-column: 1 / -1;
      justify-content: flex-start;
    }
  }
</style>
