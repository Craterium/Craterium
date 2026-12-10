<script lang="ts">
  // The texts players see before a restart or stop (internal/countdown).
  import { onMount } from 'svelte';
  import { get, put, message } from '#lib/api.ts';
  import Icon from '#lib/components/Icon.svelte';
  import Status from '#lib/components/Status.svelte';

  interface View {
    restart_text: string;
    stop_text: string;
    default_restart_text: string;
    default_stop_text: string;
    max_length: number;
  }

  let v = $state<View | null>(null);
  let restart = $state('');
  let stop = $state('');
  let error = $state('');
  let busy = $state(false);
  let saved = $state(false);

  onMount(async () => {
    try {
      v = await get<View>('/settings/warnings');
      restart = v.restart_text;
      stop = v.stop_text;
    } catch (e) {
      error = message(e);
    }
  });

  // what players see five minutes before, as the panel fills in {time}
  const preview = (t: string, fallback: string) => (t.trim() || fallback).replaceAll('{time}', '5 minutes');

  async function save(e: SubmitEvent) {
    e.preventDefault();
    busy = true;
    error = '';
    try {
      v = await put<View>('/settings/warnings', { restart_text: restart, stop_text: stop });
      restart = v.restart_text;
      stop = v.stop_text;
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
  <header class="row"><Icon name="broadcast" size={36} duotone /><h2>Warnings in game</h2></header>
  <p class="small muted">
    What players see before a restart or stop with a warning, and before scheduled restarts. <code>{'{time}'}</code> becomes “5 minutes”,
    “30 seconds” and so on. Plain text only: color codes with § are not allowed. Servers from 1.13 on show it in chat and the last 10 seconds
    above the hotbar; older servers get <code>say</code>.
  </p>
  {#if v}
    <label class="field">
      <span>Before a restart</span>
      <input bind:value={restart} maxlength={v.max_length} placeholder={v.default_restart_text} spellcheck="false" autocomplete="off" />
      <span class="hint">Players see: {preview(restart, v.default_restart_text)}</span>
    </label>
    <label class="field">
      <span>Before a stop</span>
      <input bind:value={stop} maxlength={v.max_length} placeholder={v.default_stop_text} spellcheck="false" autocomplete="off" />
      <span class="hint">Players see: {preview(stop, v.default_stop_text)}</span>
    </label>
  {/if}
  {#if error}<p class="error"><Icon name="alert" size={24} /> {error}</p>{/if}
  <div class="row">
    <button class="btn btn--primary" disabled={busy || !v || (restart === v.restart_text && stop === v.stop_text)}>Save</button>
    {#if saved}<Status state="running" label="Saved" />{/if}
  </div>
</form>
