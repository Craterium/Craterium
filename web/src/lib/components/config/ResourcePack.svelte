<script lang="ts">
  import { get, del, message } from '#lib/api.ts';
  import { files } from '#lib/files.ts';
  import { bytes, ago } from '#lib/format.ts';
  import Icon from '../Icon.svelte';

  // Upload a pack the panel hosts; it writes resource-pack, -sha1 and -id.
  let {
    serverID,
    canWrite,
    dirty,
    onchanged,
  }: { serverID: string; canWrite: boolean; dirty: boolean; onchanged: () => void } = $props();

  interface PackView {
    hosted: { name: string; sha1: string; size: number; flattened: boolean; uploaded_at: string } | null;
    url?: string;
    in_use: boolean;
    warning?: string;
  }

  let view = $state<PackView | null>(null);
  let busy = $state(false);
  let progress = $state(0);
  let error = $state('');
  let input = $state<HTMLInputElement>();
  let over = $state(false);

  async function load() {
    try {
      view = await get<PackView>(`/servers/${serverID}/resource-pack`);
    } catch (e) {
      error = message(e);
    }
  }
  $effect(() => {
    serverID;
    load();
  });

  async function send(file: File | undefined) {
    if (!file || busy) return;
    error = '';
    if (!/\.zip$/i.test(file.name)) {
      error = 'Choose the resource pack as a .zip file.';
      return;
    }
    if (file.size > 250 * 1024 * 1024) {
      error = 'Minecraft downloads resource packs up to 250 MB.';
      return;
    }
    busy = true;
    progress = 0;
    try {
      await files(serverID).resourcePackUpload(file, file.name, (l, t) => (progress = t ? l / t : 0));
      await load();
      onchanged();
    } catch (e) {
      error = message(e);
    } finally {
      busy = false;
      if (input) input.value = '';
    }
  }

  async function remove() {
    if (!confirm('Remove the hosted pack? Players stop getting it at the next restart.')) return;
    busy = true;
    error = '';
    try {
      await del(`/servers/${serverID}/resource-pack`);
      await load();
      onchanged();
    } catch (e) {
      error = message(e);
    } finally {
      busy = false;
    }
  }

  function drop(e: DragEvent) {
    e.preventDefault();
    over = false;
    if (canWrite && !dirty) send(e.dataTransfer?.files[0]);
  }
</script>

<div class="rp">
  {#if view?.hosted}
    <div class="hosted">
      <Icon name="package" size={36} duotone />
      <div class="grow">
        <strong>{view.hosted.name}</strong>
        <span class="small muted block">
          {bytes(view.hosted.size)} · uploaded {ago(view.hosted.uploaded_at)} ·
          {#if view.in_use}<span class="ok">in server.properties</span>{:else}not in server.properties (changed by hand){/if}
        </span>
        {#if view.hosted.flattened}
          <span class="small muted block">The zip held the pack in a folder; the panel moved its contents to the top level.</span>
        {/if}
      </div>
      {#if canWrite}
        <button type="button" class="btn btn--ghost btn--sm" onclick={remove} disabled={busy}><Icon name="trash" /> Remove</button>
      {/if}
    </div>
  {/if}

  {#if canWrite}
    <label
      class="drop"
      class:over
      class:disabled={busy || dirty}
      ondragover={(e) => (e.preventDefault(), (over = true))}
      ondragleave={() => (over = false)}
      ondrop={drop}
    >
      <input bind:this={input} type="file" accept=".zip,application/zip" disabled={busy || dirty} onchange={(e) => send(e.currentTarget.files?.[0])} />
      <Icon name="upload" size={24} />
      <span>
        {#if busy}
          Uploading… {Math.round(progress * 100)}%
        {:else if dirty}
          Save or discard your changes first
        {:else}
          <strong>{view?.hosted ? 'Replace the pack' : 'Upload a resource pack'}</strong>: drop a .zip here or click.
          <span class="small muted block">The panel hosts it and fills in the URL, SHA-1 and ID below. Up to 250 MB.</span>
        {/if}
      </span>
    </label>
  {/if}

  {#if view?.warning}<p class="small warn"><Icon name="alert" /> {view.warning}</p>{/if}
  {#if error}<p class="error" role="alert"><Icon name="alert" size={24} /> {error}</p>{/if}
  <p class="small muted">Applies at the next restart. Bedrock players (Geyser) do not get Java resource packs.</p>
</div>

<style>
  .rp {
    display: grid;
    gap: var(--crt-space-3);
  }
  .hosted {
    display: flex;
    gap: var(--crt-space-3);
    align-items: center;
    padding: var(--crt-space-3);
    border: 2px solid var(--crt-border);
    border-radius: var(--crt-radius-md);
    background: var(--crt-surface-2);
  }
  .grow {
    flex: 1;
    min-width: 0;
    overflow-wrap: anywhere;
  }
  .block {
    display: block;
  }
  .ok {
    color: var(--crt-status-running);
  }
  .drop {
    display: flex;
    gap: var(--crt-space-3);
    align-items: center;
    padding: var(--crt-space-4);
    border: 2px dashed var(--crt-border);
    border-radius: var(--crt-radius-md);
    cursor: pointer;
  }
  .drop.over {
    border-color: var(--crt-accent);
  }
  .drop.disabled {
    opacity: 0.6;
    cursor: default;
  }
  .drop input {
    position: absolute;
    width: 1px;
    height: 1px;
    opacity: 0;
  }
  .warn {
    color: var(--crt-status-starting);
    margin: 0;
  }
  p {
    margin: 0;
  }
</style>
