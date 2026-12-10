<script lang="ts">
  // The contents of one backup: browse, search, preview text files, and
  // restore or download single files and folders. Looks like the file
  // manager; nothing here changes the backup.
  import { onDestroy, untrack } from 'svelte';
  import { get, post, message, type Backup, type BackupFileEntry, type BackupFiles, type BackupFilePreview } from '#lib/api.ts';
  import { isArchive, languageOf, parentOf } from '#lib/files.ts';
  import { ago, bytes } from '#lib/format.ts';
  import type { Progress } from '#lib/progress.ts';
  import Icon from './Icon.svelte';
  import Modal from './Modal.svelte';
  import CodeEditor from './CodeEditor.svelte';
  import ProgressBar from './ProgressBar.svelte';

  let {
    serverID,
    backup,
    onclose,
    onstarted,
  }: { serverID: string; backup: Backup; onclose: () => void; onstarted: (text: string) => void } = $props();

  const base = $derived(`/servers/${serverID}/backups/${backup.id}/files`);
  const taken = $derived(new Date(backup.created_at).toLocaleString(undefined, { dateStyle: 'medium', timeStyle: 'short' }));

  let dir = $state('.');
  let entries = $state<BackupFileEntry[]>([]);
  let truncated = $state(false);
  let hidden = $state(0);
  let canSecrets = $state(false);
  let running = $state(false);
  let sideFolder = $state('');
  let total = $state<{ files: number; bytes: number } | null>(null);
  let loading = $state(false);
  let error = $state('');
  // the node reads the backup's file list once (older and S3-only backups)
  let indexing = $state<{ progress?: Progress | null } | null>(null);
  let selected = $state<Map<string, BackupFileEntry>>(new Map());

  let query = $state('');
  let results = $state<BackupFileEntry[] | null>(null);

  const rows = $derived(results ?? entries);
  const crumbs = $derived(dir === '.' ? [] : dir.split('/'));
  const selection = $derived([...selected.values()]);
  const selBytes = $derived(selection.reduce((n, e) => n + (e.type === 'symlink' ? 0 : e.size), 0));

  let timer: ReturnType<typeof setTimeout> | undefined;
  onDestroy(() => clearTimeout(timer));

  async function load(p: string, q = '') {
    clearTimeout(timer);
    loading = true;
    error = '';
    try {
      const r = await get<BackupFiles>(`${base}?path=${encodeURIComponent(p)}${q ? `&q=${encodeURIComponent(q)}` : ''}`);
      if (r.state === 'indexing') {
        indexing = { progress: r.progress };
        timer = setTimeout(() => load(p, q), 1000);
        return;
      }
      indexing = null;
      hidden = r.hidden;
      canSecrets = r.can_secrets;
      running = r.running;
      sideFolder = r.side_folder;
      total = { files: r.files, bytes: r.bytes };
      truncated = r.truncated;
      if (q) {
        results = r.entries;
      } else {
        dir = r.path;
        entries = r.entries;
        results = null;
      }
    } catch (e) {
      indexing = null;
      error = message(e);
    } finally {
      loading = false;
    }
  }

  $effect(() => {
    backup.id;
    untrack(() => load('.'));
  });

  function open(p: string) {
    query = '';
    load(p);
  }

  let searchTimer: ReturnType<typeof setTimeout> | undefined;
  function onsearch() {
    clearTimeout(searchTimer);
    searchTimer = setTimeout(() => {
      const q = query.trim();
      if (!q) {
        results = null;
        return;
      }
      load(dir, q);
    }, 300);
  }

  function toggle(e: BackupFileEntry) {
    const m = new Map(selected);
    if (m.has(e.path)) m.delete(e.path);
    else m.set(e.path, e);
    selected = m;
  }
  function toggleAll() {
    const all = rows.length > 0 && rows.every((r) => selected.has(r.path));
    const m = new Map(selected);
    for (const r of rows) {
      if (all) m.delete(r.path);
      else m.set(r.path, r);
    }
    selected = m;
  }

  function iconFor(e: BackupFileEntry): string {
    if (e.type === 'dir') return 'folder';
    if (isArchive(e.name)) return 'file-zip';
    if (/\.jar$/i.test(e.name)) return 'package';
    if (/\.(png|jpe?g|gif|webp)$/i.test(e.name)) return 'file-image';
    if (/\.(ya?ml|json5?|toml|properties|txt|cfg|conf|ini|log|md|sh|hocon|mcmeta)$/i.test(e.name)) return 'file-text';
    return 'file';
  }
  const previewable = (e: BackupFileEntry) => e.type === 'file' && !/\.(jar|zip|gz|zst|tar|png|jpe?g|gif|webp|mca|dat|dat_old|db|mv\.db|sqlite)$/i.test(e.name);

  function activate(e: BackupFileEntry) {
    if (e.type === 'dir') open(e.path);
    else if (e.type === 'file') preview(e);
  }

  // ---- preview ----
  let previewOpen = $state(false);
  let previewing = $state<BackupFileEntry | null>(null);
  let previewText = $state('');
  let previewMasked = $state(false);
  let previewError = $state('');
  let previewLoading = $state(false);

  async function preview(e: BackupFileEntry) {
    previewing = e;
    previewText = '';
    previewMasked = false;
    previewError = '';
    previewOpen = true;
    previewLoading = true;
    try {
      const r = await get<BackupFilePreview>(`${base}/content?path=${encodeURIComponent(e.path)}`);
      previewText = r.content;
      previewMasked = r.masked;
    } catch (err) {
      previewError = message(err);
    } finally {
      previewLoading = false;
    }
  }

  // ---- restore and download ----
  let restoreOpen = $state(false);
  let inPlace = $state(false);
  let restorePaths = $state<BackupFileEntry[]>([]);
  let restoreError = $state('');
  let restoreBusy = $state(false);

  function askRestore(list: BackupFileEntry[], place: boolean) {
    restorePaths = list;
    inPlace = place;
    restoreError = '';
    restoreOpen = true;
  }

  async function restore() {
    restoreBusy = true;
    restoreError = '';
    try {
      await post(`${base}/restore`, { paths: restorePaths.map((e) => e.path), in_place: inPlace });
      restoreOpen = false;
      const what = restorePaths.length === 1 ? restorePaths[0].path : `${restorePaths.length} items`;
      onstarted(inPlace ? `Restoring ${what} in place.` : `Restoring ${what} into ${sideFolder}.`);
    } catch (e) {
      restoreError = message(e);
    } finally {
      restoreBusy = false;
    }
  }

  function download(list: BackupFileEntry[]) {
    const q = list.map((e) => 'path=' + encodeURIComponent(e.path)).join('&');
    const a = document.createElement('a');
    a.href = `/api/v1${base}/download?${q}`;
    a.download = '';
    document.body.append(a);
    a.click();
    a.remove();
  }
</script>

<section class="card browser" aria-label="Files in the backup">
  <header class="row head">
    <h2><Icon name="archive" /> Backup from {taken}</h2>
    <button class="btn btn--ghost btn--sm" onclick={onclose}><Icon name="arrow-left" /> Back to backups</button>
  </header>
  <p class="small muted">
    {#if backup.note}“{backup.note}”.{' '}{/if}Browse the backup, open text files, and restore single files or folders. The backup itself never changes.
    {#if total}{total.files} files, {bytes(total.bytes)}.{/if}
  </p>

  {#if indexing}
    <div class="indexing">
      <p class="small"><Icon name="clock" /> Reading the backup's file list. This happens once per backup and can take a while for large ones.</p>
      <ProgressBar progress={indexing.progress} label={indexing.progress?.label ?? 'Reading the backup'} />
    </div>
  {:else}
    <div class="toolbar row">
      <nav class="crumbs grow" aria-label="Folder">
        <button class="crumb" onclick={() => open('.')} aria-label="Top of the backup"><Icon name="home" /></button>
        {#each crumbs as c, i}
          <span class="sep">/</span>
          <button class="crumb" onclick={() => open(crumbs.slice(0, i + 1).join('/'))} aria-current={i === crumbs.length - 1 ? 'page' : undefined}>{c}</button>
        {/each}
      </nav>
      <label class="search">
        <Icon name="search" />
        <input type="search" placeholder="Search by name" bind:value={query} oninput={onsearch} aria-label="Search the backup" />
      </label>
    </div>

    {#if selection.length}
      <div class="selbar row" role="toolbar" aria-label="Selection">
        <strong>{selection.length} selected</strong>
        <span class="small muted">{bytes(selBytes)}</span>
        <button class="btn btn--secondary btn--sm" onclick={() => askRestore(selection, false)}><Icon name="restore" /> Restore next to the files</button>
        <button class="btn btn--ghost btn--sm" onclick={() => askRestore(selection, true)}><Icon name="restore" /> Restore in place</button>
        {#if canSecrets}
          <button class="btn btn--ghost btn--sm" onclick={() => download(selection)}><Icon name="download" /> Download</button>
        {/if}
        <span class="spacer"></span>
        <button class="btn btn--ghost btn--sm" onclick={() => (selected = new Map())}>Clear</button>
      </div>
    {/if}

    {#if error}<p class="error" role="alert"><Icon name="alert" size={24} /> {error}</p>{/if}
    {#if results}
      <p class="small muted">
        {results.length}{truncated ? '+' : ''} result{results.length === 1 ? '' : 's'} for “{query.trim()}”{dir === '.' ? '' : ` in ${dir}`}.
        <button class="link" onclick={() => ((query = ''), (results = null))}>Back to {dir === '.' ? 'the top' : dir}</button>
      </p>
    {/if}

    <div class="scroll">
      <table class="table">
        <thead>
          <tr>
            <th class="check">
              <input type="checkbox" aria-label="Select all" checked={rows.length > 0 && rows.every((r) => selected.has(r.path))} onchange={toggleAll} />
            </th>
            <th>Name</th>
            <th class="num">Size</th>
            <th class="when">Modified</th>
            <th class="acts"><span class="visually-hidden">Actions</span></th>
          </tr>
        </thead>
        <tbody>
          {#if !results && dir !== '.'}
            <tr class="up">
              <td></td>
              <td colspan="4"><button class="name" onclick={() => open(parentOf(dir))}><Icon name="arrow-up" /> ..</button></td>
            </tr>
          {/if}
          {#each rows as e (e.path)}
            <tr class:sel={selected.has(e.path)} ondblclick={() => activate(e)}>
              <td class="check">
                <input type="checkbox" aria-label="Select {e.name}" checked={selected.has(e.path)} onchange={() => toggle(e)} />
              </td>
              <td>
                <button class="name" onclick={() => (e.type === 'dir' ? open(e.path) : previewable(e) ? preview(e) : toggle(e))} title={results ? e.path : e.name}>
                  <Icon name={iconFor(e)} duotone={e.type === 'dir'} />
                  <span>{results ? e.path : e.name}</span>
                  {#if e.type === 'symlink'}<span class="tag" title={e.link}>link</span>{/if}
                </button>
              </td>
              <td class="num">
                {#if e.type === 'dir'}{e.items ? `${bytes(e.size) === '–' ? '0 B' : bytes(e.size)} · ${e.items}` : results ? '' : 'empty'}{:else if e.type === 'file'}{bytes(e.size) === '–' ? '0 B' : bytes(e.size)}{/if}
              </td>
              <td class="when" title={e.mod_time ? new Date(e.mod_time).toLocaleString() : ''}>{e.mod_time ? ago(e.mod_time) : ''}</td>
              <td class="acts">
                <span class="row-acts">
                  {#if previewable(e)}
                    <button class="btn btn--ghost btn--sm" onclick={() => preview(e)} aria-label="Open {e.name}" title="Open"><Icon name="eye" /></button>
                  {/if}
                  <button class="btn btn--ghost btn--sm" onclick={() => askRestore([e], false)} aria-label="Restore {e.name}" title="Restore next to the files"><Icon name="restore" /></button>
                  {#if canSecrets}
                    <button class="btn btn--ghost btn--sm" onclick={() => download([e])} aria-label="Download {e.name}" title="Download as zip"><Icon name="download" /></button>
                  {/if}
                </span>
              </td>
            </tr>
          {:else}
            {#if !loading}
              <tr><td colspan="5" class="muted empty-row">{results ? 'Nothing matches.' : 'This folder is empty in the backup.'}</td></tr>
            {/if}
          {/each}
        </tbody>
      </table>
    </div>
    {#if truncated && !results}
      <p class="small muted hint-line">This folder holds more entries than are shown. Search by name to find the rest.</p>
    {/if}
    {#if hidden}
      <p class="small muted hint-line">
        <Icon name="lock" size={12} />
        {hidden} secret file{hidden === 1 ? ' is' : 's are'} hidden here. Seeing them needs the Secrets right on this server.
      </p>
    {/if}
    {#if !canSecrets}
      <p class="small muted hint-line">Downloading from a backup needs the Secrets right on this server. Text files open here, with passwords masked.</p>
    {/if}
  {/if}
</section>

<Modal bind:open={previewOpen} title={previewing?.name ?? ''} icon="file-text" wide>
  {#if previewing}
    <p class="small muted mono">{previewing.path} · {bytes(previewing.size) === '–' ? '0 B' : bytes(previewing.size)} · in the backup from {taken}</p>
  {/if}
  {#if previewLoading}
    <p class="small muted">Reading the file from the backup…</p>
  {:else if previewError}
    <p class="error" role="alert"><Icon name="alert" size={24} /> {previewError}</p>
  {:else if previewing}
    {#if previewMasked}
      <p class="note small"><Icon name="lock" /> Passwords and tokens are shown as ********. Seeing them needs the Secrets right on this server.</p>
    {/if}
    <div class="preview">
      <CodeEditor value={previewText} language={languageOf(previewing.name)} readonly label="File in the backup" />
    </div>
  {/if}
  {#snippet actions()}
    <button class="btn btn--ghost" onclick={() => (previewOpen = false)}>Close</button>
    {#if previewing}
      <button class="btn btn--secondary" onclick={() => ((previewOpen = false), askRestore([previewing!], false))}><Icon name="restore" /> Restore this file</button>
    {/if}
  {/snippet}
</Modal>

<Modal bind:open={restoreOpen} title={inPlace ? 'Restore in place?' : 'Restore next to the files'} icon="restore">
  <p>
    {restorePaths.length === 1 ? `“${restorePaths[0].path}”` : `${restorePaths.length} files and folders`}
    ({bytes(restorePaths.reduce((n, e) => n + e.size, 0))}) from the backup of {taken}:
  </p>
  {#if restorePaths.length > 1}
    <ul class="paths mono small">
      {#each restorePaths.slice(0, 8) as e (e.path)}<li>{e.path}</li>{/each}
      {#if restorePaths.length > 8}<li>and {restorePaths.length - 8} more</li>{/if}
    </ul>
  {/if}
  {#if inPlace}
    <ol class="steps">
      <li>A safety backup of the whole server is taken first. If anything goes wrong, restore that one.</li>
      <li>Each chosen file or folder is replaced with its copy from the backup. Files added to a chosen folder since then are removed.</li>
    </ol>
    {#if running}
      <p class="note small"><Icon name="info" /> The server is running. World folders can only be restored in place while it is stopped; other files are replaced while it runs, and most plugins read them on the next restart.</p>
    {/if}
  {:else}
    <p class="small">
      They are unpacked into <code>{sideFolder}/</code> in the server folder, with their own paths below it. Nothing that is there now is overwritten. Copy what you need from there in the Files tab.
    </p>
  {/if}
  {#if restoreError}<p class="error" role="alert"><Icon name="alert" size={24} /> {restoreError}</p>{/if}
  {#snippet actions()}
    <button class="btn btn--ghost" onclick={() => (restoreOpen = false)}>Cancel</button>
    {#if inPlace}
      <button class="btn btn--danger" disabled={restoreBusy} onclick={restore}><Icon name="restore" /> Replace the files</button>
    {:else}
      <button class="btn btn--primary" disabled={restoreBusy} onclick={restore}><Icon name="restore" /> Restore</button>
    {/if}
  {/snippet}
</Modal>

<style>
  .browser {
    display: grid;
    gap: var(--crt-space-3);
    align-content: start;
  }
  h2 {
    display: flex;
    align-items: center;
    gap: 8px;
    margin: 0;
  }
  .head {
    justify-content: space-between;
    flex-wrap: wrap;
    gap: var(--crt-space-2);
  }
  .browser > p {
    margin: 0;
  }
  .indexing {
    display: grid;
    gap: 8px;
    padding: 8px 12px;
    border: 2px solid var(--crt-status-starting);
  }
  .indexing p {
    display: flex;
    align-items: center;
    gap: 8px;
    margin: 0;
  }
  .toolbar {
    gap: var(--crt-space-2);
  }
  .grow {
    flex: 1;
    min-width: 0;
  }
  .crumbs {
    display: flex;
    align-items: center;
    flex-wrap: wrap;
    gap: 2px;
    font-family: var(--crt-font-mono);
    font-size: var(--crt-type-code-size);
  }
  .crumb {
    display: inline-flex;
    align-items: center;
    padding: 4px 6px;
    font: inherit;
    color: var(--crt-text-2);
    background: none;
    border: 2px solid transparent;
    border-radius: var(--crt-radius-sm);
    cursor: pointer;
  }
  .crumb:hover,
  .crumb[aria-current] {
    color: var(--crt-text);
    border-color: var(--crt-border);
  }
  .sep {
    color: var(--crt-text-3);
  }
  .search {
    display: inline-flex;
    align-items: center;
    gap: 6px;
    padding: 0 8px;
    border: 2px solid var(--crt-border);
    border-radius: var(--crt-radius-md);
    background: var(--crt-surface-1);
  }
  .search:focus-within {
    border-color: var(--crt-focus);
  }
  .search input {
    width: 180px;
    padding: 6px 0;
    font: inherit;
    font-size: var(--crt-type-small-size);
    color: var(--crt-text);
    background: none;
    border: 0;
    outline: 0;
  }
  .selbar {
    gap: var(--crt-space-2);
    flex-wrap: wrap;
    padding: 6px 10px;
    background: var(--crt-surface-2);
    border: 2px solid var(--crt-border-strong);
    border-radius: var(--crt-radius-md);
  }
  .spacer {
    flex: 1;
  }
  .scroll {
    position: relative;
    overflow-x: auto;
    border: 2px solid var(--crt-border);
    border-radius: var(--crt-radius-md);
    background: var(--crt-surface-1);
  }
  .table td,
  .table th {
    padding: 6px 10px;
  }
  .table tbody tr:hover {
    background: var(--crt-surface-2);
  }
  .table tbody tr.sel {
    background: var(--crt-selection);
  }
  .check {
    width: 1px;
  }
  .check input {
    accent-color: var(--crt-accent);
    width: 16px;
    height: 16px;
  }
  .num,
  .when {
    white-space: nowrap;
    color: var(--crt-text-2);
    font-family: var(--crt-font-mono);
    font-size: var(--crt-type-code-size);
  }
  .num {
    text-align: right;
  }
  .acts {
    width: 1px;
    white-space: nowrap;
  }
  .row-acts {
    display: inline-flex;
    gap: 2px;
    opacity: 0;
  }
  tr:hover .row-acts,
  tr:focus-within .row-acts,
  tr.sel .row-acts {
    opacity: 1;
  }
  @media (hover: none) {
    .row-acts {
      opacity: 1;
    }
  }
  @media (max-width: 560px) {
    .when {
      display: none;
    }
    .search input {
      width: 120px;
    }
  }
  .name {
    display: inline-flex;
    align-items: center;
    gap: 8px;
    max-width: 100%;
    padding: 2px 0;
    font: inherit;
    color: var(--crt-text);
    text-align: left;
    background: none;
    border: 0;
    cursor: pointer;
  }
  .name span {
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }
  .name:hover span:first-of-type {
    text-decoration: underline;
    text-decoration-thickness: 2px;
  }
  .tag {
    padding: 0 6px;
    font-size: var(--crt-type-label-size);
    color: var(--crt-text-2);
    border: 2px solid var(--crt-border);
    border-radius: var(--crt-radius-sm);
  }
  .empty-row {
    padding: var(--crt-space-6) !important;
    text-align: center;
  }
  .hint-line {
    margin: 0;
  }
  .link {
    padding: 0;
    font: inherit;
    color: var(--crt-accent);
    background: none;
    border: 0;
    text-decoration: underline;
    cursor: pointer;
  }
  .mono {
    font-family: var(--crt-font-mono);
  }
  .preview {
    height: min(60vh, 520px);
    border: 2px solid var(--crt-border);
  }
  .paths {
    margin: 0;
    padding-left: 20px;
    overflow-wrap: anywhere;
  }
  .steps {
    margin: 0;
    padding-left: 20px;
    display: grid;
    gap: 4px;
  }
</style>
