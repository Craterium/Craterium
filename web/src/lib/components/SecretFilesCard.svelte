<script lang="ts">
  import { onMount } from 'svelte';
  import { get, put, message } from '#lib/api.ts';
  import Icon from '#lib/components/Icon.svelte';
  import Status from '#lib/components/Status.svelte';

  interface View {
    patterns: string;
    builtin: string[];
  }

  let v = $state<View | null>(null);
  let patterns = $state('');
  let error = $state('');
  let busy = $state(false);
  let saved = $state(false);

  onMount(async () => {
    try {
      v = await get<View>('/settings/secret-files');
      patterns = v.patterns;
    } catch (e) {
      error = message(e);
    }
  });

  async function save(e: SubmitEvent) {
    e.preventDefault();
    busy = true;
    error = '';
    try {
      v = await put<View>('/settings/secret-files', { patterns });
      patterns = v.patterns;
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
  <header class="row"><Icon name="lock" size={36} duotone /><h2>Secret files</h2></header>
  <p class="small muted">
    Users without the <strong>Secrets</strong> right on a server do not see these files at all, read config files with passwords and tokens shown
    as ********, and cannot download folders or backups. Admins, operators and anyone who can write files have the right.
  </p>
  {#if v}
    <details>
      <summary class="small">Always hidden ({v.builtin.length})</summary>
      <p class="builtin">{#each v.builtin as b (b)}<code>{b}</code>{' '}{/each}</p>
    </details>
  {/if}
  <label class="field">
    <span>Also hide</span>
    <textarea bind:value={patterns} rows="5" spellcheck="false" placeholder={'plugins/LuckPerms/config.yml\nplugins/*/database.yml'}></textarea>
    <span class="hint">
      One pattern per line; <code>*</code> and <code>?</code> are wildcards, case does not matter, lines starting with # are notes. Without a
      <code>/</code> it matches the file name anywhere, with one the path inside the server folder. Use it for plugins that keep a password under
      a key the masking does not recognise.
    </span>
  </label>
  {#if error}<p class="error"><Icon name="alert" size={24} /> {error}</p>{/if}
  <div class="row">
    <button class="btn btn--primary" disabled={busy || !v || patterns === v.patterns}>Save</button>
    {#if saved}<Status state="running" label="Saved" />{/if}
  </div>
</form>

<style>
  textarea {
    font-family: var(--crt-font-mono);
    font-size: var(--crt-type-code-size);
  }
  .builtin {
    display: flex;
    flex-wrap: wrap;
    gap: 6px;
    margin: var(--crt-space-2) 0 0;
  }
  summary {
    cursor: pointer;
  }
</style>
