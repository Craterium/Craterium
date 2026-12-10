<script lang="ts">
  import { onMount } from 'svelte';
  import { get, post, message } from '#lib/api.ts';
  import { has, type Right } from '#lib/access.ts';
  import { ago, bytes } from '#lib/format.ts';
  import {
    compact,
    safeHref,
    safeSrc,
    sourceName,
    versionsSummary,
    type AddonInfo,
    type Block,
    type Dependency,
    type Hit,
    type Inline,
    type Installed,
    type InstalledList,
    type InstallResult,
    type Project,
    type SearchResult,
    type Source,
    type Version,
  } from '#lib/plugins.ts';
  import Icon from '#lib/components/Icon.svelte';
  import Modal from '#lib/components/Modal.svelte';
  import Status from '#lib/components/Status.svelte';
  import ProgressRing from '#lib/components/ProgressRing.svelte';
  import type { Progress } from '#lib/progress.ts';

  // Plugins (Paper, Velocity, ...) or mods (Fabric, NeoForge, ...) from Modrinth
  // and Hangar. The panel looks everything up; the server's node downloads and
  // checks the files. Nothing here loads from a third-party origin: icons and
  // images come through the panel's image proxy.
  let { serverID, running, rights = [] }: { serverID: string; running: boolean; rights?: readonly Right[] } = $props();

  const base = $derived(`/servers/${serverID}/addons`);

  // downloads in flight: the node reports them on GET /servers/{id}/progress
  // ("addon:<version id>"); polled only while an install request is pending
  let jobs = $state<Record<string, Progress>>({});
  let pending = 0;
  let jobTimer: ReturnType<typeof setTimeout> | undefined;
  async function pollJobs() {
    try {
      const r = await get<{ jobs: { key: string; progress: Progress }[] }>(`/servers/${serverID}/progress`);
      jobs = Object.fromEntries(r.jobs.map((j) => [j.key, j.progress]));
    } catch {
      // the install's own answer says what went wrong
    }
  }
  async function tracked<T>(fn: () => Promise<T>): Promise<T> {
    if (pending++ === 0) {
      const loop = async () => {
        await pollJobs();
        if (pending > 0) jobTimer = setTimeout(loop, 500);
      };
      jobTimer = setTimeout(loop, 250);
    }
    try {
      return await fn();
    } finally {
      if (--pending === 0) {
        clearTimeout(jobTimer);
        jobs = {};
      }
    }
  }
  const jobOf = (versionID: string | undefined) => (versionID ? (jobs['addon:' + versionID] ?? null) : null);

  let info = $state<AddonInfo | null>(null);
  let error = $state('');
  let view = $state<'installed' | 'browse'>('installed');

  // installed
  let list = $state<InstalledList | null>(null);
  let listError = $state('');
  let loadingList = $state(false);
  let restartNeeded = $state(false);
  let restarting = $state(false);
  let removing = $state<Installed | null>(null);
  let removeOpen = $state(false);
  let rowBusy = $state<Record<string, boolean>>({});

  // browse
  let source = $state<Source>('modrinth');
  let query = $state('');
  let category = $state('');
  let sort = $state('relevance');
  let compatibleOnly = $state(true);
  let results = $state<Hit[]>([]);
  let total = $state(0);
  let searching = $state(false);
  let searchError = $state('');

  // project page
  let project = $state<Project | null>(null);
  let projectError = $state('');
  let versions = $state<Version[] | null>(null);
  let allVersions = $state(false);
  let installing = $state('');
  let notice = $state('');

  // dependencies offered after an install
  let deps = $state<Dependency[]>([]);
  let depsFor = $state('');
  let depsOpen = $state(false);
  let depsPick = $state<Record<string, boolean>>({});
  let depsBusy = $state(false);
  let depsError = $state('');

  const label = $derived(info?.platform.label ?? 'Plugins');
  const noun = $derived(info?.platform.kind === 'mod' ? 'mod' : 'plugin');
  const canWrite = $derived(!!info?.can_write);
  const installedIDs = $derived(new Set((list?.items ?? []).filter((i) => i.project_id).map((i) => `${i.source}/${i.project_id}`)));
  const updates = $derived((list?.items ?? []).filter((i) => i.update));
  const categories = $derived(info?.categories[source] ?? []);

  async function loadInfo() {
    try {
      info = await get<AddonInfo>(base);
      if (info.platform.sources.length && !info.platform.sources.includes(source)) source = info.platform.sources[0];
      error = '';
    } catch (e) {
      error = message(e);
    }
  }

  // updates from the installed version's channel (a release gets releases);
  // the toggle offers betas and alphas too. Kept per browser.
  let prerelease = $state(readPrerelease());
  function readPrerelease() {
    try {
      return localStorage.getItem('crt-addons-prerelease') === '1';
    } catch {
      return false;
    }
  }
  function setPrerelease(on: boolean) {
    prerelease = on;
    try {
      if (on) localStorage.setItem('crt-addons-prerelease', '1');
      else localStorage.removeItem('crt-addons-prerelease');
    } catch {
      // private mode: only for this page
    }
    loadList();
  }

  async function loadList() {
    loadingList = true;
    try {
      list = await get<InstalledList>(base + '/installed' + (prerelease ? '?prerelease=1' : ''));
      listError = '';
    } catch (e) {
      listError = message(e);
    } finally {
      loadingList = false;
    }
  }

  let searchSeq = 0;
  async function search(more = false) {
    const seq = ++searchSeq;
    searching = true;
    searchError = '';
    const p = new URLSearchParams({ source, q: query, sort, offset: String(more ? results.length : 0) });
    if (category) p.set('category', category);
    if (!compatibleOnly) p.set('all', '1');
    try {
      const r = await get<SearchResult>(`${base}/search?${p}`);
      if (seq !== searchSeq) return;
      results = more ? [...results, ...r.hits] : r.hits;
      total = r.total;
    } catch (e) {
      if (seq === searchSeq) searchError = message(e);
    } finally {
      if (seq === searchSeq) searching = false;
    }
  }

  // search as the user types, a moment after they stop
  let timer: ReturnType<typeof setTimeout> | undefined;
  function searchSoon() {
    clearTimeout(timer);
    timer = setTimeout(() => search(), 300);
  }

  function setSource(s: Source) {
    if (s === source) return;
    source = s;
    category = '';
    search();
  }

  async function openProject(h: { source: Source; id: string }) {
    project = null;
    versions = null;
    projectError = '';
    notice = '';
    allVersions = false;
    showAllRows = false;
    view = 'browse';
    window.scrollTo({ top: 0 });
    try {
      const [p] = await Promise.all([get<Project>(`${base}/project?source=${h.source}&id=${encodeURIComponent(h.id)}`), loadVersions(h)]);
      project = p;
    } catch (e) {
      projectError = message(e);
    }
  }

  async function loadVersions(h: { source: Source; id: string }) {
    const r = await get<{ versions: Version[] }>(
      `${base}/versions?source=${h.source}&id=${encodeURIComponent(h.id)}${allVersions ? '&all=1' : ''}`,
    );
    versions = r.versions;
  }

  async function toggleAllVersions() {
    if (!project) return;
    allVersions = !allVersions;
    versions = null;
    try {
      await loadVersions(project);
    } catch (e) {
      projectError = message(e);
    }
  }

  // the version a card's Install button takes: newest compatible release,
  // else the newest compatible version. Looked up a few at a time.
  let best = $state<Record<string, Version | null>>({});
  const bestQueue: Hit[] = [];
  let bestRunning = 0;
  const hitKey = (h: { source: Source; id: string }) => `${h.source}/${h.id}`;
  function pickBest(list: Version[]): Version | null {
    const ok = list.filter((v) => v.compatible && v.file && !v.file.external);
    return ok.find((v) => !v.channel || v.channel.toLowerCase() === 'release') ?? ok[0] ?? null;
  }
  function pumpBest() {
    while (bestRunning < 4 && bestQueue.length) {
      const h = bestQueue.shift()!;
      bestRunning++;
      get<{ versions: Version[] }>(`${base}/versions?source=${h.source}&id=${encodeURIComponent(h.id)}`)
        .then((r) => (best[hitKey(h)] = pickBest(r.versions)))
        .catch(() => (best[hitKey(h)] = null))
        .finally(() => {
          bestRunning--;
          pumpBest();
        });
    }
  }
  $effect(() => {
    for (const h of results) {
      const k = hitKey(h);
      if (k in best || bestQueue.some((q) => hitKey(q) === k)) continue;
      bestQueue.push(h);
    }
    pumpBest();
  });
  let cardInstalling = $state('');
  async function quickInstall(h: Hit) {
    const v = best[hitKey(h)];
    if (!v) return;
    cardInstalling = hitKey(h);
    searchError = '';
    try {
      const r = await tracked(() => post<InstallResult>(base + '/install', { source: v.source, project: v.project_id, version: v.id }));
      notice = r.already && !r.replaced ? `${h.title} ${v.number} is already installed.` : `Installed ${h.title} ${v.number}.`;
      if (r.replaced && r.replaced !== r.file) notice += ` It replaced ${r.replaced}.`;
      restartNeeded ||= r.restart_needed;
      offerDeps(h.title, r.deps);
      await loadList();
    } catch (e) {
      searchError = `${h.title}: ${message(e)}`;
    } finally {
      cardInstalling = '';
    }
  }

  // the project page shows the newest versions first, the rest on request
  const VERSIONS_SHOWN = 8;
  let showAllRows = $state(false);

  function installedOf(p: { source: Source; id: string }) {
    return list?.items.find((i) => i.source === p.source && i.project_id === p.id);
  }

  async function install(v: Version, title: string) {
    installing = v.id;
    notice = '';
    projectError = '';
    try {
      const r = await tracked(() => post<InstallResult>(base + '/install', { source: v.source, project: v.project_id, version: v.id }));
      notice = r.already && !r.replaced ? `${title} ${v.number} is already installed.` : `Installed ${title} ${v.number} as ${r.file}.`;
      if (r.replaced && r.replaced !== r.file) notice += ` It replaced ${r.replaced}.`;
      restartNeeded ||= r.restart_needed;
      offerDeps(title, r.deps);
      await loadList();
    } catch (e) {
      projectError = message(e);
    } finally {
      installing = '';
    }
  }

  function offerDeps(title: string, list: Dependency[]) {
    if (!list.length) return;
    deps = list;
    depsFor = title;
    depsPick = Object.fromEntries(list.filter((d) => !d.problem).map((d) => [d.project_id, true]));
    depsError = '';
    depsOpen = true;
  }

  async function installDeps() {
    depsBusy = true;
    depsError = '';
    try {
      const more: Dependency[] = [];
      for (const d of deps) {
        if (d.problem || !depsPick[d.project_id] || !d.version_id) continue;
        const r = await post<InstallResult>(base + '/install', { source: d.source, project: d.project_id, version: d.version_id });
        restartNeeded ||= r.restart_needed;
        more.push(...r.deps.filter((x) => !deps.some((y) => y.project_id === x.project_id)));
      }
      depsOpen = false;
      await loadList();
      if (more.length) offerDeps(depsFor, more);
    } catch (e) {
      depsError = message(e);
    } finally {
      depsBusy = false;
    }
  }

  async function rowAction(it: Installed, fn: () => Promise<{ restart_needed: boolean }>) {
    rowBusy = { ...rowBusy, [it.file]: true };
    listError = '';
    try {
      const r = await fn();
      restartNeeded ||= r.restart_needed;
      await loadList();
    } catch (e) {
      listError = message(e);
    } finally {
      rowBusy = { ...rowBusy, [it.file]: false };
    }
  }

  const update = (it: Installed) =>
    rowAction(it, async () => {
      const r = await tracked(() =>
        post<InstallResult>(base + '/install', {
          source: it.source,
          project: it.project_id,
          version: it.update!.version_id,
          replace: it.file,
        }),
      );
      offerDeps(it.title || it.file, r.deps);
      return r;
    });

  async function updateAll() {
    for (const it of updates) await update(it);
  }

  const toggle = (it: Installed) =>
    rowAction(it, () => post<{ restart_needed: boolean }>(base + '/toggle', { file: it.file, enabled: !it.enabled }));

  async function remove() {
    const it = removing;
    if (!it) return;
    removeOpen = false;
    await rowAction(it, () => post<{ restart_needed: boolean }>(base + '/remove', { file: it.file }));
  }

  async function restart() {
    restarting = true;
    try {
      await post(`/servers/${serverID}/power`, { action: 'restart' });
      restartNeeded = false;
    } catch (e) {
      listError = message(e);
    } finally {
      restarting = false;
    }
  }

  function showBrowse() {
    view = 'browse';
    project = null;
    if (!results.length) search();
  }

  onMount(() => {
    loadInfo().then(() => {
      if (info?.platform.supported) loadList();
    });
    return () => clearTimeout(timer);
  });

  const headingTag = (level = 1) => `h${Math.min(6, level + 2)}`;
</script>

{#snippet inlines(xs: Inline[] | undefined)}
  {#each xs ?? [] as x, i (i)}
    {#if x.t === 'text'}
      <span class:b={x.b} class:i={x.i} class:s={x.s}>{x.text}</span>
    {:else if x.t === 'code'}
      <code>{x.text}</code>
    {:else if x.t === 'br'}
      <br />
    {:else if x.t === 'link'}
      {#if safeHref(x.href)}
        <a href={safeHref(x.href)} target="_blank" rel="noopener noreferrer nofollow" class:b={x.b}>{@render inlines(x.in)}</a>
      {:else}
        {@render inlines(x.in)}
      {/if}
    {:else if x.t === 'img'}
      {#if safeSrc(x.src)}
        {#if safeHref(x.href)}
          <a href={safeHref(x.href)} target="_blank" rel="noopener noreferrer nofollow"><img class="md-img" src={safeSrc(x.src)} alt={x.text ?? ''} loading="lazy" /></a>
        {:else}
          <img class="md-img" src={safeSrc(x.src)} alt={x.text ?? ''} loading="lazy" />
        {/if}
      {:else if safeHref(x.href)}
        <!-- an image on another site: linked, not loaded -->
        <a class="ext-img" href={safeHref(x.href)} target="_blank" rel="noopener noreferrer nofollow" title="Image on another site (not loaded)">
          <Icon name="image" size={12} />{x.text || 'image'}
        </a>
      {/if}
    {/if}
  {/each}
{/snippet}

{#snippet blocks(bs: Block[] | undefined)}
  {#each bs ?? [] as b, i (i)}
    {#if b.t === 'h'}
      <svelte:element this={headingTag(b.level)} class="md-h">{@render inlines(b.in)}</svelte:element>
    {:else if b.t === 'p'}
      <p>{@render inlines(b.in)}</p>
    {:else if b.t === 'ul' || b.t === 'ol'}
      <svelte:element this={b.t}>
        {#each b.items ?? [] as it, j (j)}
          <li style:margin-left="{it.level * 20}px">{@render inlines(it.in)}</li>
        {/each}
      </svelte:element>
    {:else if b.t === 'code'}
      <pre><code>{b.text}</code></pre>
    {:else if b.t === 'quote'}
      <blockquote>{@render blocks(b.blocks)}</blockquote>
    {:else if b.t === 'hr'}
      <hr />
    {:else if b.t === 'table'}
      <div class="scroll">
        <table class="table md-table">
          <tbody>
            {#each b.rows ?? [] as row, r (r)}
              <tr>
                {#each row as cell, c (c)}
                  {#if r === 0}<th>{@render inlines(cell)}</th>{:else}<td>{@render inlines(cell)}</td>{/if}
                {/each}
              </tr>
            {/each}
          </tbody>
        </table>
      </div>
    {/if}
  {/each}
{/snippet}

{#snippet icon(src: string | undefined, size: number)}
  {#if safeSrc(src)}
    <img class="logo" src={safeSrc(src)} alt="" width={size} height={size} loading="lazy" />
  {:else}
    <span class="logo blank" style:width="{size}px" style:height="{size}px"><Icon name={noun === 'mod' ? 'mods' : 'plugin'} size={size >= 36 ? 24 : 12} /></span>
  {/if}
{/snippet}

{#if error}
  <p class="error" role="alert"><Icon name="alert" size={24} /> {error}</p>
{:else if info && !info.platform.supported}
  <section class="card">
    <div class="empty">
      <Icon name="plugin" size={48} />
      <p><strong>No plugins or mods here</strong></p>
      <p class="muted small">{info.platform.reason}</p>
    </div>
  </section>
{:else if info}
  <div class="bar">
    <div class="seg" role="tablist" aria-label="{label} view">
      <button role="tab" aria-selected={view === 'installed'} class:on={view === 'installed'} onclick={() => (view = 'installed')}>
        Installed{list ? ` (${list.items.length})` : ''}
      </button>
      <button role="tab" aria-selected={view === 'browse'} class:on={view === 'browse'} onclick={showBrowse}>Browse</button>
    </div>
    <span class="muted small">
      {info.platform.dir}/ · {info.platform.loaders.join(', ')}{info.platform.game_version ? ` · Minecraft ${info.platform.game_version}` : ''}
    </span>
  </div>

  {#if info.native_locked}
    <p class="note small"><Icon name="lock" size={24} /> This server runs natively, so only admins can install, update or remove {noun}s: a jar runs as the panel's own user. Switch it to Docker (Settings, Runtime) to let operators and users with the Plugins right manage them.</p>
  {/if}
  {#if restartNeeded && running}
    <p class="restart small" role="status">
      <Icon name="restart" size={24} />
      <span class="grow">Restart the server to apply the changes. {label} load on start.</span>
      {#if has(rights, 'power')}
        <button class="btn btn--secondary btn--sm" onclick={restart} disabled={restarting}><Icon name="restart" /> Restart now</button>
      {/if}
    </p>
  {/if}

  {#if view === 'installed'}
    <section class="card">
      <header class="row head">
        <h2><Icon name={noun === 'mod' ? 'mods' : 'plugin'} /> Installed {label.toLowerCase()}</h2>
        <div class="row">
          {#if canWrite && updates.length > 1}
            <button class="btn btn--secondary btn--sm" onclick={updateAll}><Icon name="update" /> Update all ({updates.length})</button>
          {/if}
          <button class="btn btn--ghost btn--sm" onclick={loadList} disabled={loadingList} aria-label="Check again"><Icon name="refresh" /></button>
        </div>
      </header>
      <p class="small muted">
        Jars in <code>{info.platform.dir}/</code>, matched by their hash against Modrinth (and the panel's own install records) to find updates.
        Disabled ones are renamed to <code>.jar.disabled</code>. Updates come from the installed version's channel: a release is offered releases only.
      </p>
      {#if list?.items.length}
        <label class="pre small">
          <input type="checkbox" checked={prerelease} onchange={(e) => setPrerelease(e.currentTarget.checked)} />
          <span>Offer beta and alpha versions as updates</span>
        </label>
      {/if}
      {#if listError}<p class="error" role="alert"><Icon name="alert" size={24} /> {listError}</p>{/if}
      {#if list?.lookup_error}<p class="note small"><Icon name="alert" size={24} /> {list.lookup_error} Updates are not known right now.</p>{/if}

      {#if !list && loadingList}
        <p class="muted small"><Status state="starting" label="Reading {info.platform.dir}/…" /></p>
      {:else if list && list.items.length === 0}
        <div class="empty">
          <Icon name={noun === 'mod' ? 'mods' : 'plugin'} size={48} />
          <p><strong>No {label.toLowerCase()} yet</strong></p>
          <p class="muted small">Find some on {info.platform.sources.map((s) => sourceName[s]).join(' and ')}.</p>
          <button class="btn btn--primary" onclick={showBrowse}><Icon name="search" /> Browse {label.toLowerCase()}</button>
        </div>
      {:else if list}
        <ul class="installed">
          {#each list.items as it (it.file)}
            <li class:off={!it.enabled}>
              {@render icon(it.icon, 36)}
              <div class="what">
                <div class="title-row">
                  {#if it.project_id && it.source}
                    <button class="linkish" onclick={() => openProject({ source: it.source!, id: it.project_id! })}>{it.title || it.project_id}</button>
                  {:else}
                    <strong>{it.file}</strong>
                  {/if}
                  {#if it.version}<span class="mono small">{it.version}</span>{/if}
                  {#if it.source}<span class="tag">{sourceName[it.source]}</span>{:else}<span class="tag muted">Unknown</span>{/if}
                  {#if !it.enabled}<span class="tag">Disabled</span>{/if}
                  {#if it.update}<span class="tag up"><Icon name="arrow-up" size={12} /> {it.update.version}</span>{/if}
                </div>
                <span class="mono small muted file">{it.file} · {bytes(it.size)}</span>
              </div>
              {#if canWrite}
                <div class="acts">
                  {#if it.update}
                    <button class="btn btn--primary btn--sm" disabled={rowBusy[it.file]} onclick={() => update(it)}>
                      {#if rowBusy[it.file] && jobOf(it.update.version_id)}<ProgressRing progress={jobOf(it.update.version_id)} label="Downloading the update" />{:else}<Icon name="update" />{/if}
                      Update
                    </button>
                  {/if}
                  <label class="toggle" title={it.enabled ? 'Enabled' : 'Disabled'}>
                    <input type="checkbox" role="switch" checked={it.enabled} disabled={rowBusy[it.file]} onchange={() => toggle(it)} />
                    <span class="visually-hidden">Enabled</span>
                  </label>
                  <button
                    class="btn btn--ghost btn--sm"
                    disabled={rowBusy[it.file]}
                    onclick={() => ((removing = it), (removeOpen = true))}
                    aria-label="Remove {it.file}"
                  >
                    <Icon name="trash" />
                  </button>
                </div>
              {/if}
            </li>
          {/each}
        </ul>
        {#if list.truncated}<p class="small muted">Only the first 1000 jars are listed.</p>{/if}
      {/if}
    </section>
  {:else if project || projectError || versions}
    <!-- project page -->
    <div class="row">
      <button class="btn btn--ghost btn--sm" onclick={() => ((project = null), (projectError = ''), (versions = null))}>
        <Icon name="arrow-left" /> Back to results
      </button>
    </div>
    {#if projectError}<p class="error" role="alert"><Icon name="alert" size={24} /> {projectError}</p>{/if}
    {#if notice}<p class="done small" role="status"><Icon name="check" size={24} /> {notice}</p>{/if}
    {#if project}
      {@const have = installedOf(project)}
      <section class="card">
        <header class="proj-head">
          {@render icon(project.icon, 48)}
          <div class="grow">
            <h2>{project.title}</h2>
            <p class="muted small">
              {#if project.author}by {project.author} · {/if}{compact(project.downloads)} downloads · updated {ago(project.updated)}{#if project.license}
                · {project.license}{/if}
            </p>
          </div>
        </header>
        <p>{project.description}</p>
        <div class="row small">
          <a href={safeHref(project.url)} target="_blank" rel="noopener noreferrer"><Icon name="external-link" size={12} /> {sourceName[project.source]}</a>
          {#each project.links as l (l.url)}
            <a href={safeHref(l.url)} target="_blank" rel="noopener noreferrer nofollow"><Icon name="external-link" size={12} /> {l.name}</a>
          {/each}
        </div>
        {#if have}
          <p class="small"><Status state="running" label="Installed: {have.version ?? have.file}" /></p>
        {/if}
      </section>

      <div class="proj-cols">
        <section class="card versions">
          <header class="row head">
            <h3>Versions</h3>
            <label class="toggle small">
              <input type="checkbox" role="switch" checked={!allVersions} onchange={toggleAllVersions} />
              <span>For {info.platform.game_version ? `Minecraft ${info.platform.game_version}` : 'this server'}</span>
            </label>
          </header>
          {#if !versions}
            <p class="muted small"><Status state="starting" label="Loading versions…" /></p>
          {:else if versions.length === 0}
            <p class="muted small">
              No version for this server{info.platform.game_version && !allVersions ? ` (Minecraft ${info.platform.game_version}, ${info.platform.loaders.join('/')})` : ''}.
            </p>
          {:else}
            <ul class="vlist">
              {#each showAllRows ? versions : versions.slice(0, VERSIONS_SHOWN) as v (v.id)}
                <li>
                  <div class="grow">
                    <strong class="mono">{v.number}</strong>
                    {#if v.channel && v.channel.toLowerCase() !== 'release'}<span class="tag warn">{v.channel}</span>{/if}
                    {#if !v.compatible}<span class="tag warn" title="Not made for this server's Minecraft version">Other version</span>{/if}
                    <span class="block small muted">{versionsSummary(v.game_versions)} · {ago(v.published)}{v.file ? ` · ${bytes(v.file.size)}` : ''}</span>
                  </div>
                  {#if have?.version_id === v.id}
                    <span class="tag ok">Installed</span>
                  {:else if v.file?.external}
                    <a class="btn btn--ghost btn--sm" href={safeHref(v.file.external)} target="_blank" rel="noopener noreferrer"><Icon name="external-link" /> External</a>
                  {:else if canWrite && v.file}
                    <button class="btn btn--sm" class:btn--primary={v.compatible} class:btn--secondary={!v.compatible} disabled={!!installing} onclick={() => install(v, project!.title)}>
                      {#if installing === v.id}<ProgressRing progress={jobOf(v.id)} label="Downloading {v.number}" />{:else}<Icon name="download" />{/if}
                      {installing === v.id ? 'Installing…' : have ? 'Switch' : 'Install'}
                    </button>
                  {/if}
                </li>
              {/each}
            </ul>
            {#if versions.length > VERSIONS_SHOWN}
              <button class="btn btn--ghost btn--sm" onclick={() => (showAllRows = !showAllRows)}>
                <Icon name={showAllRows ? 'chevron-up' : 'chevron-down'} />
                {showAllRows ? 'Show fewer' : `Show all ${versions.length} versions`}
              </button>
            {/if}
          {/if}
          {#if !canWrite && !info.native_locked}<p class="small muted">You can browse; installing needs the Plugins right on this server.</p>{/if}
        </section>

        <section class="card md">
          {#if project.body.length}
            {@render blocks(project.body)}
          {:else}
            <p class="muted small">No description.</p>
          {/if}
        </section>
      </div>
    {:else if !projectError}
      <p class="muted small"><Status state="starting" label="Loading…" /></p>
    {/if}
  {:else}
    <!-- search -->
    <section class="card">
      <div class="filters">
        {#if info.platform.sources.length > 1}
          <div class="seg" role="radiogroup" aria-label="Source">
            {#each info.platform.sources as s (s)}
              <button role="radio" aria-checked={source === s} class:on={source === s} onclick={() => setSource(s)}>{sourceName[s]}</button>
            {/each}
          </div>
        {/if}
        <label class="q">
          <span class="visually-hidden">Search</span>
          <input type="search" placeholder="Search {label.toLowerCase()} on {sourceName[source]}" bind:value={query} oninput={searchSoon} />
        </label>
        <label>
          <span class="visually-hidden">Category</span>
          <select bind:value={category} onchange={() => search()}>
            <option value="">All categories</option>
            {#each categories as c (c.id)}<option value={c.id}>{c.name}</option>{/each}
          </select>
        </label>
        <label>
          <span class="visually-hidden">Sort</span>
          <select bind:value={sort} onchange={() => search()}>
            <option value="relevance">Relevance</option>
            <option value="downloads">Downloads</option>
            <option value="updated">Recently updated</option>
            <option value="newest">Newest</option>
          </select>
        </label>
        <label class="toggle small">
          <input type="checkbox" role="switch" bind:checked={compatibleOnly} onchange={() => search()} />
          <span>Compatible only</span>
        </label>
      </div>

      {#if searchError}<p class="error" role="alert"><Icon name="alert" size={24} /> {searchError}</p>{/if}
      {#if notice}<p class="done small" role="status"><Icon name="check" size={24} /> {notice}</p>{/if}

      {#if results.length === 0 && !searching && !searchError}
        <div class="empty">
          <Icon name="search" size={48} />
          <p><strong>Nothing found</strong></p>
          <p class="muted small">Try other words{compatibleOnly ? ', or turn off "Compatible only"' : ''}.</p>
        </div>
      {:else}
        <p class="small muted">{compact(total)} {total === 1 ? 'result' : 'results'} on {sourceName[source]}</p>
        <ul class="hits">
          {#each results as h (h.source + h.id)}
            {@const k = hitKey(h)}
            {@const v = best[k]}
            {@const has = installedIDs.has(k)}
            <li class="hit-card">
              <button class="hit" onclick={() => openProject(h)}>
                {@render icon(h.icon, 48)}
                <span class="hit-text">
                  <span class="title-row">
                    <strong>{h.title}</strong>
                    {#if has}<span class="tag ok">Installed</span>{/if}
                  </span>
                  {#if h.author}<span class="small muted">by {h.author}</span>{/if}
                  <span class="desc small">{h.description}</span>
                  <span class="small muted stats">
                    <span><Icon name="download" size={12} /> {compact(h.downloads)}</span>
                    <span><Icon name="clock" size={12} /> {ago(h.updated)}</span>
                    {#each h.categories.slice(0, 3) as c (c)}<span class="tag">{c.replaceAll('_', ' ').replaceAll('-', ' ')}</span>{/each}
                  </span>
                </span>
              </button>
              <div class="hit-foot small">
                {#if !(k in best)}
                  <span class="muted">Finding a version…</span>
                {:else if v}
                  <span class="mono ver" title="{v.name} · {versionsSummary(v.game_versions)}">{v.number}</span>
                  {#if v.channel && v.channel.toLowerCase() !== 'release'}<span class="tag warn">{v.channel}</span>{/if}
                  <span class="muted">{versionsSummary(v.game_versions)}</span>
                {:else}
                  <span class="muted">No version for this server</span>
                {/if}
                <span class="spacer"></span>
                {#if canWrite && v && !has}
                  <button class="btn btn--primary btn--sm" disabled={!!cardInstalling} onclick={() => quickInstall(h)}>
                    {#if cardInstalling === k}<ProgressRing progress={jobOf(v.id)} label="Downloading {h.title}" />{:else}<Icon name="download" />{/if}
                    {cardInstalling === k ? 'Installing…' : 'Install'}
                  </button>
                {/if}
              </div>
            </li>
          {/each}
        </ul>
        {#if results.length < total}
          <div class="row center">
            <button class="btn btn--secondary" onclick={() => search(true)} disabled={searching}>{searching ? 'Loading…' : 'Load more'}</button>
          </div>
        {/if}
      {/if}
      {#if searching && results.length === 0}<p class="muted small"><Status state="starting" label="Searching…" /></p>{/if}
    </section>
  {/if}
{/if}

<Modal bind:open={removeOpen} title="Remove {removing?.title || removing?.file}?" icon="trash">
  <p>This deletes <code>{info?.platform.dir}/{removing?.file}</code>. Its configuration folder stays.{running ? ' The server keeps using it until it restarts.' : ''}</p>
  {#snippet actions()}
    <button class="btn btn--ghost" onclick={() => (removeOpen = false)}>Cancel</button>
    <button class="btn btn--danger" onclick={remove}><Icon name="trash" /> Remove</button>
  {/snippet}
</Modal>

<Modal bind:open={depsOpen} title="{depsFor} needs more" icon="package">
  <p>These are required and not installed yet. Install them too?</p>
  <ul class="deps">
    {#each deps as d (d.project_id || d.title)}
      <li>
        {#if d.problem}
          <span class="grow">
            <strong>{d.title}</strong>
            <span class="block small muted">{d.problem}</span>
          </span>
          {#if safeHref(d.external)}<a class="small" href={safeHref(d.external)} target="_blank" rel="noopener noreferrer"><Icon name="external-link" size={12} /> Open</a>{/if}
        {:else}
          <label class="dep">
            <input type="checkbox" bind:checked={depsPick[d.project_id]} />
            {@render icon(d.icon, 24)}
            <span class="grow"><strong>{d.title}</strong> <span class="mono small muted">{d.version}</span></span>
          </label>
        {/if}
      </li>
    {/each}
  </ul>
  {#if depsError}<p class="error"><Icon name="alert" size={24} /> {depsError}</p>{/if}
  {#snippet actions()}
    <button class="btn btn--ghost" onclick={() => (depsOpen = false)}>Not now</button>
    <button class="btn btn--primary" disabled={depsBusy || !Object.values(depsPick).some(Boolean)} onclick={installDeps}>
      <Icon name="download" /> {depsBusy ? 'Installing…' : 'Install selected'}
    </button>
  {/snippet}
</Modal>

<style>
  h2,
  h3 {
    display: flex;
    align-items: center;
    gap: 8px;
    margin: 0;
  }
  .head {
    justify-content: space-between;
  }
  .card > p {
    margin: 0;
  }
  .bar {
    display: flex;
    align-items: center;
    gap: var(--crt-space-3);
    flex-wrap: wrap;
  }
  .grow {
    flex: 1;
    min-width: 0;
  }
  .center {
    justify-content: center;
  }
  .mono {
    font-family: var(--crt-font-mono);
    font-size: var(--crt-type-code-size);
  }
  .tag {
    display: inline-flex;
    align-items: center;
    gap: 4px;
    font-size: var(--crt-type-label-size);
    padding: 0 6px;
    border: 2px solid var(--crt-border);
    color: var(--crt-text-2);
    white-space: nowrap;
    text-transform: capitalize;
  }
  .tag.ok {
    border-color: var(--crt-status-running);
    color: var(--crt-text);
  }
  .tag.up {
    border-color: var(--crt-accent);
    color: var(--crt-text);
    text-transform: none;
  }
  .tag.warn {
    border-color: var(--crt-status-warning);
  }
  .restart,
  .done {
    display: flex;
    gap: 8px;
    align-items: center;
    flex-wrap: wrap;
    margin: 0;
    padding: 8px 12px;
    border: 2px solid var(--crt-status-starting);
    background: var(--crt-surface-1);
  }
  .done {
    border-color: var(--crt-status-running);
  }
  .logo {
    flex: none;
    border: 2px solid var(--crt-border);
    background: var(--crt-surface-2);
    object-fit: cover;
    box-sizing: content-box;
  }
  .logo.blank {
    display: inline-grid;
    place-items: center;
    color: var(--crt-text-3);
  }
  .linkish {
    font: inherit;
    font-weight: 600;
    padding: 0;
    border: 0;
    background: none;
    color: var(--crt-text);
    cursor: pointer;
    text-align: left;
  }
  .linkish:hover {
    color: var(--crt-accent);
    text-decoration: underline;
  }

  .pre {
    display: inline-flex;
    gap: var(--crt-space-2);
    align-items: center;
    justify-self: start;
    cursor: pointer;
  }
  .pre input {
    accent-color: var(--crt-accent);
  }
  /* installed */
  .installed,
  .vlist,
  .hits,
  .deps {
    list-style: none;
    margin: 0;
    padding: 0;
  }
  .installed li {
    display: flex;
    align-items: center;
    gap: var(--crt-space-3);
    padding: var(--crt-space-3) 0;
    border-top: 2px solid var(--crt-border);
  }
  .installed li.off .logo,
  .installed li.off .what {
    opacity: 0.6;
  }
  .what {
    flex: 1;
    min-width: 0;
    display: grid;
    gap: 2px;
  }
  .title-row {
    display: flex;
    align-items: center;
    gap: 8px;
    flex-wrap: wrap;
  }
  .file {
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }
  .acts {
    display: flex;
    align-items: center;
    gap: var(--crt-space-2);
    flex: none;
  }

  /* search */
  .filters {
    display: flex;
    flex-wrap: wrap;
    gap: var(--crt-space-3);
    align-items: center;
  }
  .filters .q {
    flex: 1 1 260px;
  }
  .filters select {
    width: auto;
  }
  .hits {
    display: grid;
    grid-template-columns: repeat(auto-fill, minmax(min(100%, 380px), 1fr));
    gap: var(--crt-space-3);
  }
  .hit-card {
    display: flex;
    flex-direction: column;
    background: var(--crt-surface-1);
    border: 2px solid var(--crt-border);
    border-radius: var(--crt-radius-md);
  }
  .hit-card:hover {
    border-color: var(--crt-border-strong);
  }
  .hit {
    flex: 1;
    display: flex;
    gap: var(--crt-space-3);
    width: 100%;
    padding: var(--crt-space-3);
    font: inherit;
    text-align: left;
    color: var(--crt-text);
    background: none;
    border: 0;
    cursor: pointer;
  }
  .hit:focus-visible {
    outline: 3px solid var(--crt-focus);
    outline-offset: -3px;
  }
  .hit-foot {
    display: flex;
    align-items: center;
    flex-wrap: wrap;
    gap: 6px var(--crt-space-2);
    min-height: 44px;
    padding: var(--crt-space-2) var(--crt-space-3);
    border-top: 2px solid var(--crt-border);
  }
  .hit-foot .ver {
    max-width: 14ch;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }
  .hit-foot .spacer {
    flex: 1;
  }
  .hit-text {
    display: grid;
    gap: 4px;
    min-width: 0;
    align-content: start;
  }
  .desc {
    color: var(--crt-text-2);
    display: -webkit-box;
    -webkit-line-clamp: 2;
    line-clamp: 2;
    -webkit-box-orient: vertical;
    overflow: hidden;
  }
  .stats {
    display: flex;
    gap: 10px;
    flex-wrap: wrap;
    align-items: center;
  }
  .stats > span {
    display: inline-flex;
    align-items: center;
    gap: 4px;
  }

  /* project page */
  .proj-head {
    display: flex;
    gap: var(--crt-space-4);
    align-items: center;
  }
  .proj-head p {
    margin: 4px 0 0;
  }
  .proj-cols {
    display: grid;
    grid-template-columns: minmax(0, 340px) minmax(0, 1fr);
    gap: var(--crt-space-4);
    align-items: start;
  }
  @media (max-width: 900px) {
    .proj-cols {
      grid-template-columns: minmax(0, 1fr);
    }
  }
  .vlist li {
    display: flex;
    gap: var(--crt-space-3);
    align-items: center;
    padding: var(--crt-space-2) 0;
    border-top: 2px solid var(--crt-border);
  }
  .vlist .tag {
    margin-left: 4px;
  }

  /* description */
  .md {
    overflow-wrap: anywhere;
    gap: var(--crt-space-3);
  }
  .md :global(.md-h) {
    margin: var(--crt-space-2) 0 0;
  }
  .md p,
  .md ul,
  .md ol,
  .md pre,
  .md blockquote {
    margin: 0;
  }
  .md ul,
  .md ol {
    padding-left: 22px;
  }
  .md blockquote {
    padding-left: var(--crt-space-3);
    border-left: 4px solid var(--crt-border-strong);
    color: var(--crt-text-2);
  }
  .md hr {
    width: 100%;
    border: 0;
    border-top: 2px solid var(--crt-border);
  }
  .md pre {
    overflow-x: auto;
  }
  /* a code block is one box, not one inline-code chip per line */
  .md pre code {
    padding: 0;
    border: 0;
    background: none;
    font-size: inherit;
  }
  .md :global(h3.md-h) {
    font-size: var(--crt-type-h2-size);
    line-height: var(--crt-type-h2-line);
  }
  .md :global(h4.md-h) {
    font-size: var(--crt-type-h3-size);
    line-height: var(--crt-type-h3-line);
  }
  .md :global(h5.md-h),
  .md :global(h6.md-h) {
    font-size: var(--crt-type-body-size);
  }
  .md .md-img {
    max-width: 100%;
    height: auto;
    vertical-align: middle;
  }
  .md .b {
    font-weight: 700;
  }
  .md .i {
    font-style: italic;
  }
  .md .s {
    text-decoration: line-through;
  }
  .ext-img {
    display: inline-flex;
    align-items: center;
    gap: 4px;
    font-size: var(--crt-type-small-size);
    padding: 0 4px;
    border: 2px dashed var(--crt-border-strong);
    color: var(--crt-text-2);
    text-decoration: none;
  }
  .scroll {
    overflow-x: auto;
  }
  .md-table td,
  .md-table th {
    padding: 6px 10px;
  }

  /* dependencies */
  .deps li {
    display: flex;
    align-items: center;
    gap: var(--crt-space-3);
    padding: var(--crt-space-2) 0;
    border-top: 2px solid var(--crt-border);
  }
  .dep {
    display: flex;
    align-items: center;
    gap: var(--crt-space-3);
    width: 100%;
    cursor: pointer;
  }
  .dep input {
    width: 18px;
    height: 18px;
    accent-color: var(--crt-accent);
  }

  @media (max-width: 640px) {
    .installed li {
      flex-wrap: wrap;
    }
    .acts {
      width: 100%;
      justify-content: flex-end;
    }
    .filters select,
    .filters label:not(.toggle) {
      width: 100%;
    }
    .proj-head {
      align-items: flex-start;
    }
  }
</style>
