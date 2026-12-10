<script lang="ts">
  // Settings, Bedrock (Geyser): the panel's one Geyser for Bedrock players. Admins only.
  import { onMount } from 'svelte';
  import { get, post, put, message } from '#lib/api.ts';
  import { firewallPorts, mediaPort, runtimeLabel, statusState, type GeyserStatus, type GeyserTransport } from '#lib/bedrock.ts';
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
      default:
        return st.enabled ? 'Not running' : 'Off';
    }
  });

  // the jar download shows its progress: poll fast while it runs
  const downloading = $derived(busy === 'update' || st?.state === 'downloading');
  onMount(() => {
    load(true);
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
  <header class="row"><Icon name="phone" size={36} duotone /><h2>Bedrock (Geyser)</h2></header>
  <p class="small muted">
    One Geyser on this host lets Bedrock players (phones, tablets, consoles, Windows) join your servers. They type the same hostname as Java players;
    servers take them once "Bedrock players" is on in the server's settings.
  </p>

  {#if unavailable}
    <p class="note small"><Icon name="info" /> {unavailable}</p>
  {:else if st}
    <div class="facts">
      <div>
        <span class="small muted">State</span>
        <Status state={shown} label={stateLabel} />
      </div>
      <div>
        <span class="small muted">Geyser</span>
        <strong class="mono">{st.version || 'not downloaded'}</strong>
      </div>
      <div>
        <span class="small muted">Newest</span>
        <strong class="mono">{st.latest || '–'}</strong>
      </div>
      {#if st.runtime}
        <div>
          <span class="small muted">Runs as</span>
          <strong>{runtimeLabel(st.runtime)}</strong>
        </div>
      {/if}
    </div>
    {#if st.error}<p class="error"><Icon name="alert" size={24} /> {st.error}</p>{/if}
    {#if st.next_restart}<p class="small muted">Restarting at {new Date(st.next_restart).toLocaleTimeString()} (attempt {st.restarts}).</p>{/if}
    {#if st.proxy_off}<p class="note small"><Icon name="info" /> The built-in proxy is off (<code>proxy.enabled = false</code>). Geyser connects through it.</p>{/if}

    <label class="toggle">
      <input type="checkbox" role="switch" bind:checked={enabled} />
      <span>
        <strong>Run Geyser</strong>
        <span class="hint block">Downloads Geyser from GeyserMC (checksum verified) and keeps it running; it is restarted if it crashes.</span>
      </span>
    </label>

    <fieldset disabled={!enabled}>
      <div class="grid2">
        <label class="field">
          <span>Bedrock port</span>
          <input type="number" bind:value={port} min="1" max="65535" required />
          <span class="hint">What players enter as the port. 19132 is the default every client fills in.</span>
        </label>
        <label class="field">
          <span>RAM</span>
          <div class="row"><input type="number" bind:value={memory} min="256" max="16384" step="128" required class="num" /><span class="muted">MB</span></div>
          <span class="hint">About 1 GB is plenty for a few dozen players.</span>
        </label>
      </div>
      <div class="field">
        <span>Connections</span>
        <div class="seg narrow" role="radiogroup" aria-label="Connections">
          <button type="button" role="radio" aria-checked={transport === 'both'} class:on={transport === 'both'} onclick={() => (transport = 'both')}>NetherNet + RakNet</button>
          <button type="button" role="radio" aria-checked={transport === 'nethernet'} class:on={transport === 'nethernet'} onclick={() => (transport = 'nethernet')}>NetherNet only</button>
        </div>
        <span class="hint">
          NetherNet is how current Bedrock clients connect; RakNet keeps older clients and tools working. Both use the Bedrock port; NetherNet also needs its own UDP port.
        </span>
      </div>
      <label class="field">
        <span>NetherNet port (UDP)</span>
        <input type="number" bind:value={webrtc} min="0" max="65535" class="num" />
        <span class="hint">0 = automatic ({autoMedia}).</span>
      </label>
      <label class="field">
        <span>Server list text</span>
        <textarea bind:value={motd} rows="2" maxlength="160" placeholder="The panel's name"></textarea>
        <span class="hint">Shown in the Bedrock server list, two lines at most. &amp;a-style color codes work. The player count is the sum over servers with Bedrock players.</span>
      </label>
    </fieldset>

    <div class="how">
      <p class="small"><Icon name="firewall" /> Open <strong class="mono">{ports}</strong> in the firewall of this host.</p>
      <p class="small">
        <Icon name="console" /> Consoles (Xbox, PlayStation, Switch) cannot add servers: use a BedrockConnect DNS, then enter the server's hostname and port
        <strong class="mono">{port}</strong>.
        <a href="/api/v1/bedrock/bedrockconnect.json" download>BedrockConnect server list</a>
      </p>
    </div>

    {#if error}<p class="error"><Icon name="alert" size={24} /> {error}</p>{/if}
    <div class="row">
      <button class="btn btn--primary" disabled={!!busy || !dirty}>Save</button>
      {#if st.update_available && st.latest}
        <button type="button" class="btn btn--secondary" disabled={!!busy} onclick={update}><Icon name="download" /> Update to {st.latest}</button>
      {/if}
      {#if st.enabled}
        <button type="button" class="btn btn--ghost" disabled={!!busy} onclick={restart}><Icon name="restart" /> Restart</button>
      {/if}
      <button type="button" class="btn btn--ghost" onclick={() => ((showLog = !showLog), showLog && loadLog())}>
        <Icon name="logs" /> {showLog ? 'Hide log' : 'Log'}
      </button>
      {#if busy === 'update' && !st.progress}<Status state="starting" label="Downloading and verifying" />{/if}
      {#if busy === 'save'}<Status state="starting" label="Saving" />{/if}
      {#if saved}<Status state="running" label="Saved" />{/if}
    </div>
    {#if downloading}
      <div class="dl"><ProgressBar progress={st.progress} label={st.progress?.label ?? 'Downloading Geyser'} /></div>
    {/if}
    {#if showLog}
      <pre class="log" bind:this={logEl}>{log.length ? log.join('\n') : 'Nothing logged yet.'}</pre>
    {/if}
  {:else if error}
    <p class="error"><Icon name="alert" size={24} /> {error}</p>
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
    max-width: 120px;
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
    margin: 0;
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
