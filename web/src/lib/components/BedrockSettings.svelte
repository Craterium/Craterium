<script lang="ts">
  // Server settings, "Bedrock players": Floodgate with the panel's key, so
  // Bedrock players coming through the panel's Geyser can join. Admins only.
  import { get, put, message, type Server } from '#lib/api.ts';
  import type { ServerBedrock } from '#lib/bedrock.ts';
  import Icon from '#lib/components/Icon.svelte';
  import Status from '#lib/components/Status.svelte';

  let { server }: { server: Server } = $props();

  let b = $state<ServerBedrock | null>(null);
  let error = $state('');
  let busy = $state(false);
  let loadedFor = '';

  async function load() {
    try {
      b = await get<ServerBedrock>(`/servers/${server.id}/bedrock`);
      error = '';
    } catch (e) {
      error = message(e);
    }
  }
  $effect(() => {
    if (loadedFor === server.id) return;
    loadedFor = server.id;
    load();
  });

  async function set(enabled: boolean) {
    busy = true;
    error = '';
    try {
      b = await put<ServerBedrock>(`/servers/${server.id}/bedrock`, { enabled });
    } catch (e) {
      error = message(e);
    } finally {
      busy = false;
    }
  }

  const running = $derived(server.state === 'running' || server.state === 'starting');
</script>

<section class="card">
  <h2><Icon name="phone" /> Bedrock players</h2>
  {#if !b}
    {#if error}<p class="error"><Icon name="alert" size={24} /> {error}</p>{:else}<Status state="starting" label="Loading" />{/if}
  {:else if !b.floodgate_plan.supported}
    <p class="note small"><Icon name="info" /> {b.floodgate_plan.reason}</p>
  {:else}
    <label class="toggle">
      <input type="checkbox" role="switch" checked={b.enabled} disabled={busy} onchange={(e) => set(e.currentTarget.checked)} />
      <span>
        <strong>Let Bedrock players join</strong>
        <span class="hint block">
          Installs {b.floodgate_plan.label} from {b.floodgate_plan.source === 'modrinth' ? 'Modrinth' : 'GeyserMC'} (checksum verified) with the panel's key.
          Without it, Bedrock players are told this server does not accept them.
        </span>
      </span>
    </label>
    {#if busy}<Status state="starting" label="Installing Floodgate" />{/if}

    {#if b.enabled}
      <dl class="facts">
        <dt>Floodgate</dt>
        <dd>
          {#if b.jar}
            <span class="mono">{b.floodgate_plan.dir}/{b.jar}</span>
            {#if b.jar_disabled}<span class="err">disabled</span>{/if}
            {#if b.latest}<span class="muted small">newest {b.latest}</span>{/if}
          {:else}<span class="err">not installed</span>{/if}
        </dd>
        <dt>Key</dt>
        <dd>{#if b.key_ok}<Status state="running" label="The panel's key" />{:else}<Status state="error" label="Missing or different" />{/if}</dd>
        <dt>Players type</dt>
        <dd>
          {#if b.address}<span class="mono">{b.address}</span>{:else}<span class="muted">Give the server a hostname (or make it the default server).</span>{/if}
        </dd>
      </dl>
      {#if b.restart_needed && running}<p class="note small"><Icon name="restart" /> Restart the server to load Floodgate and its key.</p>{/if}
      {#if b.update_available || !b.key_ok || !b.jar || b.jar_disabled}
        <div class="row">
          <button class="btn btn--secondary" disabled={busy} onclick={() => set(true)}>
            <Icon name="download" /> {b.update_available ? 'Update Floodgate' : 'Repair Floodgate'}
          </button>
        </div>
      {/if}
      {#if !b.geyser_enabled}
        <p class="note small"><Icon name="info" /> Geyser is off. Turn it on in <a href="/settings">Settings, Bedrock (Geyser)</a>.</p>
      {/if}
      {#if b.fabric_api === false}<p class="note small"><Icon name="alert" /> Fabric API is not in mods/. Floodgate needs it; install it on the Mods tab.</p>{/if}
    {:else if b.jar}
      <p class="small muted">Floodgate stays installed ({b.floodgate_plan.dir}/{b.jar}); remove it on the {b.floodgate_plan.dir === 'mods' ? 'Mods' : 'Plugins'} tab if you like.</p>
    {/if}
    {#if b.floodgate_plan.note}<p class="small muted">{b.floodgate_plan.note}</p>{/if}
    {#if b.error}<p class="small muted"><Icon name="info" /> {b.error}</p>{/if}
  {/if}
  {#if b && error}<p class="error"><Icon name="alert" size={24} /> {error}</p>{/if}
</section>

<style>
  .facts {
    display: grid;
    grid-template-columns: max-content minmax(0, 1fr);
    gap: 6px var(--crt-space-4);
    margin: 0;
  }
  .facts dt {
    color: var(--crt-text-3);
  }
  .facts dd {
    margin: 0;
    display: flex;
    gap: 8px;
    flex-wrap: wrap;
    align-items: center;
    min-width: 0;
    overflow-wrap: anywhere;
  }
  .mono {
    font-family: var(--crt-font-mono);
    font-size: var(--crt-type-code-size);
  }
  .err {
    color: var(--crt-status-error);
  }
</style>
