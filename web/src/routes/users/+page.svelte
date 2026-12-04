<script lang="ts">
  import { onMount } from 'svelte';
  import { get, post, patch, del, message, type User, type Role } from '#lib/api.ts';
  import { session } from '#lib/session.svelte.ts';
  import { ago } from '#lib/format.ts';
  import { rightLabel } from '#lib/access.ts';
  import Icon from '#lib/components/Icon.svelte';
  import Modal from '#lib/components/Modal.svelte';
  import PasswordMeter from '#lib/components/PasswordMeter.svelte';

  let users = $state<User[]>([]);
  let error = $state('');

  let createOpen = $state(false);
  let form = $state({ username: '', display_name: '', role: 'operator' as Role, password: '' });
  let deleting = $state<User | null>(null);
  let deleteOpen = $state(false);
  let busy = $state(false);
  let dialogError = $state('');
  // "Reset authenticator" for a user who lost their phone
  let resetting = $state<User | null>(null);
  let resetOpen = $state(false);

  const roles: { id: Role; label: string; text: string }[] = [
    { id: 'admin', label: 'Admin', text: 'Everything, including users, nodes and settings.' },
    { id: 'operator', label: 'Operator', text: 'Runs every server: start, stop, console, files and config. Cannot create or delete servers, or manage users, nodes, bans and settings.' },
    { id: 'viewer', label: 'Viewer', text: 'Sees every server, its console and files. Cannot change anything.' },
  ];

  async function load() {
    try {
      users = await get<User[]>('/users');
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

  async function setRole(u: User, role: Role) {
    error = '';
    try {
      await patch('/users/' + u.id, { role });
      await load();
    } catch (e) {
      error = message(e);
      await load();
    }
  }
</script>

<div class="page-head">
  <div>
    <h1>Users</h1>
    <p class="muted">People who can sign in to this panel. A role applies to every server; extra rights on one server are given in that server's Settings tab, under Access.</p>
  </div>
  <button class="btn btn--primary" onclick={() => ((form = { username: '', display_name: '', role: 'operator', password: '' }), (createOpen = true))}>
    <Icon name="plus" /> Add user
  </button>
</div>

{#if error}<p class="error"><Icon name="alert" size={24} /> {error}</p>{/if}

<div class="card wrap">
  <table class="table">
    <thead><tr><th>User</th><th>Role</th><th>Extra rights</th><th class="opt">2FA</th><th class="opt">Added</th><th></th></tr></thead>
    <tbody>
      {#each users as u (u.id)}
        <tr>
          <td>
            <strong>{u.display_name || u.username}</strong>
            <span class="muted small">@{u.username}</span>
          </td>
          <td>
            <select value={u.role} onchange={(e) => setRole(u, e.currentTarget.value as Role)} disabled={u.id === session.me?.user.id} aria-label="Role">
              {#each roles as r (r.id)}<option value={r.id}>{r.label}</option>{/each}
            </select>
          </td>
          <td class="grants">
            {#if u.role === 'admin'}
              <span class="muted small">all servers</span>
            {:else if u.grants?.length}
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
        await post('/users', form);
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
    <label class="field">
      <span>Initial password</span>
      <input type="password" bind:value={form.password} autocomplete="new-password" required />
    </label>
    <PasswordMeter value={form.password} />
  </form>
  {#if dialogError}<p class="error"><Icon name="alert" size={24} /> {dialogError}</p>{/if}
  {#snippet actions()}
    <button class="btn btn--ghost" onclick={() => (createOpen = false)}>Cancel</button>
    <button form="user-form" class="btn btn--primary" disabled={busy}>Add user</button>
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
</style>
