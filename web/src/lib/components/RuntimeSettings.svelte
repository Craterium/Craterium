<script lang="ts">
  import { patch, message, type Server } from '#lib/api.ts';
  import Icon from '#lib/components/Icon.svelte';
  import Status from '#lib/components/Status.svelte';

  let { server, hasDocker, cpus, onsaved }: { server: Server; hasDocker: boolean; cpus?: number; onsaved: (s: Server) => void } = $props();

  let runtime = $state<'native' | 'docker'>('native');
  let cpu = $state(0);
  let image = $state('');
  let relaxed = $state(false);
  let busy = $state(false);
  let saved = $state(false);
  let error = $state('');
  let loadedFor = '';
  $effect.pre(() => {
    if (loadedFor === server.id) return;
    loadedFor = server.id;
    runtime = server.runtime;
    cpu = server.cpu_limit;
    image = server.docker_image;
    relaxed = server.docker_relaxed;
  });

  const stopped = $derived(['stopped', 'crashed', 'install_failed'].includes(server.state));
  const dirty = $derived(runtime !== server.runtime || Number(cpu) !== server.cpu_limit || image.trim() !== server.docker_image || relaxed !== server.docker_relaxed);
  const defaultImage = $derived(`ghcr.io/craterium/java:temurin-${server.java_major || 21}`);

  async function save(e: SubmitEvent) {
    e.preventDefault();
    busy = true;
    error = '';
    try {
      const s = await patch<Server>('/servers/' + server.id, {
        runtime,
        cpu_limit: Number(cpu) || 0,
        docker_image: image.trim(),
        docker_relaxed: relaxed,
      });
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
  <h2><Icon name="container" /> Runtime</h2>
  {#if !stopped}
    <p class="note small"><Icon name="info" /> Stop the server to change how it runs.</p>
  {/if}
  <fieldset disabled={!stopped}>
    <div class="field" role="radiogroup" aria-label="Runtime">
      <label class="mode" class:on={runtime === 'native'}>
        <input type="radio" name="runtime" value="native" bind:group={runtime} />
        <span><strong>Native Java</strong><span class="hint block">Runs directly on the node with an installed Java.</span></span>
      </label>
      <label class="mode" class:on={runtime === 'docker'} class:off={!hasDocker}>
        <input type="radio" name="runtime" value="docker" bind:group={runtime} disabled={!hasDocker && server.runtime !== 'docker'} />
        <span>
          <strong>Docker</strong>
          <span class="hint block">
            {hasDocker ? 'An isolated container with its own Java, memory and CPU limits.' : 'Docker is not available on this node.'}
          </span>
        </span>
      </label>
    </div>

    {#if runtime === 'docker'}
      <label class="field">
        <span>CPU limit</span>
        <div class="row">
          <input type="number" min="0" max={cpus ?? 64} step="0.5" bind:value={cpu} class="num" />
          <span class="muted">cores{cpus ? ` of ${cpus}` : ''}, 0 = unlimited</span>
        </div>
      </label>
      <details class="adv" open={!!server.docker_image || server.docker_relaxed}>
        <summary>Advanced</summary>
        <label class="field">
          <span>Image</span>
          <input bind:value={image} placeholder={defaultImage} spellcheck="false" autocomplete="off" />
          <span class="hint">Leave empty for Craterium's image for this server's Java (it falls back to eclipse-temurin until ours is published). A custom image needs <code>java</code> on its PATH.</span>
        </label>
        <label class="toggle">
          <input type="checkbox" role="switch" bind:checked={relaxed} />
          <span>
            <strong>Relax the hardening</strong>
            <span class="hint block">Writable root filesystem and Docker's default capabilities, for plugins that write outside the server folder. The server still runs as a normal user.</span>
          </span>
        </label>
      </details>
    {/if}
  </fieldset>

  {#if error}<p class="error" role="alert"><Icon name="alert" size={24} /> {error}</p>{/if}
  <div class="row">
    <button class="btn btn--primary" disabled={busy || !dirty || !stopped}>Save</button>
    {#if saved}<Status state="running" label="Saved" />{/if}
  </div>
</form>

<style>
  form,
  fieldset {
    display: grid;
    gap: var(--crt-space-4);
  }
  fieldset {
    margin: 0;
    padding: 0;
    border: 0;
    min-width: 0;
  }
  fieldset:disabled {
    opacity: 0.55;
  }
  h2 {
    display: flex;
    align-items: center;
    gap: 8px;
    margin: 0;
  }
  .block {
    display: block;
  }
  .num {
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
  .mode + .mode {
    margin-top: 6px;
  }
  .mode.on {
    border-color: var(--crt-accent);
  }
  .mode.off {
    opacity: 0.6;
  }
  .mode input {
    flex: none;
    margin: 3px 0 0;
    width: 16px;
    height: 16px;
    accent-color: var(--crt-accent);
  }
  .adv[open] {
    display: grid;
    gap: var(--crt-space-4);
  }
  .adv summary {
    cursor: pointer;
    font-weight: 600;
    color: var(--crt-text-2);
  }
  .note {
    display: flex;
    gap: 8px;
    align-items: center;
    margin: 0;
    padding: 8px 12px;
    border: 2px solid var(--crt-status-warning);
  }
  input[placeholder] {
    font-family: var(--crt-font-mono);
  }
</style>
