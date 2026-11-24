<script lang="ts">
  import { onMount } from 'svelte';
  import { get, put, post, message, type ApiTest } from '#lib/api.ts';
  import { session } from '#lib/session.svelte.ts';
  import Icon from '#lib/components/Icon.svelte';
  import Status from '#lib/components/Status.svelte';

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

  onMount(async () => {
    try {
      s = await get<Settings>('/settings');
      name = s.instance_name;
      url = s.public_url;
      apiURL = s.craterium_api_url;
    } catch (e) {
      error = message(e);
    }
  });

  async function save(section: string, body: Record<string, string>) {
    busy = true;
    error = saved = '';
    try {
      s = await put<Settings>('/settings', body);
      if (session.instance) session.instance.name = s.instance_name;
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

<div class="page-head">
  <div>
    <h1>Settings</h1>
    <p class="muted">Instance-wide options. Values from the config file win and are locked here.</p>
  </div>
</div>

{#if error}<p class="error"><Icon name="alert" size={24} /> {error}</p>{/if}

{#if s}
  <div class="stack wide">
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
  </div>
{/if}

<style>
  .wide {
    max-width: 720px;
  }
  .url-row {
    display: grid;
    grid-template-columns: minmax(0, 1fr) auto;
    gap: var(--crt-space-3);
  }
</style>
