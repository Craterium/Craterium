<script lang="ts">
  import { onMount } from 'svelte';
  import { get, post, put, patch, del, message, type User, type Role, type Server } from '#lib/api.ts';
  import { session } from '#lib/session.svelte.ts';
  import { ago } from '#lib/format.ts';
  import { rightLabel, accessPath } from '#lib/access.ts';
  import Icon from '#lib/components/Icon.svelte';
  import Modal from '#lib/components/Modal.svelte';
  import PasswordMeter from '#lib/components/PasswordMeter.svelte';
  import UserSso from '#lib/components/UserSso.svelte';
  import type { UsersSSO } from '#lib/sso.ts';

  let users = $state<User[]>([]);
  // linked identity server accounts and invitations (sso.go); null: single sign-on unknown
  let sso = $state<UsersSSO | null>(null);
  const ssoOn = $derived(!!sso && (sso.oidc || sso.ldap));
  let error = $state('');

  let createOpen = $state(false);
  const blank = () => ({ username: '', display_name: '', role: 'operator' as Role, restricted: false, servers: [] as string[], password: '', sso: false, invite: '' });
  let form = $state(blank());
  let servers = $state<Pick<Server, 'id' | 'name'>[]>([]);
  // "Assigned servers" of a restricted user
  let assigning = $state<User | null>(null);
  let assignOpen = $state(false);
  let assigned = $state<string[]>([]);
  let deleting = $state<User | null>(null);
  let deleteOpen = $state(false);
  let busy = $state(false);
  let dialogError = $state('');
  // "Reset authenticator" for a user who lost their phone
  let resetting = $state<User | null>(null);
  let resetOpen = $state(false);

  const roles: { id: Role; label: string; text: string }[] = [
    { id: 'admin', label: 'Admin', text: 'Everything, including users, nodes and settings.' },
    { id: 'operator', label: 'Operator', text: 'Runs servers: start, stop, console, files and config. Cannot create or delete servers, or manage users, nodes, bans and settings.' },
    { id: 'viewer', label: 'Viewer', text: 'Sees servers, their console and files. Cannot change anything.' },
  ];

  async function load() {
    try {
      [users, servers, sso] = await Promise.all([get<User[]>('/users'), get<Server[]>('/servers'), get<UsersSSO>('/users/sso').catch(() => null)]);
    } catch (e) {
      error = message(e);
    }
  }
  onMount(load);

  async function act(fn: () => Promise<void>) {
    busy = true;
    dialogError = '';
    try {
      await fn();
    } catch (e) {
      dialogError = message(e);
    } finally {
      busy = false;
    }
  }

  async function setRole(u: User, role: Role, restricted = u.restricted) {
    error = '';
    try {
      await patch('/users/' + u.id, { role, restricted: role !== 'admin' && restricted });
      await load();
    } catch (e) {
      error = message(e);
      await load();
    }
  }

  /** assign puts a restricted user on exactly the servers in ids */
  async function assign(u: User, ids: string[]) {
    const had = new Set((u.grants ?? []).map((g) => g.server_id));
    for (const id of ids) if (!had.has(id)) await put(accessPath(id, u.id), { rights: ['view'] });
    for (const id of had) if (!ids.includes(id)) await del(accessPath(id, u.id));
  }
  function openAssign(u: User) {
    assigning = u;
    assigned = (u.grants ?? []).map((g) => g.server_id);
    dialogError = '';
    assignOpen = true;
  }
</script>

{#snippet serverPicker(bind: string[], set: (ids: string[]) => void)}
  {#if servers.length === 0}
    <p class="small muted">No servers yet.</p>
  {:else}
    <div class="picker">
      {#each servers as v (v.id)}
        <label class="pick">
          <input type="checkbox" checked={bind.includes(v.id)} onchange={(e) => set(e.currentTarget.checked ? [...bind, v.id] : bind.filter((x) => x !== v.id))} />
          {v.name}
        </label>
      {/each}
    </div>
  {/if}
{/snippet}

<div class="page-head">
  <div>
    <h1>Users</h1>
    <p class="muted">
      People who can sign in to this panel. A role applies to every server, or only to the servers assigned to a user when they are limited to those. Extra
      rights on one server are given in that server's Settings tab, under Access.
    </p>
  </div>
  <button class="btn btn--primary" onclick={() => ((form = blank()), (dialogError = ''), (createOpen = true))}>
    <Icon name="plus" /> Add user
  </button>
</div>

{#if error}<p class="error"><Icon name="alert" size={24} /> {error}</p>{/if}

<div class="card wrap">
  <table class="table">
    <thead><tr><th>User</th><th>Role</th><th>Servers</th><th class="opt">2FA</th><th class="opt">Added</th><th></th></tr></thead>
    <tbody>
      {#each users as u (u.id)}
        <tr>
          <td>
            <strong>{u.display_name || u.username}</strong>
            <span class="muted small">@{u.username}</span>
            {#if sso}
              <div>
                <UserSso
                  userId={u.id}
                  identities={sso.users[u.id]?.identities ?? []}
                  invite={sso.users[u.id]?.invite ?? ''}
                  noPassword={sso.no_password.includes(u.id)}
                  onchange={load}
                />
              </div>
            {/if}
          </td>
          <td>
            <select value={u.role} onchange={(e) => setRole(u, e.currentTarget.value as Role)} disabled={u.id === session.me?.user.id} aria-label="Role">
              {#each roles as r (r.id)}<option value={r.id}>{r.label}</option>{/each}
            </select>
            {#if u.role !== 'admin'}
              <label class="limit small" title="Sees only the servers assigned to them">
                <input type="checkbox" checked={u.restricted} disabled={u.id === session.me?.user.id} onchange={(e) => setRole(u, u.role, e.currentTarget.checked)} />
                Assigned only
              </label>
            {/if}
          </td>
          <td class="grants">
            {#if u.role === 'admin'}
              <span class="muted small">all servers</span>
            {:else if u.restricted}
              {#each u.grants ?? [] as g (g.server_id)}
                <a class="grant small" href="/servers/{g.server_id}"
                  ><strong>{g.server_name}</strong> {g.rights.filter((r) => r !== 'view').map(rightLabel).join(', ')}</a
                >
              {:else}
                <span class="muted small">none yet: sees no server</span>
              {/each}
              <button class="btn btn--ghost btn--sm" onclick={() => openAssign(u)}><Icon name="edit" /> Assign servers</button>
            {:else if u.grants?.length}
              <span class="muted small block">all servers, plus:</span>
              {#each u.grants as g (g.server_id)}
                <a class="grant small" href="/servers/{g.server_id}"><strong>{g.server_name}</strong> {g.rights.map(rightLabel).join(', ')}</a>
              {/each}
            {:else}
              <span class="muted">–</span>
            {/if}
          </td>
          <td class="opt">
            {u.totp ? 'App' : '–'}
            {#if u.totp && u.id !== session.me?.user.id}
              <button class="btn btn--ghost btn--sm reset" onclick={() => ((resetting = u), (dialogError = ''), (resetOpen = true))}>
                Reset
              </button>
            {/if}
          </td>
          <td class="muted opt">{ago(u.created_at)}</td>
          <td class="end">
            {#if u.id !== session.me?.user.id}
              <button class="btn btn--ghost btn--sm" onclick={() => ((deleting = u), (deleteOpen = true))} aria-label="Delete {u.username}">
                <Icon name="trash" />
              </button>
            {/if}
          </td>
        </tr>
      {/each}
    </tbody>
  </table>
</div>

<Modal bind:open={createOpen} title="Add user" icon="user">
  <form
    id="user-form"
    class="stack"
    onsubmit={(e) => (
      e.preventDefault(),
      act(async () => {
        const restricted = form.role !== 'admin' && form.restricted;
        const u = await post<User>('/users', {
          username: form.username,
          display_name: form.display_name,
          role: form.role,
          restricted,
          password: form.sso ? '' : form.password,
          sso_invite: form.sso ? form.invite : '',
        });
        if (restricted) await assign({ ...u, grants: [] }, form.servers);
        createOpen = false;
        await load();
      })
    )}
  >
    <div class="grid2">
      <label class="field"><span>Username</span><input bind:value={form.username} autocomplete="off" required /></label>
      <label class="field"><span>Display name</span><input bind:value={form.display_name} maxlength="64" /></label>
    </div>
    <fieldset class="roles">
      <legend class="label">Role</legend>
      {#each roles as r (r.id)}
        <label class="role" class:on={form.role === r.id}>
          <input type="radio" name="role" value={r.id} bind:group={form.role} />
          <strong>{r.label}</strong>
          <span class="small muted">{r.text}</span>
        </label>
      {/each}
    </fieldset>
    {#if form.role !== 'admin'}
      <label class="check">
        <input type="checkbox" bind:checked={form.restricted} />
        <span>
          <strong>Only servers assigned to them</strong>
          <span class="small muted block">They see no other server, not even in lists, events or notifications. Their role's rights count on the servers you pick.</span>
        </span>
      </label>
      {#if form.restricted}
        <div class="field">
          <span class="label">Assigned servers</span>
          {@render serverPicker(form.servers, (ids) => (form.servers = ids))}
        </div>
      {/if}
    {/if}
    {#if ssoOn}
      <fieldset class="roles">
        <legend class="label">Sign-in</legend>
        <label class="role" class:on={!form.sso}>
          <input type="radio" name="signin" value={false} bind:group={form.sso} />
          <strong>Password</strong>
          <span class="small muted">You set an initial password and pass it on.</span>
        </label>
        <label class="role" class:on={form.sso}>
          <input type="radio" name="signin" value={true} bind:group={form.sso} />
          <strong>Single sign-on</strong>
          <span class="small muted">No password. Their first sign-in through your identity server claims this account.</span>
        </label>
      </fieldset>
    {/if}
    {#if form.sso && ssoOn}
      <label class="field">
        <span>Email or directory username</span>
        <input bind:value={form.invite} autocomplete="off" spellcheck="false" required />
        <span class="hint"
          >OpenID Connect matches the verified email address; LDAP matches the directory username or email. Used once, then the account is linked.</span
        >
      </label>
    {:else}
      <label class="field">
        <span>Initial password</span>
        <input type="password" bind:value={form.password} autocomplete="new-password" required />
      </label>
      <PasswordMeter value={form.password} />
    {/if}
  </form>
  {#if dialogError}<p class="error"><Icon name="alert" size={24} /> {dialogError}</p>{/if}
  {#snippet actions()}
    <button class="btn btn--ghost" onclick={() => (createOpen = false)}>Cancel</button>
    <button form="user-form" class="btn btn--primary" disabled={busy}>Add user</button>
  {/snippet}
</Modal>

<Modal bind:open={assignOpen} title="Servers of {assigning?.display_name || assigning?.username}" icon="key">
  <p class="small muted">
    {assigning?.display_name || assigning?.username} sees only these servers, with the rights of their role ({roles.find((r) => r.id === assigning?.role)?.label}). Unticking a
    server also removes any extra rights given there.
  </p>
  {@render serverPicker(assigned, (ids) => (assigned = ids))}
  {#if dialogError}<p class="error"><Icon name="alert" size={24} /> {dialogError}</p>{/if}
  {#snippet actions()}
    <button class="btn btn--ghost" onclick={() => (assignOpen = false)}>Cancel</button>
    <button
      class="btn btn--primary"
      disabled={busy}
      onclick={() =>
        act(async () => {
          try {
            await assign(assigning!, assigned);
            assignOpen = false;
          } finally {
            await load();
          }
        })}
    >
      Save
    </button>
  {/snippet}
</Modal>

<Modal bind:open={deleteOpen} title="Delete {deleting?.username}?" icon="trash">
  <p>They are signed out everywhere and lose access immediately. This cannot be undone.</p>
  {#if dialogError}<p class="error"><Icon name="alert" size={24} /> {dialogError}</p>{/if}
  {#snippet actions()}
    <button class="btn btn--ghost" onclick={() => (deleteOpen = false)}>Cancel</button>
    <button
      class="btn btn--danger"
      disabled={busy}
      onclick={() =>
        act(async () => {
          await del('/users/' + deleting!.id);
          deleteOpen = false;
          await load();
        })}
    >
      Delete user
    </button>
  {/snippet}
</Modal>

<Modal bind:open={resetOpen} title="Reset the authenticator of {resetting?.username}?" icon="clock">
  <p>For a user who lost their phone. Their authenticator app is turned off and they are signed out everywhere.</p>
  <p class="note">
    <Icon name="alert" size={24} />
    <span>
      Until they set it up again, their account is protected by the password alone. Make sure the request really comes from them. They see a notice
      after their next sign-in, and the reset is recorded in the audit log.
    </span>
  </p>
  {#if dialogError}<p class="error"><Icon name="alert" size={24} /> {dialogError}</p>{/if}
  {#snippet actions()}
    <button class="btn btn--ghost" onclick={() => (resetOpen = false)}>Cancel</button>
    <button
      class="btn btn--danger"
      disabled={busy}
      onclick={() =>
        act(async () => {
          await post(`/users/${resetting!.id}/totp/reset`);
          resetOpen = false;
          await load();
        })}
    >
      Reset authenticator
    </button>
  {/snippet}
</Modal>

<style>
  .reset {
    margin-left: 6px;
  }
  td strong {
    margin-right: 6px;
  }
  td select {
    width: auto;
    min-height: 36px;
    padding: 4px 8px;
  }
  .end {
    text-align: right;
  }
  .grants {
    max-width: 360px;
  }
  /* phones: the table scrolls inside its card; 2FA and age give way */
  .wrap {
    overflow-x: auto;
  }
  @media (max-width: 700px) {
    .opt {
      display: none;
    }
  }
  .grant {
    display: block;
    color: var(--crt-text-2);
  }
  .grant + .grant {
    margin-top: 2px;
  }
  .grant strong {
    color: var(--crt-text);
  }
  .grid2 {
    display: grid;
    gap: var(--crt-space-4);
    grid-template-columns: repeat(auto-fit, minmax(180px, 1fr));
  }
  .roles {
    border: 0;
    padding: 0;
    margin: 0;
    display: grid;
    gap: var(--crt-space-2);
  }
  .role {
    display: grid;
    grid-template-columns: auto auto minmax(0, 1fr);
    gap: var(--crt-space-3);
    align-items: center;
    padding: var(--crt-space-3);
    border: 2px solid var(--crt-border);
    border-radius: var(--crt-radius-md);
    background: var(--crt-surface-2);
    cursor: pointer;
  }
  .role.on {
    border-color: var(--crt-accent);
  }
  .role input {
    accent-color: var(--crt-accent);
  }
  .limit {
    display: inline-flex;
    gap: 6px;
    align-items: center;
    margin-left: 8px;
    white-space: nowrap;
  }
  .check {
    display: grid;
    grid-template-columns: auto minmax(0, 1fr);
    gap: var(--crt-space-3);
    align-items: start;
  }
  .block {
    display: block;
  }
  .picker {
    display: grid;
    grid-template-columns: repeat(auto-fill, minmax(180px, 1fr));
    gap: 4px var(--crt-space-3);
    max-height: 240px;
    overflow-y: auto;
    padding: var(--crt-space-2);
    border: 2px solid var(--crt-border);
    border-radius: var(--crt-radius-md);
  }
  .pick {
    display: flex;
    gap: 8px;
    align-items: center;
    min-height: 32px;
  }
  .pick input,
  .check input,
  .limit input {
    accent-color: var(--crt-accent);
  }
</style>
