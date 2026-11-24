<script lang="ts">
  import { message } from '#lib/api.ts';
  import { untrack } from 'svelte';
  import { files, type ConfigDoc, type ConfigField, type ConfigListed } from '#lib/files.ts';
  import { ampToSection, parseCodes, sectionToAmp } from '#lib/mctext.ts';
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

  const changed = $derived(Object.keys(values).filter((k) => values[k] !== original[k]));
  const curated = $derived(list.filter((f) => f.curated));
  const generic = $derived(list.filter((f) => !f.curated && !f.plugin));
  const plugins = $derived(list.filter((f) => f.plugin));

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
  // only a different server resets the tab (see FileManager for why untrack)
  $effect(() => {
    sid;
    untrack(() => {
      current = '';
      doc = null;
      loadList();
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
    try {
      const r = await api.configDoc(path);
      setDoc(r.doc);
      canWrite = r.can_write;
    } catch (e) {
      error = message(e);
    }
  }

  async function save(e: SubmitEvent) {
    e.preventDefault();
    if (!doc || !changed.length) return;
    busy = true;
    error = '';
    const fields = new Map([...doc.sections, ...doc.other].flatMap((s) => s.fields.map((f) => [f.key, f] as const)));
    const out: Record<string, unknown> = {};
    for (const k of changed) {
      let v = values[k];
      const f = fields.get(k);
      if (f?.widget === 'motd' && typeof v === 'string') v = ampToSection(v);
      if ((f?.type === 'int' || f?.type === 'float') && typeof v === 'string') v = Number(v);
      out[k] = v;
    }
    try {
      const r = await api.configSave(doc.path, out);
      setDoc(r.doc);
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
  }

  const fieldID = (k: string) => 'cfg-' + k.replace(/[^a-zA-Z0-9_-]/g, '_');
</script>

{#snippet control(f: ConfigField)}
  {@const id = fieldID(f.key)}
  {@const locked = !canWrite || f.managed}
  <div class="fld" class:changed={values[f.key] !== original[f.key]}>
    {#if f.type === 'bool'}
      <label class="toggle" for={id}>
        <input {id} type="checkbox" role="switch" checked={values[f.key] === true} disabled={locked} onchange={(e) => (values[f.key] = e.currentTarget.checked)} />
        <span class="lbl">{f.label}</span>
        {#if f.managed}<span class="tag"><Icon name="lock" size={12} /> Managed</span>{/if}
      </label>
    {:else}
      <label class="lbl" for={id}>
        {f.label}
        {#if f.managed}<span class="tag"><Icon name="lock" size={12} /> Managed</span>{/if}
      </label>
      {#if f.type === 'enum'}
        <select {id} bind:value={values[f.key]} disabled={locked}>
          {#each f.options ?? [] as o}<option value={o.value}>{o.label}</option>{/each}
        </select>
      {:else if f.type === 'int' || f.type === 'float'}
        <div class="num">
          {#if f.widget === 'slider' && f.min !== undefined && f.max !== undefined}
            <input type="range" min={f.min} max={f.max} step={f.step ?? (f.type === 'int' ? 1 : 0.1)} bind:value={values[f.key]} disabled={locked} aria-label={f.label} style:--p={((Number(values[f.key]) - f.min) / (f.max - f.min)) * 100 + '%'} />
          {/if}
          <input {id} type="number" min={f.min} max={f.max} step={f.step ?? (f.type === 'int' ? 1 : 'any')} bind:value={values[f.key]} disabled={locked} />
        </div>
      {:else if f.widget === 'motd'}
        <textarea {id} rows="2" maxlength="512" spellcheck="false" disabled={locked} bind:value={values[f.key]}></textarea>
        <div class="motd" aria-label="Preview">
          <span class="motd-icon" aria-hidden="true"></span>
          <div>
            <strong class="motd-name">Minecraft Server</strong>
            {#each String(ampToSection(String(values[f.key] ?? ''))).split('\n').slice(0, 2) as line}
              <div class="motd-line">
                {#each parseCodes(line) as seg}
                  <span
                    style:color={seg.color}
                    class:b={seg.bold}
                    class:i={seg.italic}
                    class:u={seg.underline}
                    class:s={seg.strike}>{seg.obfuscated ? seg.text.replace(/\S/g, '▒') : seg.text}</span
                  >
                {/each}
              </div>
            {/each}
          </div>
        </div>
      {:else if f.widget === 'secret'}
        <div class="secret">
          <input {id} type={reveal[f.key] ? 'text' : 'password'} autocomplete="off" spellcheck="false" bind:value={values[f.key]} disabled={locked} />
          <button type="button" class="btn btn--ghost btn--sm" onclick={() => (reveal[f.key] = !reveal[f.key])} aria-label={reveal[f.key] ? 'Hide' : 'Show'}>
            <Icon name={reveal[f.key] ? 'eye-off' : 'eye'} />
          </button>
        </div>
      {:else}
        <input {id} type="text" spellcheck="false" bind:value={values[f.key]} disabled={locked} />
      {/if}
    {/if}
    {#if f.help}<span class="hint">{f.help}</span>{/if}
  </div>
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

        {#if running && canWrite}
          <p class="small muted note"><Icon name="info" /> Most settings apply on the next restart. Some servers rewrite their config when they stop.</p>
        {/if}

        {#each doc.sections as sec}
          <fieldset class="card">
            <legend>{sec.title}</legend>
            {#each sec.fields as f (f.key)}{@render control(f)}{/each}
          </fieldset>
        {/each}

        {#if doc.other.length}
          <details class="card other" open={!doc.curated}>
            <summary>{doc.curated ? 'Other settings' : 'All settings'} <span class="small muted">({doc.other.reduce((n, s) => n + s.fields.length, 0)})</span></summary>
            {#each doc.other as sec}
              <fieldset class:single={doc.other.length === 1}>
                {#if doc.other.length > 1}<legend>{sec.title}</legend>{/if}
                {#each sec.fields as f (f.key)}{@render control(f)}{/each}
              </fieldset>
            {/each}
          </details>
        {/if}

        {#if !doc.sections.length && !doc.other.length}
          <p class="empty">This file has no simple settings to show as a form. Use “Edit as text”.</p>
        {/if}

        {#if canWrite}
          <div class="row actions">
            <button class="btn btn--primary" disabled={busy || !changed.length}><Icon name="save" /> Save {changed.length ? `(${changed.length})` : ''}</button>
            <button type="button" class="btn btn--ghost" disabled={!changed.length} onclick={reset}>Reset</button>
            {#if saved}<Status state="running" label="Saved" />{/if}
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
    grid-template-columns: 280px minmax(0, 1fr);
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
  }
  .tag.accent {
    color: var(--crt-accent);
    border-color: var(--crt-accent);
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
  .grow {
    flex: 1;
    min-width: 0;
  }
  .note {
    margin: 0;
  }
  fieldset {
    margin: 0;
    min-width: 0;
    display: grid;
    gap: var(--crt-space-4);
  }
  fieldset.card {
    padding-top: var(--crt-space-4);
  }
  legend {
    padding: 0 6px;
    font-weight: 600;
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
  .head code {
    overflow-wrap: anywhere;
  }
  .fld {
    display: grid;
    gap: 6px;
    padding-left: 10px;
    border-left: 2px solid transparent;
  }
  .fld.changed {
    border-left-color: var(--crt-secondary);
  }
  .lbl {
    display: flex;
    align-items: center;
    gap: var(--crt-space-2);
    font-weight: 500;
    font-size: var(--crt-type-small-size);
  }
  .fld input[type='text'],
  .fld input[type='password'],
  .fld input[type='number'],
  .fld select,
  .fld textarea {
    width: 100%;
    max-width: 520px;
    padding: 8px 10px;
    font: inherit;
    color: var(--crt-text);
    background: var(--crt-surface-1);
    border: 2px solid var(--crt-border);
    border-radius: var(--crt-radius-md);
  }
  .fld textarea {
    font-family: var(--crt-font-mono);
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
  .num {
    display: flex;
    gap: var(--crt-space-3);
    align-items: center;
    max-width: 520px;
  }
  .num input[type='number'] {
    width: 120px;
    flex: none;
  }
  /* slider: hard color stop on the track, the one allowed gradient */
  .num input[type='range'] {
    flex: 1;
    appearance: none;
    height: 10px;
    background: linear-gradient(to right, var(--crt-accent) var(--p), var(--crt-surface-3) var(--p));
    border: 2px solid var(--crt-border-strong);
    border-radius: 0;
  }
  .num input[type='range']::-webkit-slider-thumb {
    appearance: none;
    width: 16px;
    height: 20px;
    background: var(--crt-text);
    border: 2px solid var(--crt-bg);
    border-radius: 0;
  }
  .num input[type='range']::-moz-range-thumb {
    width: 14px;
    height: 18px;
    background: var(--crt-text);
    border: 2px solid var(--crt-bg);
    border-radius: 0;
  }
  .toggle {
    display: flex;
    align-items: center;
    gap: var(--crt-space-3);
    cursor: pointer;
  }
  .toggle input {
    appearance: none;
    flex: none;
    width: 40px;
    height: 22px;
    margin: 0;
    background: var(--crt-surface-3);
    border: 2px solid var(--crt-border-strong);
    border-radius: 0;
    position: relative;
    cursor: inherit;
  }
  .toggle input::after {
    content: '';
    position: absolute;
    top: 2px;
    left: 2px;
    width: 14px;
    height: 14px;
    background: var(--crt-text-2);
    transition: transform var(--crt-duration-fast) steps(2, end);
  }
  .toggle input:checked {
    background: var(--crt-accent);
    border-color: var(--crt-accent);
  }
  .toggle input:checked::after {
    background: var(--crt-on-accent);
    transform: translateX(18px);
  }
  .toggle input:focus-visible {
    outline: 2px solid var(--crt-focus);
    outline-offset: 2px;
  }
  .secret {
    display: flex;
    gap: var(--crt-space-2);
    max-width: 520px;
  }
  .motd {
    display: flex;
    gap: 10px;
    max-width: 520px;
    padding: 8px;
    background: #000;
    border: 2px solid var(--crt-border-strong);
    font-family: 'Monocraft', var(--crt-font-mono);
    font-variant-ligatures: none;
    font-size: 13px;
    line-height: 18px;
  }
  .motd-icon {
    flex: none;
    width: 40px;
    height: 40px;
    background: var(--crt-palette-moss);
    border: 2px solid #333;
  }
  .motd-name {
    color: #fff;
    font-weight: 400;
  }
  .motd-line {
    white-space: pre;
    overflow: hidden;
    color: #aaa;
  }
  .b {
    font-weight: 700;
  }
  .i {
    font-style: italic;
  }
  .u {
    text-decoration: underline;
  }
  .s {
    text-decoration: line-through;
  }
  .u.s {
    text-decoration: underline line-through;
  }
  .actions {
    position: sticky;
    bottom: 0;
    padding: var(--crt-space-3) 0;
    background: var(--crt-bg);
    border-top: 2px solid var(--crt-border);
  }
</style>
