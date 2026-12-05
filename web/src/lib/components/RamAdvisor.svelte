<script lang="ts">
  // "How much RAM?": a few questions; for an installed server the answers start
  // from what its files show (plugins, mods, server.properties).
  import Modal from './Modal.svelte';
  import Icon from './Icon.svelte';
  import { files } from '#lib/files.ts';
  import { mb } from '#lib/servers.ts';
  import {
    contentChoices,
    detect,
    distanceChoices,
    estimate,
    playerChoices,
    type Answers,
    type Content,
    type Distance,
    type Players,
  } from '#lib/ram.ts';

  let {
    open = $bindable(false),
    serverID,
    proxy = false,
    modded = false,
    max,
    onpick,
  }: { open?: boolean; serverID?: string; proxy?: boolean; modded?: boolean; max: number; onpick: (mb: number) => void } = $props();

  let players = $state<Players>('small');
  // svelte-ignore state_referenced_locally
  let content = $state<Content>(modded ? 'modsMedium' : 'some');
  let distance = $state<Distance>('default');
  let map = $state(false);
  let notes = $state<string[]>([]);
  let scanning = $state(false);
  let scannedFor = '';

  const names = async (dir: string) => {
    try {
      return (await files(serverID!).list(dir)).entries.filter((e) => e.type === 'file').map((e) => e.name);
    } catch {
      return [];
    }
  };

  $effect(() => {
    if (!open || !serverID || scannedFor === serverID) return;
    scannedFor = serverID;
    scanning = true;
    (async () => {
      const [plugins, mods, properties] = await Promise.all([
        names('plugins'),
        names('mods'),
        files(serverID)
          .read('server.properties')
          .then((f) => f.content)
          .catch(() => ''),
      ]);
      const d = detect({ plugins, mods, properties });
      if (d.players) players = d.players;
      if (d.content) content = d.content;
      if (d.distance) distance = d.distance;
      if (d.map !== undefined) map = d.map;
      notes = d.notes;
      scanning = false;
    })();
  });

  const answers = $derived<Answers>({ players, content, distance, map, proxy });
  const est = $derived(estimate(answers));
  const capped = $derived(Math.min(est.mb, max));
</script>

<Modal bind:open title="How much RAM?" icon="memory">
  <div class="qs">
    {#if serverID}
      <p class="small muted">
        {#if scanning}Looking at the server's files…
        {:else if notes.length}Filled in from the server's files: {notes.join(' · ')}.
        {:else}The server's files did not tell much; answer below.{/if}
      </p>
    {/if}

    <fieldset>
      <legend>Players online at the same time</legend>
      <div class="chips">
        {#each playerChoices as c (c.id)}
          <label class="chip" class:on={players === c.id}><input type="radio" bind:group={players} value={c.id} />{c.label}</label>
        {/each}
      </div>
    </fieldset>

    {#if !proxy}
      <fieldset>
        <legend>Plugins or mods</legend>
        <div class="chips">
          {#each contentChoices as c (c.id)}
            <label class="chip" class:on={content === c.id}><input type="radio" bind:group={content} value={c.id} />{c.label}</label>
          {/each}
        </div>
      </fieldset>

      <fieldset>
        <legend>View distance</legend>
        <div class="chips">
          {#each distanceChoices as c (c.id)}
            <label class="chip" class:on={distance === c.id}><input type="radio" bind:group={distance} value={c.id} />{c.label}</label>
          {/each}
        </div>
      </fieldset>

      <label class="toggle">
        <input type="checkbox" role="switch" bind:checked={map} />
        <span><strong>A web map renders the world</strong><span class="hint block">Dynmap, BlueMap, squaremap, Pl3xMap</span></span>
      </label>
    {/if}

    <div class="result">
      <table class="small">
        <tbody>
          {#each est.lines as l (l.label)}
            <tr><td>{l.label}</td><td class="mono">{l.mb > 0 ? '+' : ''}{mb(l.mb)}</td></tr>
          {/each}
        </tbody>
      </table>
      <p>Suggested: <strong class="mono">{mb(est.mb)}</strong></p>
      {#if capped < est.mb}
        <p class="note small"><Icon name="alert" /> The node has only {mb(max)}; the slider stops there.</p>
      {/if}
      <p class="small muted">
        A starting point, not a guarantee: more RAM than needed does not make a server faster, and very large heaps lengthen garbage-collection pauses. Watch the memory chart on the
        Stats tab after a busy evening and adjust.
      </p>
    </div>
  </div>
  {#snippet actions()}
    <button type="button" class="btn btn--ghost" onclick={() => (open = false)}>Cancel</button>
    <button
      type="button"
      class="btn btn--primary"
      onclick={() => {
        onpick(capped);
        open = false;
      }}>Use {mb(capped)}</button
    >
  {/snippet}
</Modal>

<style>
  .qs {
    display: grid;
    gap: var(--crt-space-4);
  }
  fieldset {
    border: 0;
    margin: 0;
    padding: 0;
    display: grid;
    gap: var(--crt-space-2);
    min-width: 0;
  }
  legend {
    font-weight: 600;
    padding: 0;
    margin-bottom: var(--crt-space-2);
  }
  .chips {
    display: flex;
    flex-wrap: wrap;
    gap: 6px;
  }
  .chip {
    padding: 4px 10px;
    border: 2px solid var(--crt-border);
    border-radius: var(--crt-radius-sm);
    cursor: pointer;
    font-size: var(--crt-type-small-size);
  }
  .chip.on {
    border-color: var(--crt-accent);
    color: var(--crt-accent);
  }
  .chip input {
    position: absolute;
    opacity: 0;
    pointer-events: none;
  }
  .chip:has(input:focus-visible) {
    outline: 3px solid var(--crt-focus);
  }
  .result {
    display: grid;
    gap: var(--crt-space-2);
    padding-top: var(--crt-space-3);
    border-top: 2px solid var(--crt-border);
  }
  .result p {
    margin: 0;
  }
  table {
    border-collapse: collapse;
  }
  td {
    padding: 2px 0;
  }
  td.mono {
    text-align: right;
    font-family: var(--crt-font-mono);
  }
  .mono {
    font-family: var(--crt-font-mono);
  }
  .note {
    display: flex;
    gap: 6px;
    color: var(--crt-status-warning);
  }
</style>
