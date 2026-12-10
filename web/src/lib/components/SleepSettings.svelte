<script lang="ts">
  import { get, del, patch, message, ApiError, type Server, type WakeMode, type LimboWorld, type LimboStructure } from '#lib/api.ts';
  import { uploadFile } from '#lib/upload.ts';
  import Icon from '#lib/components/Icon.svelte';
  import StructureGuide from '#lib/components/StructureGuide.svelte';
  let guideOpen = $state(false);
  import Status from '#lib/components/Status.svelte';
  import MotdPreview from '#lib/components/MotdPreview.svelte';

  let { server, onsaved }: { server: Server; onsaved: (s: Server) => void } = $props();

  // a form copy, filled once: the page reloads the server every 5 s
  let sleep = $state(false);
  let wake = $state<WakeMode>('limbo');
  let idle = $state(30);
  let motd = $state('');
  let opLogs = $state(true);
  let mark = $state(true);
  let world = $state<LimboWorld>('void');
  let busy = $state(false);
  let saved = $state(false);
  let error = $state('');
  let loadedFor = '';
  // the uploaded structure: undefined while unknown, null when there is none
  // (declared before the effect below, which resets it at start-up)
  let structure = $state<LimboStructure | null | undefined>(undefined);
  $effect.pre(() => {
    if (loadedFor === server.id) return;
    loadedFor = server.id;
    sleep = server.sleep;
    wake = server.wake_mode;
    idle = server.idle_minutes;
    motd = server.offline_motd;
    opLogs = server.limbo_op_logs;
    mark = server.limbo_watermark;
    world = server.limbo_world ?? 'void';
    structure = undefined;
  });

  const proxyOff = $derived(server.players < 0);
  // the limbo is a vanilla server: Forge and NeoForge clients with server-side mods refuse it
  // (gameproxy.LimboUnsupported); the proxy holds those players instead
  const noLimbo = $derived(server.software === 'forge' || server.software === 'neoforge');
  const loaderName = $derived(server.software === 'forge' ? 'Forge' : 'NeoForge');
  const dirty = $derived(sleep !== server.sleep || wake !== server.wake_mode || idle !== server.idle_minutes || motd !== server.offline_motd || opLogs !== server.limbo_op_logs || mark !== server.limbo_watermark || world !== (server.limbo_world ?? 'void'));
  const defaultMotd = $derived(sleep ? `&7${server.name} is sleeping.\n&aJoin to wake it up.` : `&c${server.name} is offline.`);

  const modes: { id: WakeMode; label: string; text: string }[] = [
    {
      id: 'limbo',
      label: 'Limbo world',
      text: 'Players wait in an empty world with the start-up progress on screen and move to the server once it is up. Needs Minecraft 1.20.5 or newer; older clients and Bedrock players wait like Hold.',
    },
    { id: 'hold', label: 'Hold', text: 'The client shows "Joining world…" until the server is up. Simple, but the client gives up after about 30 seconds.' },
    { id: 'kick', label: 'Kick', text: 'Players are disconnected with "starting, join again in a moment" and rejoin by hand.' },
  ];

  const limboOn = $derived(wake === 'limbo' && !noLimbo);
  const worlds: { id: LimboWorld; label: string; text: string }[] = [
    { id: 'void', label: 'Void', text: 'An empty sky. Players float as spectators.' },
    { id: 'room', label: 'Small room', text: 'A stone-brick room with windows and lanterns. Players stand on its floor.' },
    { id: 'custom', label: 'Your structure', text: 'Upload a build of up to 48×48×48 blocks. Players stand in the middle of it.' },
  ];

  let uploading = $state(false);
  let uploadError = $state('');
  let fileInput = $state<HTMLInputElement>();
  $effect(() => {
    if (world !== 'custom' || structure !== undefined) return;
    const id = server.id;
    get<LimboStructure>(`/servers/${id}/limbo-structure`)
      .then((s) => id === server.id && (structure = s))
      .catch((err) => {
        if (id !== server.id) return;
        structure = null;
        if (!(err instanceof ApiError && err.status === 404)) uploadError = message(err);
      });
  });

  async function uploadStructure() {
    const file = fileInput?.files?.[0];
    if (!file) return;
    uploading = true;
    uploadError = '';
    try {
      structure = await uploadFile<LimboStructure>(`/api/v1/servers/${server.id}/limbo-structure`, file);
    } catch (err) {
      uploadError = message(err);
    } finally {
      uploading = false;
      if (fileInput) fileInput.value = '';
    }
  }

  async function removeStructure() {
    uploadError = '';
    try {
      await del(`/servers/${server.id}/limbo-structure`);
      structure = null;
    } catch (err) {
      uploadError = message(err);
    }
  }

  async function save(e: SubmitEvent) {
    e.preventDefault();
    busy = true;
    error = '';
    try {
      const s = await patch<Server>('/servers/' + server.id, { sleep, wake_mode: wake, idle_minutes: idle, offline_motd: motd, limbo_op_logs: opLogs, limbo_watermark: mark, limbo_world: world });
      onsaved(s);
      saved = true;
      setTimeout(() => (saved = false), 2000);
    } catch (err) {
      error = message(err);
    } finally {
      busy = false;
    }
  }
</script>

<form class="card" onsubmit={save}>
  <h2><Icon name="moon" /> Sleep</h2>
  {#if proxyOff}
    <p class="note small"><Icon name="info" /> The built-in proxy is off (<code>[proxy] enabled</code> in the panel config). Sleep needs it.</p>
  {/if}

  <label class="toggle">
    <input type="checkbox" role="switch" bind:checked={sleep} />
    <span>
      <strong>Stop when nobody plays, start when someone joins</strong>
      <span class="hint block">Saves memory and CPU for servers that are empty most of the time. With the whitelist on, only whitelisted players and operators can wake the server.</span>
    </span>
  </label>

  <fieldset disabled={!sleep}>
    <label class="field">
      <span>Stop after</span>
      <div class="row">
        <input type="number" bind:value={idle} min="1" max="1440" required class="mins" />
        <span class="muted">minutes without players</span>
      </div>
    </label>

    <div class="field" role="radiogroup" aria-label="When a player joins a sleeping server">
      <span>When a player joins</span>
      {#each modes as m (m.id)}
        <label class="mode" class:on={wake === m.id} class:off={m.id === 'limbo' && noLimbo}>
          <input type="radio" name="wake" value={m.id} bind:group={wake} disabled={m.id === 'limbo' && noLimbo && wake !== 'limbo'} />
          <span>
            <strong>{m.label}</strong>{#if m.id === 'limbo'} <span class="tag">{noLimbo ? 'Not for ' + loaderName : 'Default'}</span>{/if}
            <span class="hint block">{m.text}</span>
            {#if m.id === 'limbo' && noLimbo}
              <span class="hint block warn"
                >{loaderName} clients with mods that need {loaderName} on the server refuse the limbo, which is a vanilla server.
                Players of this server are held instead{wake === 'limbo' ? ' (this setting acts like Hold)' : ''}.</span>
            {/if}
          </span>
        </label>
      {/each}
    </div>

    <label class="toggle" class:off={wake !== 'limbo' || noLimbo}>
      <input type="checkbox" role="switch" bind:checked={opLogs} disabled={wake !== 'limbo' || noLimbo} />
      <span>
        <strong>Show ops the console while they wait</strong>
        <span class="hint block"
          >Operators (level 4 in <code>ops.json</code>) waiting in the limbo see the start-up log in chat. The limbo first checks their Minecraft account with
          Mojang, so someone using an op's name sees nothing. Only for online-mode servers.</span
        >
      </span>
    </label>
    <label class="toggle" class:off={wake !== 'limbo' || noLimbo}>
      <input type="checkbox" role="switch" bind:checked={mark} disabled={wake !== 'limbo' || noLimbo} />
      <span>
        <strong>Show "craterium.app" in the limbo</strong>
        <span class="hint block">A small line in the tab list and the waiting dialog.</span>
      </span>
    </label>

    {#if !noLimbo}
      <div class="field" class:off={!limboOn} role="radiogroup" aria-label="Where players wait in the limbo">
        <span>Where players wait</span>
        <div class="worlds">
          {#each worlds as m (m.id)}
            <label class="mode" class:on={world === m.id}>
              <input type="radio" name="limbo-world" value={m.id} bind:group={world} disabled={!limboOn} />
              <span>
                <strong>{m.label}</strong>
                <span class="hint block">{m.text}</span>
              </span>
            </label>
          {/each}
        </div>
        <span class="hint"
          >On Minecraft 1.20.5 and newer. Players stand in the room or your structure in adventure mode; if a structure cannot be shown, they wait in the void.</span
        >
      </div>

      {#if world === 'custom' && limboOn}
        <div class="field structure">
          <span>Structure</span>
          {#if structure}
            <p class="small">
              <Icon name="check" />
              {structure.size.join(' × ')} blocks, {structure.blocks.toLocaleString()} placed. Uploaded {new Date(structure.uploaded_at).toLocaleString()}.
            </p>
          {:else if structure === null}
            <p class="small warn"><Icon name="info" /> Nothing uploaded yet: players wait in the void until you upload a structure.</p>
          {/if}
          <div class="row">
            <input type="file" accept=".nbt,.schem" bind:this={fileInput} onchange={uploadStructure} disabled={uploading} aria-label="Structure file" />
            {#if structure}<button type="button" class="btn" onclick={removeStructure} disabled={uploading}>Remove</button>{/if}
          </div>
          <span class="hint"
            >A <code>.nbt</code> saved with a structure block, or a Sponge <code>.schem</code> (WorldEdit <code>//schem save</code>). Up to 48 blocks on each side and
            2 MB. Only blocks are shown: sign texts, chest contents and entities are left out, and blocks a player's version does not know become stone.</span
          >
          <button type="button" class="btn btn--ghost btn--sm guide" onclick={() => (guideOpen = true)}><Icon name="help" /> How do I make one?</button>
          {#if uploadError}<p class="error small" role="alert"><Icon name="alert" /> {uploadError}</p>{/if}
        </div>
      {/if}
    {/if}
  </fieldset>

  <label class="field">
    <span>Server list message while stopped</span>
    <textarea rows="2" maxlength="256" spellcheck="false" bind:value={motd} placeholder={defaultMotd}></textarea>
    <span class="hint">Two lines at most. Use &amp; codes for colors (&amp;a green, &amp;7 gray). Leave empty for the default.</span>
  </label>
  <MotdPreview text={motd || defaultMotd} name={server.address || server.name} />

  {#if error}<p class="error" role="alert"><Icon name="alert" size={24} /> {error}</p>{/if}
  <div class="row">
    <button class="btn btn--primary" disabled={busy || !dirty}>Save</button>
    {#if saved}<Status state="running" label="Saved" />{/if}
  </div>
</form>

<StructureGuide bind:open={guideOpen} />

<style>
  .guide {
    justify-self: start;
  }
  h2 {
    display: flex;
    align-items: center;
    gap: 8px;
    margin: 0;
  }
  form {
    display: grid;
    gap: var(--crt-space-4);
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
  .toggle.off,
  .field.off {
    opacity: 0.5;
  }
  .worlds {
    display: grid;
    gap: var(--crt-space-2);
  }
  .structure p {
    display: flex;
    align-items: center;
    gap: 6px;
    margin: 0;
  }
  .structure .warn {
    color: var(--crt-status-warning);
  }
  .structure input[type='file'] {
    min-width: 0;
    max-width: 100%;
  }
  .mins {
    width: 96px;
  }
  .mode {
    display: flex;
    gap: 10px;
    align-items: flex-start;
    padding: 10px 12px;
    border: 2px solid var(--crt-border);
    border-radius: var(--crt-radius-md);
    cursor: pointer;
  }
  .mode.off strong {
    opacity: 0.6;
  }
  .hint.warn {
    margin-top: 4px;
    color: var(--crt-status-warning);
  }
  .mode.on {
    border-color: var(--crt-accent);
  }
  .mode input {
    flex: none;
    margin: 3px 0 0;
    width: 16px;
    height: 16px;
    accent-color: var(--crt-accent);
  }
  fieldset:disabled .mode {
    cursor: default;
  }
  .tag {
    font-size: var(--crt-type-label-size);
    padding: 0 6px;
    margin-left: 4px;
    border: 2px solid var(--crt-border);
    color: var(--crt-text-2);
  }
  textarea {
    font-family: var(--crt-font-mono);
  }
</style>
