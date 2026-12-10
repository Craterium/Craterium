<script lang="ts">
  // A server another panel shares with this one: where it runs, what the
  // owner shares, the local category, removing it (server Settings tab).
  import { goto } from '$app/navigation';
  import { patch, del, message, type Server } from '#lib/api.ts';
  import { rightLabel } from '#lib/access.ts';
  import { sharedStatusLabel, type RemoteServer } from '#lib/sharing.ts';
  import { session } from '#lib/session.svelte.ts';
  import { ago } from '#lib/format.ts';
  import Icon from './Icon.svelte';
  import Modal from './Modal.svelte';
  import Status from './Status.svelte';

  let { server, onsaved }: { server: Server; onsaved?: () => void } = $props();
  const shared = $derived(server.shared!);

  let category = $state('');
  let seen = '';
  $effect(() => {
    if (seen !== server.id) {
      seen = server.id;
      category = server.category;
    }
  });
  let busy = $state(false);
  let saved = $state(false);
  let error = $state('');
  let removeOpen = $state(false);

  async function save(e: SubmitEvent) {
    e.preventDefault();
    busy = true;
    error = '';
    try {
      await patch<RemoteServer>(`/shared-servers/${server.id}`, { category });
      saved = true;
      setTimeout(() => (saved = false), 2000);
      onsaved?.();
    } catch (err) {
      error = message(err);
    } finally {
      busy = false;
    }
  }

  async function remove() {
    busy = true;
    error = '';
    try {
      await del(`/shared-servers/${server.id}`);
      removeOpen = false;
      goto('/servers');
    } catch (err) {
      error = message(err);
    } finally {
      busy = false;
    }
  }
</script>

<section class="card">
  <h2 class="row"><Icon name="share" /> Shared from {shared.owner_name}</h2>
  <p class="small muted">
    This server runs on another Craterium panel. Its owner decides what can be done here; backups, schedules, settings, SFTP and the database stay
    with them.
  </p>
  <dl>
    <dt>Owner's panel</dt>
    <dd><a href={shared.owner_url} target="_blank" rel="noreferrer">{shared.owner_url}</a></dd>
    <dt>Connection</dt>
    <dd>
      <Status state={shared.status === 'ok' ? 'running' : shared.status === 'unreachable' || shared.status === 'paused' ? 'starting' : 'error'} label={sharedStatusLabel[shared.status]} />
      {#if shared.last_ok_at}<span class="small muted"> · last contact {ago(shared.last_ok_at)}</span>{/if}
    </dd>
    <dt>{session.isAdmin ? 'Shared rights' : 'Your rights'}</dt>
    <dd>{server.rights.map(rightLabel).join(', ') || 'none'}</dd>
  </dl>
  {#if session.isAdmin}
    <form class="row cat" onsubmit={save}>
      <label class="field grow">
        <span>Category on this panel</span>
        <input bind:value={category} maxlength="40" placeholder="None" autocomplete="off" />
      </label>
      <button class="btn btn--secondary" disabled={busy}>Save</button>
      {#if saved}<Status state="running" label="Saved" />{/if}
    </form>
  {/if}
  {#if error}<p class="error" role="alert"><Icon name="alert" size={24} /> {error}</p>{/if}
</section>

{#if session.isAdmin}
  <section class="card danger">
    <div class="row">
      <div class="grow">
        <strong>Remove from this panel</strong>
        <p class="small muted">The server keeps running on {shared.owner_name}. The share ends there too; adding it again needs a new code.</p>
      </div>
      <button class="btn btn--danger" onclick={() => (removeOpen = true)}><Icon name="trash" /> Remove</button>
    </div>
  </section>

  <Modal bind:open={removeOpen} title="Remove {server.name}?" icon="trash">
    <p>{server.name} disappears from this panel for everyone here. It keeps running on {shared.owner_name}, and the owner sees that the share ended.</p>
    {#snippet actions()}
      <button class="btn btn--ghost" onclick={() => (removeOpen = false)}>Cancel</button>
      <button class="btn btn--danger" disabled={busy} onclick={remove}>Remove</button>
    {/snippet}
  </Modal>
{/if}

<style>
  h2 {
    gap: var(--crt-space-2);
  }
  dl {
    margin: 0;
    display: grid;
    grid-template-columns: max-content minmax(0, 1fr);
    gap: var(--crt-space-2) var(--crt-space-4);
  }
  dt {
    color: var(--crt-text-3);
    font-size: var(--crt-type-label-size);
  }
  dd {
    margin: 0;
    overflow-wrap: anywhere;
  }
  .cat {
    align-items: flex-end;
    margin-top: var(--crt-space-3);
  }
  .grow {
    flex: 1;
    min-width: 0;
  }
  .danger {
    border-color: color-mix(in srgb, var(--crt-status-error) 50%, var(--crt-border));
  }
</style>
