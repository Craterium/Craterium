<script lang="ts">
  import { onMount } from 'svelte';
  import { get, post, put, message } from '#lib/api.ts';
  import Icon from '#lib/components/Icon.svelte';
  import Status from '#lib/components/Status.svelte';

  interface Release {
    version: string;
    tag: string;
    prerelease: boolean;
    url: string;
    published_at: string;
  }
  interface PanelStatus {
    current: string;
    latest: Release | null;
    checked_at: string | null;
    check_error?: string;
    prerelease: boolean;
    mode: 'binary' | 'docker' | 'none';
    blocked?: string;
    state: 'idle' | 'updating' | 'restarting' | 'failed';
    error?: string;
  }
  interface AgentStatus {
    node_id: string;
    name: string;
    online: boolean;
    version: string;
    latest?: string;
    mode?: string;
    blocked?: string;
    error?: string;
    started?: boolean;
  }
  interface UpdateView {
    panel: PanelStatus;
    agents: AgentStatus[];
  }

  let v = $state<UpdateView | null>(null);
  let busy = $state('');
  let error = $state('');
  let waiting = $state(false); // the panel restarts; poll until it answers with the new version

  const agentsBehind = $derived(v ? v.agents.filter((a) => a.online && a.latest && !a.blocked) : []);
  const panelBehind = $derived(!!v?.panel.latest && v.panel.mode !== 'none');
  const anything = $derived(panelBehind || agentsBehind.length > 0);

  // older panels answered agents: null, which crashed this card into a 500 page
  const norm = (x: UpdateView): UpdateView => ({ ...x, agents: x.agents ?? [] });

  async function load() {
    try {
      v = norm(await get<UpdateView>('/update'));
    } catch (e) {
      error = message(e);
    }
  }

  async function run(what: string, f: () => Promise<UpdateView>) {
    busy = what;
    error = '';
    try {
      v = norm(await f());
    } catch (e) {
      error = message(e);
    } finally {
      busy = '';
    }
  }

  const check = () => run('check', () => post<UpdateView>('/update/check', {}));
  const setPre = (on: boolean) => run('pre', () => put<UpdateView>('/update/settings', { prerelease: on }));

  async function updateAll() {
    const target = v?.panel.latest?.version;
    await run('apply', () => post<UpdateView>('/update/apply', { agents: agentsBehind.length > 0, panel: panelBehind }));
    if (error || !panelBehind || !target) return;
    waiting = true;
    // the panel downloads the release, then goes away while it restarts; wait
    // for the new version (a Docker image can take a few minutes to pull)
    for (let i = 0; i < 300; i++) {
      await new Promise((r) => setTimeout(r, 2000));
      let now: UpdateView;
      try {
        now = norm(await get<UpdateView>('/update'));
      } catch {
        continue; // restarting, or the reverse proxy answers 502 meanwhile
      }
      if (now.panel.current === target) {
        location.reload();
        return;
      }
      if (now.panel.state === 'failed') {
        // the download failed, or the new version did not start and the old one came back
        v = now;
        waiting = false;
        return;
      }
      v = now;
    }
    waiting = false;
    error = `The panel did not come back as ${target} within 10 minutes. Reload this page; if the panel stays unreachable, look at its log (docker logs craterium) or run the installer again.`;
  }

  const when = (s: string | null) => (s ? new Date(s).toLocaleString() : 'never');

  onMount(load);
</script>

<section class="card">
  <header class="row"><Icon name="download" size={36} duotone /><h2>Updates</h2></header>
  {#if !v}
    {#if error}<p class="error"><Icon name="alert" size={24} /> {error}</p>{:else}<Status state="starting" label="Loading" />{/if}
  {:else}
    <div class="versions">
      <div>
        <span class="small muted">Panel</span>
        <strong class="mono">{v.panel.current}</strong>
      </div>
      <div>
        <span class="small muted">Newest</span>
        {#if v.panel.latest}
          <strong class="mono">{v.panel.latest.version}</strong>
          <a class="small" href={v.panel.latest.url} target="_blank" rel="noopener noreferrer">What's new</a>
        {:else}
          <strong>{v.panel.checked_at ? 'Up to date' : 'Not checked yet'}</strong>
        {/if}
      </div>
    </div>
    <p class="small muted">Checked {when(v.panel.checked_at)}. Updates are signed; anything that does not verify is refused. Game servers keep running while the panel restarts.</p>
    {#if v.panel.check_error}<p class="error"><Icon name="alert" size={24} /> {v.panel.check_error}</p>{/if}
    {#if v.panel.blocked}<p class="note small"><Icon name="info" /> {v.panel.blocked}</p>{/if}
    {#if v.panel.state === 'failed' && v.panel.error}<p class="error"><Icon name="alert" size={24} /> The last update failed: {v.panel.error}</p>{/if}

    {#if v.agents.length}
      <table class="agents">
        <thead><tr><th>Node</th><th>Agent</th><th>Newest</th></tr></thead>
        <tbody>
          {#each v.agents as a (a.node_id)}
            <tr>
              <td>{a.name}</td>
              <td class="mono">{a.version || '–'}</td>
              <td>
                {#if !a.online}<span class="muted">offline</span>
                {:else if a.error}<span class="err">{a.error}</span>
                {:else if a.started}<Status state="starting" label={`updating to ${a.latest}`} />
                {:else if a.blocked}<span class="muted" title={a.blocked}>cannot update itself</span>
                {:else if a.latest}<span class="mono">{a.latest}</span>
                {:else}<span class="muted">up to date</span>{/if}
              </td>
            </tr>
          {/each}
        </tbody>
      </table>
    {/if}

    <label class="toggle">
      <input type="checkbox" role="switch" checked={v.panel.prerelease} disabled={!!busy} onchange={(e) => setPre(e.currentTarget.checked)} />
      <span>
        <strong>Offer release candidates</strong>
        <span class="hint block">Pre-releases get new features first and may have bugs.</span>
      </span>
    </label>

    {#if error}<p class="error"><Icon name="alert" size={24} /> {error}</p>{/if}
    <div class="row">
      {#if waiting || v.panel.state === 'restarting' || v.panel.state === 'updating'}
        <Status state="starting" label={v.panel.state === 'updating' ? 'Downloading and verifying…' : 'Restarting into the new version…'} />
        <span class="small muted">Game servers keep running. This page reloads by itself.</span>
      {:else}
        <button class="btn btn--primary" disabled={!anything || !!busy} onclick={updateAll}>
          <Icon name="download" />
          {#if panelBehind && agentsBehind.length}Update panel and {agentsBehind.length} {agentsBehind.length === 1 ? 'agent' : 'agents'}
          {:else if panelBehind}Update panel to {v.panel.latest?.version}
          {:else if agentsBehind.length}Update {agentsBehind.length} {agentsBehind.length === 1 ? 'agent' : 'agents'}
          {:else if v.panel.checked_at}Everything is up to date{:else}No update found yet{/if}
        </button>
        <button class="btn btn--ghost" disabled={!!busy} onclick={check}><Icon name="refresh" /> Check now</button>
        {#if busy === 'check'}<Status state="starting" label="Checking" />{/if}
        {#if busy === 'apply'}<Status state="starting" label="Downloading and verifying" />{/if}
      {/if}
    </div>
  {/if}
</section>

<style>
  .versions {
    display: flex;
    gap: 32px;
    flex-wrap: wrap;
  }
  .versions div {
    display: flex;
    flex-direction: column;
    gap: 2px;
  }
  .mono {
    font-family: var(--crt-font-mono);
  }
  .agents {
    width: 100%;
    border-collapse: collapse;
  }
  .agents th,
  .agents td {
    text-align: left;
    padding: 6px 8px;
    border-bottom: 2px solid var(--crt-border);
  }
  .agents th {
    font-weight: 600;
    color: var(--crt-text-3);
  }
  .err {
    color: var(--crt-status-error);
  }
</style>
