<script lang="ts">
  // Create a node, show the install command, and wait until the agent dials in.
  import { onDestroy } from 'svelte';
  import { get, post, message, type Node, type ConnectInfo } from '#lib/api.ts';
  import Modal from './Modal.svelte';
  import Icon from './Icon.svelte';
  import CopyBlock from './CopyBlock.svelte';
  import Status from './Status.svelte';

  let { open = $bindable(false), oncreated }: { open?: boolean; oncreated?: (n: Node) => void } = $props();

  let name = $state('');
  let busy = $state(false);
  let error = $state('');
  let created = $state<{ node: Node; connect: ConnectInfo } | null>(null);
  let live = $state<Node | null>(null);
  let tab = $state<'docker' | 'binary'>('docker');
  let poll: ReturnType<typeof setInterval> | undefined;

  async function create(e: SubmitEvent) {
    e.preventDefault();
    busy = true;
    error = '';
    try {
      created = await post('/nodes', { name });
      live = created!.node;
      oncreated?.(created!.node);
      poll = setInterval(async () => {
        try {
          live = await get<Node>('/nodes/' + created!.node.id);
          if (live.online) clearInterval(poll);
        } catch {
          // keep polling
        }
      }, 2000);
    } catch (e) {
      error = message(e);
    } finally {
      busy = false;
    }
  }

  function reset() {
    clearInterval(poll);
    if (live) oncreated?.(live);
    created = live = null;
    name = '';
    error = '';
  }
  onDestroy(() => clearInterval(poll));
</script>

<Modal bind:open title={created ? `Install the agent on ${created.node.name}` : 'Add a node'} icon="nodes" wide onclose={reset}>
  {#if !created}
    <p class="muted">
      A node is a machine that runs servers. A small agent on it dials out to this panel, so the machine needs no open ports.
    </p>
    <form id="node-form" class="stack" onsubmit={create}>
      <label class="field">
        <span>Node name</span>
        <input bind:value={name} maxlength="48" placeholder="e.g. basement-pc" required />
      </label>
    </form>
  {:else}
    <div class="tabs" role="tablist">
      <button role="tab" type="button" aria-selected={tab === 'docker'} class:on={tab === 'docker'} onclick={() => (tab = 'docker')}>
        Docker
      </button>
      <button role="tab" type="button" aria-selected={tab === 'binary'} class:on={tab === 'binary'} onclick={() => (tab = 'binary')}>
        Binary
      </button>
    </div>
    <CopyBlock label="Run on the new machine" text={tab === 'docker' ? created.connect.docker : created.connect.binary} />
    <p class="hint">This token is shown only once. Lost it? Create a new one from the node's menu.</p>

    <div class="waiting" class:online={live?.online} aria-live="polite">
      {#if live?.online}
        <Status state="running" label="Online" />
        <span class="small muted">
          {live.info.hostname} · {live.info.os}/{live.info.arch} · {live.info.cpus} CPUs ·
          {live.info.docker?.available ? `Docker ${live.info.docker.version}` : 'no Docker'}
        </span>
      {:else}
        <Status state="starting" label="Waiting for the agent" />
        <span class="small muted">Run the command. This updates by itself.</span>
      {/if}
    </div>
  {/if}
  {#if error}<p class="error" role="alert"><Icon name="alert" size={24} /> {error}</p>{/if}

  {#snippet actions()}
    {#if !created}
      <button type="button" class="btn btn--ghost" onclick={() => (open = false)}>Cancel</button>
      <button form="node-form" class="btn btn--primary" disabled={busy}>Create node</button>
    {:else}
      <button type="button" class="btn {live?.online ? 'btn--primary' : 'btn--secondary'}" onclick={() => (open = false)}>
        {live?.online ? 'Done' : 'Close, finish later'}
      </button>
    {/if}
  {/snippet}
</Modal>

<style>
  .tabs {
    display: inline-flex;
    gap: 4px;
    padding: 4px;
    justify-self: start;
    background: var(--crt-surface-2);
    border: 2px solid var(--crt-border);
    border-radius: var(--crt-radius-md);
  }
  .tabs button {
    font: inherit;
    font-size: var(--crt-type-small-size);
    font-weight: 600;
    padding: 4px 14px;
    border: 0;
    border-radius: var(--crt-radius-sm);
    background: none;
    color: var(--crt-text-2);
    cursor: pointer;
  }
  .tabs button.on {
    background: var(--crt-surface-3);
    color: var(--crt-text);
  }
  .waiting {
    display: flex;
    flex-wrap: wrap;
    gap: var(--crt-space-2) var(--crt-space-4);
    align-items: center;
    padding: var(--crt-space-4);
    border: 2px dashed var(--crt-border-strong);
    border-radius: var(--crt-radius-md);
  }
  .waiting.online {
    border-style: solid;
    border-color: var(--crt-status-running);
  }
</style>
