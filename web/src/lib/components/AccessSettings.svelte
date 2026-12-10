<script lang="ts">
  import { onMount } from 'svelte';
  import { get, put, del, message, type Role, type Server, type User } from '#lib/api.ts';
  import { RIGHTS, RIGHT_WARNINGS, PRESETS, normalize, accessPath, rightLabel, type AccessList, type Grant, type Right } from '#lib/access.ts';
  import Icon from '#lib/components/Icon.svelte';
  import Modal from '#lib/components/Modal.svelte';

  let { server }: { server: Server } = $props();

  let access = $state<AccessList | null>(null);
  let users = $state<User[]>([]);
  let error = $state('');

  let editOpen = $state(false);
  let editing = $state<Grant | null>(null);
  let userID = $state('');
  let chosen = $state<Right[]>([]);
  let busy = $state(false);
  let dialogError = $state('');
  let removing = $state<Grant | null>(null);
  let removeOpen = $state(false);

  const roleLabel: Record<Role, string> = { admin: 'Admin', operator: 'Operator', viewer: 'Viewer' };
  const locked = $derived(new Set<Right>(access?.native_locked ?? []));
  const candidates = $derived(users.filter((u) => u.role !== 'admin' && !access?.grants.some((g) => g.user_id === u.id)));
  const target = $derived(editing ? { role: editing.role, restricted: editing.restricted } : users.find((u) => u.id === userID));
  const fromRole = $derived(new Set<Right>(target ? (access?.role_rights[target.role] ?? []) : []));

  async function load() {
    try {
      [access, users] = await Promise.all([get<AccessList>(accessPath(server.id)), get<User[]>('/users')]);
      error = '';
    } catch (e) {
      error = message(e);
    }
  }
  onMount(load);
  // the runtime decides which rights can be granted: reload when it changes
  let seenRuntime = '';
  $effect(() => {
    if (seenRuntime && seenRuntime !== server.runtime) load();
    seenRuntime = server.runtime;
  });

  function openAdd() {
    editing = null;
    userID = candidates[0]?.id ?? '';
    chosen = [];
    applyPreset(PRESETS[0].rights);
    dialogError = '';
    editOpen = true;
  }
  function openEdit(g: Grant) {
    editing = g;
    userID = g.user_id;
    chosen = [...g.rights];
    dialogError = '';
    editOpen = true;
  }

  /** a preset sets the extra rights: what it lists minus what the role gives or the runtime locks */
  function applyPreset(rights: Right[]) {
    chosen = rights.filter((r) => !fromRole.has(r) && !locked.has(r));
  }
  function presetOn(rights: Right[]) {
    const want = new Set(rights.filter((r) => !locked.has(r)));
    const full = new Set([...chosen, ...fromRole]);
    return [...want].every((r) => full.has(r)) && chosen.every((r) => want.has(r));
  }
  // several presets can match when the role covers the smaller ones: show the largest
  const activePreset = $derived([...PRESETS].reverse().find((p) => presetOn(p.rights))?.name ?? '');
  function toggle(r: Right, on: boolean) {
    chosen = on ? normalize([...chosen, r]) : chosen.filter((x) => x !== r);
  }

  async function save() {
    busy = true;
    dialogError = '';
    try {
      // rights the role gives are not stored: they would only matter after a demotion
      let rights = normalize(chosen.filter((r) => !fromRole.has(r)));
      // for a restricted user the grant is the assignment itself: "view" keeps
      // them on this server with just their role's rights
      // on a shared server the grant is what lets the user see it at all
      if (rights.length === 0 && (target?.restricted || server.shared)) rights = ['view'];
      if (rights.length === 0 && editing) await del(accessPath(server.id, userID));
      else if (rights.length === 0) throw new Error('Pick at least one right the user does not have yet.');
      else await put<Grant>(accessPath(server.id, userID), { rights });
      editOpen = false;
      await load();
    } catch (e) {
      dialogError = message(e);
    } finally {
      busy = false;
    }
  }

  async function remove() {
    busy = true;
    dialogError = '';
    try {
      await del(accessPath(server.id, removing!.user_id));
      removeOpen = false;
      await load();
    } catch (e) {
      dialogError = message(e);
    } finally {
      busy = false;
    }
  }
</script>

<section class="card">
  <header class="row head">
    <h2><Icon name="key" /> Access</h2>
    {#if access}
      <button class="btn btn--secondary" onclick={openAdd} disabled={candidates.length === 0} title={candidates.length === 0 ? 'Every operator and viewer already has a grant here' : ''}>
        <Icon name="plus" /> Add user
      </button>
    {/if}
  </header>
  {#if server.shared}
    <p class="small muted">
      {server.name} runs on {server.shared.owner_name}. Users of this panel see it only once they are listed here, with the rights you tick, never more
      than the owner shares. Admins have everything the owner shares.
    </p>
  {:else}
  <p class="small muted">
    Everyone has the rights of their role on every server, except users limited to their assigned servers: they see {server.name} only once they are
    listed here. Here you give a user extra rights on {server.name} only; grants never take anything away. Admins have every right.
  </p>
  {/if}
  {#if locked.size > 0 && !server.shared}
    <p class="note small">
      <Icon name="lock" size={24} />
      <span>This server runs natively, as the panel's own user: Write files, Plugins and SFTP would let someone place code the panel runs, so only admins have them here. Switch it to Docker (Runtime, above) to grant them.</span>
    </p>
  {/if}
  {#if error}<p class="error" role="alert"><Icon name="alert" size={24} /> {error}</p>{/if}

  {#if access && access.grants.length === 0}
    <p class="muted small none">No extra rights on this server yet.</p>
  {:else if access}
    <ul class="grants">
      {#each access.grants as g (g.user_id)}
        <li>
          <div class="who">
            <strong>{g.display_name || g.username}</strong>
            <span class="muted small">@{g.username}</span>
            <span class="role">{roleLabel[g.role]}</span>
            {#if g.restricted}<span class="role" title="Sees only assigned servers; this server is one">assigned</span>{/if}
          </div>
          <div class="chips">
            {#each g.rights as r (r)}
              <span class="chip" class:off={!g.effective.includes(r)} title={!g.effective.includes(r) ? (server.shared ? 'The owner no longer shares this' : 'Does not count while the server runs natively') : ''}>
                {#if !g.effective.includes(r)}<Icon name="lock" size={12} />{/if}{rightLabel(r)}
              </span>
            {/each}
          </div>
          <div class="acts">
            <button class="btn btn--ghost btn--sm" onclick={() => openEdit(g)} aria-label="Change rights of {g.username}" title="Change"><Icon name="edit" /></button>
            <button class="btn btn--ghost btn--sm" onclick={() => ((removing = g), (dialogError = ''), (removeOpen = true))} aria-label="Remove {g.username}" title="Remove">
              <Icon name="trash" />
            </button>
          </div>
        </li>
      {/each}
    </ul>
  {/if}
</section>

<Modal bind:open={editOpen} title={editing ? `Rights of ${editing.display_name || editing.username}` : 'Give a user rights'} icon="key">
  <div class="stack">
    {#if !editing}
      <label class="field">
        <span>User</span>
        <select bind:value={userID} onchange={() => applyPreset(PRESETS[0].rights)}>
          {#each candidates as u (u.id)}<option value={u.id}>{u.display_name || u.username} (@{u.username}, {roleLabel[u.role]}{u.restricted ? ', assigned servers only' : ''})</option>{/each}
        </select>
      </label>
      {#if target?.restricted && !server.shared}
        <p class="small muted">This user sees only assigned servers. Adding them here assigns {server.name}: their role's rights count here, plus what you tick.</p>
      {/if}
    {:else}
      <p class="small muted">Global role: {roleLabel[editing.role]}{editing.restricted ? ' — sees only assigned servers; remove them here to unassign ' + server.name : ''}</p>
    {/if}
    <div class="field">
      <span class="label">Preset</span>
      <div class="seg" role="group" aria-label="Preset">
        {#each PRESETS as p (p.name)}
          <button type="button" class:on={activePreset === p.name} onclick={() => applyPreset(p.rights)}>{p.name}</button>
        {/each}
      </div>
    </div>
    <fieldset class="rights">
      <legend class="label">Rights on {server.name}</legend>
      {#each RIGHTS as r (r.id)}
        {@const role = fromRole.has(r.id)}
        {@const lock = !role && locked.has(r.id)}
        <label class="right" class:dim={role || lock}>
          <input type="checkbox" checked={role || chosen.includes(r.id)} disabled={role || lock} onchange={(e) => toggle(r.id, e.currentTarget.checked)} />
          <span>
            <strong>{r.label}</strong>
            {#if role}<span class="from">role</span>{:else if lock}<span class="from"><Icon name="lock" size={12} /> {server.shared ? 'not shared by the owner' : 'admins only here'}</span>{/if}
            <span class="hint block">{r.hint}</span>
            {#if !role && chosen.includes(r.id) && RIGHT_WARNINGS[r.id]}
              <span class="warn block"><Icon name="alert" size={12} /> {RIGHT_WARNINGS[r.id]}</span>
            {/if}
          </span>
        </label>
      {/each}
    </fieldset>
  </div>
  {#if dialogError}<p class="error"><Icon name="alert" size={24} /> {dialogError}</p>{/if}
  {#snippet actions()}
    <button class="btn btn--ghost" onclick={() => (editOpen = false)}>Cancel</button>
    <button class="btn btn--primary" disabled={busy || !userID} onclick={save}>Save</button>
  {/snippet}
</Modal>

<Modal bind:open={removeOpen} title="Remove {removing?.display_name || removing?.username}?" icon="trash">
  {#if server.shared}
    <p>They no longer see {server.name} on this panel.</p>
  {:else}
    <p>They keep the rights of their role ({removing ? roleLabel[removing.role] : ''}) and lose the extra rights on {server.name}.</p>
  {/if}
  {#if dialogError}<p class="error"><Icon name="alert" size={24} /> {dialogError}</p>{/if}
  {#snippet actions()}
    <button class="btn btn--ghost" onclick={() => (removeOpen = false)}>Cancel</button>
    <button class="btn btn--danger" disabled={busy} onclick={remove}>Remove</button>
  {/snippet}
</Modal>

<style>
  .head {
    justify-content: space-between;
  }
  .head h2 {
    margin: 0;
  }
  .none {
    margin: 0;
  }
  .grants {
    list-style: none;
    margin: 0;
    padding: 0;
  }
  .grants li {
    display: grid;
    grid-template-columns: minmax(160px, 220px) minmax(0, 1fr) auto;
    gap: var(--crt-space-3);
    align-items: center;
    padding: var(--crt-space-3) 0;
    border-top: 2px solid var(--crt-border);
  }
  .who {
    display: flex;
    flex-wrap: wrap;
    gap: 4px 8px;
    align-items: baseline;
    min-width: 0;
  }
  .role,
  .from {
    font-family: var(--crt-font-mono);
    font-size: var(--crt-type-label-size);
    padding: 0 6px;
    border: 2px solid var(--crt-border);
    border-radius: var(--crt-radius-sm);
    color: var(--crt-text-2);
    background: var(--crt-surface-2);
  }
  .from {
    display: inline-flex;
    gap: 4px;
    align-items: center;
    margin-left: 6px;
  }
  .chips {
    display: flex;
    flex-wrap: wrap;
    gap: 4px;
  }
  .chip {
    display: inline-flex;
    gap: 4px;
    align-items: center;
    font-size: var(--crt-type-small-size);
    padding: 2px 8px;
    border: 2px solid var(--crt-accent);
    border-radius: var(--crt-radius-sm);
  }
  .chip.off {
    border-color: var(--crt-border);
    color: var(--crt-text-3);
    text-decoration: line-through;
  }
  .acts {
    display: flex;
    gap: 2px;
  }
  .rights {
    border: 0;
    padding: 0;
    margin: 0;
    display: grid;
    grid-template-columns: repeat(auto-fill, minmax(220px, 1fr));
    gap: var(--crt-space-2);
  }
  .rights legend {
    margin-bottom: var(--crt-space-2);
  }
  .right {
    display: flex;
    gap: var(--crt-space-2);
    align-items: flex-start;
    padding: var(--crt-space-2) var(--crt-space-3);
    border: 2px solid var(--crt-border);
    border-radius: var(--crt-radius-md);
    background: var(--crt-surface-2);
    cursor: pointer;
  }
  .right:has(input:checked:not(:disabled)) {
    border-color: var(--crt-accent);
  }
  .right.dim {
    cursor: default;
    color: var(--crt-text-2);
  }
  .right input {
    flex: none;
    margin-top: 3px;
    width: 18px;
    height: 18px;
    accent-color: var(--crt-accent);
  }
  @media (max-width: 700px) {
    .grants li {
      grid-template-columns: minmax(0, 1fr) auto;
    }
    .chips {
      grid-column: 1 / -1;
      grid-row: 2;
    }
  }
  .warn {
    color: var(--crt-text);
    font-size: 0.85rem;
    margin-top: 0.25rem;
  }
</style>
