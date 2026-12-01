<script lang="ts">
  import { get, message, type Server } from '#lib/api.ts';
  import { untrack } from 'svelte';
  import { files, type ConfigDoc, type ConfigField, type ConfigListed, type ConfigSection } from '#lib/files.ts';
  import { ampToSection, mcColors, sectionToAmp } from '#lib/mctext.ts';
  import { fieldError, matches, randomSeed, sameValue } from '#lib/configform.ts';
  import MotdPreview from '#lib/components/MotdPreview.svelte';
  import ChunkPreview from '#lib/components/config/ChunkPreview.svelte';
  import NumberField from '#lib/components/config/NumberField.svelte';
  import Segmented from '#lib/components/config/Segmented.svelte';
  import ServerIcon from '#lib/components/config/ServerIcon.svelte';
  import SpawnPreview from '#lib/components/config/SpawnPreview.svelte';
  import Icon from './Icon.svelte';
  import Status from './Status.svelte';

  let {
    serverID,
    running = false,
    onraw,
  }: { serverID: string; running?: boolean; onraw?: (path: string) => void } = $props();
  // serverID={server.id} is a getter over the whole server object, which the page
  // replaces on every 5 s poll; a derived compares values, so effects keyed on it
  // only re-run when the id really changes
  const sid = $derived(serverID);
  const api = $derived(files(sid));

  let list = $state<ConfigListed[]>([]);
  let canWrite = $state(false);
  let current = $state('');
  let doc = $state<ConfigDoc | null>(null);
  let values = $state<Record<string, unknown>>({});
  let original = $state<Record<string, unknown>>({});
  let error = $state('');
  let listError = $state('');
  let busy = $state(false);
  let saved = $state(false);
  let reveal = $state<Record<string, boolean>>({});
  let query = $state('');
  let onlyChanged = $state(false);
  let otherOpen = $state(false);
  let server = $state<Server | null>(null);
  let icon = $state('');

  const allFields = $derived(doc ? [...doc.sections, ...doc.other].flatMap((s) => s.fields) : []);
  const byKey = $derived(new Map(allFields.map((f) => [f.key, f])));
  const changed = $derived(Object.keys(values).filter((k) => !sameValue(values[k], original[k])));
  const isChanged = (k: string) => !sameValue(values[k], original[k]);
  // only edited fields block saving; a file may already hold odd values
  const invalid = $derived(changed.filter((k) => byKey.has(k) && fieldError(byKey.get(k)!, values[k])));
  const filtering = $derived(query.trim() !== '' || onlyChanged);
  const curated = $derived(list.filter((f) => f.curated));
  const generic = $derived(list.filter((f) => !f.curated && !f.plugin));
  const plugins = $derived(list.filter((f) => f.plugin));

  // two port fields with the same number would clash; the query port is UDP and
  // may share the game port
  const portWarnings = $derived.by(() => {
    const out: Record<string, string> = {};
    const ports = allFields.filter((f) => f.widget === 'port');
    for (const a of ports) {
      const other = ports.find((b) => b !== a && Number(values[b.key]) === Number(values[a.key]) && !(a.key.startsWith('query') || b.key.startsWith('query')));
      if (other) out[a.key] = `Same port as “${other.label}”.`;
    }
    return out;
  });

  async function loadList() {
    listError = '';
    try {
      const r = await api.configList();
      list = r.files;
      canWrite = r.can_write;
      if (!current && list.length) pick(list[0].path);
    } catch (e) {
      listError = message(e);
    }
  }
  async function loadServer() {
    try {
      server = await get<Server>(`/servers/${sid}`);
    } catch {
      server = null; // the preview falls back to a generic name
    }
  }
  // only a different server resets the tab (see FileManager for why untrack)
  $effect(() => {
    sid;
    untrack(() => {
      current = '';
      doc = null;
      server = null;
      loadList();
      loadServer();
    });
  });

  function setDoc(d: ConfigDoc) {
    doc = d;
    const v: Record<string, unknown> = {};
    for (const sec of [...d.sections, ...d.other]) for (const f of sec.fields) v[f.key] = editValue(f);
    values = v;
    original = { ...v };
  }

  // editValue is what the control shows; the MOTD is edited with & codes
  function editValue(f: ConfigField): unknown {
    return f.widget === 'motd' && typeof f.value === 'string' ? sectionToAmp(f.value) : f.value;
  }

  async function pick(path: string) {
    if (changed.length && !confirm('Discard unsaved changes?')) return;
    current = path;
    error = '';
    doc = null;
    reveal = {};
    query = '';
    onlyChanged = false;
    try {
      const r = await api.configDoc(path);
      setDoc(r.doc);
      canWrite = r.can_write;
      otherOpen = !r.doc.curated;
    } catch (e) {
      error = message(e);
    }
  }

  async function save(e?: SubmitEvent) {
    e?.preventDefault();
    if (!doc || !changed.length || invalid.length || busy) return;
    busy = true;
    error = '';
    const out: Record<string, unknown> = {};
    for (const k of changed) {
      let v = values[k];
      const f = byKey.get(k);
      if (f?.widget === 'motd' && typeof v === 'string') v = ampToSection(v);
      if ((f?.type === 'int' || f?.type === 'float') && typeof v === 'string') v = Number(v);
      out[k] = v;
    }
    try {
      const r = await api.configSave(doc.path, out);
      setDoc(r.doc);
      onlyChanged = false;
      saved = true;
      setTimeout(() => (saved = false), 2500);
    } catch (err) {
      error = message(err);
    } finally {
      busy = false;
    }
  }

  function reset() {
    values = { ...original };
    onlyChanged = false;
  }

  function keydown(e: KeyboardEvent) {
    if ((e.ctrlKey || e.metaKey) && e.key === 's' && doc && canWrite && changed.length) {
      e.preventDefault();
      save();
    }
  }

  const fieldID = (k: string) => 'cfg-' + k.replace(/[^a-zA-Z0-9_-]/g, '_');
  const visible = (f: ConfigField) => matches(f, query) && (!onlyChanged || isChanged(f.key));
  const shown = (sec: ConfigSection) => sec.fields.filter(visible);
  const num = (k: string) => Number(values[k]);
  const has = (...keys: string[]) => keys.every((k) => k in values);
  const wide = (f: ConfigField) => f.wide || f.widget === 'motd';

  // MOTD helpers: insert a & code where the cursor is
  const motdCodes: { code: string; label: string; color?: string; text?: string }[] = [
    ...Object.entries(mcColors).map(([c, color]) => ({ code: c, color, label: `Color ${c}` })),
    { code: 'l', text: 'B', label: 'Bold' },
    { code: 'o', text: 'I', label: 'Italic' },
    { code: 'n', text: 'U', label: 'Underline' },
    { code: 'm', text: 'S', label: 'Strikethrough' },
    { code: 'k', text: '?', label: 'Obfuscated' },
    { code: 'r', text: 'R', label: 'Reset' },
  ];
  function insertCode(f: ConfigField, code: string) {
    const ta = document.getElementById(fieldID(f.key)) as HTMLTextAreaElement | null;
    const cur = String(values[f.key] ?? '');
    const at = ta?.selectionStart ?? cur.length;
    const end = ta?.selectionEnd ?? at;
    values[f.key] = cur.slice(0, at) + '&' + code + cur.slice(end);
    requestAnimationFrame(() => {
      ta?.focus();
      ta?.setSelectionRange(at + 2, at + 2);
    });
  }
  const motdLines = (k: string) => String(values[k] ?? '').split(/\n|\\n/).length;
</script>

<svelte:window onkeydown={keydown} />

{#snippet head(f: ConfigField, id: string)}
  <div class="fhead">
    <label class="lbl" for={id}>{f.label}</label>
    {#if f.managed}<span class="tag"><Icon name="lock" size={12} /> Managed</span>{/if}
    {#if isChanged(f.key)}
      <button type="button" class="undo" onclick={() => (values[f.key] = original[f.key])} title="Undo this change" aria-label="Undo the change to {f.label}">
        <span class="dot" aria-hidden="true"></span> Changed <Icon name="undo" size={12} />
      </button>
    {/if}
  </div>
{/snippet}

{#snippet control(f: ConfigField)}
  {@const id = fieldID(f.key)}
  {@const locked = !canWrite || f.managed}
  {@const hintID = f.help ? id + '-hint' : undefined}
  {#if f.type === 'bool'}
    <div class="fld tile" class:changed={isChanged(f.key)} class:on={values[f.key] === true}>
      <label class="toggle" for={id}>
        <input {id} type="checkbox" role="switch" checked={values[f.key] === true} disabled={locked} aria-describedby={hintID} onchange={(e) => (values[f.key] = e.currentTarget.checked)} />
        <span class="tl">
          <span class="lbl">{f.label}</span>
          {#if f.help}<span class="hint" id={hintID}>{f.help}</span>{/if}
        </span>
      </label>
      <div class="tmeta">
        {#if f.managed}<span class="tag"><Icon name="lock" size={12} /> Managed</span>{/if}
        {#if isChanged(f.key)}
          <button type="button" class="undo" onclick={() => (values[f.key] = original[f.key])} title="Undo this change" aria-label="Undo the change to {f.label}">
            <span class="dot" aria-hidden="true"></span><Icon name="undo" size={12} />
          </button>
        {/if}
      </div>
    </div>
  {:else}
    <div class="fld" class:wide={wide(f)} class:changed={isChanged(f.key)}>
      {@render head(f, id)}
      {#if f.type === 'enum'}
        {#if f.widget === 'segmented'}
          <Segmented {id} label={f.label} options={f.options ?? []} bind:value={values[f.key]} disabled={locked} />
        {:else}
          <select {id} bind:value={values[f.key]} disabled={locked} aria-describedby={hintID}>
            {#each f.options ?? [] as o}<option value={o.value}>{o.label}</option>{/each}
          </select>
        {/if}
      {:else if f.type === 'int' || f.type === 'float'}
        <NumberField {f} {id} bind:value={values[f.key]} disabled={locked} warning={portWarnings[f.key]} describedby={hintID} />
      {:else if f.widget === 'motd'}
        <textarea {id} rows="2" maxlength="512" spellcheck="false" disabled={locked} aria-describedby={hintID} bind:value={values[f.key]}></textarea>
        {#if !locked}
          <div class="codes" role="toolbar" aria-label="Insert a color or format code">
            {#each motdCodes as c (c.code)}
              <button type="button" title="{c.label} (&{c.code})" aria-label={c.label} style:--sw={c.color} class:sw={!!c.color} onclick={() => insertCode(f, c.code)}>{c.text ?? ''}</button>
            {/each}
          </div>
        {/if}
        {#if motdLines(f.key) > 2}<span class="warn small">Only the first two lines show in the server list.</span>{/if}
      {:else if f.widget === 'secret'}
        <div class="inline">
          <input {id} type={reveal[f.key] ? 'text' : 'password'} autocomplete="off" spellcheck="false" bind:value={values[f.key]} disabled={locked} aria-describedby={hintID} />
          <button type="button" class="btn btn--ghost btn--sm" onclick={() => (reveal[f.key] = !reveal[f.key])} aria-label={reveal[f.key] ? 'Hide' : 'Show'}>
            <Icon name={reveal[f.key] ? 'eye-off' : 'eye'} />
          </button>
        </div>
      {:else if f.widget === 'seed'}
        <div class="inline">
          <input {id} type="text" class="mono" spellcheck="false" autocomplete="off" placeholder="Random" bind:value={values[f.key]} disabled={locked} aria-describedby={hintID} />
          {#if !locked}
            <button type="button" class="btn btn--secondary btn--sm" onclick={() => (values[f.key] = randomSeed())} title="Pick a random seed"><Icon name="refresh" /> Random</button>
            {#if values[f.key]}
              <button type="button" class="btn btn--ghost btn--sm" onclick={() => (values[f.key] = '')} aria-label="Clear the seed"><Icon name="close" /></button>
            {/if}
          {/if}
        </div>
      {:else}
        <input {id} type="text" spellcheck="false" bind:value={values[f.key]} disabled={locked} aria-describedby={hintID} />
      {/if}
      {#if f.help}<span class="hint" id={hintID}>{f.help}</span>{/if}
    </div>
  {/if}
{/snippet}

{#snippet preview(kind: string)}
  {#if kind === 'server-list' && has('motd')}
    <div class="pv wide">
      <MotdPreview
        text={String(values.motd ?? '')}
        name={server?.address || server?.name || 'Minecraft Server'}
        {icon}
        players={has('max-players') ? { online: Math.max(0, server?.players ?? 0), max: num('max-players') || 0 } : undefined}
        offline={values['enable-status'] === false}
      />
      <ServerIcon serverID={sid} {canWrite} bind:icon />
    </div>
  {:else if kind === 'chunks' && has('view-distance', 'simulation-distance')}
    <div class="pv wide"><ChunkPreview view={num('view-distance')} sim={num('simulation-distance')} /></div>
  {:else if kind === 'spawn' && has('spawn-protection')}
    <div class="pv wide"><SpawnPreview protection={num('spawn-protection')} border={has('max-world-size') ? num('max-world-size') : 29999984} /></div>
  {/if}
{/snippet}

<div class="cfg">
  <nav class="list card" aria-label="Config files">
    {#if listError}<p class="error"><Icon name="alert" size={24} /> {listError}</p>{/if}
    {#if !list.length && !listError}
      <p class="small muted">No config files yet. Start the server once so it writes them.</p>
    {/if}
    {#each [{ title: 'Server', items: curated }, { title: 'Other files', items: generic }, { title: 'Plugins', items: plugins }] as group}
      {#if group.items.length}
        <h3 class="label">{group.title}</h3>
        <ul>
          {#each group.items as f (f.path)}
            <li>
              <button class:on={current === f.path} onclick={() => pick(f.path)} title={f.path}>
                <Icon name={f.plugin ? 'plugin' : 'file-text'} />
                <span class="nm">{f.title}</span>
                {#if f.enhanced}<span class="tag accent">Enhanced</span>{/if}
              </button>
            </li>
          {/each}
        </ul>
      {/if}
    {/each}
  </nav>

  <div class="doc">
    {#if error}<p class="error" role="alert"><Icon name="alert" size={24} /> {error}</p>{/if}
    {#if doc}
      <form class="stack" onsubmit={save}>
        <header class="row head">
          <div class="grow">
            <h2>
              {doc.title}
              {#if doc.enhanced}<span class="tag accent">Enhanced</span>{/if}
            </h2>
            <p class="small muted"><code>{doc.path}</code>{doc.description ? ' · ' + doc.description : ''}</p>
          </div>
          {#if onraw}
            <button type="button" class="btn btn--ghost btn--sm" onclick={() => onraw!(doc!.path)}><Icon name="code" /> Edit as text</button>
          {/if}
        </header>

        <div class="tools">
          <label class="search">
            <Icon name="search" />
            <span class="visually-hidden">Filter settings</span>
            <input type="search" placeholder="Filter {allFields.length} settings by name, key or description" bind:value={query} />
          </label>
          <button type="button" class="btn btn--sm" class:btn--secondary={!onlyChanged} class:btn--primary={onlyChanged} aria-pressed={onlyChanged} disabled={!changed.length && !onlyChanged} onclick={() => (onlyChanged = !onlyChanged)}>
            <Icon name="filter" /> Changed{changed.length ? ` (${changed.length})` : ''}
          </button>
        </div>

        {#if running && canWrite}
          <p class="small muted note"><Icon name="info" /> Most settings apply on the next restart. Some servers rewrite their config when they stop.</p>
        {/if}

        {#each doc.sections as sec}
          {@const fields = shown(sec)}
          {#if fields.length}
            <fieldset class="card sec">
              <legend>{sec.title}</legend>
              <div class="fields">
                {#if sec.preview && !filtering}{@render preview(sec.preview)}{/if}
                {#each fields as f (f.key)}{@render control(f)}{/each}
              </div>
            </fieldset>
          {/if}
        {/each}

        {#if doc.other.length}
          {@const total = doc.other.reduce((n, s) => n + s.fields.length, 0)}
          {@const hits = doc.other.reduce((n, s) => n + shown(s).length, 0)}
          {#if hits || !filtering}
            <details class="card other" open={otherOpen || filtering} ontoggle={(e) => !filtering && (otherOpen = e.currentTarget.open)}>
              <summary>{doc.curated ? 'Other settings' : 'All settings'} <span class="small muted">({filtering ? `${hits} of ${total}` : total})</span></summary>
              {#each doc.other as sec}
                {@const fields = shown(sec)}
                {#if fields.length}
                  <fieldset class:single={doc.other.length === 1}>
                    {#if doc.other.length > 1}<legend>{sec.title}</legend>{/if}
                    <div class="fields">
                      {#each fields as f (f.key)}{@render control(f)}{/each}
                    </div>
                  </fieldset>
                {/if}
              {/each}
            </details>
          {/if}
        {/if}

        {#if filtering && !allFields.some(visible)}
          <p class="empty">
            <Icon name="search" size={36} />
            {onlyChanged && !query.trim() ? 'Nothing changed yet.' : `No settings match “${query.trim()}”.`}
            <button type="button" class="btn btn--ghost btn--sm" onclick={() => ((query = ''), (onlyChanged = false))}>Show all</button>
          </p>
        {/if}

        {#if !doc.sections.length && !doc.other.length}
          <p class="empty">This file has no simple settings to show as a form. Use “Edit as text”.</p>
        {/if}

        {#if canWrite && (changed.length || saved)}
          <div class="savebar" class:done={!changed.length} role="region" aria-label="Unsaved changes">
            {#if changed.length}
              <span class="dot" aria-hidden="true"></span>
              <span class="what">
                <strong>{changed.length} {changed.length === 1 ? 'change' : 'changes'}</strong>
                <span class="small muted keys">{changed.map((k) => byKey.get(k)?.label ?? k).join(', ')}</span>
                {#if invalid.length}<span class="small bad">Fix {invalid.length === 1 ? 'one value' : `${invalid.length} values`} before saving.</span>{/if}
              </span>
              <button type="button" class="btn btn--ghost btn--sm" onclick={reset}><Icon name="undo" /> Reset</button>
              <button class="btn btn--primary btn--sm" disabled={busy || !!invalid.length} title="Save (Ctrl+S)"><Icon name="save" /> {busy ? 'Saving…' : 'Save'}</button>
            {:else}
              <Status state="running" label="Saved" />
            {/if}
          </div>
        {/if}
      </form>
    {:else if current && !error}
      <p class="muted small">Loading…</p>
    {/if}
  </div>
</div>

<style>
  .cfg {
    display: grid;
    grid-template-columns: 260px minmax(0, 1fr);
    gap: var(--crt-space-4);
    align-items: start;
  }
  @media (max-width: 760px) {
    .cfg {
      grid-template-columns: minmax(0, 1fr);
    }
  }
  .list {
    padding: var(--crt-space-3);
    gap: var(--crt-space-1);
    /* the card is a grid; without a 0 minimum its column grows to the longest
       name plus tag and the selected item sticks out of the card */
    grid-template-columns: minmax(0, 1fr);
  }
  .list li {
    min-width: 0;
  }
  .list h3 {
    margin: var(--crt-space-2) 0 0;
    color: var(--crt-text-3);
  }
  .list ul {
    margin: 0;
    padding: 0;
    list-style: none;
    display: grid;
    gap: 2px;
  }
  .list button {
    box-sizing: border-box; /* width 100% plus padding and border stuck out of the card */
    display: flex;
    align-items: center;
    gap: 8px;
    width: 100%;
    padding: 6px 8px;
    font: inherit;
    font-size: var(--crt-type-small-size);
    color: var(--crt-text-2);
    text-align: left;
    background: none;
    border: 2px solid transparent;
    border-radius: var(--crt-radius-sm);
    cursor: pointer;
  }
  .list button:hover {
    color: var(--crt-text);
    background: var(--crt-surface-2);
  }
  .list button.on {
    color: var(--crt-text);
    background: var(--crt-surface-2);
    border-color: var(--crt-border-strong);
  }
  .nm {
    flex: 1;
    min-width: 0;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }
  .tag {
    display: inline-flex;
    align-items: center;
    gap: 4px;
    padding: 0 6px;
    font-size: var(--crt-type-label-size);
    font-weight: 500;
    line-height: 18px;
    color: var(--crt-text-2);
    border: 2px solid var(--crt-border);
    border-radius: var(--crt-radius-sm);
    vertical-align: middle;
    white-space: nowrap;
  }
  .tag.accent {
    color: var(--crt-accent);
    border-color: var(--crt-accent);
  }
  .doc {
    container-type: inline-size;
    min-width: 0;
  }
  .head h2 {
    margin: 0;
    display: flex;
    align-items: center;
    gap: var(--crt-space-2);
  }
  .head p {
    margin: 4px 0 0;
  }
  .head code {
    overflow-wrap: anywhere;
  }
  .grow {
    flex: 1;
    min-width: 0;
  }
  .note {
    margin: 0;
  }

  /* search and filter */
  .tools {
    display: flex;
    gap: var(--crt-space-2);
    align-items: center;
  }
  .search {
    flex: 1;
    min-width: 0;
    display: flex;
    align-items: center;
    gap: 8px;
    padding-left: 10px;
    color: var(--crt-text-3);
    background: var(--crt-surface-1);
    border: 2px solid var(--crt-border-strong);
    border-radius: var(--crt-radius-md);
  }
  .search:focus-within {
    border-color: var(--crt-accent);
  }
  .search input {
    min-height: 40px;
    padding: 6px 10px 6px 0;
    border: 0;
    background: none;
  }
  .search input:focus {
    outline: 0;
  }
  .tools .btn {
    min-height: 44px;
    flex: none;
  }

  /* sections: a card per section, fields in two columns when there is room */
  fieldset {
    margin: 0;
    min-width: 0;
  }
  fieldset.card {
    padding-top: var(--crt-space-4);
  }
  legend {
    padding: 0 6px;
    font-weight: 600;
  }
  .fields {
    display: grid;
    grid-template-columns: minmax(0, 1fr);
    gap: var(--crt-space-4) var(--crt-space-5);
    align-items: start;
  }
  @container (min-width: 620px) {
    .fields {
      grid-template-columns: repeat(2, minmax(0, 1fr));
    }
    .wide {
      grid-column: 1 / -1;
    }
  }
  .pv {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: var(--crt-space-4) var(--crt-space-5);
    padding-bottom: var(--crt-space-4);
    border-bottom: 2px dashed var(--crt-border);
  }
  .pv > :global(.motd) {
    flex: 1 1 360px;
  }
  .pv > :global(.srvicon) {
    flex: 0 1 360px;
  }
  .pv > :global(figure) {
    flex: 1;
  }
  .other {
    gap: var(--crt-space-4);
  }
  .other summary {
    font-weight: 600;
    cursor: pointer;
  }
  .other fieldset {
    padding: var(--crt-space-3) 0 0;
    border: 0;
    border-top: 2px solid var(--crt-border);
    display: grid;
    gap: var(--crt-space-3);
  }
  .other fieldset.single {
    border-top: 0;
    padding-top: 0;
  }
  .other legend {
    font-family: var(--crt-font-mono);
    font-size: var(--crt-type-code-size);
    font-weight: 500;
    color: var(--crt-text-2);
  }

  /* one field */
  .fld {
    position: relative;
    display: grid;
    gap: 6px;
    min-width: 0;
    padding-left: 12px;
    border-left: 2px solid var(--crt-border);
  }
  .fld.changed {
    border-left: 4px solid var(--crt-secondary);
    padding-left: 10px;
  }
  .fhead {
    display: flex;
    align-items: center;
    flex-wrap: wrap;
    gap: 4px var(--crt-space-2);
    min-height: 24px;
  }
  .lbl {
    font-weight: 600;
    font-size: var(--crt-type-small-size);
    line-height: var(--crt-type-small-line);
    color: var(--crt-text);
  }
  .undo {
    display: inline-flex;
    align-items: center;
    gap: 4px;
    padding: 0 6px;
    font: inherit;
    font-size: var(--crt-type-label-size);
    line-height: 18px;
    color: var(--crt-secondary);
    background: none;
    border: 2px solid var(--crt-secondary);
    border-radius: var(--crt-radius-sm);
    cursor: pointer;
  }
  .undo:hover {
    color: var(--crt-on-secondary);
    background: var(--crt-secondary);
  }
  .dot {
    display: inline-block;
    width: 6px;
    height: 6px;
    background: currentColor;
  }
  .fld input[type='text'],
  .fld input[type='password'],
  .fld select,
  .fld textarea {
    width: 100%;
    min-height: 40px;
    padding: 6px 10px;
    font: inherit;
    color: var(--crt-text);
    background: var(--crt-surface-1);
    border: 2px solid var(--crt-border-strong);
    border-radius: var(--crt-radius-md);
  }
  .fld input.mono {
    font-family: var(--crt-font-mono);
    font-size: var(--crt-type-code-size);
    letter-spacing: 0;
  }
  .fld textarea {
    font-family: 'Monocraft', var(--crt-font-mono);
    font-variant-ligatures: none;
    font-size: var(--crt-type-code-size);
    resize: vertical;
  }
  .fld input:focus,
  .fld select:focus,
  .fld textarea:focus {
    outline: 0;
    border-color: var(--crt-focus);
  }
  .fld :disabled {
    opacity: 0.7;
    cursor: not-allowed;
  }
  .inline {
    display: flex;
    gap: var(--crt-space-2);
    align-items: center;
  }
  .inline input {
    flex: 1;
    min-width: 0;
  }
  .inline .btn {
    flex: none;
  }
  .warn {
    color: var(--crt-status-starting);
  }

  /* booleans: tiles in the grid, switch first */
  .tile {
    display: flex;
    align-items: flex-start;
    gap: var(--crt-space-2);
    padding: 10px 12px;
    background: var(--crt-surface-2);
    border: 2px solid var(--crt-border);
    border-radius: var(--crt-radius-md);
  }
  .tile.on {
    border-color: var(--crt-border-strong);
  }
  .tile.changed {
    border: 2px solid var(--crt-secondary);
    box-shadow: 4px 4px 0 0 color-mix(in srgb, var(--crt-secondary) 35%, transparent);
    padding-left: 12px;
  }
  .tile .toggle {
    flex: 1;
    min-width: 0;
    align-items: flex-start;
  }
  .tile .toggle input {
    margin-top: 1px;
  }
  .tl {
    display: grid;
    gap: 2px;
    min-width: 0;
  }
  .tmeta {
    display: flex;
    gap: 4px;
    align-items: center;
    flex: none;
  }

  /* MOTD code buttons */
  .codes {
    display: flex;
    flex-wrap: wrap;
    gap: 4px;
  }
  .codes button {
    width: 24px;
    height: 24px;
    padding: 0;
    font: inherit;
    font-family: 'Monocraft', var(--crt-font-mono);
    font-size: 12px;
    line-height: 20px;
    color: var(--crt-text);
    background: var(--crt-surface-2);
    border: 2px solid var(--crt-border-strong);
    border-radius: 0;
    cursor: pointer;
  }
  .codes button.sw {
    background: var(--sw);
  }
  .codes button:hover {
    border-color: var(--crt-text);
    transform: translate(-1px, -1px);
    box-shadow: 2px 2px 0 0 var(--crt-border-strong);
  }

  /* save bar: sticks to the bottom of the screen while there is something to save */
  .savebar {
    position: sticky;
    bottom: var(--crt-space-3);
    z-index: 5;
    display: flex;
    align-items: center;
    gap: var(--crt-space-3);
    padding: var(--crt-space-2) var(--crt-space-2) var(--crt-space-2) var(--crt-space-4);
    color: var(--crt-text);
    background: var(--crt-surface-2);
    border: 2px solid var(--crt-secondary);
    border-radius: var(--crt-radius-md);
    box-shadow: var(--crt-shadow-pop);
    animation: rise var(--crt-duration-base) steps(3, end);
  }
  .savebar.done {
    border-color: var(--crt-status-running);
  }
  .savebar > .dot {
    color: var(--crt-secondary);
    width: 8px;
    height: 8px;
    flex: none;
  }
  .what {
    flex: 1;
    min-width: 0;
    display: grid;
  }
  .keys {
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }
  .bad {
    color: var(--crt-status-error);
  }
  @keyframes rise {
    from {
      transform: translateY(8px);
    }
  }
  @media (max-width: 480px) {
    .savebar {
      flex-wrap: wrap;
      padding-left: var(--crt-space-3);
    }
    .what {
      flex-basis: calc(100% - 24px);
    }
    .savebar .btn {
      flex: 1;
    }
    .tools {
      flex-wrap: wrap;
    }
  }
</style>
