<script lang="ts">
  // "After a crash": restart the server after a crash, a few times at most
  // (internal/crashwatch). The settings right covers it.
  import { patch, message, type Server } from '#lib/api.ts';
  import { crashSettingsError, maxRestarts, maxWindowMinutes } from '#lib/crash.ts';
  import Icon from '#lib/components/Icon.svelte';
  import Status from '#lib/components/Status.svelte';

  let { server, onsaved }: { server: Server; onsaved: (s: Server) => void } = $props();

  // a form copy, filled once: the page reloads the server every 5 s
  let on = $state(true);
  let max = $state(3);
  let windowMin = $state(10);
  let busy = $state(false);
  let saved = $state(false);
  let error = $state('');
  let loadedFor = '';
  $effect.pre(() => {
    if (loadedFor === server.id) return;
    loadedFor = server.id;
    on = server.crash_restart;
    max = server.crash_max;
    windowMin = server.crash_window_minutes;
  });

  const invalid = $derived(on ? crashSettingsError(Number(max), Number(windowMin)) : '');
  const dirty = $derived(on !== server.crash_restart || Number(max) !== server.crash_max || Number(windowMin) !== server.crash_window_minutes);

  async function save(e: SubmitEvent) {
    e.preventDefault();
    if (invalid) return;
    busy = true;
    error = '';
    try {
      onsaved(await patch<Server>('/servers/' + server.id, { crash_restart: on, crash_max: Number(max), crash_window_minutes: Number(windowMin) }));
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
  <h2><Icon name="restart" /> After a crash</h2>
  <label class="toggle">
    <input type="checkbox" role="switch" bind:checked={on} />
    <span>
      <strong>Start the server again after a crash</strong>
      <span class="hint block">
        Waits 10 s before the first try, then 30 s, 1 min, 2 min and 5 min. Never after a stop from the panel, /stop in game, a schedule, sleep, a backup or
        a restore. Starting the server by hand resets the count.
      </span>
    </span>
  </label>
  <fieldset disabled={!on}>
    <div class="field">
      <span>Limit</span>
      <div class="limit">
        <span>At most</span>
        <input type="number" min="1" max={maxRestarts} step="1" bind:value={max} aria-label="Restarts" />
        <span>restarts within</span>
        <input type="number" min="1" max={maxWindowMinutes} step="1" bind:value={windowMin} aria-label="Minutes" />
        <span>minutes</span>
      </div>
      <span class="hint">When it crashes more often, it stays down and you get a notification. A cause that comes back on every start (a wrong Java version, a missing mod) is not retried.</span>
    </div>
  </fieldset>
  {#if invalid}<p class="error small" role="alert"><Icon name="alert" /> {invalid}</p>{/if}
  {#if error}<p class="error" role="alert"><Icon name="alert" size={24} /> {error}</p>{/if}
  <div class="row">
    <button class="btn btn--primary" disabled={busy || !dirty || !!invalid}>Save</button>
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
  fieldset {
    border: 0;
    padding: 0;
    margin: 0;
    min-width: 0;
  }
  fieldset:disabled {
    opacity: 0.6;
  }
  .limit {
    display: flex;
    align-items: center;
    gap: var(--crt-space-2);
    flex-wrap: wrap;
  }
  .limit input {
    width: 5.5em;
    font-family: var(--crt-font-mono);
  }
  .block {
    display: block;
  }
</style>
