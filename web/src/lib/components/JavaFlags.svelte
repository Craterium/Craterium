<script lang="ts">
  // JVM flag presets and extra flags (admins). Applies at the next start.
  import { patch, message, type Server } from '#lib/api.ts';
  import Icon from '#lib/components/Icon.svelte';
  import Status from '#lib/components/Status.svelte';

  let { server, onsaved }: { server: Server; onsaved: (s: Server) => void } = $props();

  let preset = $state<Server['java_preset']>('');
  let extra = $state('');
  let busy = $state(false);
  let saved = $state(false);
  let error = $state('');
  let loadedFor = '';
  $effect.pre(() => {
    if (loadedFor === server.id) return;
    loadedFor = server.id;
    preset = server.java_preset;
    extra = server.java_extra;
  });

  const proxy = $derived(server.kind === 'proxy');
  const java = $derived(server.java_major || 0);
  const presets = $derived(
    [
      { id: '' as const, label: 'Default', text: 'Only the heap size. Java picks its own garbage collector settings.', ok: true },
      {
        id: 'aikar' as const,
        label: "Aikar's flags",
        text: 'G1 tuned for Minecraft: fewer and shorter lag spikes from garbage collection. The usual choice for Paper and modded servers. The full heap is reserved at start.',
        ok: !proxy,
      },
      {
        id: 'zgc' as const,
        label: 'ZGC',
        text: 'Generational ZGC: pauses under a millisecond, uses a little more CPU and memory. Worth trying for heaps of 12 GB and more.',
        ok: !java || java >= 21,
        why: 'Needs Java 21 or newer.',
      },
      { id: 'velocity' as const, label: "Velocity's flags", text: "The flags Velocity's documentation recommends for proxies.", ok: proxy },
    ].filter((p) => p.ok || p.id === preset || p.why),
  );
  const dirty = $derived(preset !== server.java_preset || extra.trim().split(/\s+/).join(' ') !== server.java_extra);

  async function save(e: SubmitEvent) {
    e.preventDefault();
    busy = true;
    error = '';
    try {
      onsaved(await patch<Server>('/servers/' + server.id, { java_preset: preset, java_extra: extra.trim() }));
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
  <h2><Icon name="sliders" /> Java flags</h2>
  <div class="field" role="radiogroup" aria-label="Flag preset">
    {#each presets as p (p.id)}
      <label class="mode" class:on={preset === p.id} class:off={!p.ok}>
        <input type="radio" name="preset" value={p.id} bind:group={preset} disabled={!p.ok} />
        <span>
          <strong>{p.label}</strong>
          <span class="hint block">{p.ok ? p.text : p.why}</span>
        </span>
      </label>
    {/each}
  </div>
  <details class="adv" open={!!server.java_extra}>
    <summary>Extra flags</summary>
    <label class="field">
      <span>Added after the preset</span>
      <input bind:value={extra} placeholder="-XX:+UseStringDeduplication -Dfile.encoding=UTF-8" spellcheck="false" autocomplete="off" />
      <span class="hint">Space separated. Flags that load other code (<code>-javaagent</code>, <code>-XX:OnError</code>, …) and the heap size (set by Memory) are refused.</span>
    </label>
  </details>
  <p class="hint">Takes effect on the next start.</p>
  {#if error}<p class="error" role="alert"><Icon name="alert" size={24} /> {error}</p>{/if}
  <div class="row">
    <button class="btn btn--primary" disabled={busy || !dirty}>Save</button>
    {#if saved}<Status state="running" label="Saved" />{/if}
  </div>
</form>

<style>
  form {
    display: grid;
    gap: var(--crt-space-4);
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
    opacity: 0.55;
    cursor: default;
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
    gap: var(--crt-space-3);
  }
  .adv summary {
    cursor: pointer;
    font-weight: 600;
    color: var(--crt-text-2);
  }
  input {
    font-family: var(--crt-font-mono);
  }
</style>
