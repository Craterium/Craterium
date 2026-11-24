<script lang="ts">
  import { page } from '$app/state';
  import { goto } from '$app/navigation';
  import { onMount } from 'svelte';
  import { get, post, patch, del, message, type Node, type ConnectInfo } from '#lib/api.ts';
  import { session } from '#lib/session.svelte.ts';
  import { NodeStats } from '#lib/nodestats.svelte.ts';
  import { ago, bytes } from '#lib/format.ts';
  import Icon from '#lib/components/Icon.svelte';
  import Status from '#lib/components/Status.svelte';
  import Chart from '#lib/components/Chart.svelte';
  import UsageBar from '#lib/components/UsageBar.svelte';
  import Modal from '#lib/components/Modal.svelte';
  import CopyBlock from '#lib/components/CopyBlock.svelte';

  const id = $derived(page.params.id!);
  let node = $state<Node | null>(null);
  let error = $state('');
  let stats = $state<NodeStats | null>(null);

  let renameOpen = $state(false);
  let newName = $state('');
  let tokenOpen = $state(false);
  let connect = $state<ConnectInfo | null>(null);
  let deleteOpen = $state(false);
  let busy = $state(false);
  let dialogError = $state('');

  async function load() {
    try {
      node = await get<Node>('/nodes/' + id);
    } catch (e) {
      error = message(e);
    }
  }

  onMount(() => {
    load();
    stats = new NodeStats(id);
    const stop = stats.start();
    const t = setInterval(load, 10_000);
    return () => {
      stop();
      clearInterval(t);
    };
  });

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

  const pct = (v: number) => `${v.toFixed(0)}%`;
</script>

{#if node}
  <div class="page-head">
    <div>
      <p class="crumb small"><a href="/nodes">Nodes</a> /</p>
      <h1 class="row">
        {node.name}
        {#if node.local}<span class="tag">This machine</span>{/if}
      </h1>
      <p class="row muted">
        {#if node.online}<Status state="running" label="Online" />{:else}<Status state="stopped" label="Offline" />{/if}
        <span>{node.info.hostname} · {node.info.os}/{node.info.arch}</span>
        <span>· {node.online ? 'up since ' + ago(node.connected_since) : 'last seen ' + ago(node.last_seen_at)}</span>
      </p>
    </div>
    {#if session.isAdmin}
      <div class="row">
        <button class="btn btn--secondary btn--sm" onclick={() => ((newName = node!.name), (renameOpen = true))}>
          <Icon name="edit" /> Rename
        </button>
        {#if !node.local}
          <button class="btn btn--secondary btn--sm" onclick={() => ((connect = null), (tokenOpen = true))}>
            <Icon name="key" /> New token
          </button>
          <button class="btn btn--danger btn--sm" onclick={() => (deleteOpen = true)}><Icon name="trash" /> Delete</button>
        {/if}
      </div>
    {/if}
  </div>

  {#if error}<p class="error"><Icon name="alert" size={24} /> {error}</p>{/if}

  <div class="cols">
    <section class="card">
      <div class="row">
        <h2>Usage</h2>
        <span class="spacer"></span>
        {#if stats}
          <div class="seg" role="group" aria-label="Time range">
            {#each ['15m', '1h', '6h', '24h'] as const as r (r)}
              <button class:on={stats.range === r} onclick={() => ((stats!.range = r), stats!.load())}>{r}</button>
            {/each}
          </div>
        {/if}
      </div>
      {#if stats && stats.points.length > 1}
        <Chart times={stats.times} series={[{ label: 'CPU', color: 'var(--crt-accent)', values: stats.cpu, format: pct }]} max={100} height={180} />
        <Chart
          times={stats.times}
          series={[{ label: 'RAM', color: 'var(--crt-status-info)', values: stats.mem, format: (v) => bytes(v) }]}
          max={stats.latest?.mem_total}
          height={180}
        />
      {:else if node.local}
        <p class="muted">Collecting data. The first points show up after about 20 seconds.</p>
      {:else}
        <p class="muted">Metrics for remote nodes arrive with the agent.</p>
      {/if}
    </section>

    <div class="stack">
      <section class="card">
        <h2>Hardware</h2>
        <dl class="facts">
          <dt>CPU</dt><dd>{node.info.cpus ?? '–'} cores</dd>
          <dt>RAM</dt><dd>{bytes(node.info.memory_bytes)}</dd>
          <dt>Disk</dt><dd>{bytes(node.info.disk_bytes)}</dd>
          <dt>Docker</dt><dd>{node.info.docker?.available ? node.info.docker.version : 'not available'}</dd>
          <dt>Java</dt>
          <dd>{node.info.java?.length ? node.info.java.map((j) => `${j.major} (${j.version})`).join(', ') : 'none found'}</dd>
          <dt>Agent</dt><dd>{node.agent_version || '–'}</dd>
        </dl>
      </section>
      {#if stats?.latest}
        <section class="card">
          <h2>Storage</h2>
          <UsageBar
            total={stats.latest.disk_total}
            segments={[{ label: 'Used', value: stats.latest.disk_used, color: 'var(--crt-secondary)' }]}
            format={(v) => bytes(v)}
          />
        </section>
      {/if}
    </div>
  </div>

  <Modal bind:open={renameOpen} title="Rename node" icon="edit">
    <form
      id="rename-form"
      class="stack"
      onsubmit={(e) => (
        e.preventDefault(),
        act(async () => {
          node = await patch<Node>('/nodes/' + id, { name: newName });
          renameOpen = false;
        })
      )}
    >
      <label class="field"><span>Name</span><input bind:value={newName} maxlength="48" required /></label>
    </form>
    {#if dialogError}<p class="error"><Icon name="alert" size={24} /> {dialogError}</p>{/if}
    {#snippet actions()}
      <button class="btn btn--ghost" onclick={() => (renameOpen = false)}>Cancel</button>
      <button form="rename-form" class="btn btn--primary" disabled={busy}>Save</button>
    {/snippet}
  </Modal>

  <Modal bind:open={tokenOpen} title="New agent token" icon="key" wide>
    {#if connect}
      <CopyBlock label="Run on {node.name}" text={connect.docker} />
      <p class="hint">The old token stopped working and the agent was disconnected.</p>
    {:else}
      <p>This disconnects the running agent. It needs the new token to come back online.</p>
    {/if}
    {#if dialogError}<p class="error"><Icon name="alert" size={24} /> {dialogError}</p>{/if}
    {#snippet actions()}
      {#if connect}
        <button class="btn btn--primary" onclick={() => (tokenOpen = false)}>Done</button>
      {:else}
        <button class="btn btn--ghost" onclick={() => (tokenOpen = false)}>Cancel</button>
        <button
          class="btn btn--danger"
          disabled={busy}
          onclick={() =>
            act(async () => {
              connect = (await post<{ connect: ConnectInfo }>(`/nodes/${id}/token`)).connect;
            })}
        >
          Replace token
        </button>
      {/if}
    {/snippet}
  </Modal>

  <Modal bind:open={deleteOpen} title="Delete {node.name}?" icon="trash">
    <p>The agent is disconnected and its token stops working. Servers must be moved or deleted first.</p>
    {#if dialogError}<p class="error"><Icon name="alert" size={24} /> {dialogError}</p>{/if}
    {#snippet actions()}
      <button class="btn btn--ghost" onclick={() => (deleteOpen = false)}>Cancel</button>
      <button
        class="btn btn--danger"
        disabled={busy}
        onclick={() =>
          act(async () => {
            await del('/nodes/' + id);
            goto('/nodes');
          })}
      >
        Delete node
      </button>
    {/snippet}
  </Modal>
{:else if error}
  <p class="error"><Icon name="alert" size={24} /> {error}</p>
{/if}

<style>
  .crumb a {
    color: var(--crt-text-2);
  }
  .tag {
    padding: 0 8px;
    font-size: var(--crt-type-label-size);
    line-height: 24px;
    font-weight: 600;
    letter-spacing: 0;
    background: var(--crt-palette-moss);
    color: var(--crt-palette-moldavite);
    border-radius: var(--crt-radius-sm);
  }
  .cols {
    display: grid;
    grid-template-columns: minmax(0, 2fr) minmax(0, 1fr);
    gap: var(--crt-space-5);
  }
  @media (max-width: 1100px) {
    .cols {
      grid-template-columns: minmax(0, 1fr);
    }
  }
  .facts {
    margin: 0;
    display: grid;
    grid-template-columns: auto minmax(0, 1fr);
    gap: var(--crt-space-2) var(--crt-space-5);
  }
  .facts dt {
    color: var(--crt-text-3);
    font-size: var(--crt-type-small-size);
  }
  .facts dd {
    margin: 0;
    font-family: var(--crt-font-mono);
    font-size: var(--crt-type-code-size);
    overflow-wrap: anywhere;
  }
</style>
