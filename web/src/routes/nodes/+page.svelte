<script lang="ts">
  import { onMount } from 'svelte';
  import { get, message, type Node } from '#lib/api.ts';
  import { session } from '#lib/session.svelte.ts';
  import { ago, bytes } from '#lib/format.ts';
  import Icon from '#lib/components/Icon.svelte';
  import Status from '#lib/components/Status.svelte';
  import AddNodeDialog from '#lib/components/AddNodeDialog.svelte';

  let nodes = $state<Node[]>([]);
  let error = $state('');
  let loaded = $state(false);
  let addOpen = $state(false);

  async function load() {
    try {
      nodes = await get<Node[]>('/nodes');
      error = '';
    } catch (e) {
      error = message(e);
    } finally {
      loaded = true;
    }
  }
  onMount(() => {
    load();
    const t = setInterval(load, 10_000);
    return () => clearInterval(t);
  });
</script>

<div class="page-head">
  <div>
    <h1>Nodes</h1>
    <p class="muted">The machines your servers run on.</p>
  </div>
  {#if session.isAdmin}
    <button class="btn btn--primary" onclick={() => (addOpen = true)}><Icon name="plus" /> Add node</button>
  {/if}
</div>

{#if error}<p class="error"><Icon name="alert" size={24} /> {error}</p>{/if}

<div class="grid">
  {#each nodes as n (n.id)}
    <a class="node" href="/nodes/{n.id}">
      <div class="top">
        <Icon name={n.local ? 'home' : 'server'} size={36} duotone />
        <div class="title">
          <strong>{n.name}</strong>
          <span class="small muted">{n.info.hostname ?? 'not connected yet'}</span>
        </div>
        {#if n.online}<Status state="running" label="Online" />{:else}<Status state="stopped" label="Offline" />{/if}
      </div>
      <dl>
        <div><dt>CPU</dt><dd>{n.info.cpus ?? '–'} cores</dd></div>
        <div><dt>RAM</dt><dd>{bytes(n.info.memory_bytes)}</dd></div>
        <div><dt>Disk</dt><dd>{bytes(n.info.disk_bytes)}</dd></div>
        <div><dt>Docker</dt><dd>{n.info.docker?.available ? n.info.docker.version : 'no'}</dd></div>
      </dl>
      <p class="small muted foot">
        {#if n.local}Built into the panel{:else}Agent {n.agent_version || '–'}{/if}
        · {n.online ? 'up since ' + ago(n.connected_since) : 'last seen ' + ago(n.last_seen_at)}
      </p>
    </a>
  {:else}
    {#if loaded}
      <div class="empty">
        <Icon name="nodes" size={96} duotone />
        <h2>No nodes</h2>
        <p>Add a machine to run servers on.</p>
      </div>
    {/if}
  {/each}
</div>

<AddNodeDialog bind:open={addOpen} oncreated={load} />

<style>
  .grid {
    display: grid;
    grid-template-columns: repeat(auto-fill, minmax(320px, 1fr));
    gap: var(--crt-space-4);
  }
  .node {
    display: grid;
    gap: var(--crt-space-4);
    padding: var(--crt-space-5);
    background: var(--crt-surface-1);
    border: 2px solid var(--crt-border);
    border-radius: var(--crt-radius-lg);
    color: var(--crt-text);
    text-decoration: none;
  }
  .node:hover {
    color: var(--crt-text);
    border-color: var(--crt-border-strong);
    transform: translate(-2px, -2px);
    box-shadow: var(--crt-shadow-pop);
  }
  .top {
    display: grid;
    grid-template-columns: auto minmax(0, 1fr) auto;
    gap: var(--crt-space-3);
    align-items: center;
  }
  .title {
    display: grid;
    min-width: 0;
  }
  .title span {
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }
  dl {
    margin: 0;
    display: grid;
    grid-template-columns: repeat(4, 1fr);
    gap: var(--crt-space-2);
  }
  dl div {
    padding: 8px;
    background: var(--crt-surface-2);
    border-radius: var(--crt-radius-md);
  }
  dt {
    font-size: var(--crt-type-label-size);
    color: var(--crt-text-3);
  }
  dd {
    margin: 0;
    font-family: var(--crt-font-mono);
    font-size: var(--crt-type-code-size);
    white-space: nowrap;
    overflow: hidden;
    text-overflow: ellipsis;
  }
  .foot {
    margin-top: auto;
  }
</style>
