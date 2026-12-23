<script lang="ts">
  // Bot protection settings (admins): rate limits, the automatic switch and
  // per-server overrides. Self-contained, so it can sit in a dialog on the
  // Network page or in a section of Settings.
  import { get, put, message } from '#lib/api.ts';
  import { LIMIT_ROWS, validateConfig, type ProtectionConfig, type ProtectionView, type ServerOverride } from '#lib/protection.ts';
  import Icon from './Icon.svelte';

  let {
    servers = [],
    formId = 'protection-form',
    onsaved,
  }: {
    /** servers for the per-server overrides */
    servers?: { id: string; name: string }[];
    /** lets a dialog's footer button submit the form */
    formId?: string;
    onsaved?: (v: ProtectionView) => void;
  } = $props();

  let cfg = $state<ProtectionConfig | null>(null);
  let error = $state('');
  let busy = $state(false);
  let saved = $state(false);

  $effect(() => {
    if (cfg) return;
    get<ProtectionView>('/network/protection')
      .then((v) => (cfg = structuredClone(v.config)))
      .catch((e) => (error = message(e)));
  });

  function override(id: string): string {
    return cfg?.servers[id] ?? '';
  }
  function setOverride(id: string, v: string) {
    if (!cfg) return;
    const next = { ...cfg.servers };
    if (v) next[id] = v as ServerOverride;
    else delete next[id];
    cfg.servers = next;
  }

  export async function save(e?: SubmitEvent) {
    e?.preventDefault();
    if (!cfg) return;
    const c: ProtectionConfig = structuredClone($state.snapshot(cfg));
    for (const r of LIMIT_ROWS) {
      const l = c[r.key];
      l.burst = Number(l.burst) || 0;
      l.per_minute = Number(l.per_minute) || 0;
    }
    for (const k of ['names_per_address', 'auto_threshold', 'auto_seconds', 'quiet_minutes'] as const) c[k] = Number(c[k]) || 0;
    error = validateConfig(c);
    if (error) return;
    busy = true;
    try {
      const v = await put<ProtectionView>('/settings/proxy-protection', c);
      cfg = structuredClone(v.config);
      saved = true;
      setTimeout(() => (saved = false), 2000);
      onsaved?.(v);
    } catch (err) {
      error = message(err);
    } finally {
      busy = false;
    }
  }
</script>

{#if cfg}
  <form id={formId} class="stack" onsubmit={save}>
    <fieldset class="stack">
      <legend>Under attack mode</legend>
      <label class="toggle">
        <input type="checkbox" role="switch" bind:checked={cfg.auto} />
        <span>
          <strong>Switch on by itself</strong>
          <span class="hint block">When many logins come from players who never joined before, or over the limits below.</span>
        </span>
      </label>
      <div class="grid3">
        <label class="field">
          <span>Logins</span>
          <input type="number" min="1" max="100000" bind:value={cfg.auto_threshold} disabled={!cfg.auto} />
        </label>
        <label class="field">
          <span>Within (seconds)</span>
          <input type="number" min="5" max="300" bind:value={cfg.auto_seconds} disabled={!cfg.auto} />
        </label>
        <label class="field">
          <span>Off after quiet (minutes)</span>
          <input type="number" min="1" max="1440" bind:value={cfg.quiet_minutes} disabled={!cfg.auto} />
        </label>
      </div>
      <label class="toggle">
        <input type="checkbox" role="switch" bind:checked={cfg.allow_whitelisted} />
        <span>
          <strong>Also let in whitelisted players and operators</strong>
          <span class="hint block">Even when they never joined through the proxy before. The server's whitelist.json and ops.json are read.</span>
        </span>
      </label>
    </fieldset>

    <fieldset class="stack">
      <legend>Rate limits</legend>
      <p class="hint">Over a limit, a login is turned away with "try again in a moment", and no sleeping server is woken. 0 at once turns a limit off.</p>
      <table class="table limits">
        <thead>
          <tr><th>Limit</th><th>At once</th><th>Then per minute</th></tr>
        </thead>
        <tbody>
          {#each LIMIT_ROWS as r (r.key)}
            <tr>
              <td>
                <strong>{r.label}</strong>
                {#if r.hint}<span class="hint block">{r.hint}</span>{/if}
              </td>
              <td data-label="At once"><input type="number" min="0" aria-label="{r.label}: at once" bind:value={cfg[r.key].burst} /></td>
              <td data-label="Then per minute"><input type="number" min="0" aria-label="{r.label}: per minute" bind:value={cfg[r.key].per_minute} /></td>
            </tr>
          {/each}
        </tbody>
      </table>
      <label class="field">
        <span>New names per address in 10 minutes</span>
        <input type="number" min="0" max="1000" bind:value={cfg.names_per_address} class="short" />
        <span class="hint">More different players who never joined before from one address are refused. Known players and local or private addresses do not count. 0 turns it off.</span>
      </label>
    </fieldset>

    {#if servers.length}
      <fieldset class="stack">
        <legend>Per server</legend>
        <p class="hint">"Known players only" keeps a server closed to new players all the time. "Never" keeps it open even under attack.</p>
        <ul class="plain">
          {#each servers as s (s.id)}
            <li>
              <span class="name">{s.name}</span>
              <select aria-label="Under attack mode for {s.name}" value={override(s.id)} onchange={(e) => setOverride(s.id, e.currentTarget.value)}>
                <option value="">Follow the network</option>
                <option value="always">Known players only</option>
                <option value="never">Never</option>
              </select>
            </li>
          {/each}
        </ul>
      </fieldset>
    {/if}
  </form>
  {#if error}<p class="error" role="alert"><Icon name="alert" size={24} /> {error}</p>{/if}
  {#if saved}<p class="small muted" role="status">Saved.</p>{/if}
  {#if busy}<p class="small muted" role="status">Saving…</p>{/if}
{:else if error}
  <p class="error" role="alert"><Icon name="alert" size={24} /> {error}</p>
{:else}
  <p class="muted">Loading…</p>
{/if}

<style>
  fieldset {
    border: 0;
    padding: 0;
    margin: 0;
    min-width: 0;
  }
  legend {
    font-weight: 700;
    margin-bottom: var(--crt-space-2);
  }
  .grid3 {
    display: grid;
    grid-template-columns: repeat(3, minmax(0, 1fr));
    gap: var(--crt-space-3);
  }
  .limits input {
    width: 100%;
    min-width: 64px;
  }
  .limits td {
    vertical-align: top;
  }
  .short {
    max-width: 120px;
  }
  .plain {
    list-style: none;
    margin: 0;
    padding: 0;
    display: grid;
    gap: var(--crt-space-2);
  }
  .plain li {
    display: flex;
    align-items: center;
    gap: var(--crt-space-3);
  }
  /* selects are 100% wide by default, which would squeeze the name */
  .plain select {
    flex: 0 1 240px;
    width: auto;
    min-width: 0;
  }
  .plain .name {
    flex: 1 1 0;
    min-width: 0;
    overflow-wrap: anywhere;
    font-weight: 600;
  }
  @media (max-width: 560px) {
    .plain li {
      flex-direction: column;
      align-items: stretch;
      gap: var(--crt-space-1);
    }
    .plain select,
    .plain .name {
      flex: none;
    }
    .grid3 {
      grid-template-columns: minmax(0, 1fr);
    }
    /* each limit: its name, then the two numbers side by side */
    .limits thead {
      display: none;
    }
    .limits,
    .limits tbody {
      display: block;
    }
    .limits tr {
      display: grid;
      grid-template-columns: minmax(0, 1fr) minmax(0, 1fr);
      gap: var(--crt-space-2);
      padding: var(--crt-space-2) 0;
    }
    .limits td {
      padding: 0;
      border: 0;
    }
    .limits td:first-child {
      grid-column: 1 / -1;
    }
    .limits td[data-label]::before {
      content: attr(data-label);
      display: block;
      color: var(--crt-text-3);
      font-size: var(--crt-type-label-size);
    }
  }
</style>
