<script lang="ts">
  // Code of Conduct (Minecraft Java 1.21.9+): codeofconduct/<language>.txt plus
  // enable-code-of-conduct in server.properties. Players see the text for their
  // client language, then en_us, then any language, and must accept it to join.
  import { message } from '#lib/api.ts';
  import { untrack } from 'svelte';
  import { files } from '#lib/files.ts';
  import Icon from './Icon.svelte';
  import Status from './Status.svelte';

  let { serverID }: { serverID: string } = $props();
  // serverID={server.id} is a getter over the whole server object, which the page
  // replaces on every 5 s poll; a derived compares values, so effects keyed on it
  // only re-run when the id really changes
  const sid = $derived(serverID);
  const api = $derived(files(sid));

  const known: Record<string, string> = {
    en_us: 'English (US)',
    en_gb: 'English (UK)',
    de_de: 'Deutsch',
    fr_fr: 'Français',
    es_es: 'Español',
    it_it: 'Italiano',
    nl_nl: 'Nederlands',
    pl_pl: 'Polski',
    pt_br: 'Português (Brasil)',
    pt_pt: 'Português',
    sv_se: 'Svenska',
    cs_cz: 'Čeština',
    tr_tr: 'Türkçe',
    uk_ua: 'Українська',
    ru_ru: 'Русский',
    ja_jp: '日本語',
    ko_kr: '한국어',
    zh_cn: '简体中文',
    zh_tw: '繁體中文',
  };
  const templates: { name: string; text: string }[] = [
    {
      name: 'Friendly community',
      text: `Welcome! This server is a friendly place for everyone.

1. Be kind. No harassment, hate speech or bullying.
2. No cheating, hacked clients or exploiting bugs.
3. Do not grief or steal from other players' builds.
4. Keep chat readable: no spam or advertising.
5. Listen to the staff. If something is wrong, tell us.

Breaking these rules can get you kicked or banned.
Have fun!`,
    },
    {
      name: 'Short',
      text: `Be respectful, do not cheat, do not grief.
Staff decisions are final. Have fun!`,
    },
  ];

  let supported = $state(true);
  let enabled = $state(false);
  let langs = $state<Record<string, string>>({});
  let saved = $state('');
  let canWrite = $state(false);
  let lang = $state('en_us');
  let addCode = $state('');
  let error = $state('');
  let busy = $state(false);
  let ok = $state(false);
  let loaded = $state(false);

  const order = $derived(Object.keys(langs).sort((a, b) => (a === 'en_us' ? -1 : b === 'en_us' ? 1 : a.localeCompare(b))));
  const dirty = $derived(JSON.stringify({ enabled, langs }) !== saved);
  const addOptions = $derived(Object.keys(known).filter((k) => !(k in langs)));

  async function load() {
    error = '';
    try {
      const c = await api.coc();
      supported = c.supported;
      enabled = c.enabled;
      langs = { ...c.languages };
      canWrite = c.can_write;
      saved = JSON.stringify({ enabled, langs });
      lang = order[0] ?? 'en_us';
      loaded = true;
    } catch (e) {
      error = message(e);
    }
  }
  // only a different server reloads; otherwise the 5 s server poll would discard edits
  $effect(() => {
    sid;
    untrack(load);
  });

  function add(code: string) {
    code = code.trim().toLowerCase();
    if (!/^[a-z]{2,3}_[a-z]{2,4}$/.test(code)) {
      error = `“${code}” is not a Minecraft language code like en_us.`;
      return;
    }
    error = '';
    if (!(code in langs)) langs[code] = '';
    lang = code;
    addCode = '';
  }
  function remove(code: string) {
    if (langs[code] && !confirm(`Remove the ${known[code] ?? code} text?`)) return;
    delete langs[code];
    lang = order.find((c) => c !== code) ?? 'en_us';
  }
  function useTemplate(t: string) {
    if (!(lang in langs)) langs[lang] = '';
    if (langs[lang] && !confirm('Replace the current text with the template?')) return;
    langs[lang] = t;
  }

  async function save() {
    busy = true;
    error = '';
    // empty languages are not saved
    const out = Object.fromEntries(Object.entries(langs).filter(([, t]) => t.trim() !== ''));
    try {
      const c = await api.cocSave(enabled, out);
      enabled = c.enabled;
      langs = { ...c.languages };
      saved = JSON.stringify({ enabled, langs });
      if (!(lang in langs)) lang = order[0] ?? 'en_us';
      ok = true;
      setTimeout(() => (ok = false), 2500);
    } catch (e) {
      error = message(e);
    } finally {
      busy = false;
    }
  }

  const text = $derived(langs[lang] ?? '');
</script>

{#if !loaded && !error}
  <p class="muted small">Loading…</p>
{:else if !supported}
  <div class="empty">
    <Icon name="info" size={48} duotone />
    <strong>This server version has no Code of Conduct</strong>
    <p class="small">It needs Minecraft Java 1.21.9 or newer. After updating, start the server once so <code>server.properties</code> lists <code>enable-code-of-conduct</code>.</p>
  </div>
{:else}
  <div class="coc stack">
    <div class="row head">
      <div class="grow">
        <h2>Code of Conduct</h2>
        <p class="small muted">Players must accept it before they can join. They see the text for their game language, otherwise English (US), otherwise any language you add.</p>
      </div>
      <label class="toggle">
        <input type="checkbox" role="switch" bind:checked={enabled} disabled={!canWrite} />
        <span>{enabled ? 'On' : 'Off'}</span>
      </label>
    </div>

    {#if error}<p class="error" role="alert"><Icon name="alert" size={24} /> {error}</p>{/if}

    <div class="tabs row" role="tablist" aria-label="Languages">
      {#each order as code (code)}
        <span class="tab" class:on={lang === code}>
          <button role="tab" aria-selected={lang === code} onclick={() => (lang = code)}>
            {known[code] ?? code}
            {#if !langs[code]?.trim()}<span class="small muted">(empty)</span>{/if}
          </button>
          {#if canWrite}
            <button class="x" onclick={() => remove(code)} aria-label="Remove {known[code] ?? code}"><Icon name="close" size={12} /></button>
          {/if}
        </span>
      {/each}
      {#if canWrite}
        <form class="add row" onsubmit={(e) => (e.preventDefault(), add(addCode))}>
          <input list="coc-langs" bind:value={addCode} placeholder={order.length ? 'Add language' : 'en_us'} aria-label="Language code" size="12" spellcheck="false" />
          <datalist id="coc-langs">
            {#each addOptions as k}<option value={k}>{known[k]}</option>{/each}
          </datalist>
          <button class="btn btn--ghost btn--sm" disabled={!addCode.trim()}><Icon name="plus" /> Add</button>
        </form>
      {/if}
    </div>

    {#if !order.length}
      <div class="empty">
        <p>No text yet.</p>
        {#if canWrite}<button class="btn btn--primary" onclick={() => add('en_us')}><Icon name="plus" /> Write it in English (US)</button>{/if}
      </div>
    {:else}
      <div class="split">
        <div class="stack">
          <label class="field">
            <span>Text ({known[lang] ?? lang}) <code class="small muted">codeofconduct/{lang}.txt</code></span>
            <textarea rows="14" bind:value={langs[lang]} disabled={!canWrite} maxlength="16384" spellcheck="true" lang={lang.replace('_', '-')}></textarea>
          </label>
          {#if canWrite}
            <div class="row small">
              <span class="muted">Start from a template:</span>
              {#each templates as t}
                <button class="btn btn--ghost btn--sm" onclick={() => useTemplate(t.text)}>{t.name}</button>
              {/each}
            </div>
          {/if}
        </div>

        <figure class="preview" aria-label="Preview">
          <div class="screen">
            <div class="mc-title">Code of Conduct</div>
            <div class="mc-box">{text || ' '}</div>
            <span class="mc-check"><span class="mc-cb"></span> Don't show this again</span>
            <div class="mc-buttons">
              <span class="mc-btn">Acknowledge</span>
              <span class="mc-btn">Disconnect</span>
            </div>
          </div>
          <figcaption class="small muted">Approximate in-game preview. The exact layout depends on the game version.</figcaption>
        </figure>
      </div>
    {/if}

    {#if canWrite}
      <div class="row actions">
        <button class="btn btn--primary" onclick={save} disabled={busy || !dirty}><Icon name="save" /> Save</button>
        {#if dirty}<span class="small muted">Unsaved changes</span>{/if}
        {#if ok}<Status state="running" label="Saved" />{/if}
        <span class="spacer"></span>
        <span class="small muted">Applies the next time the server starts.</span>
      </div>
    {/if}
  </div>
{/if}

<style>
  .head h2 {
    margin: 0;
  }
  .head p {
    margin: 4px 0 0;
  }
  .grow {
    flex: 1;
    min-width: 0;
  }
  .toggle {
    display: inline-flex;
    align-items: center;
    gap: var(--crt-space-2);
    font-weight: 600;
    cursor: pointer;
  }
  .toggle input {
    appearance: none;
    width: 40px;
    height: 22px;
    margin: 0;
    position: relative;
    background: var(--crt-surface-3);
    border: 2px solid var(--crt-border-strong);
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
  .tabs {
    gap: 4px;
    border-bottom: 2px solid var(--crt-border);
  }
  .tab {
    display: inline-flex;
    align-items: center;
    margin-bottom: -2px;
    border: 2px solid transparent;
    border-bottom: 0;
    border-radius: var(--crt-radius-md) var(--crt-radius-md) 0 0;
  }
  .tab.on {
    background: var(--crt-surface-1);
    border-color: var(--crt-border);
  }
  .tab button {
    padding: 6px 10px;
    font: inherit;
    font-size: var(--crt-type-small-size);
    font-weight: 600;
    color: var(--crt-text-2);
    background: none;
    border: 0;
    cursor: pointer;
  }
  .tab.on button {
    color: var(--crt-text);
  }
  .tab .x {
    padding: 6px 8px 6px 0;
  }
  .add {
    gap: 4px;
    margin-left: auto;
    padding-bottom: 4px;
    flex-wrap: nowrap;
  }
  .add input {
    width: 150px;
    min-width: 0;
    padding: 4px 8px;
    font: inherit;
    font-size: var(--crt-type-small-size);
    color: var(--crt-text);
    background: var(--crt-surface-1);
    border: 2px solid var(--crt-border);
    border-radius: var(--crt-radius-md);
  }
  .split {
    display: grid;
    grid-template-columns: minmax(0, 1fr) minmax(0, 1fr);
    gap: var(--crt-space-5);
    align-items: start;
  }
  @media (max-width: 1100px) {
    .split {
      grid-template-columns: minmax(0, 1fr);
    }
  }
  textarea {
    width: 100%;
    padding: 10px;
    font-family: var(--crt-font-mono);
    font-size: var(--crt-type-code-size);
    line-height: var(--crt-type-code-line);
    color: var(--crt-text);
    background: var(--crt-surface-1);
    border: 2px solid var(--crt-border);
    border-radius: var(--crt-radius-md);
    resize: vertical;
  }
  textarea:focus {
    outline: 0;
    border-color: var(--crt-focus);
  }

  /* in-game screen: flat dark menu, pixel font, chunky buttons */
  .preview {
    margin: 0;
    display: grid;
    gap: var(--crt-space-2);
  }
  .screen {
    display: grid;
    justify-items: center;
    gap: 12px;
    padding: 20px 16px;
    background: #1b1b1b;
    border: 2px solid #000;
    box-shadow: var(--crt-shadow-pop);
    font-family: 'Monocraft', var(--crt-font-mono);
    font-variant-ligatures: none;
    font-feature-settings: 'liga' 0, 'calt' 0;
    font-size: 13px;
    line-height: 18px;
    color: #fff;
  }
  .mc-title {
    text-shadow: 2px 2px 0 #3f3f3f;
  }
  .mc-box {
    width: 100%;
    max-height: 260px;
    min-height: 120px;
    overflow-y: auto;
    padding: 8px 10px;
    white-space: pre-wrap;
    overflow-wrap: anywhere;
    color: #e0e0e0;
    background: #000;
    border: 2px solid #a0a0a0;
  }
  .mc-check {
    display: flex;
    align-items: center;
    gap: 8px;
    justify-self: start;
    color: #e0e0e0;
  }
  .mc-cb {
    width: 14px;
    height: 14px;
    background: #000;
    border: 2px solid #a0a0a0;
  }
  .mc-buttons {
    display: grid;
    grid-template-columns: 1fr 1fr;
    gap: 8px;
    width: 100%;
  }
  .mc-btn {
    padding: 6px 0;
    text-align: center;
    color: #fff;
    background: #6f6f6f;
    border: 2px solid #000;
    box-shadow:
      inset 2px 2px 0 #a8a8a8,
      inset -2px -2px 0 #4a4a4a;
    text-shadow: 2px 2px 0 #3f3f3f;
  }
  .actions {
    padding-top: var(--crt-space-3);
    border-top: 2px solid var(--crt-border);
  }
</style>
