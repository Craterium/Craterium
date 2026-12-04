<script lang="ts">
  // Create-server wizard: software → version → resources → network → review,
  // with a live summary of the server on the side.
  import { goto } from '$app/navigation';
  import { onMount } from 'svelte';
  import { fly, fade } from 'svelte/transition';
  import { get, post, message, isUnverified, type Software, type Version, type Node, type Server } from '#lib/api.ts';
  import { ramAdvice, mb } from '#lib/servers.ts';
  import { bytes } from '#lib/format.ts';
  import UnverifiedConfirm from '#lib/components/UnverifiedConfirm.svelte';
  import Icon from '#lib/components/Icon.svelte';
  import Status from '#lib/components/Status.svelte';
  import UsageBar from '#lib/components/UsageBar.svelte';

  type Step = 'software' | 'version' | 'resources' | 'network' | 'review';
  const steps: { id: Step; label: string; icon: string }[] = [
    { id: 'software', label: 'Software', icon: 'package' },
    { id: 'version', label: 'Version', icon: 'tag' },
    { id: 'resources', label: 'Resources', icon: 'memory' },
    { id: 'network', label: 'Network', icon: 'network' },
    { id: 'review', label: 'Review', icon: 'check' },
  ];
  let step = $state<Step>('software');
  let dir = $state(1);
  const index = $derived(steps.findIndex((s) => s.id === step));
  function go(to: Step) {
    dir = steps.findIndex((s) => s.id === to) >= index ? 1 : -1;
    error = '';
    step = to;
  }

  let error = $state('');
  let busy = $state(false);

  let software = $state<Software[]>([]);
  let nodes = $state<Node[]>([]);
  let servers = $state<Server[]>([]);
  let loading = $state(true);

  let sw = $state<Software | null>(null);
  let versions = $state<Version[]>([]);
  let versionsLoading = $state(false);
  let showUnstable = $state(false);
  let version = $state('');
  let nodeID = $state('');
  let runtime = $state<'native' | 'docker'>('native');
  let cpuLimit = $state(0);
  let memory = $state(4096);
  let name = $state('');
  let nameTouched = $state(false);
  let hostname = $state('');
  let eula = $state(false);
  // the API has no sha256 for the jar: the admin confirms this install
  let unverified = $state(false);
  let allowUnverified = $state(false);
  let swFilter = $state('server');

  onMount(async () => {
    try {
      const [s, n, v] = await Promise.all([
        get<{ items: Software[] }>('/software'),
        get<Node[]>('/nodes'),
        get<Server[]>('/servers'),
      ]);
      software = s.items.filter((x) => x.downloads_available);
      nodes = n;
      servers = v;
      nodeID = (n.find((x) => x.local) ?? n[0])?.id ?? '';
    } catch (e) {
      error = message(e);
    } finally {
      loading = false;
    }
  });

  // short, factual descriptions; unknown software falls back to its category
  const blurbs: Record<string, string> = {
    vanilla: 'The official server from Mojang. No plugins or mods.',
    paper: 'Fast and plugin-ready. The most common choice.',
    folia: 'Paper with multithreaded regions, for very large worlds and player counts.',
    purpur: 'Paper plus many extra gameplay and config options.',
    velocity: 'Joins several servers into one network.',
    fabric: 'Lightweight mod loader, popular for performance and tech mods.',
    neoforge: 'Mod loader behind most modern large modpacks.',
    forge: 'The classic mod loader for older modpacks.',
    arclight: 'Forge mods and Bukkit plugins on one server.',
  };
  const popular = new Set(['paper', 'fabric', 'velocity']);
  const icons: Record<string, string> = { server: 'server', proxy: 'network', loader: 'mods', hybrid: 'layers' };
  const catLabel: Record<string, string> = { server: 'Servers', proxy: 'Proxies', loader: 'Mod loaders', hybrid: 'Hybrids' };

  const categories = $derived([...new Set(software.map((s) => s.category))]);
  const shownSoftware = $derived(software.filter((s) => s.category === swFilter));

  async function pickSoftware(s: Software) {
    if (sw?.id !== s.id) {
      sw = s;
      memory = ramAdvice(s.category, s.id).rec;
      if (!nameTouched) name = s.name;
      version = '';
      versions = [];
      versionsLoading = true;
      get<{ items: Version[] }>(`/catalog/software/${s.id}/versions?limit=100`)
        .then((res) => {
          versions = res.items;
          version = latest?.id ?? versions[0]?.id ?? '';
        })
        .catch((e) => (error = message(e)))
        .finally(() => (versionsLoading = false));
    }
    go('version');
  }

  const latest = $derived(versions.find((v) => v.stable));
  const shownVersions = $derived(versions.filter((v) => (showUnstable || v.stable) && v.id !== latest?.id));
  const node = $derived(nodes.find((n) => n.id === nodeID));
  const nodeRAM = $derived(Math.floor((node?.info.memory_bytes ?? 0) / 1048576));
  const assigned = $derived(servers.filter((s) => s.node_id === nodeID).reduce((a, s) => a + s.memory_mb, 0));
  const advice = $derived(sw ? ramAdvice(sw.category, sw.id) : { min: 1024, rec: 4096, why: '' });
  const maxRAM = $derived(Math.max(1024, Math.floor((nodeRAM || 16384) / 512) * 512));
  const freeAfter = $derived(nodeRAM - assigned - memory);
  const needsEULA = $derived(sw?.category !== 'proxy');
  const hasDocker = $derived(!!node?.info.docker?.available);
  // mirrors serverrt.containerMemoryMB: heap plus max(512 MB, 25 %)
  const containerMB = $derived(memory + Math.max(512, Math.floor(memory / 4)));
  // Docker is the default where it is available: the server is confined to its
  // container. Natively it runs as the panel's own user.
  let runtimeChosen = false;
  $effect(() => {
    if (!node) return;
    if (!hasDocker) runtime = 'native';
    else if (!runtimeChosen) runtime = 'docker';
  });
  const hostOK = $derived(!hostname || /^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z][a-z0-9-]{0,61}[a-z0-9]$/.test(hostname.toLowerCase()));

  async function create() {
    busy = true;
    error = '';
    try {
      const s = await post<Server>('/servers', {
        name,
        node_id: nodeID,
        runtime,
        software: sw!.id,
        version,
        memory_mb: memory,
        hostname,
        accept_eula: needsEULA ? eula : false,
        cpu_limit: runtime === 'docker' ? Number(cpuLimit) || 0 : 0,
        allow_unverified: unverified && allowUnverified,
      });
      goto(`/servers/${s.id}`);
    } catch (e) {
      if (isUnverified(e)) unverified = true;
      else error = message(e);
      busy = false;
    }
  }
</script>

<div class="page-head">
  <div>
    <p class="crumb small"><a href="/servers">Servers</a> /</p>
    <h1>New server</h1>
  </div>
</div>

<div class="wizard">
  <div class="flow">
    <ol class="progress" aria-label="Steps">
      {#each steps as s, i (s.id)}
        <li class:done={i < index} class:current={i === index}>
          <button type="button" disabled={i >= index} onclick={() => go(s.id)}>
            <span class="dot"></span>
            <span class="name"><Icon name={i < index ? 'check' : s.icon} size={24} /> {s.label}</span>
          </button>
        </li>
      {/each}
    </ol>

    {#if error}<p class="error" role="alert"><Icon name="alert" size={24} /> {error}</p>{/if}

    {#key step}
      <section class="card step" in:fly={{ x: 24 * dir, duration: 180, delay: 90 }} out:fade={{ duration: 80 }}>
        {#if step === 'software'}
          <header>
            <div>
              <h2>What should it run?</h2>
              <p class="muted small">Everything here comes from your Craterium API and installs automatically.</p>
            </div>
            <div class="seg" role="group" aria-label="Category">
              {#each categories as c (c)}
                <button class:on={swFilter === c} onclick={() => (swFilter = c)}>{catLabel[c] ?? c}</button>
              {/each}
            </div>
          </header>
          {#if loading}
            <Status state="starting" label="Loading software" />
          {:else}
            <div class="sw-grid">
              {#each shownSoftware as s (s.id)}
                <button class="sw" class:on={sw?.id === s.id} onclick={() => pickSoftware(s)}>
                  <span class="sw-top">
                    <Icon name={icons[s.category] ?? 'package'} size={36} duotone />
                    {#if popular.has(s.id)}<span class="tag good">Popular</span>{/if}
                  </span>
                  <span class="sw-name">{s.name}</span>
                  <span class="sw-blurb">{blurbs[s.id] ?? `A ${s.category} from the catalog.`}</span>
                  <span class="sw-lic">{s.license.family}</span>
                </button>
              {:else}
                <p class="muted">Nothing downloadable in this category.</p>
              {/each}
            </div>
          {/if}
        {:else if step === 'version'}
          <header>
            <div>
              <h2>Which version of {sw?.name}?</h2>
              <p class="muted small">Players need the same Minecraft version, or a proxy that translates.</p>
            </div>
          </header>
          {#if versionsLoading}
            <Status state="starting" label="Loading versions" />
          {:else}
            {#if latest}
              <button class="latest" class:on={version === latest.id} onclick={() => (version = latest!.id)}>
                <Icon name="star" size={36} duotone />
                <span>
                  <strong>{latest.id}</strong>
                  <span class="small muted">Latest stable release. Recommended for new servers.</span>
                </span>
                {#if version === latest.id}<Icon name="check" size={24} />{/if}
              </button>
            {/if}
            <div class="row between">
              <span class="label">Older versions</span>
              <label class="toggle small"><input type="checkbox" bind:checked={showUnstable} /> Snapshots and pre-releases</label>
            </div>
            <div class="versions" role="radiogroup" aria-label="Version">
              {#each shownVersions as v (v.id)}
                <button role="radio" aria-checked={version === v.id} class:on={version === v.id} onclick={() => (version = v.id)}>
                  {v.id}
                  {#if !v.stable}<span class="tag">{v.type}</span>{/if}
                </button>
              {/each}
            </div>
          {/if}
          <div class="actions">
            <button class="btn btn--ghost" onclick={() => go('software')}>Back</button>
            <button class="btn btn--primary" disabled={!version} onclick={() => go('resources')}>Continue <Icon name="arrow-right" /></button>
          </div>
        {:else if step === 'resources'}
          <header><div><h2>Where it runs and how much memory</h2></div></header>
          <div class="grid2">
            <div class="field">
              <span>Node</span>
              <div class="nodes">
                {#each nodes as n (n.id)}
                  <button class="node" class:on={nodeID === n.id} disabled={!n.local} onclick={() => (nodeID = n.id)}>
                    <Icon name={n.local ? 'home' : 'server'} size={24} />
                    <span>
                      <strong>{n.name}</strong>
                      <span class="small muted">{n.local ? 'This machine' : 'Needs the agent (coming soon)'}</span>
                    </span>
                  </button>
                {/each}
              </div>
            </div>
            <div class="field">
              <span>Runtime</span>
              <div class="nodes">
                <button class="node" class:on={runtime === 'docker'} disabled={!hasDocker} onclick={() => ((runtime = 'docker'), (runtimeChosen = true))}>
                  <Icon name="container" size={24} />
                  <span>
                    <strong>Docker{hasDocker ? ' (recommended)' : ''}</strong>
                    <span class="small muted">{hasDocker ? 'Isolated container, no Java needed on the node' : 'Docker is not available on this node'}</span>
                  </span>
                </button>
                <button class="node" class:on={runtime === 'native'} onclick={() => ((runtime = 'native'), (runtimeChosen = true))}>
                  <Icon name="cpu" size={24} />
                  <span><strong>Native Java</strong><span class="small muted">Runs as the panel's own user; only admins can change its files</span></span>
                </button>
              </div>
            </div>
          </div>
          {#if runtime === 'docker'}
            <label class="field cpu">
              <span>CPU limit <span class="muted">(optional)</span></span>
              <div class="row">
                <input type="number" min="0" max={node?.info.cpus ?? 64} step="0.5" bind:value={cpuLimit} />
                <span class="muted">cores{node?.info.cpus ? ` of ${node.info.cpus}` : ''}, 0 = unlimited</span>
              </div>
              <span class="hint">
                The container also gets a memory limit of {mb(containerMB)}: the heap below plus room for Java itself.
              </span>
            </label>
          {/if}

          <div class="ram">
            <div class="ram-head">
              <span class="label">Memory</span>
              <strong class="ram-val">{mb(memory)}</strong>
              {#if memory === advice.rec}<span class="tag good">Recommended</span>
              {:else if memory < advice.min}<span class="tag warn">Low for {sw?.name}</span>{/if}
            </div>
            <input
              type="range"
              min="512"
              max={maxRAM}
              step="512"
              bind:value={memory}
              style:--pct="{((memory - 512) / (maxRAM - 512)) * 100}%"
              aria-label="Memory in MB"
            />
            <div class="marks small muted">
              <span>512 MB</span>
              <button class="linkish" onclick={() => (memory = advice.rec)}>Use recommended: {mb(advice.rec)}</button>
              <span>{mb(maxRAM)}</span>
            </div>
            <p class="small muted">{advice.why}</p>
          </div>

          {#if nodeRAM}
            <div class="stack">
              <span class="label">Memory on {node?.name}</span>
              <UsageBar
                total={nodeRAM * 1048576}
                segments={[
                  { label: 'Other servers', value: assigned * 1048576, color: 'var(--crt-status-info)' },
                  { label: 'This server', value: memory * 1048576, color: 'var(--crt-accent)' },
                ]}
                format={(v) => bytes(v)}
              />
              {#if freeAfter < 1024}
                <p class="error"><Icon name="alert" size={24} /> That leaves under 1 GB for the system and the panel. Servers may crash or swap.</p>
              {/if}
            </div>
          {/if}
          <div class="actions">
            <button class="btn btn--ghost" onclick={() => go('version')}>Back</button>
            <button class="btn btn--primary" onclick={() => go('network')}>Continue <Icon name="arrow-right" /></button>
          </div>
        {:else if step === 'network'}
          <header><div><h2>Name and address</h2></div></header>
          <label class="field">
            <span>Server name</span>
            <input bind:value={name} oninput={() => (nameTouched = true)} maxlength="48" required />
            <span class="hint">Only shown in the panel.</span>
          </label>
          <label class="field">
            <span>Hostname <span class="muted">(optional)</span></span>
            <input bind:value={hostname} placeholder="survival.example.com" spellcheck="false" class:bad={!hostOK} />
            <span class="hint">
              Players join with this address through Craterium's built-in proxy, without a port. Point the domain's DNS at this
              machine.
            </span>
          </label>
          <div class="note small"><Icon name="info" /> The internal port is picked for you from 30000 to 39999.</div>
          <div class="actions">
            <button class="btn btn--ghost" onclick={() => go('resources')}>Back</button>
            <button class="btn btn--primary" disabled={!name.trim() || !hostOK} onclick={() => go('review')}>Continue <Icon name="arrow-right" /></button>
          </div>
        {:else if step === 'review'}
          <header><div><h2>Ready when you are</h2><p class="muted small">Check the summary on the right, then create.</p></div></header>
          <div class="next">
            <span class="label">What happens next</span>
            <ol>
              <li>Craterium finds {sw?.name} {version} on your Craterium API.</li>
              {#if runtime === 'docker'}
                <li>It pulls the Java image that fits this version.</li>
              {:else}
                <li>It picks a Java runtime installed on the node that fits this version.</li>
              {/if}
              <li>It downloads the server and verifies the checksum.</li>
              {#if sw?.category === 'loader' && /forge/.test(sw.id)}<li>It runs the {sw.name} installer.</li>{/if}
              {#if needsEULA}<li>It writes eula.txt and server.properties.</li>{/if}
              <li>You press Start.</li>
            </ol>
          </div>
          {#if needsEULA}
            <label class="eula" class:on={eula}>
              <input type="checkbox" bind:checked={eula} />
              <span class="eula-text">
                <span>I accept the <a href="https://aka.ms/MinecraftEULA" target="_blank" rel="noreferrer">Minecraft End User License Agreement</a>.</span>
                <span class="small muted">Required to run a Minecraft server. Recorded with your account.</span>
              </span>
            </label>
          {/if}
          {#if unverified}<UnverifiedConfirm bind:checked={allowUnverified} />{/if}
          <div class="actions">
            <button class="btn btn--ghost" onclick={() => go('network')}>Back</button>
            <button class="btn btn--primary big" disabled={busy || (needsEULA && !eula) || (unverified && !allowUnverified)} onclick={create}>
              <Icon name="plus" /> {busy ? 'Creating…' : 'Create server'}
            </button>
          </div>
        {/if}
      </section>
    {/key}
  </div>

  <aside class="summary" aria-label="Summary">
    <h3>Your server</h3>
    <div class="sum-name">
      <Icon name={sw ? (icons[sw.category] ?? 'package') : 'server'} size={48} duotone />
      <div>
        <strong>{name || 'Unnamed'}</strong>
        <span class="small muted">{sw ? `${sw.name} ${version || ''}` : 'Pick a software'}</span>
      </div>
    </div>
    <dl>
      <div class:current={step === 'software'}><dt>Software</dt><dd>{sw?.name ?? '–'}</dd></div>
      <div class:current={step === 'version'}><dt>Version</dt><dd>{version || '–'}</dd></div>
      <div class:current={step === 'resources'}><dt>Node</dt><dd>{node?.name ?? '–'}</dd></div>
      <div class:current={step === 'resources'}><dt>Runtime</dt><dd>{index >= 2 ? (runtime === 'docker' ? `Docker${Number(cpuLimit) > 0 ? `, ${cpuLimit} CPUs` : ''}` : 'Native Java') : '–'}</dd></div>
      <div class:current={step === 'resources'}><dt>Memory</dt><dd>{index >= 2 ? mb(memory) : '–'}</dd></div>
      <div class:current={step === 'network'}><dt>Address</dt><dd>{hostname || '–'}</dd></div>
    </dl>
  </aside>
</div>

<style>
  .cpu {
    max-width: 520px;
  }
  .cpu input {
    width: 96px;
  }
  .crumb a {
    color: var(--crt-text-2);
  }
  .wizard {
    display: grid;
    grid-template-columns: minmax(0, 1fr) 300px;
    gap: var(--crt-space-5);
    align-items: start;
  }
  @media (max-width: 1100px) {
    .wizard {
      grid-template-columns: minmax(0, 1fr);
    }
    .summary {
      order: -1;
    }
  }
  .flow {
    display: grid;
    gap: var(--crt-space-4);
    min-width: 0;
  }

  .progress {
    list-style: none;
    margin: 0;
    padding: 0;
    display: grid;
    grid-template-columns: repeat(5, 1fr);
    gap: 4px;
  }
  .progress button {
    display: grid;
    gap: 8px;
    width: 100%;
    padding: 0;
    border: 0;
    background: none;
    font: inherit;
    font-size: var(--crt-type-small-size);
    color: var(--crt-text-3);
    text-align: left;
    cursor: pointer;
  }
  .progress button:disabled {
    cursor: default;
  }
  .progress .name {
    display: inline-flex;
    align-items: center;
    gap: 6px;
  }
  .progress .dot {
    height: 8px;
    background: var(--crt-surface-3);
  }
  .progress .done .dot {
    background: var(--crt-palette-moldavite-deep);
  }
  .progress .done button {
    color: var(--crt-text-2);
  }
  .progress .current .dot {
    background: var(--crt-accent);
  }
  .progress .current button {
    color: var(--crt-text);
    font-weight: 600;
  }
  @media (max-width: 640px) {
    .progress .name {
      font-size: 0;
    }
  }

  .step {
    padding: var(--crt-space-6);
    gap: var(--crt-space-5);
    box-shadow: var(--crt-shadow-pop);
  }
  .step header {
    display: flex;
    align-items: flex-end;
    gap: var(--crt-space-4);
    flex-wrap: wrap;
    justify-content: space-between;
  }
  .step header > div:first-child {
    display: grid;
    gap: 4px;
  }
  .actions {
    display: flex;
    justify-content: space-between;
    gap: var(--crt-space-3);
    padding-top: var(--crt-space-2);
  }
  .btn.big {
    min-height: 52px;
    padding-inline: 24px;
    font-size: 17px;
  }
  .grid2 {
    display: grid;
    gap: var(--crt-space-4);
    grid-template-columns: repeat(auto-fit, minmax(240px, 1fr));
    align-items: start;
  }
  .between {
    justify-content: space-between;
  }

  .sw-grid {
    display: grid;
    grid-template-columns: repeat(auto-fill, minmax(200px, 1fr));
    gap: var(--crt-space-3);
  }
  .sw {
    display: grid;
    grid-template-rows: auto auto 1fr auto;
    justify-items: start;
    gap: var(--crt-space-2);
    padding: var(--crt-space-4);
    background: var(--crt-surface-2);
    border: 2px solid var(--crt-border);
    border-radius: var(--crt-radius-md);
    color: var(--crt-text);
    font: inherit;
    text-align: left;
    cursor: pointer;
    transition:
      transform var(--crt-duration-fast) var(--crt-ease-pixel),
      box-shadow var(--crt-duration-fast) var(--crt-ease-pixel);
  }
  .sw:hover {
    border-color: var(--crt-border-strong);
    transform: translate(-2px, -2px);
    box-shadow: var(--crt-shadow-pop);
  }
  .sw.on {
    border-color: var(--crt-accent);
  }
  .sw-top {
    display: flex;
    justify-content: space-between;
    align-items: flex-start;
    width: 100%;
  }
  .sw-name {
    font-weight: 700;
    font-size: 17px;
  }
  .sw-blurb {
    font-size: var(--crt-type-small-size);
    line-height: var(--crt-type-small-line);
    color: var(--crt-text-2);
  }
  .sw-lic {
    font-family: var(--crt-font-mono);
    font-size: var(--crt-type-label-size);
    color: var(--crt-text-3);
  }

  .latest {
    display: grid;
    grid-template-columns: auto minmax(0, 1fr) auto;
    gap: var(--crt-space-4);
    align-items: center;
    padding: var(--crt-space-4) var(--crt-space-5);
    background: var(--crt-surface-2);
    border: 2px solid var(--crt-border-strong);
    border-radius: var(--crt-radius-md);
    color: var(--crt-text);
    font: inherit;
    text-align: left;
    cursor: pointer;
  }
  .latest.on {
    border-color: var(--crt-accent);
  }
  .latest > span {
    display: grid;
  }
  .latest strong {
    font-family: var(--crt-font-mono);
    font-size: 24px;
    line-height: 32px;
    font-weight: 400;
  }
  .latest > :global(.icon:last-child) {
    color: var(--crt-accent);
  }

  .toggle {
    display: inline-flex;
    gap: 8px;
    align-items: center;
    color: var(--crt-text-2);
  }
  .toggle input,
  .eula input {
    accent-color: var(--crt-accent);
    width: 18px;
    height: 18px;
    flex: none;
  }
  .versions {
    display: flex;
    flex-wrap: wrap;
    gap: 6px;
    max-height: 260px;
    overflow-y: auto;
  }
  .versions button {
    display: inline-flex;
    align-items: center;
    gap: 6px;
    padding: 6px 12px;
    font: inherit;
    font-family: var(--crt-font-mono);
    font-size: var(--crt-type-code-size);
    background: var(--crt-surface-2);
    color: var(--crt-text);
    border: 2px solid var(--crt-border);
    border-radius: var(--crt-radius-sm);
    cursor: pointer;
  }
  .versions button:hover {
    border-color: var(--crt-border-strong);
  }
  .versions button.on {
    background: var(--crt-accent);
    border-color: var(--crt-accent);
    color: var(--crt-on-accent);
  }
  .tag {
    padding: 0 6px;
    font-family: var(--crt-font-ui);
    font-size: var(--crt-type-label-size);
    font-weight: 600;
    border-radius: var(--crt-radius-sm);
    background: var(--crt-surface-3);
    color: var(--crt-text-2);
    white-space: nowrap;
  }
  .tag.good {
    background: var(--crt-palette-moss);
    color: var(--crt-palette-moldavite);
  }
  .tag.warn {
    background: var(--crt-status-starting);
    color: var(--crt-bg);
  }

  .nodes {
    display: grid;
    gap: var(--crt-space-2);
  }
  .node {
    display: flex;
    gap: var(--crt-space-3);
    align-items: center;
    padding: var(--crt-space-3);
    background: var(--crt-surface-2);
    border: 2px solid var(--crt-border);
    border-radius: var(--crt-radius-md);
    color: var(--crt-text);
    font: inherit;
    text-align: left;
    cursor: pointer;
  }
  .node > span {
    display: grid;
  }
  .node.on {
    border-color: var(--crt-accent);
  }
  .node.on > :global(.icon) {
    color: var(--crt-accent);
  }
  .node:disabled {
    opacity: 0.5;
    cursor: not-allowed;
    border-style: dashed;
  }

  .ram {
    display: grid;
    gap: var(--crt-space-2);
  }
  .ram-head {
    display: flex;
    align-items: baseline;
    gap: var(--crt-space-3);
  }
  .ram-val {
    font-family: var(--crt-font-mono);
    font-size: 28px;
    line-height: 36px;
    font-weight: 400;
  }
  /* chunky pixel slider: hard color stop, no gradient blending */
  input[type='range'] {
    -webkit-appearance: none;
    appearance: none;
    width: 100%;
    height: 24px;
    background: transparent;
    cursor: pointer;
  }
  input[type='range']::-webkit-slider-runnable-track {
    height: 12px;
    background: linear-gradient(to right, var(--crt-accent) var(--pct), var(--crt-surface-3) var(--pct));
    border: 2px solid var(--crt-border-strong);
    border-radius: var(--crt-radius-sm);
  }
  input[type='range']::-moz-range-track {
    height: 8px;
    background: var(--crt-surface-3);
    border: 2px solid var(--crt-border-strong);
  }
  input[type='range']::-moz-range-progress {
    height: 8px;
    background: var(--crt-accent);
  }
  input[type='range']::-webkit-slider-thumb {
    -webkit-appearance: none;
    width: 24px;
    height: 24px;
    margin-top: -8px;
    background: var(--crt-text);
    border: 2px solid var(--crt-bg);
    border-radius: var(--crt-radius-sm);
    box-shadow: 2px 2px 0 0 rgba(0, 0, 0, 0.5);
  }
  input[type='range']::-moz-range-thumb {
    width: 20px;
    height: 20px;
    background: var(--crt-text);
    border: 2px solid var(--crt-bg);
    border-radius: var(--crt-radius-sm);
  }
  .marks {
    display: flex;
    justify-content: space-between;
    align-items: center;
  }
  .linkish {
    background: none;
    border: 0;
    padding: 0;
    color: var(--crt-accent);
    text-decoration: underline;
    text-decoration-thickness: 2px;
    cursor: pointer;
    font: inherit;
  }
  input.bad {
    border-color: var(--crt-status-error);
  }
  .note {
    display: flex;
    gap: 8px;
    align-items: center;
    color: var(--crt-text-2);
  }

  .next {
    display: grid;
    gap: var(--crt-space-2);
    padding: var(--crt-space-4);
    background: var(--crt-surface-2);
    border-radius: var(--crt-radius-md);
  }
  .next ol {
    margin: 0;
    padding-left: 22px;
    display: grid;
    gap: 4px;
    color: var(--crt-text-2);
  }
  .next li::marker {
    font-family: var(--crt-font-mono);
    color: var(--crt-accent);
  }
  .eula {
    display: flex;
    gap: var(--crt-space-3);
    align-items: flex-start;
    padding: var(--crt-space-4);
    border: 2px solid var(--crt-border-strong);
    border-radius: var(--crt-radius-md);
    cursor: pointer;
  }
  .eula input {
    margin-top: 3px;
  }
  .eula.on {
    border-color: var(--crt-accent);
  }
  .eula-text {
    display: grid;
    gap: 2px;
  }

  .summary {
    position: sticky;
    top: var(--crt-space-5);
    display: grid;
    gap: var(--crt-space-4);
    padding: var(--crt-space-5);
    background: var(--crt-surface-1);
    border: 2px solid var(--crt-border);
    border-radius: var(--crt-radius-lg);
  }
  .summary h3 {
    font-size: var(--crt-type-label-size);
    line-height: var(--crt-type-label-line);
    text-transform: uppercase;
    letter-spacing: 0.08em;
    color: var(--crt-text-3);
  }
  .sum-name {
    display: flex;
    gap: var(--crt-space-3);
    align-items: center;
  }
  .sum-name > div {
    display: grid;
    min-width: 0;
  }
  .sum-name strong {
    font-size: 18px;
    overflow: hidden;
    text-overflow: ellipsis;
  }
  .summary dl {
    margin: 0;
    display: grid;
    gap: 2px;
  }
  .summary dl > div {
    display: flex;
    justify-content: space-between;
    gap: var(--crt-space-3);
    padding: 8px 10px;
    border-radius: var(--crt-radius-sm);
  }
  .summary dl > div.current {
    background: var(--crt-surface-2);
  }
  .summary dt {
    color: var(--crt-text-3);
    font-size: var(--crt-type-small-size);
  }
  .summary dd {
    margin: 0;
    font-family: var(--crt-font-mono);
    font-size: var(--crt-type-code-size);
    text-align: right;
    overflow-wrap: anywhere;
  }
</style>
