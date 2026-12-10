<script lang="ts">
  import { message } from '#lib/api.ts';
  import { untrack } from 'svelte';
  import { files, isArchive, joinPath, languageOf, parentOf, type FileEntry } from '#lib/files.ts';
  import { ago, bytes } from '#lib/format.ts';
  import Icon from './Icon.svelte';
  import Modal from './Modal.svelte';
  import CodeEditor from './CodeEditor.svelte';
  import { uploadQueue, etaText } from '#lib/uploads.svelte.ts';

  let {
    serverID,
    running = false,
    openFile = $bindable(''),
    onsftp,
  }: { serverID: string; running?: boolean; openFile?: string; onsftp?: () => void } = $props();
  // serverID={server.id} is a getter over the whole server object, which the page
  // replaces on every 5 s poll; a derived compares values, so effects keyed on it
  // only re-run when the id really changes
  const sid = $derived(serverID);
  const api = $derived(files(sid));

  // ---- listing ----
  let dir = $state('.');
  let entries = $state<FileEntry[]>([]);
  let canWrite = $state(false);
  /** secret files the API left out of this folder */
  let hidden = $state(0);
  let nativeLocked = $state(false);
  let loading = $state(false);
  let error = $state('');
  let notice = $state('');
  let selected = $state<Set<string>>(new Set());
  let anchor = -1; // last clicked row, for shift-select

  let query = $state('');
  let results = $state<FileEntry[] | null>(null);
  let truncated = $state(false);

  const rows = $derived(results ?? entries);
  const crumbs = $derived(dir === '.' ? [] : dir.split('/'));
  const selection = $derived(rows.filter((e) => selected.has(e.path)));

  async function open(p: string) {
    loading = true;
    error = '';
    try {
      const l = await api.list(p);
      dir = l.path;
      entries = l.entries;
      canWrite = l.can_write;
      hidden = l.hidden ?? 0;
      nativeLocked = !!l.native_locked;
      selected = new Set();
      anchor = -1;
      results = null;
      query = '';
    } catch (e) {
      error = message(e);
    } finally {
      loading = false;
    }
  }
  const refresh = () => open(dir);

  // only a different server resets the view; untrack keeps the loaders' own reads
  // from becoming dependencies
  $effect(() => {
    sid;
    untrack(() => open('.'));
  });

  // another tab asked to edit a file (e.g. "Edit as text" in the config tab)
  $effect(() => {
    const p = openFile;
    if (!p) return;
    untrack(() => {
      openFile = '';
      open(parentOf(p)).then(() => edit(p));
    });
  });

  let searchTimer: ReturnType<typeof setTimeout>;
  function onsearch() {
    clearTimeout(searchTimer);
    const q = query.trim();
    if (!q) {
      results = null;
      return;
    }
    searchTimer = setTimeout(async () => {
      try {
        const r = await api.search(q);
        if (query.trim() === q) {
          results = r.entries;
          truncated = r.truncated;
          selected = new Set();
        }
      } catch (e) {
        error = message(e);
      }
    }, 250);
  }

  // ---- selection: click selects, ctrl/cmd toggles, shift extends ----
  function select(e: MouseEvent, i: number) {
    const p = rows[i].path;
    const next = new Set(e.ctrlKey || e.metaKey || e.shiftKey ? selected : []);
    if (e.shiftKey && anchor >= 0) {
      const [a, b] = anchor < i ? [anchor, i] : [i, anchor];
      for (let k = a; k <= b; k++) next.add(rows[k].path);
    } else if ((e.ctrlKey || e.metaKey) && next.has(p)) {
      next.delete(p);
    } else {
      next.add(p);
    }
    if (!e.shiftKey) anchor = i;
    selected = next;
  }
  function toggle(i: number) {
    const p = rows[i].path;
    const next = new Set(selected);
    if (next.has(p)) next.delete(p);
    else next.add(p);
    anchor = i;
    selected = next;
  }
  function toggleAll() {
    selected = selected.size === rows.length ? new Set() : new Set(rows.map((r) => r.path));
  }

  function activate(e: FileEntry) {
    if (e.type === 'dir') open(e.path);
    else if (isArchive(e.name) || e.size > 5 << 20) download([e.path]);
    else edit(e.path);
  }

  function download(paths: string[]) {
    const a = document.createElement('a');
    a.href = api.downloadURL(paths);
    a.download = '';
    document.body.append(a);
    a.click();
    a.remove();
  }

  // ---- editor ----
  let editing = $state<{ path: string; content: string; original: string; sha: string; readonly: boolean; masked: boolean } | null>(null);
  let saving = $state(false);
  let conflict = $state(false);
  const dirty = $derived(!!editing && editing.content !== editing.original);

  async function edit(p: string) {
    error = '';
    try {
      const f = await api.read(p);
      editing = { path: f.entry.path, content: f.content, original: f.content, sha: f.sha256, readonly: !f.can_write, masked: !!f.masked };
      conflict = false;
    } catch (e) {
      error = message(e);
    }
  }
  async function save() {
    if (!editing || editing.readonly || saving) return;
    saving = true;
    error = '';
    try {
      const r = await api.write(editing.path, editing.content, editing.sha);
      editing.sha = r.sha256;
      editing.original = editing.content;
      conflict = false;
      notice = 'Saved' + (running ? '. Most settings apply after a restart.' : '.');
      setTimeout(() => (notice = ''), 3000);
    } catch (e) {
      error = message(e);
      conflict = (e as { status?: number }).status === 409;
    } finally {
      saving = false;
    }
  }
  // editor view preferences, kept per browser
  const pref = (k: string, d: string) => {
    try {
      return localStorage.getItem('crt-editor-' + k) ?? d;
    } catch {
      return d;
    }
  };
  const keep = (k: string, v: string) => {
    try {
      localStorage.setItem('crt-editor-' + k, v);
    } catch {
      // private mode: not kept
    }
  };
  let full = $state(pref('full', '0') === '1');
  let wrap = $state(pref('wrap', '0') === '1');
  let fontSize = $state(Math.min(24, Math.max(10, Number(pref('font', '13')) || 13)));
  function setFull(v: boolean) {
    full = v;
    keep('full', v ? '1' : '0');
  }
  function setWrap(v: boolean) {
    wrap = v;
    keep('wrap', v ? '1' : '0');
  }
  function zoom(d: number) {
    fontSize = Math.min(24, Math.max(10, fontSize + d));
    keep('font', String(fontSize));
  }

  function closeEditor() {
    if (dirty && !confirm('Discard unsaved changes?')) return;
    editing = null;
    conflict = false;
    refresh();
  }
  async function reloadEditor() {
    if (!editing) return;
    if (dirty && !confirm('Reloading replaces your unsaved changes with the file on disk. Continue?')) return;
    await edit(editing.path);
  }

  // ---- dialogs: new folder, new file, rename, compress, extract, delete ----
  type Dialog =
    | { kind: 'mkdir' | 'create'; value: string }
    | { kind: 'rename'; from: string; value: string }
    | { kind: 'compress'; paths: string[]; value: string }
    | { kind: 'extract'; path: string; value: string }
    | { kind: 'delete'; paths: string[] };
  let dialog = $state<Dialog | null>(null);
  let dialogOpen = $state(false);
  let dialogBusy = $state(false);
  let dialogError = $state('');

  function show(d: Dialog) {
    dialog = d;
    dialogError = '';
    dialogOpen = true;
  }
  const titles: Record<Dialog['kind'], string> = {
    mkdir: 'New folder',
    create: 'New file',
    rename: 'Rename or move',
    compress: 'Compress to zip',
    extract: 'Extract archive',
    delete: 'Delete',
  };

  async function confirmDialog(e?: SubmitEvent) {
    e?.preventDefault();
    if (!dialog) return;
    dialogBusy = true;
    dialogError = '';
    const d = dialog;
    try {
      switch (d.kind) {
        case 'mkdir':
          await api.mkdir(joinPath(dir, d.value.trim()));
          break;
        case 'create':
          await api.create(joinPath(dir, d.value.trim()));
          break;
        case 'rename':
          await api.rename(d.from, d.value.trim().replace(/^\/+/, ''));
          break;
        case 'compress':
          await api.compress(d.paths, joinPath(dir, d.value.trim()));
          break;
        case 'extract': {
          const r = await api.extract(d.path, d.value.trim().replace(/^\/+/, '') || '.');
          notice = `Extracted ${r.files} file${r.files === 1 ? '' : 's'}.`;
          setTimeout(() => (notice = ''), 4000);
          break;
        }
        case 'delete':
          await api.remove(d.paths);
          break;
      }
      dialogOpen = false;
      if (d.kind === 'create') {
        await refresh();
        await edit(joinPath(dir, d.value.trim()));
      } else {
        await refresh();
      }
    } catch (err) {
      dialogError = message(err);
    } finally {
      dialogBusy = false;
    }
  }

  // ---- uploads: buttons, drag and drop (files and folders); the queue
  // itself lives in uploads.svelte.ts so it survives tab and folder changes ----
  const queue = $derived(uploadQueue(sid));
  let dragDepth = $state(0);
  let fileInput = $state<HTMLInputElement>();
  let folderInput = $state<HTMLInputElement>();
  let showList = $state(false);
  // a listing refresh when a batch ends, if this folder is still open
  $effect(() => queue.onSettled(() => refresh()));

  // replacing files is confirmed first: an upload overwrites without asking
  let pending = $state<{ file: File; path: string }[] | null>(null);
  let clashes = $state<string[]>([]);
  let replaceOpen = $state(false);

  function enqueue(list: { file: File; path: string }[]) {
    if (!list.length) return;
    // only what is visible can be checked without asking the node: files in this folder
    const here = new Map(entries.map((e) => [e.path, e.type]));
    const hit = results ? [] : list.filter((x) => here.get(x.path) === 'file').map((x) => x.path);
    const dirHit = results ? [] : list.filter((x) => here.get(x.path) === 'dir').map((x) => x.path);
    if (dirHit.length) {
      notice = '';
      error = `${dirHit[0]} is a folder here; a file cannot replace it. Rename one of them first.`;
      list = list.filter((x) => !dirHit.includes(x.path));
    }
    if (hit.length) {
      pending = list;
      clashes = hit;
      replaceOpen = true;
      return;
    }
    start(list);
  }
  function start(list: { file: File; path: string }[]) {
    if (!list.length) return;
    queue.add(list);
    if (list.length > 300) {
      notice = `${list.length} files queued. Many small files upload slowly: a .zip uploaded and then extracted here is much faster.`;
    }
  }
  function resolveClashes(replace: boolean) {
    const list = pending ?? [];
    start(replace ? list : list.filter((x) => !clashes.includes(x.path)));
    pending = null;
    clashes = [];
    replaceOpen = false;
  }

  function onpick() {
    const list = Array.from(fileInput?.files ?? []).map((file) => ({ file, path: joinPath(dir, file.name) }));
    if (fileInput) fileInput.value = '';
    enqueue(list);
  }
  function onpickFolder() {
    // webkitRelativePath keeps the picked folder's own name: "plugins/x/config.yml"
    const list = Array.from(folderInput?.files ?? []).map((file) => ({ file, path: joinPath(dir, file.webkitRelativePath || file.name) }));
    if (folderInput) folderInput.value = '';
    enqueue(list);
  }

  async function ondrop(e: DragEvent) {
    e.preventDefault();
    dragDepth = 0;
    if (!canWrite || !e.dataTransfer) return;
    const base = results ? '.' : dir;
    const items = Array.from(e.dataTransfer.items ?? []);
    const entries = items.map((i) => i.webkitGetAsEntry?.()).filter((x): x is FileSystemEntry => !!x);
    const out: { file: File; path: string }[] = [];
    if (entries.length) {
      await Promise.all(entries.map((en) => walk(en, base, out)));
    } else {
      for (const file of Array.from(e.dataTransfer.files)) out.push({ file, path: joinPath(base, file.name) });
    }
    enqueue(out);
  }

  // walk reads dropped folders recursively (readEntries returns batches of up to 100)
  async function walk(entry: FileSystemEntry, base: string, out: { file: File; path: string }[]) {
    const path = joinPath(base, entry.name);
    if (entry.isFile) {
      const file = await new Promise<File>((res, rej) => (entry as FileSystemFileEntry).file(res, rej));
      out.push({ file, path });
      return;
    }
    const reader = (entry as FileSystemDirectoryEntry).createReader();
    for (;;) {
      const batch = await new Promise<FileSystemEntry[]>((res, rej) => reader.readEntries(res, rej));
      if (!batch.length) break;
      await Promise.all(batch.map((c) => walk(c, path, out)));
    }
  }

  function iconFor(e: FileEntry): string {
    if (e.type === 'dir') return 'folder';
    if (isArchive(e.name)) return 'file-zip';
    if (/\.jar$/i.test(e.name)) return 'package';
    if (/\.(png|jpe?g|gif|webp)$/i.test(e.name)) return 'file-image';
    if (/\.(ya?ml|json|toml|properties|txt|cfg|conf|ini|log|md|sh)$/i.test(e.name)) return 'file-text';
    return 'file';
  }

  function onkeydown(e: KeyboardEvent) {
    if (editing && full && e.key === 'Escape' && !(e.target as HTMLElement).closest?.('.monaco-editor')) {
      // Escape inside the editor closes its own widgets (find, suggestions)
      setFull(false);
      return;
    }
    if (editing || dialogOpen) return;
    const t = e.target as HTMLElement;
    if (t.closest('input, textarea, [contenteditable]')) return;
    if ((e.ctrlKey || e.metaKey) && e.key === 'a') {
      e.preventDefault();
      selected = new Set(rows.map((r) => r.path));
    } else if (e.key === 'Delete' && canWrite && selection.length) {
      show({ kind: 'delete', paths: selection.map((s) => s.path) });
    } else if (e.key === 'Escape') {
      selected = new Set();
    }
  }
</script>

<svelte:window {onkeydown} />

{#if editing}
  <section class="editor" class:full aria-label="Editor">
    <header class="row">
      <button class="btn btn--ghost btn--sm" onclick={closeEditor}><Icon name="arrow-left" /> Files</button>
      <code class="grow path">{editing.path}</code>
      {#if dirty}<span class="small muted">Unsaved changes</span>{/if}
      {#if notice}<span class="small ok">{notice}</span>{/if}
      <div class="view row" role="group" aria-label="View">
        <button class="btn btn--ghost btn--sm" onclick={() => zoom(-1)} disabled={fontSize <= 10} aria-label="Smaller text" title="Smaller text"><Icon name="zoom-out" /></button>
        <button class="btn btn--ghost btn--sm" onclick={() => zoom(1)} disabled={fontSize >= 24} aria-label="Larger text" title="Larger text"><Icon name="zoom-in" /></button>
        <button class="btn btn--ghost btn--sm" class:on={wrap} onclick={() => setWrap(!wrap)} aria-pressed={wrap} title="Wrap long lines"><Icon name="list" /> Wrap</button>
        <button class="btn btn--ghost btn--sm" onclick={() => setFull(!full)} aria-pressed={full} title={full ? 'Back to the page (Esc)' : 'Fill the window'}>
          <Icon name={full ? 'minimize' : 'maximize'} />
          {full ? 'Exit full screen' : 'Full screen'}
        </button>
      </div>
      <a class="btn btn--ghost btn--sm" href={api.downloadURL([editing.path])} download><Icon name="download" /> Download</a>
      {#if editing.masked}
        <span class="small muted" title="Passwords, tokens and keys show as ********. Seeing them needs the Secrets right on this server."><Icon name="lock" /> Secrets hidden</span>
      {:else if editing.readonly}
        <span class="small muted"><Icon name="lock" /> Read only</span>
      {:else}
        <button class="btn btn--primary btn--sm" onclick={save} disabled={saving || !dirty}><Icon name="save" /> Save</button>
      {/if}
    </header>
    {#if error}
      <p class="error" role="alert">
        <Icon name="alert" size={24} />
        {error}
        {#if conflict}<button class="btn btn--secondary btn--sm" onclick={reloadEditor}>Reload from disk</button>{/if}
      </p>
    {/if}
    <div class="editor-body">
      <CodeEditor bind:value={editing.content} language={languageOf(editing.path)} readonly={editing.readonly} onsave={save} label={editing.path} {fontSize} {wrap} />
    </div>
  </section>
{:else}
  <section
    class="files"
    class:drag={dragDepth > 0 && canWrite}
    ondragenter={(e) => (e.preventDefault(), dragDepth++)}
    ondragleave={() => dragDepth--}
    ondragover={(e) => e.preventDefault()}
    {ondrop}
    aria-label="Files"
  >
    <div class="toolbar row">
      <nav class="crumbs grow" aria-label="Folder">
        <button class="crumb" onclick={() => open('.')} aria-label="Server folder"><Icon name="home" /></button>
        {#each crumbs as c, i}
          <span class="sep">/</span>
          <button class="crumb" onclick={() => open(crumbs.slice(0, i + 1).join('/'))} aria-current={i === crumbs.length - 1 ? 'page' : undefined}>{c}</button>
        {/each}
      </nav>
      <label class="search">
        <Icon name="search" />
        <input type="search" placeholder="Search files" bind:value={query} oninput={onsearch} aria-label="Search files" />
      </label>
      <button class="btn btn--ghost btn--sm" onclick={refresh} aria-label="Refresh" title="Refresh"><Icon name="refresh" /></button>
      {#if canWrite}
        <button class="btn btn--ghost btn--sm" onclick={() => show({ kind: 'mkdir', value: '' })}><Icon name="folder-plus" /> Folder</button>
        <button class="btn btn--ghost btn--sm" onclick={() => show({ kind: 'create', value: '' })}><Icon name="file-plus" /> File</button>
        <button class="btn btn--ghost btn--sm" onclick={() => folderInput?.click()} title="Upload a whole folder with what is in it"><Icon name="folder-open" /> Upload folder</button>
        <button class="btn btn--secondary btn--sm" onclick={() => fileInput?.click()}><Icon name="upload" /> Upload files</button>
        <input type="file" multiple hidden bind:this={fileInput} onchange={onpick} />
        <input type="file" multiple hidden webkitdirectory bind:this={folderInput} onchange={onpickFolder} />
      {/if}
    </div>
    {@render uploadPanel()}
    {#if nativeLocked}
      <p class="note small"><Icon name="info" /> This server runs natively, as the panel's own user, so only admins can change its files: a plugin or jar placed here could take over the panel. An admin can switch it to Docker under Settings, Runtime.</p>
    {/if}

    {#if selection.length}
      <div class="selbar row" role="toolbar" aria-label="Selection">
        <strong>{selection.length} selected</strong>
        <button class="btn btn--ghost btn--sm" onclick={() => download(selection.map((s) => s.path))}><Icon name="download" /> Download</button>
        {#if canWrite}
          <button class="btn btn--ghost btn--sm" onclick={() => show({ kind: 'compress', paths: selection.map((s) => s.path), value: selection.length === 1 ? selection[0].name : 'archive' })}>
            <Icon name="archive" /> Compress
          </button>
          {#if selection.length === 1}
            <button class="btn btn--ghost btn--sm" onclick={() => show({ kind: 'rename', from: selection[0].path, value: selection[0].path })}><Icon name="edit" /> Rename</button>
          {/if}
          <button class="btn btn--ghost btn--sm danger" onclick={() => show({ kind: 'delete', paths: selection.map((s) => s.path) })}><Icon name="trash" /> Delete</button>
        {/if}
        <span class="spacer"></span>
        <button class="btn btn--ghost btn--sm" onclick={() => (selected = new Set())}>Clear</button>
      </div>
    {/if}

    {#if error}<p class="error" role="alert"><Icon name="alert" size={24} /> {error}</p>{/if}
    {#if notice}<p class="small ok">{notice}</p>{/if}
    {#if results}
      <p class="small muted">
        {results.length}{truncated ? '+' : ''} result{results.length === 1 ? '' : 's'} for “{query.trim()}”.
        <button class="link" onclick={() => ((query = ''), (results = null))}>Back to {dir === '.' ? 'the server folder' : dir}</button>
      </p>
    {/if}

    <div class="scroll">
      <table class="table">
        <thead>
          <tr>
            <th class="check">
              <input type="checkbox" aria-label="Select all" checked={rows.length > 0 && selected.size === rows.length} onchange={toggleAll} />
            </th>
            <th>Name</th>
            <th class="num">Size</th>
            <th class="when">Modified</th>
            <th class="acts"><span class="visually-hidden">Actions</span></th>
          </tr>
        </thead>
        <tbody>
          {#if !results && dir !== '.'}
            <tr class="up" ondblclick={() => open(parentOf(dir))}>
              <td></td>
              <td colspan="4"><button class="name" onclick={() => open(parentOf(dir))}><Icon name="arrow-up" /> ..</button></td>
            </tr>
          {/if}
          {#each rows as e, i (e.path)}
            <tr class:sel={selected.has(e.path)} onclick={(ev) => select(ev, i)} ondblclick={() => activate(e)}>
              <td class="check">
                <input type="checkbox" aria-label="Select {e.name}" checked={selected.has(e.path)} onclick={(ev) => ev.stopPropagation()} onchange={() => toggle(i)} />
              </td>
              <td>
                <button class="name" onclick={(ev) => (ev.stopPropagation(), activate(e))} title={results ? e.path : e.name}>
                  <Icon name={iconFor(e)} duotone={e.type === 'dir'} />
                  <span>{results ? e.path : e.name}</span>
                  {#if e.type === 'symlink'}<span class="tag">link</span>{/if}
                </button>
              </td>
              <td class="num">{e.type === 'dir' ? '' : bytes(e.size) === '–' ? '0 B' : bytes(e.size)}</td>
              <td class="when" title={new Date(e.mod_time).toLocaleString()}>{ago(e.mod_time)}</td>
              <td class="acts">
                <span class="row-acts">
                  {#if e.type !== 'dir'}
                    <button class="btn btn--ghost btn--sm" onclick={(ev) => (ev.stopPropagation(), download([e.path]))} aria-label="Download {e.name}" title="Download"><Icon name="download" /></button>
                  {/if}
                  {#if canWrite && isArchive(e.name)}
                    <button
                      class="btn btn--ghost btn--sm"
                      onclick={(ev) => (ev.stopPropagation(), show({ kind: 'extract', path: e.path, value: parentOf(e.path) === '.' ? '' : parentOf(e.path) }))}
                      aria-label="Extract {e.name}"
                      title="Extract"><Icon name="archive" /></button
                    >
                  {/if}
                  {#if canWrite}
                    <button class="btn btn--ghost btn--sm" onclick={(ev) => (ev.stopPropagation(), show({ kind: 'rename', from: e.path, value: e.path }))} aria-label="Rename {e.name}" title="Rename"><Icon name="edit" /></button>
                    <button class="btn btn--ghost btn--sm" onclick={(ev) => (ev.stopPropagation(), show({ kind: 'delete', paths: [e.path] }))} aria-label="Delete {e.name}" title="Delete"><Icon name="trash" /></button>
                  {/if}
                </span>
              </td>
            </tr>
          {:else}
            {#if !loading}
              <tr><td colspan="5" class="muted empty-row">{results ? 'Nothing matches.' : canWrite ? 'This folder is empty. Drop files here to upload.' : 'This folder is empty.'}</td></tr>
            {/if}
          {/each}
        </tbody>
      </table>
    </div>

    {#if hidden && !results}
      <p class="small muted hint-line">
        <Icon name="lock" size={12} />
        {hidden} secret file{hidden === 1 ? ' is' : 's are'} hidden here. Seeing them needs the Secrets right on this server.
      </p>
    {/if}
    {#if canWrite}
      <p class="small muted hint-line">
        Drop files or folders anywhere here to upload them into this folder. Click selects, Ctrl or ⌘ adds, Shift selects a range.{#if onsftp}{' '}For big or many files, <button class="link" onclick={onsftp}>connect with SFTP</button>.{/if}
      </p>
    {/if}
    {#if dragDepth > 0 && canWrite}
      <div class="dropzone" aria-hidden="true"><Icon name="upload" size={48} duotone /><strong>Drop to upload to {results ? 'the server folder' : dir === '.' ? 'the server folder' : dir}</strong></div>
    {/if}
  </section>
{/if}


<Modal bind:open={dialogOpen} title={dialog ? titles[dialog.kind] : ''} icon={dialog?.kind === 'delete' ? 'trash' : 'folder'}>
  {#if dialog}
    <form id="file-dialog" onsubmit={confirmDialog} class="stack">
      {#if dialog.kind === 'delete'}
        <p>
          Delete {dialog.paths.length === 1 ? dialog.paths[0] : `${dialog.paths.length} items`}? Folders are deleted with everything in them.
          There is no undo.
        </p>
        {#if running}<p class="small muted">The server is running. Deleting files it uses (worlds, plugins) can corrupt them; stop it first.</p>{/if}
      {:else if dialog.kind === 'rename'}
        <label class="field">
          <span>New path</span>
          <input bind:value={dialog.value} required spellcheck="false" autocomplete="off" />
          <span class="hint">Use a different folder in the path to move it, e.g. plugins/old/{dialog.from.split('/').pop()}.</span>
        </label>
      {:else if dialog.kind === 'extract'}
        <label class="field">
          <span>Extract into</span>
          <input bind:value={dialog.value} placeholder="the server folder" spellcheck="false" autocomplete="off" />
          <span class="hint">Existing files with the same name are replaced.</span>
        </label>
      {:else}
        <label class="field">
          <span>{dialog.kind === 'compress' ? 'Archive name' : 'Name'}</span>
          <input bind:value={dialog.value} required spellcheck="false" autocomplete="off" />
          {#if dialog.kind === 'compress'}<span class="hint">Saved in {dir === '.' ? 'the server folder' : dir} as a .zip.</span>{/if}
        </label>
      {/if}
      {#if dialogError}<p class="error"><Icon name="alert" size={24} /> {dialogError}</p>{/if}
    </form>
  {/if}
  {#snippet actions()}
    <button class="btn btn--ghost" onclick={() => (dialogOpen = false)}>Cancel</button>
    <button form="file-dialog" class="btn {dialog?.kind === 'delete' ? 'btn--danger' : 'btn--primary'}" disabled={dialogBusy}>
      {dialog?.kind === 'delete' ? 'Delete' : dialog?.kind === 'extract' ? 'Extract' : dialog?.kind === 'compress' ? 'Compress' : dialog?.kind === 'rename' ? 'Rename' : 'Create'}
    </button>
  {/snippet}
</Modal>


{#snippet uploadPanel()}
  {#if queue.items.length}
    {@const total = queue.totalBytes}
    {@const pct = total ? Math.min(100, (queue.loadedBytes / total) * 100) : queue.active ? 0 : 100}
    {@const n = queue.items.filter((u) => u.state !== 'cancelled').length}
    <section class="uploads" class:bad={queue.failed > 0} aria-label="Uploads" aria-live="polite">
      <div class="up-head">
        <Icon name={queue.active ? 'upload' : queue.failed ? 'alert' : 'check'} />
        <div class="up-sum">
          <strong>
            {#if queue.active}
              Uploading {queue.done + 1 > n ? n : queue.done + 1} of {n} file{n === 1 ? '' : 's'}
            {:else if queue.failed}
              {queue.failed} upload{queue.failed === 1 ? '' : 's'} failed{queue.done ? `, ${queue.done} done` : ''}
            {:else}
              {queue.done} file{queue.done === 1 ? '' : 's'} uploaded
            {/if}
          </strong>
          <span class="small muted">
            {bytes(queue.loadedBytes)} of {bytes(total)}{#if queue.active && queue.rate > 0}{` · ${bytes(queue.rate)}/s · ${etaText(queue.eta)}`}{/if}
          </span>
        </div>
        <span class="up-actions">
          {#if queue.items.length > 1 || queue.failed}
            <button class="btn btn--ghost btn--sm" onclick={() => (showList = !showList)} aria-expanded={showList}>
              <Icon name={showList ? 'chevron-up' : 'chevron-down'} /> {showList ? 'Hide' : 'Details'}
            </button>
          {/if}
          {#if queue.failed}<button class="btn btn--secondary btn--sm" onclick={() => queue.retry()}><Icon name="refresh" /> Retry failed</button>{/if}
          {#if queue.active}
            <button class="btn btn--ghost btn--sm" onclick={() => queue.cancelAll()}><Icon name="close" /> Cancel all</button>
          {:else}
            <button class="btn btn--ghost btn--sm" onclick={() => queue.clear()}>Clear</button>
          {/if}
        </span>
      </div>
      <span class="bar big" role="progressbar" aria-valuemin="0" aria-valuemax="100" aria-valuenow={Math.round(pct)}><span class="fill" style:width="{pct}%"></span></span>
      {#if showList || queue.items.length === 1 || queue.failed}
        <ul>
          {#each queue.items as u (u.id)}
            {#if showList || u.state === 'failed' || queue.items.length === 1}
              <li class:failed={u.state === 'failed'} class:off={u.state === 'cancelled'}>
                <span class="up-name" title={u.path}>{u.path}</span>
                <span class="bar"><span class="fill" style:width="{(u.size ? u.loaded / u.size : u.state === 'done' ? 1 : 0) * 100}%"></span></span>
                <span class="small muted up-state" title={u.error ?? ''}>
                  {#if u.state === 'failed'}{u.error}{:else if u.state === 'done'}Done{:else if u.state === 'cancelled'}Cancelled{:else if u.state === 'queued'}Waiting · {bytes(u.size)}{:else}{bytes(u.loaded)} / {bytes(u.size)}{/if}
                </span>
                {#if u.state === 'queued' || u.state === 'uploading'}
                  <button class="btn btn--ghost btn--sm" onclick={() => queue.cancel(u.id)} aria-label="Cancel {u.path}" title="Cancel"><Icon name="close" /></button>
                {:else if u.state === 'failed'}
                  <button class="btn btn--ghost btn--sm" onclick={() => queue.retry(u.id)} aria-label="Retry {u.path}" title="Retry"><Icon name="refresh" /></button>
                {:else}
                  <span></span>
                {/if}
              </li>
            {/if}
          {/each}
        </ul>
      {/if}
    </section>
  {/if}
{/snippet}

<Modal bind:open={replaceOpen} title="Replace existing files?" icon="upload">
  <div class="stack">
    <p>
      {clashes.length === 1 ? `${clashes[0]} already exists` : `${clashes.length} of these files already exist`} in this folder. Uploading replaces
      {clashes.length === 1 ? 'it' : 'them'}; there is no undo.
    </p>
    {#if clashes.length > 1}
      <ul class="clash-list small">
        {#each clashes.slice(0, 8) as c (c)}<li class="mono">{c}</li>{/each}
        {#if clashes.length > 8}<li class="muted">and {clashes.length - 8} more</li>{/if}
      </ul>
    {/if}
    {#if running}<p class="small muted">The server is running. Replacing a plugin or world file it has open can break it; stop it first.</p>{/if}
  </div>
  {#snippet actions()}
    <button class="btn btn--ghost" onclick={() => ((replaceOpen = false), (pending = null))}>Cancel</button>
    {#if (pending?.length ?? 0) > clashes.length}<button class="btn btn--secondary" onclick={() => resolveClashes(false)}>Skip existing</button>{/if}
    <button class="btn btn--primary" onclick={() => resolveClashes(true)}>Replace</button>
  {/snippet}
</Modal>

<style>
  .files {
    position: relative;
    display: grid;
    gap: var(--crt-space-3);
    align-content: start;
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
    padding: 6px 10px;
    background: var(--crt-surface-2);
    border: 2px solid var(--crt-border-strong);
    border-radius: var(--crt-radius-md);
  }
  .danger {
    color: var(--crt-status-error);
  }
  .scroll {
    position: relative; /* keeps the visually hidden header inside the scroll box */
    overflow-x: auto;
    border: 2px solid var(--crt-border);
    border-radius: var(--crt-radius-md);
    background: var(--crt-surface-1);
  }
  .table td,
  .table th {
    padding: 6px 10px;
  }
  .table tbody tr {
    cursor: default;
    user-select: none;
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
  /* opacity, not visibility: hidden buttons could not be reached with the keyboard */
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
  .ok {
    color: var(--crt-status-running);
  }
  .files.drag .scroll {
    border-style: dashed;
    border-color: var(--crt-accent);
  }
  .dropzone {
    position: absolute;
    inset: 0;
    display: grid;
    place-content: center;
    justify-items: center;
    gap: var(--crt-space-3);
    background: color-mix(in srgb, var(--crt-bg) 85%, transparent);
    border: 2px dashed var(--crt-accent);
    border-radius: var(--crt-radius-lg);
    pointer-events: none;
  }

  .editor {
    display: flex;
    flex-direction: column;
    gap: var(--crt-space-3);
    /* as tall as the window allows below the page header and tabs */
    height: max(520px, calc(100dvh - 240px));
  }
  .editor.full {
    position: fixed;
    inset: 0;
    z-index: 100;
    height: auto;
    padding: var(--crt-space-3) var(--crt-space-4) var(--crt-space-4);
    background: var(--crt-bg);
  }
  .editor header {
    flex-wrap: wrap;
  }
  .view {
    gap: 2px;
  }
  .view .on {
    color: var(--crt-accent);
  }
  .editor header {
    gap: var(--crt-space-2);
  }
  .path {
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
    font-family: var(--crt-font-mono);
    font-size: var(--crt-type-code-size);
  }
  .editor-body {
    flex: 1;
    min-height: 0;
  }

  .uploads {
    display: grid;
    gap: var(--crt-space-2);
    padding: var(--crt-space-3);
    border: 2px solid var(--crt-accent);
    border-radius: var(--crt-radius-md);
    background: var(--crt-surface-1);
  }
  .uploads.bad {
    border-color: var(--crt-status-error);
  }
  .up-head {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: var(--crt-space-2) var(--crt-space-3);
  }
  .up-sum {
    display: grid;
    flex: 1;
    min-width: 200px;
  }
  .up-actions {
    display: flex;
    flex-wrap: wrap;
    gap: var(--crt-space-2);
  }
  .uploads ul {
    margin: 0;
    padding: 0;
    list-style: none;
    display: grid;
    gap: 6px;
    max-height: 240px;
    overflow-y: auto;
  }
  .uploads li {
    display: grid;
    grid-template-columns: minmax(0, 2fr) minmax(80px, 1fr) minmax(0, 1fr) 32px;
    align-items: center;
    gap: var(--crt-space-3);
  }
  .uploads li.off {
    opacity: 0.55;
  }
  .up-name {
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
    font-family: var(--crt-font-mono);
    font-size: var(--crt-type-code-size);
  }
  .up-state {
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }
  .failed .up-state {
    color: var(--crt-status-error);
  }
  .bar {
    display: block;
    height: 10px;
    border: 2px solid var(--crt-border-strong);
  }
  .bar.big {
    height: 14px;
  }
  .fill {
    display: block;
    height: 100%;
    background: var(--crt-accent);
    transition: width 0.3s linear;
  }
  .failed .bar,
  .uploads.bad .bar.big {
    border-color: var(--crt-status-error);
  }
  .clash-list {
    margin: 0;
    padding-left: 20px;
  }
  @media (max-width: 560px) {
    .uploads li {
      grid-template-columns: minmax(0, 1fr) 32px;
    }
    .uploads li .bar,
    .uploads li .up-state {
      display: none;
    }
  }
</style>
