<script lang="ts">
  import { onMount } from 'svelte';
  import { get, post, put, patch, del, message, type Backup, type BackupList, type BackupOperation } from '#lib/api.ts';
  import { session } from '#lib/session.svelte.ts';
  import { has, type Right } from '#lib/access.ts';
  import { ago, bytes } from '#lib/format.ts';
  import { upload } from '#lib/files.ts';
  import Icon from '#lib/components/Icon.svelte';
  import Status from '#lib/components/Status.svelte';
  import Modal from '#lib/components/Modal.svelte';
  import ProgressBar from '#lib/components/ProgressBar.svelte';
  import ProgressRing from '#lib/components/ProgressRing.svelte';
  import BackupBrowser from '#lib/components/BackupBrowser.svelte';

  // nodeName is set for servers on a remote node: their backups are stored on that node
  let { serverID, running, nodeName = '', rights = [] }: { serverID: string; running: boolean; nodeName?: string; rights?: readonly Right[] } = $props();
  const canBackup = $derived(has(rights, 'backups'));
  // an uploaded backup brings files the server runs: it also needs files.write
  const canUpload = $derived(canBackup && has(rights, 'files.write'));
  // browsing shows the server's files: it also needs files.read
  const canBrowse = $derived(canBackup && has(rights, 'files.read'));
  // the backup whose files are shown instead of the list
  let browsing = $state<Backup | null>(null);
  let started = $state('');
  const diskLabel = $derived(nodeName ? 'Node' : 'Disk');
  const diskText = $derived(nodeName ? `the disk of the node ${nodeName}` : 'the node disk');

  let list = $state<BackupList | null>(null);
  // uploads go to the node, or to S3 when its agent cannot receive them (too
  // old, offline); "" = nowhere
  const uploadNeedsS3 = $derived(!!list && list.upload_to === '');
  let error = $state('');
  let busy = $state(false);
  let dialogError = $state('');
  let createOpen = $state(false);
  let note = $state('');
  let restoring = $state<Backup | null>(null);
  let restoreOpen = $state(false);
  let deleting = $state<Backup | null>(null);
  let deleteOpen = $state(false);
  let ignore = $state('');
  let ignoreLoaded = false;
  let ignoreSaved = $state(false);
  let ignoreError = $state('');
  // inline note edit: the id of the backup being edited
  let editing = $state('');
  let noteDraft = $state('');
  let noteError = $state('');
  let noteBusy = $state(false);

  function editNote(b: Backup) {
    editing = b.id;
    noteDraft = b.note;
    noteError = '';
  }

  async function saveNote(b: Backup) {
    if (noteDraft.trim() === b.note) {
      editing = '';
      return;
    }
    noteBusy = true;
    noteError = '';
    try {
      const r = await patch<Backup>(`${base}/${b.id}`, { note: noteDraft });
      b.note = r.note;
      editing = '';
    } catch (e) {
      noteError = message(e);
    } finally {
      noteBusy = false;
    }
  }

  // caret at the end: notes are mostly added to, not replaced
  function focus(el: HTMLInputElement) {
    el.focus();
    el.setSelectionRange(el.value.length, el.value.length);
  }

  const base = $derived(`/servers/${serverID}/backups`);
  const active = $derived(!!list?.operation || !!list?.backups.some((b) => b.status === 'running'));

  async function load() {
    try {
      list = await get<BackupList>(base);
      if (!ignoreLoaded) {
        ignore = list.ignore;
        ignoreLoaded = true;
      }
      error = '';
    } catch (e) {
      error = message(e);
    }
  }

  onMount(() => {
    load();
  });

  // poll fast while a task runs; re-armed when a task starts or ends
  $effect(() => {
    const every = active || checking ? 1000 : 10000;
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

  async function act(fn: () => Promise<void>) {
    busy = true;
    dialogError = '';
    try {
      await fn();
      await load();
    } catch (e) {
      dialogError = message(e);
    } finally {
      busy = false;
    }
  }

  // ---- upload ----
  let uploadOpen = $state(false);
  let uploadFile = $state<File | null>(null);
  let uploadNote = $state('');
  let uploadError = $state('');
  let uploading = $state(false);
  let checking = $state(false); // sent; the panel checks and stores it
  let sent = $state(0);
  let total = $state(0);
  let uploadAbort: AbortController | null = null;
  const segments = 24;
  const pct = $derived(total ? Math.min(1, sent / total) : 0);

  function openUpload() {
    uploadFile = null;
    uploadNote = '';
    uploadError = '';
    uploadOpen = true;
  }

  async function startUpload(e: SubmitEvent) {
    e.preventDefault();
    if (!uploadFile) return;
    uploadError = '';
    uploading = true;
    checking = false;
    sent = 0;
    total = uploadFile.size;
    uploadAbort = new AbortController();
    try {
      const note = uploadNote.trim();
      const q = `?name=${encodeURIComponent(uploadFile.name)}` + (note ? `&note=${encodeURIComponent(note)}` : '');
      await upload<Backup>(
        `/api/v1${base}/upload${q}`,
        uploadFile,
        (s, t) => {
          sent = s;
          total = t;
          if (s >= t) checking = true;
        },
        uploadAbort.signal,
      );
      uploadOpen = false;
      await load();
    } catch (err) {
      uploadError = message(err);
    } finally {
      uploading = false;
      checking = false;
      uploadAbort = null;
    }
  }

  // must match backup.SafetyNote in Go
  function safetyNote(b: Backup) {
    return `Before restoring the backup from ${b.created_at.slice(0, 16).replace('T', ' ')} UTC`;
  }

  const kindLabel: Record<Backup['kind'], string> = { manual: 'Manual', scheduled: 'Scheduled', safety: 'Safety' };

  const stepLabel: Record<string, string> = {
    preparing: 'Preparing',
    saving: 'Saving the world',
    archiving: 'Archiving',
    uploading: 'Uploading to S3',
    storing: 'Checking and converting',
    sending: 'Sending to the node',
    stopping: 'Stopping the server',
    backup: 'Backing up',
    installing: 'Installing the new software',
    plugins: 'Updating plugins and mods',
    safety: 'Taking a safety backup',
    restoring: 'Restoring files',
    starting: 'Starting the server',
    countdown: 'Counting down',
    worlds: 'Changing world files',
  };

  const opLabel: Record<string, string> = {
    restore: 'Restoring a backup',
    restore_paths: 'Restoring files from a backup',
    restart: 'Scheduled restart',
    backup: 'Backing up',
    migrate: 'Changing the software',
    upload: 'Storing an uploaded backup',
    world: 'Changing worlds',
  };

  // steps whose progress the node can measure; the others (saving, starting)
  // show the step only
  const measured = new Set(['archiving', 'uploading', 'storing', 'sending', 'restoring', 'worlds']);

  function opText(op: BackupOperation) {
    const what = opLabel[op.kind] ?? 'Working';
    return `${what}: ${stepLabel[op.step] ?? op.step}…`;
  }

  async function saveIgnore(e: SubmitEvent) {
    e.preventDefault();
    ignoreError = '';
    try {
      const r = await put<{ ignore: string }>(base + '/options', { ignore });
      ignore = r.ignore;
      ignoreSaved = true;
      setTimeout(() => (ignoreSaved = false), 2000);
    } catch (err) {
      ignoreError = message(err);
    }
  }
</script>

{#if browsing}
  <BackupBrowser
    {serverID}
    backup={browsing}
    onclose={() => (browsing = null)}
    onstarted={(text) => ((browsing = null), (started = text), load())}
  />
{:else}
<section class="card">
  <header class="row head">
    <h2><Icon name="backup" /> Backups</h2>
    {#if canBackup}
      <div class="row actions">
        {#if canUpload}
          <button
            class="btn btn--secondary"
            disabled={active || uploadNeedsS3}
            title={uploadNeedsS3
              ? `The agent on ${nodeName || 'this node'} cannot receive backup files (too old or offline). Update it in Settings, Updates, or set up S3 in Settings, Backups.`
              : undefined}
            onclick={openUpload}
          >
            <Icon name="upload" /> Upload backup
          </button>
        {/if}
        <button class="btn btn--primary" disabled={active} onclick={() => ((note = ''), (dialogError = ''), (createOpen = true))}>
          <Icon name="plus" /> Back up now
        </button>
      </div>
    {/if}
  </header>
  <p class="small muted">
    Archives of the server folder (tar.zst) on {diskText}{list?.s3_enabled ? ', also uploaded to S3' : ''}. A running server keeps running: saving is paused while the
    files are archived.
    {#if list?.max_per_server}At most {list.max_per_server} per server; the oldest scheduled ones go first, manual ones stay until you delete them.{/if}
  </p>

  {#if error}<p class="error" role="alert"><Icon name="alert" size={24} /> {error}</p>{/if}
  {#if started}
    <p class="small row started">
      <Icon name="info" />
      {started} The result shows in the console.
      <button class="btn btn--ghost btn--sm" onclick={() => (started = '')} aria-label="Dismiss"><Icon name="close" /></button>
    </p>
  {/if}
  {#if list?.operation}
    <div class="op-box">
      <p class="op"><Status state="starting" label={opText(list.operation)} /><span class="muted small">since {ago(list.operation.started_at)}</span></p>
      {#if measured.has(list.operation.step)}
        <ProgressBar progress={list.operation.progress} label={list.operation.progress?.label ?? stepLabel[list.operation.step] ?? ''} />
      {/if}
    </div>
  {/if}

  {#if list && list.backups.length === 0}
    <div class="empty">
      <Icon name="archive" size={48} />
      <p><strong>No backups yet</strong></p>
      <p class="muted small">Take one now, or add a backup schedule below.</p>
    </div>
  {:else if list}
    <div class="scroll">
      <table class="table">
        <thead><tr><th>Taken</th><th>Kind</th><th>Note</th><th>Size</th><th>Where</th><th>Status</th><th></th></tr></thead>
        <tbody>
          {#each list.backups as b (b.id)}
            <tr>
              <td title={new Date(b.created_at).toLocaleString()}>
                <span class="nowrap">{new Date(b.created_at).toLocaleString(undefined, { dateStyle: 'medium', timeStyle: 'short' })}</span>
                <span class="muted small block">{ago(b.created_at)}</span>
              </td>
              <td data-label="Kind">
                {#if b.upload_name}
                  <span class="tag uploaded" title="Uploaded from {b.upload_name}">Uploaded</span>
                {:else}
                  <span class="tag" class:safety={b.kind === 'safety'}>{kindLabel[b.kind]}</span>
                {/if}
              </td>
              <td data-label="Note" class="note-cell">
                {#if editing === b.id}
                  <form class="note-edit" onsubmit={(e) => (e.preventDefault(), saveNote(b))}>
                    <input
                      bind:value={noteDraft}
                      maxlength="200"
                      aria-label="Note"
                      placeholder="No note"
                      disabled={noteBusy}
                      use:focus
                      onkeydown={(e) => e.key === 'Escape' && (editing = '')}
                    />
                    <button class="btn btn--ghost btn--sm" disabled={noteBusy} aria-label="Save note" title="Save note"><Icon name="check" /></button>
                    <button type="button" class="btn btn--ghost btn--sm" onclick={() => (editing = '')} aria-label="Cancel" title="Cancel"><Icon name="close" /></button>
                  </form>
                  {#if noteError}<span class="small block err" role="alert">{noteError}</span>{/if}
                {:else}
                  {b.note || '–'}
                  {#if session.canOperate && b.status !== 'running'}
                    <button class="note-btn" onclick={() => editNote(b)} aria-label="Edit note" title="Edit note"><Icon name="edit" size={12} /></button>
                  {/if}
                {/if}
              </td>
              <td data-label="Size" class="mono">{b.status === 'done' ? bytes(b.size) : '–'}</td>
              <td data-label="Where">{b.storage.map((s) => (s === 'local' ? diskLabel : 'S3')).join(' + ') || '–'}</td>
              <td data-label="Status">
                {#if b.status === 'running'}
                  {#if list.operation?.backup_id === b.id && measured.has(list.operation.step)}
                    <span class="running"><ProgressRing progress={list.operation.progress} text /> <span class="small">Running</span></span>
                  {:else}
                    <Status state="starting" label="Running" />
                  {/if}
                {:else if b.status === 'failed'}
                  <Status state="error" label="Failed" />
                  <span class="small block err">{b.error}</span>
                {:else}
                  <Status state="running" label="Done" />
                {/if}
                {#if b.warnings.length}
                  <details class="small">
                    <summary>{b.warnings.length} {b.warnings.length === 1 ? 'warning' : 'warnings'}</summary>
                    <ul>{#each b.warnings as w, i (i)}<li>{w}</li>{/each}</ul>
                  </details>
                {/if}
              </td>
              <td class="end">
                {#if b.status === 'done' && canBrowse}
                  <button class="btn btn--ghost btn--sm" onclick={() => (browsing = b)} aria-label="Browse files" title="Browse files and restore single ones">
                    <Icon name="folder-open" />
                  </button>
                {/if}
                {#if b.status === 'done' && canBackup}
                  <a class="btn btn--ghost btn--sm" href="/api/v1{base}/{b.id}/download" download aria-label="Download">
                    <Icon name="download" />
                  </a>
                  <button
                    class="btn btn--ghost btn--sm"
                    disabled={active}
                    onclick={() => ((restoring = b), (dialogError = ''), (restoreOpen = true))}
                    aria-label="Restore"
                  >
                    <Icon name="restore" />
                  </button>
                {/if}
                {#if session.isAdmin && b.status !== 'running'}
                  <button class="btn btn--ghost btn--sm" onclick={() => ((deleting = b), (dialogError = ''), (deleteOpen = true))} aria-label="Delete">
                    <Icon name="trash" />
                  </button>
                {/if}
              </td>
            </tr>
          {/each}
        </tbody>
      </table>
    </div>
  {/if}
</section>
{/if}

<form class="card" onsubmit={saveIgnore}>
  <h2><Icon name="filter" /> Leave out of backups</h2>
  <label class="field">
    <span>Paths, one per line</span>
    <textarea rows="4" spellcheck="false" bind:value={ignore} disabled={!canBackup} placeholder={'logs/\nplugins/dynmap/web/tiles/\n*.tmp'}></textarea>
    <span class="hint">
      A name without a slash matches anywhere (<code>*.log</code>), a trailing slash matches folders only, a leading slash or a slash inside anchors at the server folder.
      Craterium's own files are never backed up.
    </span>
  </label>
  {#if ignoreError}<p class="error" role="alert"><Icon name="alert" size={24} /> {ignoreError}</p>{/if}
  {#if canBackup}
    <div class="row">
      <button class="btn btn--secondary">Save</button>
      {#if ignoreSaved}<Status state="running" label="Saved" />{/if}
    </div>
  {/if}
</form>

<Modal bind:open={createOpen} title="Back up now" icon="backup">
  <form
    id="backup-form"
    onsubmit={(e) => (
      e.preventDefault(),
      act(async () => {
        await post(base, { note });
        createOpen = false;
      })
    )}
  >
    <label class="field">
      <span>Note (optional)</span>
      <input bind:value={note} maxlength="200" placeholder="Before updating to 1.21.11" />
    </label>
  </form>
  <p class="small muted">Manual backups are kept until you delete them.</p>
  {#if dialogError}<p class="error"><Icon name="alert" size={24} /> {dialogError}</p>{/if}
  {#snippet actions()}
    <button class="btn btn--ghost" onclick={() => (createOpen = false)}>Cancel</button>
    <button form="backup-form" class="btn btn--primary" disabled={busy}>Back up</button>
  {/snippet}
</Modal>

<Modal bind:open={uploadOpen} title="Upload a backup" icon="upload" onclose={() => uploadAbort?.abort()}>
  <form id="upload-form" class="upload" onsubmit={startUpload}>
    <label class="drop" class:busy={uploading}>
      <Icon name="file-zip" size={48} duotone />
      <strong>{uploadFile ? uploadFile.name : 'Choose an archive'}</strong>
      <span class="small muted">
        {uploadFile ? bytes(uploadFile.size) : `A Craterium backup (.tar.zst), or a .zip, .tar.gz or .tar of a server folder. Up to ${bytes(list?.max_upload ?? 0)}.`}
      </span>
      <input
        type="file"
        accept=".zip,.tar,.gz,.tgz,.zst,.tzst,application/zip,application/gzip,application/zstd,application/x-tar"
        disabled={uploading}
        onchange={(e) => ((uploadFile = (e.currentTarget as HTMLInputElement).files?.[0] ?? null), (uploadError = ''))}
      />
    </label>
    <label class="field">
      <span>Note (optional)</span>
      <input bind:value={uploadNote} maxlength="200" disabled={uploading} placeholder={uploadFile ? `Uploaded: ${uploadFile.name}` : 'Uploaded: <file name>'} />
    </label>
    {#if uploading}
      <div class="bar" role="progressbar" aria-valuemin="0" aria-valuemax="100" aria-valuenow={Math.round(pct * 100)}>
        {#each Array(segments) as _, k (k)}<span class:on={k < Math.round(pct * segments)}></span>{/each}
      </div>
      <p class="small muted">{checking ? 'Checking the archive and storing it…' : `${bytes(sent)} of ${bytes(total)}`}</p>
      {#if checking && list?.operation?.kind === 'upload'}
        <ProgressBar progress={list.operation.progress} label={list.operation.progress?.label ?? stepLabel[list.operation.step] ?? ''} />
      {/if}
    {/if}
  </form>
  <p class="small muted">
    The files may sit at the top of the archive or in one folder. The archive is checked (no paths outside the server folder, no unsafe links, size limits) and stored as a
    manual backup{list?.upload_to === 's3' ? ' in S3; the node downloads it when you restore it' : nodeName ? ` on ${nodeName}` : ''}. The server's files only change when you restore it.
  </p>
  {#if uploadError}<p class="error" role="alert"><Icon name="alert" size={24} /> {uploadError}</p>{/if}
  {#snippet actions()}
    <button class="btn btn--ghost" onclick={() => (uploading ? uploadAbort?.abort() : (uploadOpen = false))}>Cancel</button>
    <button form="upload-form" class="btn btn--primary" disabled={!uploadFile || uploading}><Icon name="upload" /> Upload</button>
  {/snippet}
</Modal>

<Modal bind:open={restoreOpen} title="Restore this backup?" icon="restore">
  {#if restoring}
    <p>
      Every file of the server is replaced with the backup from <strong>{new Date(restoring.created_at).toLocaleString()}</strong>. Files created since then are removed.
    </p>
    <ol class="steps">
      {#if running}<li>The server is stopped.</li>{/if}
      <li>A safety backup of the current files is taken first: <strong>“{safetyNote(restoring)}”</strong>. If anything goes wrong, restore that one.</li>
      <li>The backup is unpacked and checked, then swapped in.</li>
      {#if running}<li>The server starts again.</li>{/if}
    </ol>
  {/if}
  {#if dialogError}<p class="error"><Icon name="alert" size={24} /> {dialogError}</p>{/if}
  {#snippet actions()}
    <button class="btn btn--ghost" onclick={() => (restoreOpen = false)}>Cancel</button>
    <button
      class="btn btn--danger"
      disabled={busy}
      onclick={() =>
        act(async () => {
          await post(`${base}/${restoring!.id}/restore`);
          restoreOpen = false;
        })}
    >
      <Icon name="restore" /> Restore
    </button>
  {/snippet}
</Modal>

<Modal bind:open={deleteOpen} title="Delete this backup?" icon="trash">
  {#if deleting}
    <p>
      The backup from {new Date(deleting.created_at).toLocaleString()}{deleting.note ? ` (“${deleting.note}”)` : ''} is deleted from
      {deleting.storage.map((s) => (s === 'local' ? diskText : 'S3')).join(' and ') || 'the list'}. There is no undo.
    </p>
  {/if}
  {#if dialogError}<p class="error"><Icon name="alert" size={24} /> {dialogError}</p>{/if}
  {#snippet actions()}
    <button class="btn btn--ghost" onclick={() => (deleteOpen = false)}>Cancel</button>
    <button
      class="btn btn--danger"
      disabled={busy}
      onclick={() =>
        act(async () => {
          await del(`${base}/${deleting!.id}`);
          deleteOpen = false;
        })}
    >
      Delete forever
    </button>
  {/snippet}
</Modal>

<style>
  h2 {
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
  .scroll {
    overflow-x: auto;
  }
  .started {
    gap: 8px;
    align-items: center;
  }
  .op-box {
    display: grid;
    gap: 8px;
    padding: 8px 12px;
    border: 2px solid var(--crt-status-starting);
  }
  .op {
    display: flex;
    gap: 12px;
    align-items: center;
    flex-wrap: wrap;
    margin: 0;
  }
  .running {
    display: inline-flex;
    align-items: center;
    gap: 4px;
  }
  .block {
    display: block;
  }
  .nowrap {
    white-space: nowrap;
  }
  .mono {
    font-family: var(--crt-font-mono);
    font-size: var(--crt-type-code-size);
    white-space: nowrap;
  }
  /* not .note: that global class is a bordered flex notice and broke the cell */
  .note-cell {
    max-width: 240px;
    overflow-wrap: break-word;
  }
  /* a small pencil after the text: the cell keeps reading as plain text */
  .note-btn {
    display: inline-grid;
    place-items: center;
    width: 24px;
    height: 24px;
    margin-left: 4px;
    padding: 0;
    vertical-align: middle;
    background: none;
    border: 2px solid transparent;
    color: var(--crt-text-3);
    cursor: pointer;
    opacity: 0;
  }
  tr:hover .note-btn,
  .note-btn:focus-visible {
    opacity: 1;
  }
  .note-btn:hover,
  .note-btn:focus-visible {
    color: var(--crt-text);
    border-color: var(--crt-border);
  }
  @media (hover: none) {
    .note-btn {
      opacity: 1;
    }
  }
  .note-cell:has(.note-edit) {
    max-width: none;
    min-width: 300px;
  }
  .note-edit {
    display: flex;
    gap: 4px;
    align-items: center;
    width: 100%;
  }
  .note-edit input {
    flex: 1 1 auto;
    width: auto;
    min-width: 120px;
  }
  .err {
    color: var(--crt-status-error);
    max-width: 260px;
    overflow-wrap: break-word;
  }
  .tag {
    font-size: var(--crt-type-label-size);
    padding: 0 6px;
    border: 2px solid var(--crt-border);
    color: var(--crt-text-2);
    white-space: nowrap;
  }
  .tag.safety {
    border-color: var(--crt-status-starting);
  }
  .tag.uploaded {
    border-color: var(--crt-accent);
  }
  .actions {
    gap: var(--crt-space-2);
    flex-wrap: wrap;
  }
  .upload {
    display: grid;
    gap: var(--crt-space-3);
  }
  .upload p {
    margin: 0;
  }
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
    overflow-wrap: anywhere;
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
  .end {
    text-align: right;
    white-space: nowrap;
  }
  details ul {
    margin: 4px 0 0;
    padding-left: 18px;
    max-width: 320px;
  }
  textarea {
    font-family: var(--crt-font-mono);
  }
  .steps {
    margin: 0;
    padding-left: 20px;
    display: grid;
    gap: 4px;
  }
  /* phones: one stacked block per backup */
  @media (max-width: 640px) {
    .table thead {
      display: none;
    }
    .table tr {
      display: grid;
      grid-template-columns: minmax(0, 1fr) auto;
      gap: 4px var(--crt-space-3);
      padding: var(--crt-space-3) 0;
      border-bottom: 2px solid var(--crt-border);
    }
    .table td {
      display: block;
      grid-column: 1;
      padding: 0;
      border: 0;
      max-width: none;
      min-width: 0;
    }
    .table td[data-label]::before {
      content: attr(data-label) ': ';
      color: var(--crt-text-3);
    }
    .table td.end {
      grid-column: 2;
      grid-row: 1;
    }
  }
</style>
