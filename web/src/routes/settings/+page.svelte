<script lang="ts">
  import { onMount } from 'svelte';
  import { get, put, post, message, type ApiTest, type BackupSettings } from '#lib/api.ts';
  import { session } from '#lib/session.svelte.ts';
  import Icon from '#lib/components/Icon.svelte';
  import Status from '#lib/components/Status.svelte';
  import UpdatesCard from '#lib/components/UpdatesCard.svelte';
  import GeyserCard from '#lib/components/GeyserCard.svelte';
  import NotificationsCard from '#lib/components/NotificationsCard.svelte';
  import PhpMyAdminCard from '#lib/components/PhpMyAdminCard.svelte';
  import OrphansCard from '#lib/components/OrphansCard.svelte';
  import SecretFilesCard from '#lib/components/SecretFilesCard.svelte';
  import WarnSettingsCard from '#lib/components/WarnSettingsCard.svelte';
  import SsoSettings from '#lib/components/settings/SsoSettings.svelte';
  import { SETTINGS_SECTIONS, searchSections, sectionFromHash } from '#lib/settingsSections.ts';

  // one section at a time, picked from the list or by search; the hash keeps
  // it across reloads and makes links like /settings#backups work
  let section = $state(sectionFromHash(typeof location === 'undefined' ? '' : location.hash));
  let query = $state('');
  let searchEl = $state<HTMLInputElement | null>(null);
  const found = $derived(searchSections(query));
  const current = $derived(SETTINGS_SECTIONS.find((x) => x.id === section)!);

  function pick(id: string) {
    section = id;
    history.replaceState(history.state, '', '#' + id);
  }
  // while searching, the best match is shown
  $effect(() => {
    if (!query.trim()) return;
    const first = found.find((x) => !x.href);
    if (first && !found.some((x) => x.id === section)) pick(first.id);
  });
  function onhash() {
    section = sectionFromHash(location.hash);
  }
  function onkey(e: KeyboardEvent) {
    const t = e.target as HTMLElement;
    if (e.key === '/' && !(t instanceof HTMLInputElement || t instanceof HTMLTextAreaElement || t.isContentEditable)) {
      e.preventDefault();
      searchEl?.focus();
    }
  }

  interface Settings {
    instance_name: string;
    public_url: string;
    craterium_api_url: string;
    default_craterium_api: string;
    locked: Record<string, boolean>;
  }

  let s = $state<Settings | null>(null);
  let name = $state('');
  let url = $state('');
  let apiURL = $state('');
  let error = $state('');
  let saved = $state('');
  let busy = $state(false);
  let test = $state<ApiTest | null>(null);
  let testing = $state(false);

  // backups, schedules and S3
  let b = $state<BackupSettings | null>(null);
  let maxPer = $state(0);
  let tz = $state('');
  let s3 = $state({ enabled: false, endpoint: '', region: '', bucket: '', prefix: '', access_key: '', secret_key: '', path_style: true, keep_local: true });
  let s3Test = $state<{ ok: boolean; error?: string; latency_ms?: number } | null>(null);
  let s3Testing = $state(false);

  function fillBackups(v: BackupSettings) {
    b = v;
    maxPer = v.max_per_server;
    tz = v.timezone;
    s3 = { ...v.s3, secret_key: '' };
  }

  onMount(async () => {
    try {
      s = await get<Settings>('/settings');
      name = s.instance_name;
      url = s.public_url;
      apiURL = s.craterium_api_url;
      fillBackups(await get<BackupSettings>('/settings/backups'));
    } catch (e) {
      error = message(e);
    }
  });

  async function saveBackups(e: SubmitEvent) {
    e.preventDefault();
    busy = true;
    error = saved = '';
    try {
      fillBackups(await put<BackupSettings>('/settings/backups', { max_per_server: maxPer, timezone: tz, s3 }));
      saved = 'backups';
      setTimeout(() => saved === 'backups' && (saved = ''), 2000);
    } catch (err) {
      error = message(err);
    } finally {
      busy = false;
    }
  }

  async function testS3() {
    s3Testing = true;
    s3Test = null;
    try {
      s3Test = await post('/settings/backups/s3/test', s3);
    } catch (err) {
      s3Test = { ok: false, error: message(err) };
    } finally {
      s3Testing = false;
    }
  }

  async function save(section: string, body: Record<string, string>) {
    busy = true;
    error = saved = '';
    try {
      s = await put<Settings>('/settings', body);
      if (session.instance) {
        session.instance.name = s.instance_name;
        session.instance.public_url = s.public_url;
      }
      saved = section;
      setTimeout(() => saved === section && (saved = ''), 2000);
    } catch (e) {
      error = message(e);
    } finally {
      busy = false;
    }
  }

  async function testAPI() {
    testing = true;
    test = null;
    try {
      test = await post<ApiTest>('/settings/craterium-api/test', { url: apiURL });
    } catch (e) {
      test = { ok: false, error: message(e) };
    } finally {
      testing = false;
    }
  }
</script>

<svelte:window onhashchange={onhash} onkeydown={onkey} />

<div class="page-head">
  <div>
    <h1>Settings</h1>
    <p class="muted">Instance-wide options. Values from the config file win and are locked here.</p>
  </div>
</div>

{#if error}<p class="error"><Icon name="alert" size={24} /> {error}</p>{/if}

{#if s}
  <div class="layout">
    <nav class="side" aria-label="Settings sections">
      <label class="search">
        <Icon name="search" />
        <span class="visually-hidden">Search settings</span>
        <input type="search" bind:this={searchEl} bind:value={query} placeholder="Search settings" autocomplete="off" />
        {#if !query}<kbd>/</kbd>{/if}
      </label>
      <ul>
        {#each found as x (x.id)}
          <li>
            {#if x.href}
              <a class="item" href={x.href}>
                <Icon name={x.icon} />
                <span><strong>{x.label}</strong><span class="blurb">{x.blurb}</span></span>
                <Icon name="arrow-right" size={12} />
              </a>
            {:else}
              <button type="button" class="item" class:on={x.id === section} aria-current={x.id === section ? 'page' : undefined} onclick={() => pick(x.id)}>
                <Icon name={x.icon} />
                <span><strong>{x.label}</strong><span class="blurb">{x.blurb}</span></span>
              </button>
            {/if}
          </li>
        {:else}
          <li class="muted small none">No setting matches “{query}”.</li>
        {/each}
      </ul>
    </nav>

    <div class="content stack" aria-label={current.label}>
      {#if section === 'general'}
      <form class="card" onsubmit={(e) => (e.preventDefault(), save('general', { instance_name: name, ...(s!.locked.public_url ? {} : { public_url: url }) }))}>
        <header class="row"><Icon name="flag" size={36} duotone /><h2>General</h2></header>
        <label class="field">
          <span>Panel name</span>
          <input bind:value={name} maxlength="48" required />
        </label>
        <label class="field">
          <span>Panel URL</span>
          <input type="url" bind:value={url} disabled={s.locked.public_url} required />
          <span class="hint">
            {#if s.locked.public_url}Set in the config file (server.public_url).{:else}Passkeys are bound to this host. Changing it makes existing passkeys stop working.{/if}
          </span>
        </label>
        <div class="row">
          <button class="btn btn--primary" disabled={busy}>Save</button>
          {#if saved === 'general'}<Status state="running" label="Saved" />{/if}
        </div>
      </form>
      {:else if section === 'updates'}
        <UpdatesCard />
      {:else if section === 'software'}
      <form class="card" onsubmit={(e) => (e.preventDefault(), save('api', { craterium_api_url: apiURL }))}>
        <header class="row"><Icon name="package" size={36} duotone /><h2>Craterium API</h2></header>
        <p class="small muted">Where server software comes from. The public instance by default; point it at your own if you run one.</p>
        <label class="field">
          <span>URL</span>
          <div class="url-row">
            <input type="url" bind:value={apiURL} oninput={() => (test = null)} required />
            <button type="button" class="btn btn--secondary" onclick={testAPI} disabled={testing}>Test</button>
          </div>
        </label>
        {#if testing}
          <Status state="starting" label="Checking" />
        {:else if test?.ok}
          <p class="row small"><Status state="running" label="Connected" /><span class="muted">version {test.version} · {test.latency_ms} ms · {test.software?.length} projects</span></p>
        {:else if test}
          <p class="error"><Icon name="alert" size={24} /> {test.error}</p>
        {/if}
        <div class="row">
          <button class="btn btn--primary" disabled={busy}>Save</button>
          {#if apiURL !== s.default_craterium_api}
            <button type="button" class="btn btn--ghost" onclick={() => ((apiURL = s!.default_craterium_api), (test = null))}>Use public instance</button>
          {/if}
          {#if saved === 'api'}<Status state="running" label="Saved" />{/if}
        </div>
      </form>
      {:else if section === 'signin'}
        <SsoSettings />
      {:else if section === 'notifications'}
        <NotificationsCard />
      {:else if section === 'bedrock'}
        <GeyserCard />
      {:else if section === 'database'}
        <PhpMyAdminCard />
      {:else if section === 'backups'}
      {#if b}
        <form class="card" onsubmit={saveBackups}>
          <header class="row"><Icon name="backup" size={36} duotone /><h2>Backups and schedules</h2></header>
          <div class="grid2">
            <label class="field">
              <span>Backups per server</span>
              <input type="number" bind:value={maxPer} min="0" max="10000" />
              <span class="hint">0 = no limit. Over the limit, the oldest scheduled and safety backups are deleted; manual ones never are.</span>
            </label>
            <label class="field">
              <span>Schedule time zone</span>
              <input bind:value={tz} placeholder={b.host_timezone} spellcheck="false" />
              <span class="hint">An IANA name like Europe/Berlin. Empty uses the panel host's zone ({b.host_timezone}).</span>
            </label>
          </div>

          <h3 class="sub"><Icon name="cloud-upload" /> S3-compatible storage</h3>
          <p class="small muted">Upload every backup to AWS S3, MinIO, Garage, SeaweedFS, Backblaze B2, Cloudflare R2 or any other S3-compatible service.</p>
          <label class="toggle">
            <input type="checkbox" role="switch" bind:checked={s3.enabled} />
            <span>Upload backups to S3</span>
          </label>
          <fieldset disabled={!s3.enabled}>
            <label class="field">
              <span>Endpoint</span>
              <input type="url" bind:value={s3.endpoint} placeholder="https://s3.eu-central-1.amazonaws.com" spellcheck="false" oninput={() => (s3Test = null)} />
              <span class="hint">Empty means AWS for the region.</span>
            </label>
            <div class="grid2">
              <label class="field"><span>Bucket</span><input bind:value={s3.bucket} spellcheck="false" oninput={() => (s3Test = null)} /></label>
              <label class="field"><span>Region</span><input bind:value={s3.region} placeholder="us-east-1" spellcheck="false" /></label>
            </div>
            <div class="grid2">
              <label class="field"><span>Access key</span><input bind:value={s3.access_key} spellcheck="false" autocomplete="off" /></label>
              <label class="field">
                <span>Secret key</span>
                <input type="password" bind:value={s3.secret_key} autocomplete="new-password" placeholder={b.s3.secret_set ? 'Saved; type to replace' : ''} />
              </label>
            </div>
            <label class="field">
              <span>Path prefix</span>
              <input bind:value={s3.prefix} placeholder="craterium" spellcheck="false" />
              <span class="hint">Backups go to &lt;prefix&gt;/&lt;server id&gt;/&lt;file&gt;.</span>
            </label>
            <label class="toggle">
              <input type="checkbox" role="switch" bind:checked={s3.path_style} />
              <span>Path-style addressing <span class="hint block">Needed by most self-hosted servers (MinIO, Garage, SeaweedFS).</span></span>
            </label>
            <label class="toggle">
              <input type="checkbox" role="switch" bind:checked={s3.keep_local} />
              <span>Keep a copy on the node disk <span class="hint block">Off: the local file is removed after a successful upload; restores download it.</span></span>
            </label>
            <div class="row">
              <button type="button" class="btn btn--secondary" onclick={testS3} disabled={s3Testing}>Test connection</button>
              {#if s3Testing}
                <Status state="starting" label="Checking" />
              {:else if s3Test?.ok}
                <Status state="running" label="Write, read and delete work" /><span class="muted small">{s3Test.latency_ms} ms</span>
              {/if}
            </div>
            {#if s3Test && !s3Test.ok}<p class="error"><Icon name="alert" size={24} /> {s3Test.error}</p>{/if}
          </fieldset>
          <div class="row">
            <button class="btn btn--primary" disabled={busy}>Save</button>
            {#if saved === 'backups'}<Status state="running" label="Saved" />{/if}
          </div>
        </form>
        <OrphansCard />
      {/if}
      {:else if section === 'warnings'}
        <WarnSettingsCard />
      {:else if section === 'files'}
        <SecretFilesCard />
      {/if}
    </div>
  </div>
{/if}

<style>
  .layout {
    display: grid;
    grid-template-columns: 260px minmax(0, 760px);
    gap: var(--crt-space-6, 32px);
    align-items: start;
  }
  .side {
    position: sticky;
    top: var(--crt-space-4);
    display: grid;
    gap: var(--crt-space-3);
  }
  .search {
    display: flex;
    align-items: center;
    gap: 8px;
    padding: 0 10px;
    background: var(--crt-surface-1);
    border: var(--crt-border-width) solid var(--crt-border);
    border-radius: var(--crt-radius-md);
  }
  .search:focus-within {
    border-color: var(--crt-focus);
  }
  .search input {
    flex: 1;
    min-width: 0;
    border: 0;
    background: transparent;
    padding: 10px 0;
    outline: none;
  }
  kbd {
    font-family: var(--crt-font-mono);
    font-size: 12px;
    padding: 0 6px;
    border: var(--crt-border-width) solid var(--crt-border);
    border-radius: var(--crt-radius-sm);
    color: var(--crt-text-3);
  }
  ul {
    list-style: none;
    margin: 0;
    padding: 0;
    display: grid;
    gap: 2px;
  }
  .item {
    display: grid;
    grid-template-columns: auto 1fr auto;
    align-items: center;
    gap: 10px;
    width: 100%;
    padding: 8px 10px;
    border: var(--crt-border-width) solid transparent;
    border-radius: var(--crt-radius-md);
    background: none;
    color: var(--crt-text);
    text-align: left;
    text-decoration: none;
    cursor: pointer;
    font: inherit;
  }
  .item:hover {
    background: var(--crt-surface-1);
  }
  .item.on {
    background: var(--crt-surface-2);
    border-color: var(--crt-border);
  }
  .item strong {
    display: block;
    font-weight: 600;
  }
  .blurb {
    display: block;
    font-size: var(--crt-type-small-size);
    line-height: var(--crt-type-small-line);
    color: var(--crt-text-3);
  }
  .none {
    padding: 8px 10px;
  }
  @media (max-width: 900px) {
    .layout {
      grid-template-columns: minmax(0, 1fr);
    }
    .side {
      position: static;
    }
    ul {
      grid-auto-flow: column;
      grid-auto-columns: max-content;
      overflow-x: auto;
      padding-bottom: 4px;
    }
    .blurb {
      display: none;
    }
  }
  .grid2 {
    display: grid;
    gap: var(--crt-space-4);
    grid-template-columns: repeat(auto-fit, minmax(200px, 1fr));
  }
  .sub {
    display: flex;
    align-items: center;
    gap: 8px;
    margin: var(--crt-space-2) 0 0;
  }
  .block {
    display: block;
  }
  fieldset {
    display: grid;
    gap: var(--crt-space-4);
    margin: 0;
    padding: 0;
    border: 0;
    min-width: 0;
  }
  fieldset:disabled {
    opacity: 0.5;
  }
  .url-row {
    display: grid;
    grid-template-columns: minmax(0, 1fr) auto;
    gap: var(--crt-space-3);
  }
</style>
