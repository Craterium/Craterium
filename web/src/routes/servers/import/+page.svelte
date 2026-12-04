<script lang="ts">
  // Import an existing server: from Crafty Controller, a folder on the panel
  // host, or a zip. Pick a server from a list, check what was detected, import.
  // The source is only read; the files are copied into a new server folder.
  import { goto } from '$app/navigation';
  import { onMount } from 'svelte';
  import { get, post, del, message, isUnverified, type Node, type Server } from '#lib/api.ts';
  import { softwares, softwareName, uploadZip, type Candidate, type ImportOverview, type ScanResult } from '#lib/importer.ts';
  import { ramAdvice, mb } from '#lib/servers.ts';
  import { bytes } from '#lib/format.ts';
  import { session } from '#lib/session.svelte.ts';
  import UnverifiedConfirm from '#lib/components/UnverifiedConfirm.svelte';
  import Icon from '#lib/components/Icon.svelte';
  import Status from '#lib/components/Status.svelte';

  type Tab = 'crafty' | 'folder' | 'zip';
  let tab = $state<Tab>('crafty');
  let overview = $state<ImportOverview | null>(null);
  let localNode = $state<Node | null>(null);
  let nodes = $state<Node[]>([]);
  // the target node; remote nodes get a fresh jar (the agent creates a
  // server folder only by installing)
  let nodeID = $state('');
  const target = $derived(nodes.find((n) => n.id === nodeID) ?? localNode);
  const remote = $derived(!!target && !target.local);
  let loading = $state(true);
  let error = $state('');

  // scans
  let craftyPath = $state('');
  let folderPath = $state('');
  let scanning = $state(false);
  let craftyScan = $state<ScanResult | null>(null);
  let folderScan = $state<ScanResult | null>(null);

  // zip
  let file = $state<File | null>(null);
  let sent = $state(0);
  let total = $state(0);
  let uploading = $state(false);
  let unpacking = $state(false);
  let uploaded = $state<Candidate | null>(null);
  let uploadSkipped = $state<string[]>([]);
  let abort: AbortController | null = null;

  // the form
  let picked = $state<Candidate | null>(null);
  let name = $state('');
  let software = $state('');
  let version = $state('');
  let fresh = $state(false);
  let jar = $state('');
  let runtime = $state<'docker' | 'native'>('native');
  let memory = $state(4096);
  let hostname = $state('');
  let confirmStopped = $state(false);
  let eula = $state(false);
  // a fresh jar without a sha256 on the API: the admin confirms this import
  let unverified = $state(false);
  let allowUnverified = $state(false);
  let busy = $state(false);

  onMount(async () => {
    try {
      const [ov, list] = await Promise.all([get<ImportOverview>('/import'), get<Node[]>('/nodes')]);
      overview = ov;
      nodes = list;
      localNode = list.find((n) => n.local) ?? null;
      nodeID = localNode?.id ?? list.find((n) => n.online)?.id ?? '';
      if (ov.crafty.length === 0) tab = 'folder';
    } catch (e) {
      error = message(e);
    } finally {
      loading = false;
    }
  });

  const hasDocker = $derived(!!target?.info.docker?.available);
  const kind = $derived(softwares.find((s) => s.id === software)?.kind ?? 'server');
  const needsEULA = $derived(kind !== 'proxy');
  const advice = $derived(ramAdvice(kind, software));
  const nodeRAM = $derived(Math.floor((target?.info.memory_bytes ?? 0) / 1048576));
  const maxRAM = $derived(Math.max(4096, Math.floor((nodeRAM || 16384) / 512) * 512, memory));
  const hostOK = $derived(!hostname || /^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z][a-z0-9-]{0,61}[a-z0-9]$/.test(hostname.toLowerCase()));
  const versionOK = $derived(/^[A-Za-z0-9][A-Za-z0-9._+-]{0,63}$/.test(version));
  const launchOK = $derived(fresh || !!jar || !!picked?.args_file);
  $effect(() => {
    if (remote) fresh = true;
  });
  const canImport = $derived(
    !!target &&
      (target.local || target.online) &&
      !!picked &&
      !picked.running &&
      !picked.problem &&
      !!name.trim() &&
      !!software &&
      versionOK &&
      hostOK &&
      launchOK &&
      (!needsEULA || eula) &&
      (picked.maybe_running.length === 0 || confirmStopped),
  );

  function pick(c: Candidate) {
    picked = c;
    name = c.name.slice(0, 48);
    software = c.software || 'vanilla';
    version = c.version;
    jar = c.args_file ? '' : c.jar || c.jars[0] || '';
    fresh = !c.jar && !c.args_file && c.jars.length === 0;
    runtime = hasDocker ? 'docker' : 'native';
    const k = softwares.find((s) => s.id === software)?.kind ?? 'server';
    memory = c.memory_mb >= 512 ? Math.round(c.memory_mb / 512) * 512 : ramAdvice(k, software).rec;
    hostname = '';
    confirmStopped = false;
    eula = false;
    error = '';
    window.scrollTo({ top: 0 });
  }

  async function scan(path: string, into: 'crafty' | 'folder') {
    scanning = true;
    error = '';
    try {
      const res = await post<ScanResult>('/import/scan', { path });
      if (into === 'crafty') craftyScan = res;
      else folderScan = res;
      if (res.servers.length === 1 && res.kind === 'server') pick(res.servers[0]);
    } catch (e) {
      error = message(e);
    } finally {
      scanning = false;
    }
  }

  async function upload() {
    if (!file) return;
    error = '';
    uploading = true;
    unpacking = false;
    sent = 0;
    total = file.size;
    abort = new AbortController();
    try {
      const res = await uploadZip(
        file,
        (s, t) => {
          sent = s;
          total = t;
          if (s >= t) unpacking = true;
        },
        abort.signal,
      );
      uploaded = res.server;
      uploadSkipped = res.skipped;
    } catch (e) {
      error = message(e);
    } finally {
      uploading = false;
      unpacking = false;
      abort = null;
    }
  }

  async function discardUpload() {
    if (uploaded?.upload_id) await del(`/import/upload/${uploaded.upload_id}`).catch(() => {});
    uploaded = null;
    file = null;
    uploadSkipped = [];
  }

  async function doImport() {
    if (!picked) return;
    busy = true;
    error = '';
    try {
      const s = await post<Server>('/import', {
        path: picked.upload_id ? undefined : picked.path,
        upload_id: picked.upload_id,
        crafty_id: picked.crafty_id,
        name: name.trim(),
        node_id: target?.id ?? '',
        runtime,
        software,
        version,
        memory_mb: memory,
        hostname,
        cpu_limit: 0,
        jar: fresh ? '' : jar,
        fresh,
        accept_eula: needsEULA ? eula : false,
        confirm_stopped: confirmStopped,
        allow_unverified: fresh && unverified && allowUnverified,
      });
      goto(`/servers/${s.id}`);
    } catch (e) {
      busy = false;
      if (isUnverified(e)) {
        unverified = true;
        return;
      }
      error = message(e);
      window.scrollTo({ top: 0 });
    }
  }

  // inside a Crafty install the folder name is enough; the full path is the tooltip
  function shortPath(c: Candidate): string {
    if (c.upload_id) return 'Uploaded zip';
    if (c.crafty_root && c.path.startsWith(c.crafty_root + '/')) return c.path.slice(c.crafty_root.length + 1);
    return c.path;
  }

  const segments = 24;
  const pct = $derived(total ? Math.min(1, sent / total) : 0);
</script>

<svelte:head><title>Import a server · Craterium</title></svelte:head>

<div class="page-head">
  <div>
    <p class="crumb small"><a href="/servers">Servers</a> /</p>
    <h1>Import a server</h1>
    <p class="muted">Bring a server over from Crafty Controller, a folder on this machine, or a zip. The original is only read, never changed.</p>
  </div>
</div>

{#if !session.isAdmin}
  <p class="error"><Icon name="lock" size={24} /> Only admins can import servers: it reads folders on the panel host.</p>
{:else}
  {#if error}<p class="error" role="alert"><Icon name="alert" size={24} /> {error}</p>{/if}

  {#if overview?.in_container}
    <section class="card notice">
      <Icon name="container" size={36} duotone />
      <div class="stack tight">
        <strong>The panel runs in Docker and only sees folders mounted into its container.</strong>
        <p class="small muted">
          Folders on the host, such as <code>/crafty</code> or <code>/var/opt/minecraft/crafty</code>, are invisible until they are mounted. Re-run
          the installer with the folder (read-only, at the same path), then reload this page:
        </p>
        <pre class="cmd">sudo sh install.sh --import-dir /var/opt/minecraft/crafty</pre>
        <p class="small muted">
          Or add <code>- /var/opt/minecraft/crafty:/var/opt/minecraft/crafty:ro</code> under <code>volumes:</code> in docker-compose.yml and run
          <code>docker compose up -d</code>. A zip upload works without any of this.
        </p>
        {#if overview.import_dirs.length}
          <p class="small">Mounted for imports: {#each overview.import_dirs as d, k (d)}<code>{d}</code>{k < overview.import_dirs.length - 1 ? ', ' : ''}{/each}</p>
        {/if}
      </div>
    </section>
  {/if}

  {#if overview && !overview.local && !nodes.length}
    <p class="error"><Icon name="alert" size={24} /> This panel has no node to import into. Turn on the local node or add a remote node first.</p>
  {/if}

  {#if picked}
    {@const c = picked}
    <div class="layout">
      <section class="card form">
        <header class="form-head">
          <button class="btn btn--ghost btn--sm" onclick={() => (picked = null)}><Icon name="arrow-left" /> Back to the list</button>
        </header>
        <h2>Import {c.name}</h2>

        {#if c.running}
          <p class="error"><Icon name="alert" size={24} /> This server is running: its world is locked. Stop it first (in Crafty, or wherever it runs); copying a running world can corrupt it.</p>
        {:else if c.maybe_running.length}
          <div class="warnbox">
            <Icon name="alert" size={24} />
            <div class="stack tight">
              <strong>It may still be running</strong>
              <ul class="small">{#each c.maybe_running as m (m)}<li>{m}</li>{/each}</ul>
              <label class="check"><input type="checkbox" bind:checked={confirmStopped} /> I stopped it. Copying a running world can corrupt it.</label>
            </div>
          </div>
        {/if}
        {#if c.problem}<p class="error"><Icon name="alert" size={24} /> {c.problem}</p>{/if}
        {#each c.warnings as w (w)}<p class="note small"><Icon name="info" /> {w}</p>{/each}

        <label class="field">
          <span>Server name</span>
          <input bind:value={name} maxlength="48" required />
        </label>
        <div class="grid2">
          <label class="field">
            <span>Software</span>
            <select bind:value={software}>
              {#if software && !softwares.some((s) => s.id === software)}<option value={software}>{software}</option>{/if}
              {#each softwares as s (s.id)}<option value={s.id}>{s.name}</option>{/each}
            </select>
            <span class="hint">{c.software ? `Detected: ${softwareName(c.software)}` : 'Could not tell; pick what it runs.'}</span>
          </label>
          <label class="field">
            <span>{kind === 'proxy' ? 'Version' : 'Minecraft version'}</span>
            <input bind:value={version} placeholder="1.21.11" spellcheck="false" class:bad={!!version && !versionOK} />
            <span class="hint">{c.version ? `Detected: ${c.version}${c.loader ? ` (${softwareName(c.software)} ${c.loader})` : ''}` : 'Could not tell; enter it.'}</span>
          </label>
        </div>

        {#if nodes.length > 1}
          <label class="field">
            <span>Node</span>
            <select bind:value={nodeID}>
              {#each nodes as n (n.id)}
                <option value={n.id} disabled={!n.local && !n.online}>{n.name}{n.local ? ' (this machine)' : n.online ? '' : ' (offline)'}</option>
              {/each}
            </select>
            <span class="hint">
              {#if remote}
                The files are read here and sent to {target?.name} through its agent. Folders, file contents and names are copied; symlinks, file modes and times are not.
              {:else}
                The panel host's own node: the files are copied directly.
              {/if}
            </span>
          </label>
        {/if}

        <div class="field">
          <span>Server jar</span>
          <div class="options">
            <button class="opt" class:on={!fresh} onclick={() => (fresh = false)} disabled={remote || (!c.jars.length && !c.args_file)}>
              <Icon name="package" size={24} />
              <span>
                <strong>Keep its own jar</strong>
                <span class="small muted">
                  {#if remote}Only on this machine's node: a remote node's agent creates a server folder by installing a fresh jar.{:else if c.args_file && !jar}Starts like its installer set up: <code>@{c.args_file}</code>{:else if c.jars.length}Runs exactly what it ran before.{:else}No jar in its folder.{/if}
                </span>
              </span>
            </button>
            <button class="opt" class:on={fresh} onclick={() => (fresh = true)}>
              <Icon name="cloud-download" size={24} />
              <span>
                <strong>Download a fresh jar</strong>
                <span class="small muted">{softwareName(software)} {version || '?'} from your Craterium API, next to its files.</span>
              </span>
            </button>
          </div>
          {#if !fresh && c.jars.length > 0}
            <select bind:value={jar} aria-label="Jar to start">
              {#if c.args_file}<option value="">Installer arguments (@{c.args_file.split('/').pop()})</option>{/if}
              {#each c.jars as j (j)}<option value={j}>{j}</option>{/each}
            </select>
          {/if}
        </div>

        <div class="field">
          <span>Runtime</span>
          <div class="options">
            <button class="opt" class:on={runtime === 'docker'} disabled={!hasDocker} onclick={() => (runtime = 'docker')}>
              <Icon name="container" size={24} />
              <span>
                <strong>Docker{hasDocker ? ' (recommended)' : ''}</strong>
                <span class="small muted">{hasDocker ? 'Isolated container, no Java needed on the node' : 'Docker is not available on this node'}</span>
              </span>
            </button>
            <button class="opt" class:on={runtime === 'native'} onclick={() => (runtime = 'native')}>
              <Icon name="cpu" size={24} />
              <span><strong>Native Java</strong><span class="small muted">Runs as the panel's own user; only admins can change its files</span></span>
            </button>
          </div>
        </div>

        <div class="field">
          <span>Memory: <strong class="mono">{mb(memory)}</strong>{#if c.memory_mb}&nbsp;· Crafty gave it {mb(c.memory_mb)}{/if}</span>
          <input
            type="range"
            min="512"
            max={maxRAM}
            step="512"
            bind:value={memory}
            style:--pct="{((memory - 512) / (maxRAM - 512)) * 100}%"
            aria-label="Memory in MB"
          />
          <span class="hint">{advice.why}</span>
        </div>

        <label class="field">
          <span>Hostname <span class="muted">(optional)</span></span>
          <input bind:value={hostname} placeholder="survival.example.com" spellcheck="false" class:bad={!hostOK} />
          <span class="hint">Players join with this address through Craterium's built-in proxy. Its old port {c.port || ''} is not used: Craterium picks an internal port and rewrites server.properties.</span>
        </label>

        <div class="next">
          <span class="label">What happens</span>
          <ol>
            {#if remote}
              <li>The node {target?.name} installs {softwareName(software)} {version}: a new server folder with a fresh jar.</li>
              <li>Craterium sends {c.files.toLocaleString()} files ({bytes(c.size)}{c.size_partial ? '+' : ''}) to it through the agent and keeps the fresh jar. {c.upload_id ? 'The upload is removed afterwards.' : 'The original folder stays as it is.'} Progress shows in the server's console.</li>
            {:else}
              <li>Craterium copies {c.files.toLocaleString()} files ({bytes(c.size)}{c.size_partial ? '+' : ''}) into a new server folder. {c.upload_id ? 'The upload is removed afterwards.' : 'The original folder stays as it is.'}</li>
            {/if}
            <li>It writes eula.txt and sets the port in server.properties{kind === 'proxy' ? ' (proxies: on start)' : ''}.</li>
            {#if fresh && !remote}<li>It downloads {softwareName(software)} {version} and keeps the world, plugins and configs.</li>{/if}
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
        {#if unverified && fresh}<UnverifiedConfirm bind:checked={allowUnverified} />{/if}
        <div class="actions">
          <button class="btn btn--ghost" onclick={() => (picked = null)}>Back</button>
          <button class="btn btn--primary big" disabled={busy || !canImport || (unverified && fresh && !allowUnverified)} onclick={doImport}>
            <Icon name="download" /> {busy ? 'Starting the import…' : 'Import server'}
          </button>
        </div>
      </section>

      <aside class="card summary" aria-label="What was found">
        <h3>What was found</h3>
        <div class="sum-name">
          <Icon name={c.kind === 'proxy' ? 'network' : 'server'} size={48} duotone />
          <div>
            <strong>{c.name}</strong>
            <span class="small muted">{softwareName(c.software)} {c.version}</span>
          </div>
        </div>
        <dl>
          <div><dt>From</dt><dd class="path">{c.upload_id ? 'Uploaded zip' : c.path}</dd></div>
          {#if c.crafty_id}<div><dt>Crafty id</dt><dd class="path">{c.crafty_id}</dd></div>{/if}
          <div><dt>Size</dt><dd>{bytes(c.size)}{c.size_partial ? '+' : ''} · {c.files.toLocaleString()} files</dd></div>
          <div><dt>Old port</dt><dd>{c.port || '–'}</dd></div>
          <div><dt>Java</dt><dd>{c.java_major || '–'}</dd></div>
        </dl>
        {#if c.evidence.length}
          <details>
            <summary class="small">How it was detected</summary>
            <ul class="small muted evidence">{#each c.evidence as e (e)}<li>{e}</li>{/each}</ul>
          </details>
        {/if}
      </aside>
    </div>
  {:else}
    <div class="seg tabs" role="tablist" aria-label="Import from">
      <button role="tab" aria-selected={tab === 'crafty'} class:on={tab === 'crafty'} onclick={() => (tab = 'crafty')}>Crafty Controller</button>
      <button role="tab" aria-selected={tab === 'folder'} class:on={tab === 'folder'} onclick={() => (tab = 'folder')}>Folder</button>
      <button role="tab" aria-selected={tab === 'zip'} class:on={tab === 'zip'} onclick={() => (tab = 'zip')}>Zip upload</button>
    </div>
    <p class="note small remote">
      <Icon name="info" />
      <span>
        The source is read on this machine. Import onto <strong>{localNode?.name ?? 'this machine'}</strong>, the panel host's own node, or onto a remote node: its
        agent installs a fresh jar and the files are sent to it.
      </span>
    </p>

    {#if tab === 'crafty'}
      {#if loading}
        <Status state="starting" label="Looking for Crafty Controller" />
      {:else}
        {#each [...(overview?.crafty ?? []), ...(craftyScan?.crafty && !overview?.crafty.some((x) => x.root === craftyScan?.crafty?.root) ? [craftyScan.crafty] : [])] as ci (ci.root)}
          <section class="card install">
            <header class="install-head">
              <Icon name="database" size={36} duotone />
              <div>
                <h2>Crafty Controller</h2>
                <p class="small muted path">{ci.root}</p>
              </div>
              <span class="spacer"></span>
              <span class="tag">{ci.servers.length} {ci.servers.length === 1 ? 'server' : 'servers'}</span>
            </header>
            {#if ci.error}
              <p class="note small"><Icon name="info" /> {ci.error}</p>
            {:else}
              <p class="small muted">Read from <code>{ci.db}</code> (a copy; Crafty is not touched).</p>
            {/if}
            <div class="list">
              {#each ci.servers as c (c.path + c.name)}
                {@render row(c)}
              {:else}
                <p class="muted">No servers in this install.</p>
              {/each}
            </div>
          </section>
        {:else}
          <section class="card empty-card">
            <Icon name="search" size={48} duotone />
            <h2>No Crafty Controller found</h2>
            <p class="muted small">
              Looked in the usual places{overview?.searched.length ? '' : ', and none of them exist on this machine'}.
              {#if overview?.in_container}The panel runs in Docker, so mount the Crafty folder first (see above).{/if}
            </p>
            {#if overview?.searched.length}<p class="small muted">Checked: {overview.searched.join(', ')}</p>{/if}
          </section>
        {/each}
        <form class="card scan" onsubmit={(e) => (e.preventDefault(), scan(craftyPath, 'crafty'))}>
          <label class="field">
            <span>Crafty in another folder?</span>
            <div class="row nowrap">
              <input bind:value={craftyPath} placeholder="/var/opt/minecraft/crafty/crafty-4" spellcheck="false" />
              <button class="btn btn--secondary" disabled={scanning || !craftyPath.trim()}><Icon name="search" /> {scanning ? 'Looking…' : 'Look'}</button>
            </div>
            <span class="hint">The folder with Crafty's <code>servers/</code> and <code>app/config/</code> (or <code>config/</code> in Docker setups).</span>
          </label>
          {#if craftyScan && craftyScan.kind !== 'crafty'}
            <p class="small muted">That is not a Crafty folder, but it holds servers:</p>
            <div class="list">{#each craftyScan.servers as c (c.path)}{@render row(c)}{/each}</div>
          {/if}
        </form>
      {/if}
    {:else if tab === 'folder'}
      <form class="card scan" onsubmit={(e) => (e.preventDefault(), scan(folderPath, 'folder'))}>
        <label class="field">
          <span>Server folder on this machine</span>
          <div class="row nowrap">
            <input bind:value={folderPath} placeholder="/crafty/servers/7fbeceb0-f56f-4805-aa7f-e8dea8c9fa80" spellcheck="false" />
            <button class="btn btn--secondary" disabled={scanning || !folderPath.trim()}><Icon name="search" /> {scanning ? 'Looking…' : 'Look'}</button>
          </div>
          <span class="hint">A server's own folder (with server.properties), or a folder of server folders. System folders and the panel's own data are refused.</span>
        </label>
      </form>
      {#if folderScan}
        <div class="list">{#each folderScan.servers as c (c.path)}{@render row(c)}{/each}</div>
      {/if}
    {:else}
      <section class="card zip">
        {#if uploaded}
          <div class="row between">
            <span class="small muted">Unpacked {file?.name}{uploadSkipped.length ? `; left out ${uploadSkipped.length} (symlinks or special files)` : ''}.</span>
            <button class="btn btn--ghost btn--sm" onclick={discardUpload}><Icon name="trash" /> Discard</button>
          </div>
          <div class="list">{@render row(uploaded)}</div>
        {:else}
          <label class="drop" class:busy={uploading}>
            <Icon name="file-zip" size={48} duotone />
            <strong>{file ? file.name : 'Choose a zip of the server folder'}</strong>
            <span class="small muted">
              {file ? bytes(file.size) : `Up to ${bytes(overview?.max_zip ?? 0)}. The zip may hold the server's files directly or one folder with them.`}
            </span>
            <input type="file" accept=".zip,application/zip" disabled={uploading} onchange={(e) => (file = (e.currentTarget as HTMLInputElement).files?.[0] ?? null)} />
          </label>
          {#if uploading}
            <div class="bar" role="progressbar" aria-valuemin="0" aria-valuemax="100" aria-valuenow={Math.round(pct * 100)}>
              {#each Array(segments) as _, k (k)}<span class:on={k < Math.round(pct * segments)}></span>{/each}
            </div>
            <div class="row between small muted">
              <span>{unpacking ? 'Unpacking and checking…' : `${bytes(sent)} of ${bytes(total)}`}</span>
              <button class="btn btn--ghost btn--sm" onclick={() => abort?.abort()}>Cancel</button>
            </div>
          {:else}
            <div class="row">
              <button class="btn btn--primary" disabled={!file} onclick={upload}><Icon name="upload" /> Upload and check</button>
            </div>
          {/if}
        {/if}
      </section>
    {/if}
  {/if}
{/if}

{#snippet row(c: Candidate)}
  <article class="cand" class:off={!!c.problem}>
    <Icon name={c.kind === 'proxy' ? 'network' : 'server'} size={36} duotone />
    <div class="title">
      <strong>{c.name}</strong>
      <span class="small muted path" title={c.path}>{shortPath(c)}</span>
      {#if c.problem}<span class="small problem">{c.problem}</span>{/if}
    </div>
    <div class="meta">
      <span class="chip">{softwareName(c.software)} {c.version || '?'}</span>
      <span class="chip">{bytes(c.size)}{c.size_partial ? '+' : ''}</span>
      {#if c.port}<span class="chip">:{c.port}</span>{/if}
      {#if c.memory_mb}<span class="chip">{mb(c.memory_mb)}</span>{/if}
    </div>
    <div class="state">
      {#if c.running}
        <Status state="error" label="Running" />
      {:else if c.maybe_running.length}
        <Status state="starting" label="May be running" />
      {:else}
        <Status state="stopped" label="Stopped" />
      {/if}
    </div>
    <button class="btn btn--secondary btn--sm" disabled={!!c.problem || !nodes.some((n) => n.local || n.online)} onclick={() => pick(c)}>
      Import <Icon name="arrow-right" />
    </button>
  </article>
{/snippet}

<style>
  .crumb a {
    color: var(--crt-text-2);
  }
  .page-head p.muted {
    max-width: 70ch;
  }
  .tight {
    gap: var(--crt-space-2);
  }
  .notice {
    display: grid;
    grid-template-columns: auto minmax(0, 1fr);
    gap: var(--crt-space-4);
    border-color: var(--crt-status-info);
    margin-bottom: var(--crt-space-4);
  }
  .notice p {
    margin: 0;
  }
  .cmd {
    margin: 0;
    padding: var(--crt-space-2) var(--crt-space-3);
    overflow-x: auto;
  }
  .tabs {
    margin-bottom: var(--crt-space-3);
    max-width: 100%;
    overflow-x: auto;
  }
  .remote {
    border-color: var(--crt-border);
    margin-bottom: var(--crt-space-4);
  }
  .install,
  .scan,
  .empty-card,
  .zip {
    margin-bottom: var(--crt-space-4);
  }
  .install-head {
    display: flex;
    gap: var(--crt-space-3);
    align-items: center;
  }
  .install-head h2 {
    margin: 0;
  }
  .install-head p {
    margin: 0;
  }
  .path {
    font-family: var(--crt-font-mono);
    font-size: var(--crt-type-code-size);
    overflow-wrap: anywhere;
  }
  .empty-card {
    justify-items: center;
    text-align: center;
  }
  .empty-card h2,
  .empty-card p {
    margin: 0;
  }
  .row.nowrap {
    flex-wrap: nowrap;
  }
  .row.nowrap input {
    flex: 1;
    min-width: 0;
  }
  .between {
    justify-content: space-between;
  }

  .list {
    display: grid;
    gap: var(--crt-space-2);
  }
  .cand {
    display: grid;
    grid-template-columns: auto minmax(0, 1.4fr) minmax(0, 1.2fr) 130px auto;
    gap: var(--crt-space-3);
    align-items: center;
    padding: var(--crt-space-3) var(--crt-space-4);
    background: var(--crt-surface-1);
    border: 2px solid var(--crt-border);
    border-radius: var(--crt-radius-md);
  }
  .install .cand {
    background: var(--crt-surface-2);
  }
  .cand:hover {
    border-color: var(--crt-border-strong);
  }
  .cand.off {
    border-style: dashed;
  }
  .cand.off > :global(.icon) {
    opacity: 0.5;
  }
  .title {
    display: grid;
    min-width: 0;
  }
  .problem {
    color: var(--crt-status-error);
  }
  .meta {
    display: flex;
    flex-wrap: wrap;
    gap: 6px;
  }
  .chip {
    padding: 2px 8px;
    font-family: var(--crt-font-mono);
    font-size: var(--crt-type-code-size);
    background: var(--crt-surface-2);
    border: 2px solid var(--crt-border);
    border-radius: var(--crt-radius-sm);
    white-space: nowrap;
  }
  .install .chip {
    background: var(--crt-surface-1);
  }
  @media (max-width: 900px) {
    .cand {
      grid-template-columns: auto minmax(0, 1fr) auto;
    }
    .cand .meta {
      grid-column: 2 / -1;
    }
    .cand .state {
      grid-column: 2;
    }
    .cand > .btn {
      grid-column: 3;
      grid-row: 3;
    }
  }
  @media (max-width: 640px) {
    .install {
      padding: var(--crt-space-3);
    }
    .install-head > :global(.icon),
    .cand > :global(.icon) {
      display: none;
    }
    .cand {
      grid-template-columns: minmax(0, 1fr) auto;
      padding: var(--crt-space-3);
    }
    .cand .meta {
      grid-column: 1 / -1;
    }
    .cand .state {
      grid-column: 1;
    }
    .cand > .btn {
      grid-column: 2;
      grid-row: 3;
    }
  }

  .tag {
    padding: 0 6px;
    font-size: var(--crt-type-label-size);
    font-weight: 600;
    border-radius: var(--crt-radius-sm);
    background: var(--crt-surface-3);
    color: var(--crt-text-2);
    white-space: nowrap;
  }

  /* zip upload */
  .drop {
    position: relative;
    display: grid;
    justify-items: center;
    gap: var(--crt-space-2);
    padding: var(--crt-space-6) var(--crt-space-4);
    border: 2px dashed var(--crt-border-strong);
    border-radius: var(--crt-radius-md);
    text-align: center;
    cursor: pointer;
  }
  .drop:hover,
  .drop:focus-within {
    border-color: var(--crt-accent);
  }
  .drop.busy {
    cursor: default;
    opacity: 0.7;
  }
  .drop input {
    position: absolute;
    inset: 0;
    opacity: 0;
    cursor: pointer;
  }
  .bar {
    display: grid;
    grid-template-columns: repeat(24, 1fr);
    gap: 3px;
  }
  .bar span {
    height: 12px;
    background: var(--crt-surface-3);
    border-radius: 1px;
  }
  .bar span.on {
    background: var(--crt-accent);
  }

  /* the form */
  .layout {
    display: grid;
    grid-template-columns: minmax(0, 1fr) 320px;
    gap: var(--crt-space-5);
    align-items: start;
  }
  @media (max-width: 1100px) {
    .layout {
      grid-template-columns: minmax(0, 1fr);
    }
  }
  .form {
    padding: var(--crt-space-6);
    gap: var(--crt-space-5);
    box-shadow: var(--crt-shadow-pop);
  }
  @media (max-width: 640px) {
    .form {
      padding: var(--crt-space-4);
    }
  }
  .form h2 {
    margin: 0;
  }
  .form-head {
    display: flex;
  }
  .grid2 {
    display: grid;
    grid-template-columns: 1fr 1fr;
    gap: var(--crt-space-4);
  }
  @media (max-width: 640px) {
    .grid2 {
      grid-template-columns: 1fr;
    }
  }
  .mono {
    font-family: var(--crt-font-mono);
    color: var(--crt-text);
  }
  .options {
    display: grid;
    grid-template-columns: 1fr 1fr;
    gap: var(--crt-space-2);
  }
  @media (max-width: 640px) {
    .options {
      grid-template-columns: 1fr;
    }
  }
  .opt {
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
  .opt > span {
    display: grid;
    min-width: 0;
  }
  .opt code {
    overflow-wrap: anywhere;
  }
  .opt.on {
    border-color: var(--crt-accent);
  }
  .opt.on > :global(.icon) {
    color: var(--crt-accent);
  }
  .opt:disabled {
    opacity: 0.5;
    cursor: not-allowed;
    border-style: dashed;
  }
  /* chunky pixel slider, as in the create wizard: hard color stop, no blending */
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
  input.bad {
    border-color: var(--crt-status-error);
  }
  .warnbox {
    display: flex;
    gap: var(--crt-space-3);
    padding: var(--crt-space-3);
    border: 2px solid var(--crt-status-starting);
    border-radius: var(--crt-radius-md);
    background: color-mix(in srgb, var(--crt-status-starting) 12%, transparent);
  }
  .warnbox ul {
    margin: 0;
    padding-left: 18px;
  }
  .check {
    display: flex;
    gap: var(--crt-space-2);
    align-items: center;
    font-weight: 600;
    cursor: pointer;
  }
  .note {
    margin: 0;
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
  .actions {
    display: flex;
    justify-content: space-between;
    gap: var(--crt-space-3);
    flex-wrap: wrap;
  }
  .btn.big {
    min-height: 52px;
  }

  @media (min-width: 1101px) {
    .summary {
      position: sticky;
      top: var(--crt-space-5);
    }
  }
  .summary h3 {
    margin: 0;
    font-size: var(--crt-type-label-size);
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
  .summary dl {
    margin: 0;
    display: grid;
    gap: 0;
  }
  .summary dl > div {
    display: grid;
    grid-template-columns: 90px minmax(0, 1fr);
    gap: var(--crt-space-2);
    padding: 6px 0;
    border-top: 2px solid var(--crt-border);
  }
  .summary dt {
    color: var(--crt-text-3);
    font-size: var(--crt-type-small-size);
  }
  .summary dd {
    margin: 0;
    font-size: var(--crt-type-small-size);
  }
  .evidence {
    margin: var(--crt-space-2) 0 0;
    padding-left: 18px;
    overflow-wrap: anywhere;
  }
  details summary {
    cursor: pointer;
  }
</style>
