<script lang="ts">
  import { onMount } from 'svelte';
  import { get, post, message, type Backup } from '#lib/api.ts';
  import { ago, bytes } from '#lib/format.ts';
  import { upload } from '#lib/files.ts';
  import { describe, nameFromFile, nameProblem, removedPaths, resettable, type World, type WorldsView } from '#lib/worlds.ts';
  import Icon from '#lib/components/Icon.svelte';
  import Status from '#lib/components/Status.svelte';
  import Modal from '#lib/components/Modal.svelte';
  import ProgressBar from '#lib/components/ProgressBar.svelte';

  let { serverID, running }: { serverID: string; running: boolean } = $props();

  const base = $derived(`/servers/${serverID}/worlds`);
  let view = $state<WorldsView | null>(null);
  let error = $state('');
  let notice = $state('');
  let busy = $state(false);
  let dialogError = $state('');

  async function load() {
    try {
      view = await get<WorldsView>(base);
      error = '';
    } catch (e) {
      error = message(e);
    }
  }

  onMount(() => {
    load();
  });
  // fast while the panel unpacks an upload or a task runs, for its progress;
  // re-armed when that changes
  $effect(() => {
    const every = checking || view?.operation ? 1000 : 15000;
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
  // the server started or stopped: what may be changed changes
  let lastRunning: boolean | undefined;
  $effect(() => {
    if (lastRunning !== undefined && lastRunning !== running) load();
    lastRunning = running;
  });

  const stopped = $derived(!!view?.stopped);
  const busyOp = $derived(!!view?.operation);
  const backupsOK = $derived(!!view?.backups && !!view?.can_backup);
  const anyCompanions = $derived(!!view?.worlds.some((w) => w.parent));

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

  function sizeText(n: number) {
    return n >= 0 ? bytes(n) : '–';
  }

  // ---- set active ----
  let activating = $state<World | null>(null);
  let activateOpen = $state(false);
  function openActivate(w: World) {
    activating = w;
    dialogError = '';
    activateOpen = true;
  }

  // ---- reset / delete ----
  let target = $state<World | null>(null);
  let removeOpen = $state(false);
  let removeMode = $state<'reset' | 'delete'>('reset');
  let dimension = $state(''); // '' = the whole folder
  let withCompanions = $state(true);
  let newSeed = $state(false);
  let seed = $state('');
  let takeBackup = $state(true);
  let confirm = $state('');

  function openRemove(w: World, mode: 'reset' | 'delete', dim = '') {
    target = w;
    removeMode = mode;
    dimension = dim;
    withCompanions = w.companions.length > 0;
    newSeed = false;
    seed = '';
    takeBackup = backupsOK;
    confirm = '';
    dialogError = '';
    removeOpen = true;
  }
  const removing = $derived(target ? removedPaths(target, dimension, withCompanions && !dimension) : []);

  async function doRemove() {
    if (!target) return;
    const w = target;
    await act(async () => {
      const body: Record<string, unknown> = { name: w.name, backup: takeBackup, confirm };
      if (removeMode === 'reset') {
        body.dimension = dimension;
        body.companions = !dimension && withCompanions;
        if (newSeed && !dimension && w.active) body.seed = seed.trim();
      }
      const r = await post<{ deleted: string[]; backup?: Backup }>(`${base}/${removeMode}`, body);
      removeOpen = false;
      notice =
        (removeMode === 'reset' ? `Reset: ${r.deleted.join(', ')} deleted; the server generates ${dimension ? 'it' : 'them'} on its next start.` : `Deleted ${w.name}.`) +
        (r.backup ? ` The files from before are in the safety backup “${r.backup.note}”.` : '');
    });
  }

  // ---- upload ----
  let uploadOpen = $state(false);
  let uploadFile = $state<File | null>(null);
  let uploadName = $state('');
  let replace = $state(false);
  let oldMode = $state<'keep' | 'backup'>('keep');
  let uploadError = $state('');
  let uploading = $state(false);
  let checking = $state(false);
  let sent = $state(0);
  let total = $state(0);
  let uploadAbort: AbortController | null = null;
  const segments = 24;
  const pct = $derived(total ? Math.min(1, sent / total) : 0);
  const existing = $derived(view?.worlds.find((w) => w.name === uploadName) ?? null);
  const uploadNameProblem = $derived(uploadName ? nameProblem(uploadName) : '');

  function openUpload() {
    uploadFile = null;
    uploadName = '';
    replace = false;
    oldMode = 'keep';
    uploadError = '';
    uploadOpen = true;
  }

  async function startUpload(e: SubmitEvent) {
    e.preventDefault();
    if (!uploadFile || uploadNameProblem) return;
    uploadError = '';
    uploading = true;
    checking = false;
    sent = 0;
    total = uploadFile.size;
    uploadAbort = new AbortController();
    try {
      let q = `?name=${encodeURIComponent(uploadName)}`;
      if (existing && replace) q += `&replace=1&old=${oldMode}`;
      const r = await upload<{ folders: string[]; files: number; bytes: number; warnings: string[]; aside: string[]; replaced: string[]; backup?: Backup }>(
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
      notice =
        `Uploaded ${r.folders.join(', ')}: ${r.files} files, ${bytes(r.bytes)}.` +
        (r.aside.length ? ` The old ${r.aside.length === 1 ? 'world was' : 'worlds were'} moved to ${r.aside.join(', ')}.` : '') +
        (r.backup ? ` ${r.replaced.join(', ')} ${r.replaced.length === 1 ? 'was' : 'were'} deleted after the safety backup “${r.backup.note}”.` : '') +
        (r.warnings.length ? ` ${r.warnings.join('. ')}.` : '');
      await load();
    } catch (err) {
      uploadError = message(err);
    } finally {
      uploading = false;
      checking = false;
      uploadAbort = null;
    }
  }

  const roleLabel = { nether: 'Nether', end: 'End' } as const;

  // tasks of the server (internal/backup): one at a time
  const opLabel: Record<string, string> = {
    world: 'Changing worlds',
    backup: 'Backing up',
    restore: 'Restoring a backup',
    restart: 'Scheduled restart',
    upload: 'Storing an uploaded backup',
  };
  const stepLabel: Record<string, string> = { safety: 'taking a safety backup', worlds: 'changing files', preparing: 'preparing', archiving: 'archiving' };
</script>

<section class="card">
  <header class="row head">
    <h2><Icon name="world" /> Worlds</h2>
    {#if view?.can_modify}
      <button class="btn btn--secondary" disabled={busyOp} onclick={openUpload}><Icon name="upload" /> Upload world</button>
    {/if}
  </header>
  {#if view}
    <p class="small muted">
      The server loads the world in the folder named by <code>level-name</code> in server.properties (now <strong>{view.level_name}</strong>) and creates it if it is missing.
      {#if anyCompanions}
        On Paper, Purpur, Folia and Spigot before Minecraft 26.1 the Nether and the End are separate folders that follow it: <code>{view.level_name}_nether</code> and
        <code>{view.level_name}_the_end</code>.
      {/if}
    </p>
  {/if}

  {#if error}<p class="error" role="alert"><Icon name="alert" size={24} /> {error}</p>{/if}
  {#if notice}
    <p class="done small" role="status">
      <Icon name="check" />
      <span>{notice}</span>
      <button class="btn btn--ghost btn--sm" onclick={() => (notice = '')} aria-label="Dismiss"><Icon name="close" /></button>
    </p>
  {/if}
  {#if view?.operation}
    <div class="op">
      <Status state="starting" label="{opLabel[view.operation.kind] ?? 'Working'}: {stepLabel[view.operation.step] ?? view.operation.step}…" />
      {#if view.operation.step === 'worlds' || view.operation.step === 'archiving'}
        <ProgressBar progress={view.operation.progress} />
      {/if}
    </div>
  {/if}
  {#if view?.can_modify && !stopped}
    <p class="note small"><Icon name="info" /> Stop the server to reset, delete or replace worlds. A new active world applies on the next start.</p>
  {/if}
  {#if view?.active_missing}
    <p class="note small">
      <Icon name="info" /> There is no world named <strong>{view.level_name}</strong> yet: the server generates it on its next start{view.level_seed
        ? ` with the seed ${view.level_seed}`
        : ''}.
    </p>
  {/if}

  {#if view && view.worlds.length === 0}
    <div class="empty">
      <Icon name="world" size={48} />
      <p><strong>No worlds yet</strong></p>
      <p class="muted small">Start the server once to generate one, or upload a world.</p>
    </div>
  {:else if view}
    <div class="scroll">
      <table class="table">
        <thead><tr><th>World</th><th>Details</th><th>Dimensions</th><th>Size</th><th>Saved</th><th></th></tr></thead>
        <tbody>
          {#each view.worlds as w (w.name)}
            <tr class:active={w.active}>
              <td class="name">
                <strong class="mono">{w.name}</strong>
                {#if w.active}<span class="tag on">Active</span>{/if}
                {#if w.role}<span class="tag" title="Bukkit keeps this dimension of {w.parent} in its own folder">{roleLabel[w.role]} of {w.parent}</span>{/if}
              </td>
              <td data-label="Details" class="details">
                {#if w.level}
                  <span class="block">
                    {w.level.version ? `Minecraft ${w.level.version}` : 'Unknown version'}{describe(w.level) ? ` · ${describe(w.level)}` : ''}
                  </span>
                  {#if w.level.seed}<span class="block small muted">Seed <code>{w.level.seed}</code></span>{/if}
                {:else if w.level_error}
                  <span class="small err">{w.level_error}</span>
                {/if}
              </td>
              <td data-label="Dimensions">
                <span class="dims">
                  {#each w.dimensions as d (d.id)}
                    <span class="tag" title="{d.path}{d.size >= 0 ? ` · ${bytes(d.size)}` : ''}">{d.label}</span>
                  {:else}
                    <span class="muted">–</span>
                  {/each}
                </span>
              </td>
              <td data-label="Size" class="mono">{sizeText(w.size)}</td>
              <td data-label="Saved" title={new Date(w.mod_time).toLocaleString()}>
                <span class="nowrap">{ago(w.mod_time)}</span>
                {#if w.level?.last_played}<span class="block small muted">played {ago(w.level.last_played)}</span>{/if}
              </td>
              <td class="end">
                {#if view.can_download}
                  <a
                    class="btn btn--ghost btn--sm"
                    href="/api/v1{base}/download?name={encodeURIComponent(w.name)}&companions=1"
                    download
                    aria-label="Download {w.name}"
                    title={w.companions.length ? `Download as a zip, with ${w.companions.join(' and ')}` : 'Download as a zip'}
                  >
                    <Icon name="download" />
                  </a>
                {/if}
                {#if view.can_modify}
                  {#if !w.active && !w.parent}
                    <button class="btn btn--ghost btn--sm" disabled={busyOp} onclick={() => openActivate(w)} aria-label="Make {w.name} active" title="Make active">
                      <Icon name="flag" />
                    </button>
                  {/if}
                  <button
                    class="btn btn--ghost btn--sm"
                    disabled={!stopped || busyOp}
                    onclick={() => openRemove(w, 'reset')}
                    aria-label="Reset {w.name}"
                    title={stopped ? 'Reset: generate again' : 'Stop the server to reset'}
                  >
                    <Icon name="refresh" />
                  </button>
                  {#if !w.in_use}
                    <button
                      class="btn btn--ghost btn--sm"
                      disabled={!stopped || busyOp}
                      onclick={() => openRemove(w, 'delete')}
                      aria-label="Delete {w.name}"
                      title={stopped ? 'Delete' : 'Stop the server to delete'}
                    >
                      <Icon name="trash" />
                    </button>
                  {/if}
                {/if}
              </td>
            </tr>
          {/each}
        </tbody>
      </table>
    </div>
    {#if !view.sizes}
      <p class="small muted">Sizes are not shown: the agent on this server's node is older than the panel. Update it in Settings, Updates.</p>
    {/if}
  {/if}
</section>

<Modal bind:open={activateOpen} title="Make {activating?.name} the active world?" icon="world">
  {#if activating && view}
    <p>
      <code>level-name</code> in server.properties changes from <strong>{view.level_name}</strong> to <strong>{activating.name}</strong>. Nothing is deleted:
      {view.level_name} stays in the server folder and you can switch back.
    </p>
    {#if activating.companions.length}
      <p class="small muted">On Paper, Purpur and Folia its Nether and End come along: {activating.companions.join(' and ')}.</p>
    {:else if anyCompanions}
      <p class="small muted">On Paper, Purpur and Folia the server looks for {activating.name}_nether and {activating.name}_the_end and creates them if missing.</p>
    {/if}
    {#if !stopped}<p class="note small"><Icon name="info" /> The server is running: the change applies on its next start.</p>{/if}
  {/if}
  {#if dialogError}<p class="error"><Icon name="alert" size={24} /> {dialogError}</p>{/if}
  {#snippet actions()}
    <button class="btn btn--ghost" onclick={() => (activateOpen = false)}>Cancel</button>
    <button
      class="btn btn--primary"
      disabled={busy}
      onclick={() =>
        act(async () => {
          const r = await post<{ level_name: string; next_start: boolean }>(`${base}/activate`, { name: activating!.name });
          activateOpen = false;
          notice = `${r.level_name} is the active world${r.next_start ? ' from the next start' : ''}.`;
        })}
    >
      <Icon name="flag" /> Make active
    </button>
  {/snippet}
</Modal>

<Modal bind:open={removeOpen} title={removeMode === 'reset' ? `Reset ${target?.name}?` : `Delete ${target?.name}?`} icon={removeMode === 'reset' ? 'refresh' : 'trash'}>
  {#if target}
    {@const dims = resettable(target)}
    <form id="remove-form" class="stack" onsubmit={(e) => (e.preventDefault(), doRemove())}>
      {#if removeMode === 'reset'}
        <p>Resetting deletes the files so the server generates them again on its next start, from the seed{dimension ? ' the world keeps' : ' in server.properties or a new one'}.</p>
        {#if dims.length}
          <fieldset class="choices">
            <legend class="label">What to reset</legend>
            <label class="choice"><input type="radio" bind:group={dimension} value="" /> The whole world folder</label>
            {#each dims as d (d.id)}
              <label class="choice">
                <input type="radio" bind:group={dimension} value={d.id} /> Only the {d.label}
                <span class="muted small">({d.path}{d.size >= 0 ? `, ${bytes(d.size)}` : ''})</span>
              </label>
            {/each}
          </fieldset>
        {/if}
        {#if !dimension && target.companions.length}
          <label class="choice">
            <input type="checkbox" bind:checked={withCompanions} /> Also reset {target.companions.join(' and ')}
          </label>
        {/if}
        {#if !dimension && target.active}
          <label class="choice"><input type="checkbox" bind:checked={newSeed} /> Set a new seed (<code>level-seed</code>)</label>
          {#if newSeed}
            <label class="field">
              <span>Seed</span>
              <input bind:value={seed} maxlength="64" placeholder="Empty for a random seed" spellcheck="false" />
              <span class="hint">Now: {view?.level_seed || 'random'}. A seed only applies when a world is generated.</span>
            </label>
          {/if}
        {/if}
        {#if !dimension}
          <p class="small muted">The whole folder goes, with player inventories and positions if the world keeps them (players/ or playerdata/).</p>
        {/if}
      {:else}
        <p>The world folder is deleted from the server.</p>
      {/if}
      <div>
        <span class="label">Deleted</span>
        <ul class="paths">{#each removing as p (p)}<li><code>{p}</code></li>{/each}</ul>
      </div>
      <label class="choice">
        <input type="checkbox" bind:checked={takeBackup} disabled={!backupsOK} />
        <span>
          Take a backup of the server first
          {#if !backupsOK}<span class="block small muted">{view?.backups ? 'Backups need the Backups right.' : 'Backups are not available on this panel.'}</span>{:else}<span
              class="block small muted">A safety backup in the Backups tab; it can take a while on a big server.</span
            >{/if}
        </span>
      </label>
      <label class="field">
        <span>Type <strong>{target.name}</strong> to confirm</span>
        <input bind:value={confirm} autocomplete="off" spellcheck="false" />
      </label>
    </form>
  {/if}
  {#if dialogError}<p class="error"><Icon name="alert" size={24} /> {dialogError}</p>{/if}
  {#snippet actions()}
    <button class="btn btn--ghost" onclick={() => (removeOpen = false)}>Cancel</button>
    <button form="remove-form" class="btn btn--danger" disabled={busy || confirm !== target?.name}>
      {#if busy}{takeBackup ? 'Backing up…' : 'Working…'}{:else if removeMode === 'reset'}<Icon name="refresh" /> Reset{:else}<Icon name="trash" /> Delete{/if}
    </button>
  {/snippet}
</Modal>

<Modal bind:open={uploadOpen} title="Upload a world" icon="upload" onclose={() => uploadAbort?.abort()}>
  <form id="world-upload-form" class="stack" onsubmit={startUpload}>
    <label class="drop" class:busy={uploading}>
      <Icon name="file-zip" size={48} duotone />
      <strong>{uploadFile ? uploadFile.name : 'Choose an archive'}</strong>
      <span class="small muted">{uploadFile ? bytes(uploadFile.size) : `A .zip, .tar.gz, .tar.zst or .tar with one world. Up to ${bytes(view?.max_upload ?? 0)} unpacked.`}</span>
      <input
        type="file"
        accept=".zip,.tar,.gz,.tgz,.zst,.tzst,application/zip,application/gzip,application/zstd,application/x-tar"
        disabled={uploading}
        onchange={(e) => {
          uploadFile = (e.currentTarget as HTMLInputElement).files?.[0] ?? null;
          uploadError = '';
          if (uploadFile && !uploadName) uploadName = nameFromFile(uploadFile.name);
        }}
      />
    </label>
    <label class="field">
      <span>World folder</span>
      <input bind:value={uploadName} maxlength="64" disabled={uploading} spellcheck="false" placeholder="world" />
      {#if uploadNameProblem}<span class="hint err">{uploadNameProblem}</span>{/if}
    </label>
    {#if existing}
      <div class="replace">
        <label class="choice">
          <input type="checkbox" bind:checked={replace} disabled={uploading} />
          <span>
            Replace the existing world <strong>{existing.name}</strong>{existing.active ? ' (the active world)' : ''}
            {#if !stopped}<span class="block small err">Stop the server first.</span>{/if}
          </span>
        </label>
        {#if replace}
          <fieldset class="choices">
            <legend class="label">The old world</legend>
            <label class="choice"><input type="radio" bind:group={oldMode} value="keep" /> Keep it as <code>{existing.name}.old-&lt;date&gt;</code> in the server folder</label>
            <label class="choice">
              <input type="radio" bind:group={oldMode} value="backup" disabled={!backupsOK} /> Delete it after a backup of the server
              {#if !backupsOK}<span class="small muted">(needs backups and the Backups right)</span>{/if}
            </label>
          </fieldset>
        {/if}
      </div>
    {/if}
    {#if uploading}
      <div class="bar" role="progressbar" aria-valuemin="0" aria-valuemax="100" aria-valuenow={Math.round(pct * 100)}>
        {#each Array(segments) as _, k (k)}<span class:on={k < Math.round(pct * segments)}></span>{/each}
      </div>
      <p class="small muted">{checking ? 'Checking the world and installing it…' : `${bytes(sent)} of ${bytes(total)}`}</p>
      {#if checking && view?.operation}
        <ProgressBar progress={view.operation.progress} label={view.operation.progress?.label ?? (stepLabel[view.operation.step] ?? '')} />
      {/if}
    {/if}
  </form>
  <p class="small muted">
    The world may sit at the top of the archive or in a folder inside it: the folder with level.dat is installed, anything around it is left out. A Bukkit world
    with its <code>_nether</code> and <code>_the_end</code> folders next to it (as this tab downloads it) is installed as all three. The archive is checked
    like an uploaded backup (no paths outside the folder, no links, size limits) and counts against the disk quota. To use it, make it the active world.
  </p>
  {#if uploadError}<p class="error" role="alert"><Icon name="alert" size={24} /> {uploadError}</p>{/if}
  {#snippet actions()}
    <button class="btn btn--ghost" onclick={() => (uploading ? uploadAbort?.abort() : (uploadOpen = false))}>Cancel</button>
    <button form="world-upload-form" class="btn btn--primary" disabled={!uploadFile || uploading || !!uploadNameProblem || !uploadName || (!!existing && (!replace || !stopped))}>
      <Icon name="upload" /> Upload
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
  .op,
  .done {
    display: flex;
    gap: 12px;
    align-items: center;
    padding: 8px 12px;
  }
  .op {
    border: 2px solid var(--crt-status-starting);
    flex-wrap: wrap;
  }
  .op :global(.pbar) {
    flex: 1;
    min-width: 200px;
  }
  .done {
    border: 2px solid var(--crt-status-running);
  }
  .done span {
    flex: 1;
  }
  .nowrap {
    white-space: nowrap;
  }
  .mono {
    font-family: var(--crt-font-mono);
    font-size: var(--crt-type-code-size);
    white-space: nowrap;
  }
  .name {
    min-width: 140px;
  }
  .name .tag {
    margin-left: 6px;
  }
  .details {
    max-width: 280px;
  }
  .err {
    color: var(--crt-status-error);
  }
  .tag {
    display: inline-block;
    font-size: var(--crt-type-label-size);
    padding: 0 6px;
    border: 2px solid var(--crt-border);
    color: var(--crt-text-2);
    white-space: nowrap;
  }
  .tag.on {
    border-color: var(--crt-accent);
    color: var(--crt-text);
  }
  .dims {
    display: flex;
    flex-wrap: wrap;
    gap: 4px;
  }
  tr.active td {
    background: color-mix(in srgb, var(--crt-accent) 6%, transparent);
  }
  .end {
    text-align: right;
    white-space: nowrap;
  }
  .stack {
    display: grid;
    gap: var(--crt-space-3);
  }
  .stack p {
    margin: 0;
  }
  .choices {
    display: grid;
    gap: 6px;
    margin: 0;
    padding: 0;
    border: 0;
  }
  .choice {
    display: flex;
    gap: 8px;
    align-items: baseline;
  }
  .choice input {
    flex: none;
    accent-color: var(--crt-accent);
  }
  .paths {
    margin: 4px 0 0;
    padding-left: 20px;
  }
  .replace {
    display: grid;
    gap: var(--crt-space-2);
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
  /* phones: one stacked block per world */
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
