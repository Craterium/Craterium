<script lang="ts">
  // Settings, Bedrock (Geyser): the panel's one Geyser for Bedrock players. Admins only.
  import { onMount } from 'svelte';
  import { get, post, put, message } from '#lib/api.ts';
  import { firewallPorts, mediaPort, runtimeLabel, statusState, type GeyserPlugin, type GeyserStatus, type GeyserTransport } from '#lib/bedrock.ts';
  import Icon from '#lib/components/Icon.svelte';
  import Status from '#lib/components/Status.svelte';
  import ProgressBar from '#lib/components/ProgressBar.svelte';

  let st = $state<GeyserStatus | null>(null);
  let error = $state('');
  let busy = $state('');
  let saved = $state(false);
  let unavailable = $state('');

  // form
  let enabled = $state(false);
  let port = $state(19132);
  let transport = $state<GeyserTransport>('both');
  let webrtc = $state(0);
  let motd = $state('');
  let memory = $state(1024);

  let plugins = $state<GeyserPlugin[]>([]);
  let showLog = $state(false);
  let log = $state<string[]>([]);
  let logEl = $state<HTMLPreElement | null>(null);

  function fill(s: GeyserStatus) {
    enabled = s.enabled;
    port = s.port;
    transport = s.transport;
    webrtc = s.webrtc_port;
    motd = s.motd;
    memory = s.memory_mb;
  }

  async function load(first = false) {
    try {
      const s = await get<GeyserStatus>('/settings/geyser');
      st = s;
      if (first) fill(s);
      error = '';
    } catch (e) {
      if (first) unavailable = message(e);
      else error = message(e);
    }
    if (showLog) loadLog();
  }

  // servers with a Geyser of their own; asks every server's node, so not polled
  async function loadPlugins() {
    try {
      plugins = await get<GeyserPlugin[]>('/settings/geyser/plugins');
    } catch {
      plugins = []; // only a hint
    }
  }

  async function loadLog() {
    try {
      const r = await get<{ lines: string[] }>('/settings/geyser/log');
      const atEnd = !logEl || logEl.scrollTop + logEl.clientHeight >= logEl.scrollHeight - 8;
      log = r.lines;
      if (atEnd) queueMicrotask(() => logEl && (logEl.scrollTop = logEl.scrollHeight));
    } catch (e) {
      log = ['Could not load the log: ' + message(e)];
    }
  }

  async function run(what: string, f: () => Promise<GeyserStatus>) {
    busy = what;
    error = '';
    try {
      st = await f();
      if (what === 'save') {
        fill(st);
        loadPlugins();
        saved = true;
        setTimeout(() => (saved = false), 2000);
      }
    } catch (e) {
      error = message(e);
    } finally {
      busy = '';
    }
  }

  const save = (e: SubmitEvent) => {
    e.preventDefault();
    run('save', () => put<GeyserStatus>('/settings/geyser', { enabled, port, transport, webrtc_port: webrtc, motd, memory_mb: memory }));
  };
  const update = () => run('update', () => post<GeyserStatus>('/settings/geyser/update', {}));
  const restart = () => run('restart', () => post<GeyserStatus>('/settings/geyser/restart', {}));

  const ports = $derived(firewallPorts({ port, transport, webrtc_port: webrtc }));
  const autoMedia = $derived(mediaPort({ port, transport, webrtc_port: 0 }));
  const dirty = $derived(
    !!st && (enabled !== st.enabled || port !== st.port || transport !== st.transport || webrtc !== st.webrtc_port || motd !== st.motd || memory !== st.memory_mb),
  );
  const shown = $derived(st ? statusState(st.state) : 'stopped');
  const stateLabel = $derived.by(() => {
    if (!st) return '';
    switch (st.state) {
      case 'disabled':
        return 'Off';
      case 'downloading':
        return 'Downloading Geyser';
      case 'running':
        return 'Running';
      case 'starting':
        return 'Starting';
      case 'stopping':
        return 'Stopping';
      case 'crashed':
        return 'Crashed';
      case 'blocked':
        return 'Port in use';
      default:
        return st.enabled ? 'Not running' : 'Off';
    }
  });

  // the jar download shows its progress: poll fast while it runs
  const downloading = $derived(busy === 'update' || st?.state === 'downloading');
  onMount(() => {
    load(true);
    loadPlugins();
  });
  // re-armed when a download starts or ends
  $effect(() => {
    const every = downloading ? 1000 : 4000;
    let stop = false;
    let t: ReturnType<typeof setTimeout>;
    const tick = () => {
      t = setTimeout(async () => {
        await load();
        if (!stop) tick();
      }, every);
    };
    tick();
    return () => {
      stop = true;
      clearTimeout(t);
    };
  });
</script>

<form class="card" onsubmit={save}>
  <header class="top">
    <div class="row"><Icon name="phone" size={36} duotone /><h2>Bedrock (Geyser)</h2></div>
    {#if st}<Status state={shown} label={stateLabel} />{/if}
  </header>
  <p class="small muted">
    One Geyser on this host lets Bedrock players (phones, tablets, consoles, Windows) join your servers with the same hostname as Java players. Turn on "Bedrock
    players" in the settings of each server that should take them.
  </p>

  {#if unavailable}
    <p class="note small"><Icon name="info" /> {unavailable}</p>
  {:else if st}
    {#if st.conflicts?.length}
      <div class="problem" role="alert">
        <strong><Icon name="alert" size={24} /> Geyser cannot start: its port is taken</strong>
        {#each st.conflicts as c (c.port + c.protocol)}
          <div>
            <p>{c.text}</p>
            {#if c.fix}<p class="muted">{c.fix}</p>{/if}
          </div>
        {/each}
        <p class="small muted">The panel looks again every 15 seconds and starts Geyser once the port is free.</p>
        <div class="row">
          {#each [...new Map(st.conflicts.filter((c) => c.holder.server_id).map((c) => [c.holder.server_id, c])).values()] as c (c.holder.server_id)}
            <a class="btn btn--secondary" href="/servers/{c.holder.server_id}"><Icon name="server" /> Open {c.server_name}</a>
          {/each}
          {#if st.suggested_port}
            <button type="button" class="btn btn--ghost" onclick={() => ((port = st!.suggested_port!), (webrtc = 0))}>Fill in free port {st.suggested_port}</button>
          {/if}
        </div>
      </div>
    {:else if st.error}
      <p class="error"><Icon name="alert" size={24} /> {st.error}</p>
      {#if st.next_restart}<p class="small muted">Trying again at {new Date(st.next_restart).toLocaleTimeString()} (attempt {st.restarts}).</p>{/if}
    {/if}
    {#if st.proxy_off}<p class="note small"><Icon name="info" /> The built-in proxy is off (<code>proxy.enabled = false</code>). Geyser connects through it.</p>{/if}

    {#if plugins.length && enabled}
      <div class="warn">
        <strong><Icon name="alert" /> Geyser is also installed on {plugins.length === 1 ? 'a server' : `${plugins.length} servers`}</strong>
        <p class="small muted">This Geyser already covers all servers, so remove these and restart the server. Keep Floodgate: Bedrock players need it.</p>
        <ul>
          {#each plugins as p (p.server_id)}
            <li>
              <a href="/servers/{p.server_id}">{p.server_name}</a>
              <span class="mono small">{p.file}</span>
              <span class="small" class:muted={!p.conflict}>port {p.port}{p.conflict ? ', same as here' : ''}</span>
            </li>
          {/each}
        </ul>
      </div>
    {/if}

    <label class="toggle">
      <input type="checkbox" role="switch" bind:checked={enabled} />
      <span>
        <strong>Run Geyser</strong>
        <span class="hint block">Downloaded from GeyserMC (checksum verified), kept running and restarted if it crashes.</span>
      </span>
    </label>

    <fieldset disabled={!enabled}>
      <label class="field">
        <span>Bedrock port</span>
        <input type="number" bind:value={port} min="1" max="65535" required class="num" />
        <span class="hint">19132 is filled in on every Bedrock client. With another port, players have to type it.</span>
      </label>
      <label class="field">
        <span>Server list text</span>
        <textarea bind:value={motd} rows="2" maxlength="160" placeholder="The panel's name"></textarea>
        <span class="hint">Two lines at most; &amp;a-style color codes work. The player count is the sum over servers with Bedrock players.</span>
      </label>
      <details>
        <summary>Advanced: connections, NetherNet port, RAM</summary>
        <div class="adv">
          <div class="field">
            <span>Connections</span>
            <div class="seg narrow" role="radiogroup" aria-label="Connections">
              <button type="button" role="radio" aria-checked={transport === 'both'} class:on={transport === 'both'} onclick={() => (transport = 'both')}>NetherNet + RakNet</button>
              <button type="button" role="radio" aria-checked={transport === 'nethernet'} class:on={transport === 'nethernet'} onclick={() => (transport = 'nethernet')}>NetherNet only</button>
            </div>
            <span class="hint">NetherNet is how current Bedrock clients connect; RakNet keeps older clients and tools working.</span>
          </div>
          <div class="grid2">
            <label class="field">
              <span>NetherNet port (UDP)</span>
              <input type="number" bind:value={webrtc} min="0" max="65535" />
              <span class="hint">0 = automatic ({autoMedia}).</span>
            </label>
            <label class="field">
              <span>RAM (MB)</span>
              <input type="number" bind:value={memory} min="256" max="16384" step="128" required />
              <span class="hint">1024 is plenty for a few dozen players.</span>
            </label>
          </div>
        </div>
      </details>
    </fieldset>

    {#if error}<p class="error"><Icon name="alert" size={24} /> {error}</p>{/if}
    <div class="row">
      <button class="btn btn--primary" disabled={!!busy || !dirty}>Save</button>
      {#if st.enabled}
        <button type="button" class="btn btn--ghost" disabled={!!busy} onclick={restart}><Icon name="restart" /> {st.state === 'running' ? 'Restart' : 'Try now'}</button>
      {/if}
      <button type="button" class="btn btn--ghost" onclick={() => ((showLog = !showLog), showLog && loadLog())}>
        <Icon name="logs" /> {showLog ? 'Hide log' : 'Log'}
      </button>
      {#if busy === 'save'}<Status state="starting" label="Saving" />{/if}
      {#if saved}<Status state="running" label="Saved" />{/if}
    </div>
    {#if showLog}
      <pre class="log" bind:this={logEl}>{log.length ? log.join('\n') : 'Nothing logged yet.'}</pre>
    {/if}

    {#if enabled}
      <div class="how">
        <strong>So players can join</strong>
        <p class="small"><Icon name="firewall" /> <span>Open <strong class="mono">{ports}</strong> in the firewall of this host.</span></p>
        <p class="small">
          <Icon name="console" />
          <span>
            Consoles (Xbox, PlayStation, Switch) cannot add servers: use a BedrockConnect DNS, then enter the server's hostname and port
            <strong class="mono">{port}</strong>. <a href="/api/v1/bedrock/bedrockconnect.json" download>BedrockConnect server list</a>
          </span>
        </p>
      </div>
    {/if}

    <div class="version">
      <span class="small muted">
        {st.version ? `Geyser ${st.version}` : 'Geyser is not downloaded yet'}{st.version && !st.update_available && st.latest ? ', up to date' : ''}{st.runtime
          ? `. Runs as: ${runtimeLabel(st.runtime)}.`
          : ''}
      </span>
      {#if st.update_available && st.latest}
        <button type="button" class="btn btn--secondary" disabled={!!busy} onclick={update}><Icon name="download" /> Update to {st.latest}</button>
      {/if}
      {#if busy === 'update' && !st.progress}<Status state="starting" label="Downloading and verifying" />{/if}
    </div>
    {#if downloading}
      <div class="dl"><ProgressBar progress={st.progress} label={st.progress?.label ?? 'Downloading Geyser'} /></div>
    {/if}
  {:else if error}
    <p class="error"><Icon name="alert" size={24} /> {error}</p>
  {:else}
    <Status state="starting" label="Loading" />
  {/if}
</form>

<style>
  .top {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: var(--crt-space-3);
    flex-wrap: wrap;
  }
  .problem,
  .warn {
    display: grid;
    gap: var(--crt-space-3);
    padding: var(--crt-space-4);
    border: 2px solid var(--crt-status-error);
    border-radius: var(--crt-radius-md);
    background: color-mix(in srgb, var(--crt-status-error) 12%, transparent);
    overflow-wrap: anywhere;
  }
  .warn {
    gap: var(--crt-space-2);
    border-color: var(--crt-status-warning);
    background: color-mix(in srgb, var(--crt-status-warning) 12%, transparent);
  }
  .problem p,
  .warn p {
    margin: 0;
  }
  .problem > strong,
  .warn > strong {
    display: flex;
    align-items: center;
    gap: var(--crt-space-2);
  }
  .warn ul {
    display: grid;
    gap: var(--crt-space-1);
    margin: 0;
    padding: 0;
    list-style: none;
  }
  .warn li {
    display: flex;
    flex-wrap: wrap;
    align-items: baseline;
    gap: 0 var(--crt-space-3);
  }
  summary {
    min-height: 44px;
    display: list-item;
    align-content: center;
    cursor: pointer;
    font-weight: 600;
  }
  .adv {
    display: grid;
    gap: var(--crt-space-4);
    padding-top: var(--crt-space-2);
  }
  .version {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: var(--crt-space-3);
  }
  .mono {
    font-family: var(--crt-font-mono);
  }
  .grid2 {
    display: grid;
    gap: var(--crt-space-4);
    grid-template-columns: repeat(auto-fit, minmax(200px, 1fr));
  }
  .num {
    max-width: 160px;
  }
  .narrow {
    justify-self: start;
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
    display: flex;
    align-items: flex-start;
    gap: var(--crt-space-2);
    margin: 0;
  }
  .how p :global(.icon) {
    flex: none;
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
  .dl {
    max-width: 520px;
  }
</style>
