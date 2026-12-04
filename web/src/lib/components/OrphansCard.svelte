<script lang="ts">
  // Orphaned backup archives (admins): files in a node's backups folder that
  // no backup record names, e.g. when the panel stopped while recording one.
  import { get, put, post, message } from '../api.ts';
  import { ago, bytes } from '../format.ts';
  import Icon from './Icon.svelte';
  import Status from './Status.svelte';
  import Modal from './Modal.svelte';

  interface Orphan {
    server: string;
    file: string;
    size: number;
    mod_time: string;
    server_name: string;
  }
  interface OrphanNode {
    node_id: string;
    node_name: string;
    files: Orphan[];
    error?: string;
  }

  let nodes = $state<OrphanNode[] | null>(null);
  let grace = $state(0);
  let loading = $state(false);
  let error = $state('');
  let saved = $state(false);
  let confirmOpen = $state(false);
  let deleting = $state<{ node: OrphanNode; files: Orphan[] } | null>(null);
  let busy = $state(false);
  let result = $state('');

  const total = $derived((nodes ?? []).reduce((n, x) => n + x.files.length, 0));
  const totalSize = $derived((nodes ?? []).reduce((n, x) => n + x.files.reduce((m, f) => m + f.size, 0), 0));

  async function scan() {
    loading = true;
    error = '';
    try {
      const r = await get<{ nodes: OrphanNode[]; grace_days: number }>('/settings/backups/orphans');
      nodes = r.nodes;
      grace = r.grace_days;
    } catch (e) {
      error = message(e);
    } finally {
      loading = false;
    }
  }

  async function saveGrace(e: SubmitEvent) {
    e.preventDefault();
    error = '';
    try {
      const r = await put<{ grace_days: number }>('/settings/backups/orphans', { grace_days: Number(grace) || 0 });
      grace = r.grace_days;
      saved = true;
      setTimeout(() => (saved = false), 2000);
    } catch (err) {
      error = message(err);
    }
  }

  async function remove() {
    if (!deleting) return;
    busy = true;
    try {
      const r = await post<{ deleted: number; failed: string[] }>('/settings/backups/orphans/delete', {
        files: deleting.files.map((f) => ({ node_id: deleting!.node.node_id, server: f.server, file: f.file })),
      });
      result = `Deleted ${r.deleted} ${r.deleted === 1 ? 'archive' : 'archives'}.` + (r.failed.length ? ` Not deleted: ${r.failed.join('; ')}` : '');
      confirmOpen = false;
      await scan();
    } catch (e) {
      error = message(e);
    } finally {
      busy = false;
    }
  }
</script>

<section class="card">
  <header class="row"><Icon name="archive" size={36} duotone /><h2>Orphaned backup archives</h2></header>
  <p class="small muted">
    Archives in a node's backups folder that no backup in the panel belongs to: the panel stopped while recording a backup, or a server was deleted while its node was
    offline. Archives younger than an hour are never listed.
  </p>
  <form class="row grace" onsubmit={saveGrace}>
    <label class="field">
      <span>Delete them automatically after</span>
      <span class="days"><input type="number" min="0" max="3650" bind:value={grace} /> days</span>
      <span class="hint">0 = never; you delete them here. Checked every 6 hours, by the file's age.</span>
    </label>
    <button class="btn btn--secondary">Save</button>
    {#if saved}<Status state="running" label="Saved" />{/if}
  </form>
  <div class="row">
    <button class="btn btn--secondary" onclick={scan} disabled={loading}><Icon name="search" /> {nodes ? 'Check again' : 'Check the nodes'}</button>
    {#if loading}<Status state="starting" label="Listing the backups folders" />{/if}
    {#if nodes && !loading}<span class="small muted">{total ? `${total} found, ${bytes(totalSize)}` : 'None found'}</span>{/if}
  </div>
  {#if error}<p class="error" role="alert"><Icon name="alert" size={24} /> {error}</p>{/if}
  {#if result}<p class="small">{result}</p>{/if}
  {#each nodes ?? [] as n (n.node_id)}
    {#if n.error || n.files.length}
      <div class="node">
        <div class="row">
          <strong>{n.node_name}</strong>
          <span class="spacer"></span>
          {#if n.files.length}
            <button class="btn btn--ghost btn--sm" onclick={() => ((deleting = { node: n, files: n.files }), (confirmOpen = true))}>
              <Icon name="trash" /> Delete all ({n.files.length})
            </button>
          {/if}
        </div>
        {#if n.error}<p class="note small"><Icon name="alert" size={24} /> {n.error}</p>{/if}
        {#if n.files.length}
          <ul class="files">
            {#each n.files as f (f.server + f.file)}
              <li>
                <span class="what">
                  <code>{f.file}</code>
                  <span class="small muted">{f.server_name || `a deleted server (${f.server})`} · {bytes(f.size)} · written {ago(f.mod_time)}</span>
                </span>
                <button class="btn btn--ghost btn--sm" onclick={() => ((deleting = { node: n, files: [f] }), (confirmOpen = true))} aria-label="Delete {f.file}">
                  <Icon name="trash" />
                </button>
              </li>
            {/each}
          </ul>
        {/if}
      </div>
    {/if}
  {/each}
</section>

<Modal bind:open={confirmOpen} title="Delete orphaned archives?" icon="trash">
  {#if deleting}
    <p>
      {deleting.files.length === 1 ? `${deleting.files[0].file} is` : `${deleting.files.length} archives are`} deleted from the backups folder of
      <strong>{deleting.node.node_name}</strong>. No backup in the panel uses them; there is no undo.
    </p>
  {/if}
  {#snippet actions()}
    <button class="btn btn--ghost" onclick={() => (confirmOpen = false)}>Cancel</button>
    <button class="btn btn--danger" disabled={busy} onclick={remove}>Delete</button>
  {/snippet}
</Modal>

<style>
  h2 {
    margin: 0;
  }
  .grace {
    align-items: end;
    flex-wrap: wrap;
  }
  .days {
    display: inline-flex;
    align-items: center;
    gap: 8px;
  }
  .days input {
    width: 96px;
  }
  .node {
    display: grid;
    gap: var(--crt-space-2);
    padding-top: var(--crt-space-3);
    border-top: 2px solid var(--crt-border);
  }
  .files {
    list-style: none;
    margin: 0;
    padding: 0;
    display: grid;
    gap: var(--crt-space-2);
  }
  .files li {
    display: flex;
    gap: var(--crt-space-3);
    align-items: center;
    padding: 6px 6px 6px 12px;
    background: var(--crt-surface-2);
    border-radius: var(--crt-radius-md);
  }
  .what {
    flex: 1;
    display: grid;
    min-width: 0;
  }
  .what code {
    overflow-wrap: anywhere;
  }
</style>
