<script lang="ts">
  import { onMount } from 'svelte';
  import { get, post, patch, del, message, type Schedule, type ScheduleKind, type CronPreview } from '#lib/api.ts';
  import { has, type Right } from '#lib/access.ts';
  import { ago } from '#lib/format.ts';
  import Icon from '#lib/components/Icon.svelte';
  import Status from '#lib/components/Status.svelte';
  import Modal from '#lib/components/Modal.svelte';

  let { serverID, isProxy = false, rights = [] }: { serverID: string; isProxy?: boolean; rights?: readonly Right[] } = $props();
  const canEdit = $derived(has(rights, 'schedules'));

  let schedules = $state<Schedule[] | null>(null);
  let timezone = $state('');
  let error = $state('');
  let busy = $state(false);
  let dialogError = $state('');
  let editOpen = $state(false);
  let deleteOpen = $state(false);
  let editing = $state<Schedule | null>(null);
  let deleting = $state<Schedule | null>(null);

  interface Form {
    name: string;
    kind: ScheduleKind;
    cron: string;
    payload: string;
    warn_seconds: number;
    keep: number;
    enabled: boolean;
  }
  let form = $state<Form>(blank());
  let preview = $state<CronPreview | null>(null);

  const base = $derived(`/servers/${serverID}/schedules`);

  const presets = [
    { label: 'Daily 04:00', cron: '0 4 * * *' },
    { label: 'Every 6 h', cron: '0 */6 * * *' },
    { label: 'Hourly', cron: '0 * * * *' },
    { label: 'Every 30 min', cron: '*/30 * * * *' },
    { label: 'Mondays 04:00', cron: '0 4 * * 1' },
  ];
  const kinds: { id: ScheduleKind; label: string; icon: string }[] = [
    { id: 'backup', label: 'Backup', icon: 'backup' },
    { id: 'restart', label: 'Restart', icon: 'restart' },
    { id: 'command', label: 'Commands', icon: 'console' },
  ];
  const warnings = [
    { s: 0, label: 'No warning' },
    { s: 60, label: '1 minute' },
    { s: 300, label: '5 minutes' },
    { s: 600, label: '10 minutes' },
    { s: 900, label: '15 minutes' },
  ];

  function blank(): Form {
    return { name: '', kind: 'backup', cron: '0 4 * * *', payload: '', warn_seconds: 300, keep: 7, enabled: true };
  }

  async function load() {
    try {
      const r = await get<{ schedules: Schedule[]; timezone: string }>(base);
      schedules = r.schedules;
      timezone = r.timezone;
      error = '';
    } catch (e) {
      error = message(e);
    }
  }
  onMount(() => {
    load();
    const t = setInterval(load, 15000);
    return () => clearInterval(t);
  });

  // live preview of the next runs while the cron field changes
  let previewTimer: ReturnType<typeof setTimeout>;
  $effect(() => {
    const cron = form.cron;
    if (!editOpen) return;
    clearTimeout(previewTimer);
    previewTimer = setTimeout(async () => {
      try {
        preview = await get<CronPreview>('/schedules/preview?cron=' + encodeURIComponent(cron));
      } catch (e) {
        preview = { ok: false, error: message(e) };
      }
    }, 250);
  });

  function openNew() {
    editing = null;
    form = blank();
    dialogError = '';
    preview = null;
    editOpen = true;
  }
  function openEdit(s: Schedule) {
    editing = s;
    form = {
      name: s.name,
      kind: s.kind,
      cron: s.cron,
      payload: s.payload,
      warn_seconds: s.kind === 'restart' ? s.warn_seconds : 300,
      keep: s.kind === 'backup' ? s.keep : 7,
      enabled: s.enabled,
    };
    dialogError = '';
    preview = null;
    editOpen = true;
  }

  async function act(fn: () => Promise<void>) {
    busy = true;
    dialogError = '';
    try {
      await fn();
      await load();
    } catch (e) {
      dialogError = message(e);
    } finally {
      busy = false;
    }
  }

  async function save(e: SubmitEvent) {
    e.preventDefault();
    await act(async () => {
      if (editing) await patch(`${base}/${editing.id}`, form);
      else await post(base, form);
      editOpen = false;
    });
  }

  async function toggle(s: Schedule) {
    try {
      await patch(`${base}/${s.id}`, { enabled: !s.enabled });
      await load();
    } catch (e) {
      error = message(e);
    }
  }

  async function runNow(s: Schedule) {
    try {
      await post(`${base}/${s.id}/run`);
      setTimeout(load, 1500);
    } catch (e) {
      error = message(e);
    }
  }

  function describe(s: Schedule) {
    switch (s.kind) {
      case 'backup':
        return s.keep ? `Backup, keeps the newest ${s.keep}` : 'Backup, keeps all';
      case 'restart':
        return s.warn_seconds ? `Restart, warns ${s.warn_seconds >= 60 ? `${Math.round(s.warn_seconds / 60)} min` : `${s.warn_seconds} s`} ahead` : 'Restart';
      default: {
        const n = s.payload.split('\n').filter((l) => l.trim() && !l.trim().startsWith('#')).length;
        return n === 1 ? `Command: ${s.payload.trim().replace(/^\//, '')}` : `${n} commands`;
      }
    }
  }

  // times are shown in the schedule time zone, not the browser's
  function zone(tz: string | undefined) {
    try {
      return tz ? new Intl.DateTimeFormat(undefined, { timeZone: tz }).resolvedOptions().timeZone : undefined;
    } catch {
      return undefined; // "UTC+01:00" and the like: fall back to the browser's zone
    }
  }
  const when = (iso: string, tz = timezone) =>
    new Date(iso).toLocaleString(undefined, { weekday: 'short', month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit', timeZone: zone(tz) });
</script>

<section class="card">
  <header class="row head">
    <h2><Icon name="calendar" /> Schedules</h2>
    {#if canEdit}
      <button class="btn btn--secondary" onclick={openNew}><Icon name="plus" /> Add schedule</button>
    {/if}
  </header>
  <p class="small muted">
    Backups, restarts and console commands on a timetable, in the panel's time zone ({timezone || '…'}). Runs missed while the panel was down are made up once if they are less
    than one interval late. Restarts and commands skip a stopped server.
  </p>
  {#if error}<p class="error" role="alert"><Icon name="alert" size={24} /> {error}</p>{/if}

  {#if schedules && schedules.length === 0}
    <div class="empty">
      <Icon name="calendar" size={48} />
      <p><strong>No schedules</strong></p>
      <p class="muted small">A nightly backup that keeps the last seven is a good start.</p>
    </div>
  {:else if schedules}
    <div class="scroll">
      <table class="table">
        <thead><tr><th>What</th><th>When</th><th>Next</th><th>Last run</th><th>On</th><th></th></tr></thead>
        <tbody>
          {#each schedules as s (s.id)}
            <tr class:off={!s.enabled}>
              <td>
                <strong>{s.name || kinds.find((k) => k.id === s.kind)?.label}</strong>
                <span class="small muted block">{describe(s)}</span>
              </td>
              <td data-label="When" class="mono">{s.cron}</td>
              <td data-label="Next">{s.next_run ? when(s.next_run) : '–'}</td>
              <td data-label="Last run">
                {#if !s.last_run}
                  <span class="muted">never</span>
                {:else}
                  <Status
                    state={s.last_status === 'ok' ? 'running' : s.last_status === 'failed' ? 'error' : 'stopped'}
                    label={s.last_status === 'ok' ? 'OK' : s.last_status === 'failed' ? 'Failed' : 'Skipped'}
                  />
                  <span class="small muted block">{ago(s.last_run)}</span>
                  {#if s.last_error}<span class="small block reason">{s.last_error}</span>{/if}
                {/if}
              </td>
              <td data-label="On">
                <label class="toggle" title={s.enabled ? 'Enabled' : 'Disabled'}>
                  <input type="checkbox" role="switch" checked={s.enabled} disabled={!canEdit} onchange={() => toggle(s)} />
                  <span class="visually-hidden">Enabled</span>
                </label>
              </td>
              <td class="end">
                {#if canEdit}
                  <button class="btn btn--ghost btn--sm" onclick={() => runNow(s)} aria-label="Run now" title="Run now"><Icon name="play" /></button>
                  <button class="btn btn--ghost btn--sm" onclick={() => openEdit(s)} aria-label="Edit"><Icon name="edit" /></button>
                  <button class="btn btn--ghost btn--sm" onclick={() => ((deleting = s), (dialogError = ''), (deleteOpen = true))} aria-label="Delete">
                    <Icon name="trash" />
                  </button>
                {/if}
              </td>
            </tr>
          {/each}
        </tbody>
      </table>
    </div>
  {/if}
</section>

<Modal bind:open={editOpen} title={editing ? 'Edit schedule' : 'New schedule'} icon="calendar" wide>
  <form id="schedule-form" class="stack" onsubmit={save}>
    <div class="field" role="radiogroup" aria-label="What to run">
      <span>What</span>
      <div class="seg">
        {#each kinds as k (k.id)}
          <button type="button" class:on={form.kind === k.id} aria-pressed={form.kind === k.id} onclick={() => (form.kind = k.id)}>{k.label}</button>
        {/each}
      </div>
    </div>
    <label class="field">
      <span>Name (optional)</span>
      <input bind:value={form.name} maxlength="48" placeholder={form.kind === 'backup' ? 'Nightly backup' : form.kind === 'restart' ? 'Daily restart' : 'Announcement'} />
    </label>

    <div class="field">
      <label for="cron" class="label">When (cron: minute hour day month weekday)</label>
      <input id="cron" class="mono-in" bind:value={form.cron} spellcheck="false" autocomplete="off" required />
      <div class="presets">
        {#each presets as p (p.cron)}
          <button type="button" class="btn btn--ghost btn--sm" class:on={form.cron === p.cron} onclick={() => (form.cron = p.cron)}>{p.label}</button>
        {/each}
      </div>
      {#if preview?.ok}
        <span class="hint">Next: {preview.next?.map((t) => when(t, preview?.timezone)).join(' · ')} ({preview.timezone})</span>
      {:else if preview}
        <span class="hint bad">{preview.error}</span>
      {/if}
    </div>

    {#if form.kind === 'backup'}
      <label class="field">
        <span>Keep the newest</span>
        <div class="row">
          <input type="number" class="num" bind:value={form.keep} min="0" max="1000" />
          <span class="muted">backups of this schedule (0 = all)</span>
        </div>
      </label>
    {:else if form.kind === 'restart'}
      <label class="field">
        <span>Warn players in chat</span>
        <select bind:value={form.warn_seconds} disabled={isProxy}>
          {#each warnings as w (w.s)}<option value={w.s}>{w.label}</option>{/each}
        </select>
        <span class="hint">{isProxy ? 'Proxies have no chat to warn in.' : 'Counts down in chat before the server stops (the text is in Settings, Warnings in game). If nobody is online, it restarts at once.'}</span>
      </label>
    {:else}
      <label class="field">
        <span>Console commands, one per line</span>
        <textarea rows="4" class="mono-in" bind:value={form.payload} spellcheck="false" placeholder={'say Remember to vote!\nsave-all'} required></textarea>
        <span class="hint">Lines starting with # are left out.</span>
      </label>
    {/if}

    <label class="toggle">
      <input type="checkbox" role="switch" bind:checked={form.enabled} />
      <span>Enabled</span>
    </label>
  </form>
  {#if dialogError}<p class="error"><Icon name="alert" size={24} /> {dialogError}</p>{/if}
  {#snippet actions()}
    <button class="btn btn--ghost" onclick={() => (editOpen = false)}>Cancel</button>
    <button form="schedule-form" class="btn btn--primary" disabled={busy}>{editing ? 'Save' : 'Add schedule'}</button>
  {/snippet}
</Modal>

<Modal bind:open={deleteOpen} title="Delete this schedule?" icon="trash">
  <p>{deleting?.name || 'The schedule'} stops running. Backups it made stay.</p>
  {#if dialogError}<p class="error"><Icon name="alert" size={24} /> {dialogError}</p>{/if}
  {#snippet actions()}
    <button class="btn btn--ghost" onclick={() => (deleteOpen = false)}>Cancel</button>
    <button
      class="btn btn--danger"
      disabled={busy}
      onclick={() =>
        act(async () => {
          await del(`${base}/${deleting!.id}`);
          deleteOpen = false;
        })}
    >
      Delete
    </button>
  {/snippet}
</Modal>

<style>
  h2 {
    display: flex;
    align-items: center;
    gap: 8px;
    margin: 0;
  }
  .head {
    justify-content: space-between;
  }
  .card > p {
    margin: 0;
  }
  .scroll {
    overflow-x: auto;
  }
  .block {
    display: block;
  }
  .mono {
    font-family: var(--crt-font-mono);
    font-size: var(--crt-type-code-size);
    white-space: nowrap;
  }
  .mono-in {
    font-family: var(--crt-font-mono);
  }
  .reason {
    max-width: 240px;
    overflow-wrap: break-word;
    color: var(--crt-text-2);
  }
  tr.off td {
    color: var(--crt-text-3);
  }
  .end {
    text-align: right;
    white-space: nowrap;
  }
  .presets {
    display: flex;
    flex-wrap: wrap;
    gap: 4px;
    margin-top: 4px;
  }
  .presets .on {
    border-color: var(--crt-accent);
  }
  .num {
    width: 96px;
  }
  .bad {
    color: var(--crt-status-error);
  }
  @media (max-width: 640px) {
    .table thead {
      display: none;
    }
    .table tr {
      display: grid;
      grid-template-columns: minmax(0, 1fr) auto;
      gap: 4px var(--crt-space-3);
      padding: var(--crt-space-3) 0;
      border-bottom: 2px solid var(--crt-border);
    }
    .table td {
      display: block;
      grid-column: 1;
      padding: 0;
      border: 0;
    }
    .table td[data-label]::before {
      content: attr(data-label) ': ';
      color: var(--crt-text-3);
    }
    .table td.end {
      grid-column: 2;
      grid-row: 1;
    }
  }
</style>
