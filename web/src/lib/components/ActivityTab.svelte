<script lang="ts">
  // Who did what on this server, newest first, filtered by what the user may see.
  import { get, message } from '#lib/api.ts';
  import { ago } from '#lib/format.ts';
  import { GROUP_LABELS, actionLabel, activityPath, type ActivityEntry, type ActivityPage } from '#lib/activity.ts';
  import Icon from './Icon.svelte';

  let { serverID }: { serverID: string } = $props();

  let group = $state('');
  let entries = $state<ActivityEntry[]>([]);
  let groups = $state<string[]>([]);
  let next = $state('');
  let loading = $state(false);
  let error = $state('');

  async function load(more = false) {
    loading = true;
    error = '';
    try {
      const p = await get<ActivityPage>(activityPath(serverID, group, more ? next : ''));
      entries = more ? [...entries, ...p.entries] : p.entries;
      next = p.next;
      groups = p.groups;
    } catch (e) {
      error = message(e);
    } finally {
      loading = false;
    }
  }

  $effect(() => {
    void serverID;
    void group;
    load();
  });

  const full = (iso: string) => new Date(iso).toLocaleString();
</script>

<section class="card">
  <header class="row head">
    <Icon name="activity" size={36} duotone />
    <h2 class="grow">Activity</h2>
    <button class="btn btn--ghost btn--sm" onclick={() => load()} disabled={loading}><Icon name="refresh" /> Refresh</button>
  </header>
  <p class="small muted">What people and the panel did on this server, newest first. You see the kinds of activity your rights on this server cover.</p>

  {#if groups.length > 1}
    <div class="filters" role="group" aria-label="Filter">
      <button type="button" class="chip" class:on={group === ''} onclick={() => (group = '')}>All</button>
      {#each groups as g (g)}
        <button type="button" class="chip" class:on={group === g} onclick={() => (group = g)}>{GROUP_LABELS[g] ?? g}</button>
      {/each}
    </div>
  {/if}

  {#if error}<p class="error"><Icon name="alert" size={24} /> {error}</p>{/if}

  {#if entries.length}
    <ol class="log">
      {#each entries as e (e.cursor)}
        <li>
          <time datetime={e.at} title={full(e.at)} class="small muted">{ago(e.at)}</time>
          <span class="who">{e.user_name || 'Panel'}</span>
          <span class="what">
            <strong>{actionLabel(e.action)}</strong>
            {#if e.detail}<code class="detail">{e.detail}</code>{/if}
          </span>
        </li>
      {/each}
    </ol>
    {#if next}
      <button class="btn btn--secondary" onclick={() => load(true)} disabled={loading}>Load more</button>
    {/if}
  {:else if !loading && !error}
    <p class="muted">Nothing yet.</p>
  {/if}
</section>

<style>
  .head {
    align-items: center;
  }
  .grow {
    flex: 1;
  }
  .filters {
    display: flex;
    flex-wrap: wrap;
    gap: 6px;
  }
  .chip {
    font: inherit;
    font-size: var(--crt-type-small-size);
    padding: 4px 10px;
    border: var(--crt-border-width) solid var(--crt-border);
    border-radius: var(--crt-radius-md);
    background: var(--crt-surface-1);
    color: var(--crt-text);
    cursor: pointer;
  }
  .chip.on {
    background: var(--crt-accent);
    border-color: var(--crt-accent);
    color: var(--crt-on-accent);
  }
  .log {
    list-style: none;
    margin: 0;
    padding: 0;
    display: grid;
  }
  .log li {
    display: grid;
    grid-template-columns: 120px 160px minmax(0, 1fr);
    gap: var(--crt-space-3);
    align-items: baseline;
    padding: 8px 0;
    border-bottom: var(--crt-border-width) solid var(--crt-border);
  }
  .log li:last-child {
    border-bottom: 0;
  }
  .who {
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }
  .what {
    display: flex;
    flex-wrap: wrap;
    gap: 4px 10px;
    align-items: baseline;
    min-width: 0;
  }
  .detail {
    font-size: var(--crt-type-code-size);
    color: var(--crt-text-2);
    overflow-wrap: anywhere;
  }
  @media (max-width: 700px) {
    .log li {
      grid-template-columns: minmax(0, 1fr) auto;
    }
    .log li .what {
      grid-column: 1 / -1;
    }
    time {
      order: 2;
    }
  }
</style>
