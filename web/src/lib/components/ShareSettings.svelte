<script lang="ts">
  // Sharing one of this panel's servers with another Craterium panel (admins,
  // server Settings tab). The other panel's admin pastes the code; nothing
  // reaches this panel unless someone here made a code for it.
  import { onMount } from 'svelte';
  import { get, post, patch, del, message, type Server } from '#lib/api.ts';
  import { RIGHTS, CODE_RIGHTS, normalize, rightLabel, type Right } from '#lib/access.ts';
  import { DEFAULT_SHARE_RIGHTS, SHARE_WARNINGS, CODE_HOURS, SHARE_DAYS, shareStatusLabel, type Share, type ShareList } from '#lib/sharing.ts';
  import { ago } from '#lib/format.ts';
  import Icon from './Icon.svelte';
  import Modal from './Modal.svelte';
  import CopyBlock from './CopyBlock.svelte';

  let { server }: { server: Server } = $props();

  let list = $state<ShareList | null>(null);
  let error = $state('');
  let busy = $state(false);
  let dialogError = $state('');

  let createOpen = $state(false);
  let form = $state({ label: '', rights: [...DEFAULT_SHARE_RIGHTS] as Right[], code_hours: 24, expires_days: 0 });
  let codeOpen = $state(false);
  let code = $state('');
  let codeUntil = $state('');

  let editOpen = $state(false);
  let editing = $state<Share | null>(null);
  let editRights = $state<Right[]>([]);
  let revoking = $state('');

  const native = $derived(server.runtime !== 'docker');
  const sharable = $derived(RIGHTS.filter((r) => list?.sharable.includes(r.id)));
  const plainHTTP = $derived(!!list && list.public_url.startsWith('http://'));

  async function load() {
    try {
      list = await get<ShareList>(`/servers/${server.id}/shares`);
      error = '';
    } catch (e) {
      error = message(e);
    }
  }
  onMount(() => {
    load();
    // claims and last use show up without a reload
    const t = setInterval(load, 15000);
    return () => clearInterval(t);
  });

  function locked(r: Right) {
    return r === 'view' || (native && CODE_RIGHTS.includes(r));
  }
  function toggle(cur: Right[], r: Right, on: boolean): Right[] {
    let out = on ? normalize([...cur, r]) : cur.filter((x) => x !== r);
    // writing files includes reading secrets, as for users
    if (on && r === 'files.write') out = normalize([...out, 'secrets', 'files.read']);
    if (!on && r === 'secrets') out = out.filter((x) => x !== 'files.write');
    return out;
  }

  function openCreate() {
    form = { label: '', rights: [...DEFAULT_SHARE_RIGHTS], code_hours: 24, expires_days: 0 };
    dialogError = '';
    createOpen = true;
  }

  async function create(e: SubmitEvent) {
    e.preventDefault();
    busy = true;
    dialogError = '';
    try {
      const out = await post<{ share: Share; code: string }>(`/servers/${server.id}/shares`, form);
      createOpen = false;
      code = out.code;
      codeUntil = out.share.code_expires_at ?? '';
      codeOpen = true;
      await load();
    } catch (err) {
      dialogError = message(err);
    } finally {
      busy = false;
    }
  }

  function openEdit(s: Share) {
    editing = s;
    editRights = [...s.rights];
    dialogError = '';
    editOpen = true;
  }

  async function saveEdit() {
    if (!editing) return;
    busy = true;
    dialogError = '';
    try {
      await patch(`/servers/${server.id}/shares/${editing.id}`, { rights: editRights });
      editOpen = false;
      await load();
    } catch (err) {
      dialogError = message(err);
    } finally {
      busy = false;
    }
  }

  async function setPaused(s: Share, paused: boolean) {
    try {
      await patch(`/servers/${server.id}/shares/${s.id}`, { paused });
      await load();
    } catch (e) {
      error = message(e);
    }
  }

  async function revoke(s: Share) {
    if (revoking !== s.id) {
      revoking = s.id; // a second click confirms
      return;
    }
    revoking = '';
    try {
      await del(`/servers/${server.id}/shares/${s.id}`);
      await load();
    } catch (e) {
      error = message(e);
    }
  }

  function describe(s: Share): string {
    const parts: string[] = [];
    if (s.status === 'waiting' && s.code_expires_at) parts.push('code works until ' + new Date(s.code_expires_at).toLocaleString());
    if (s.claimed_at) parts.push('added ' + ago(s.claimed_at));
    if (s.last_used_at) parts.push('last used ' + ago(s.last_used_at) + (s.remote_user ? ` by ${s.remote_user}` : ''));
    if (s.expires_at) parts.push((s.status === 'expired' ? 'ended ' : 'ends ') + new Date(s.expires_at).toLocaleDateString());
    return parts.join(' · ');
  }
</script>

<section class="card">
  <header class="row head">
    <h2><Icon name="share" /> Share with another panel</h2>
    {#if list}
      <button class="btn btn--secondary" onclick={openCreate} disabled={list.shares.length >= 20}><Icon name="plus" /> Make a code</button>
    {/if}
  </header>
  <p class="small muted">
    Another Craterium panel can show {server.name}: you make a code, send it to that panel's admin any way you like, and they paste it there. The server
    keeps running here. You choose what the other panel's users may do, and can pause or end it at any time. Nobody can ask this panel to share: only
    codes made here work, each once.
  </p>
  {#if plainHTTP}
    <p class="note small">
      <Icon name="alert" size={24} />
      <span>Other panels reach this one at {list?.public_url}, without https. That only works for a panel on the same network.</span>
    </p>
  {/if}
  {#if error}<p class="error" role="alert"><Icon name="alert" size={24} /> {error}</p>{/if}

  {#if list && list.shares.length === 0}
    <p class="muted small none">Not shared with any panel.</p>
  {:else if list}
    <ul class="shares">
      {#each list.shares as s (s.id)}
        <li class:off={s.status !== 'active' && s.status !== 'waiting'}>
          <div class="who">
            <strong>{s.label}</strong>
            <span class="chip" data-status={s.status}>{shareStatusLabel[s.status]}</span>
            {#if s.remote_name}<span class="small">{s.remote_name}{s.remote_url ? ` · ${s.remote_url}` : ''}</span>{/if}
            <span class="small muted">{s.rights.map(rightLabel).join(', ')}</span>
            {#if describe(s)}<span class="small muted">{describe(s)}</span>{/if}
          </div>
          <div class="acts">
            {#if s.status === 'active' || s.status === 'paused'}
              <button class="btn btn--ghost btn--sm" onclick={() => openEdit(s)}><Icon name="edit" /> Rights</button>
              <button class="btn btn--ghost btn--sm" onclick={() => setPaused(s, !s.paused)}>
                <Icon name={s.paused ? 'play' : 'pause'} />
                {s.paused ? 'Resume' : 'Pause'}
              </button>
            {/if}
            <button class="btn btn--ghost btn--sm" onclick={() => revoke(s)} aria-label="Revoke {s.label}">
              <Icon name="trash" />{revoking === s.id ? (s.claimed_at ? ' Stop sharing?' : ' Delete code?') : ''}
            </button>
          </div>
        </li>
      {/each}
    </ul>
  {/if}
</section>

{#snippet rightsPicker(chosen: Right[], set: (r: Right[]) => void)}
  <fieldset class="rights">
    <legend class="label">What the other panel's users may do</legend>
    {#each sharable as r (r.id)}
      <label class="check" class:dim={locked(r.id) && r.id !== 'view'}>
        <input
          type="checkbox"
          checked={chosen.includes(r.id)}
          disabled={locked(r.id)}
          onchange={(e) => set(toggle(chosen, r.id, e.currentTarget.checked))}
        />
        <span>
          <strong>{r.label}</strong>
          <span class="hint block">{r.hint}</span>
          {#if chosen.includes(r.id) && SHARE_WARNINGS[r.id]}
            <span class="warn block"><Icon name="alert" size={12} /> {SHARE_WARNINGS[r.id]}</span>
          {/if}
        </span>
      </label>
    {/each}
    {#if native}
      <p class="hint">This server runs natively, as the panel's own user: Write files and Plugins cannot be shared. Switch it to Docker to share them.</p>
    {/if}
    <p class="hint">Backups, schedules, settings, SFTP and the database stay on this panel. The other panel's admin decides which of their users get these rights.</p>
  </fieldset>
{/snippet}

<Modal bind:open={createOpen} title="Share {server.name}" icon="share">
  <form id="share-form" class="stack" onsubmit={create}>
    <label class="field">
      <span>Name</span>
      <input bind:value={form.label} maxlength="64" required placeholder="Who it is for, e.g. Alex's panel" autocomplete="off" />
    </label>
    {@render rightsPicker(form.rights, (r) => (form.rights = r))}
    <label class="field">
      <span>The code works for</span>
      <select bind:value={form.code_hours}>
        {#each CODE_HOURS as c (c.hours)}<option value={c.hours}>{c.label}</option>{/each}
      </select>
      <span class="hint">Once used, or after this, the code stops working.</span>
    </label>
    <label class="field">
      <span>The share ends</span>
      <select bind:value={form.expires_days}>
        {#each SHARE_DAYS as d (d.days)}<option value={d.days}>{d.label}</option>{/each}
      </select>
    </label>
  </form>
  {#if dialogError}<p class="error"><Icon name="alert" size={24} /> {dialogError}</p>{/if}
  {#snippet actions()}
    <button class="btn btn--ghost" onclick={() => (createOpen = false)}>Cancel</button>
    <button form="share-form" class="btn btn--primary" disabled={busy || !form.label.trim()}>Make the code</button>
  {/snippet}
</Modal>

<Modal bind:open={codeOpen} title="Share code for {server.name}" icon="key" onclose={() => (code = '')}>
  <div class="stack">
    <p>
      Send this code to the other panel's admin. They open Servers, choose <strong>Add shared server</strong> and paste it. It works once{codeUntil
        ? `, until ${new Date(codeUntil).toLocaleString()}`
        : ''}.
    </p>
    <CopyBlock label="Code" text={code} />
    <p class="small muted">This panel stores only a hash and cannot show the code again. Anyone with it can add the server until it is used, so send it privately.</p>
  </div>
  {#snippet actions()}
    <button class="btn btn--primary" onclick={() => (codeOpen = false)}>Done</button>
  {/snippet}
</Modal>

<Modal bind:open={editOpen} title="Rights for {editing?.label ?? ''}" icon="key">
  <div class="stack">
    {@render rightsPicker(editRights, (r) => (editRights = r))}
    <p class="small muted">Open consoles on the other panel close and reconnect with the new rights.</p>
  </div>
  {#if dialogError}<p class="error"><Icon name="alert" size={24} /> {dialogError}</p>{/if}
  {#snippet actions()}
    <button class="btn btn--ghost" onclick={() => (editOpen = false)}>Cancel</button>
    <button class="btn btn--primary" disabled={busy} onclick={saveEdit}>Save</button>
  {/snippet}
</Modal>

<style>
  .head {
    justify-content: space-between;
  }
  .head h2 {
    display: inline-flex;
    align-items: center;
    gap: var(--crt-space-2);
    margin: 0;
  }
  .shares {
    list-style: none;
    margin: 0;
    padding: 0;
    display: grid;
    gap: var(--crt-space-2);
  }
  .shares li {
    display: flex;
    flex-wrap: wrap;
    gap: var(--crt-space-3);
    align-items: center;
    justify-content: space-between;
    padding: 10px 12px;
    background: var(--crt-surface-2);
    border: 2px solid var(--crt-border);
    border-radius: var(--crt-radius-md);
  }
  .shares li.off {
    opacity: 0.7;
  }
  .who {
    display: grid;
    gap: 2px;
    min-width: 0;
    flex: 1 1 260px;
  }
  .who strong {
    overflow-wrap: anywhere;
  }
  .acts {
    display: flex;
    flex-wrap: wrap;
    gap: var(--crt-space-2);
  }
  .chip {
    justify-self: start;
    padding: 0 8px;
    font-size: var(--crt-type-label-size);
    font-weight: 600;
    border: 2px solid var(--crt-border);
    border-radius: var(--crt-radius-sm);
    background: var(--crt-surface-1);
  }
  .chip[data-status='active'] {
    border-color: var(--crt-status-running);
  }
  .chip[data-status='paused'],
  .chip[data-status='waiting'] {
    border-color: var(--crt-status-starting);
  }
  .rights {
    display: grid;
    gap: var(--crt-space-2);
    border: 0;
    margin: 0;
    padding: 0;
    min-width: 0;
  }
  .check {
    display: flex;
    gap: 10px;
    align-items: flex-start;
    cursor: pointer;
  }
  .check.dim {
    opacity: 0.6;
  }
  .check input {
    width: 18px;
    height: 18px;
    margin: 2px 0 0;
    accent-color: var(--crt-accent);
    flex: none;
  }
  .block {
    display: block;
  }
  .warn {
    color: var(--crt-status-warning);
    font-size: var(--crt-type-small-size);
  }
  .none {
    margin: 0;
  }
</style>
