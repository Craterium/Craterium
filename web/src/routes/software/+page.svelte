<script lang="ts">
  import { onMount } from 'svelte';
  import { get, message, type Software } from '#lib/api.ts';
  import Icon from '#lib/components/Icon.svelte';
  import Status from '#lib/components/Status.svelte';

  let items = $state<Software[]>([]);
  let source = $state('');
  let error = $state('');
  let loaded = $state(false);
  let filter = $state('all');
  let q = $state('');

  onMount(async () => {
    try {
      const res = await get<{ source: string; items: Software[] }>('/software');
      items = res.items;
      source = res.source;
    } catch (e) {
      error = message(e);
    } finally {
      loaded = true;
    }
  });

  const categories = $derived(['all', ...new Set(items.map((i) => i.category))]);
  const shown = $derived(
    items.filter(
      (i) => (filter === 'all' || i.category === filter) && (!q || i.name.toLowerCase().includes(q.toLowerCase())),
    ),
  );
  const icons: Record<string, string> = { server: 'server', proxy: 'network', loader: 'mods', hybrid: 'layers' };
</script>

<div class="page-head">
  <div>
    <h1>Software</h1>
    <p class="muted">What your servers can run, from <a href={source} target="_blank" rel="noreferrer">{source || 'the Craterium API'}</a>.</p>
  </div>
</div>

{#if error}<p class="error"><Icon name="alert" size={24} /> {error}</p>{/if}

{#if loaded && !error}
  <div class="row filters">
    <div class="seg" role="group" aria-label="Category">
      {#each categories as c (c)}
        <button class:on={filter === c} onclick={() => (filter = c)}>{c}</button>
      {/each}
    </div>
    <span class="spacer"></span>
    <input class="search" placeholder="Search" bind:value={q} />
  </div>

  <div class="grid">
    {#each shown as s (s.id)}
      <article class="sw" class:off={!s.downloads_available}>
        <div class="top">
          <Icon name={icons[s.category] ?? 'package'} size={36} duotone />
          <div>
            <h3>{s.name}</h3>
            <span class="small muted">{s.category} · {s.license.name || s.license.family}</span>
          </div>
        </div>
        <div class="row small">
          {#if s.downloads_available}
            <Status state="running" label={s.method === 'mirror' ? 'Mirrored' : 'Via upstream'} />
          {:else}
            <Status state="stopped" label="Listed only" />
          {/if}
          {#if s.lifecycle.status !== 'active'}<span class="muted">{s.lifecycle.status}</span>{/if}
        </div>
      </article>
    {/each}
  </div>
{/if}

<style>
  .filters {
    margin-bottom: var(--crt-space-5);
  }
  .search {
    max-width: 240px;
  }
  .grid {
    display: grid;
    grid-template-columns: repeat(auto-fill, minmax(260px, 1fr));
    gap: var(--crt-space-4);
  }
  .sw {
    display: grid;
    gap: var(--crt-space-4);
    padding: var(--crt-space-5);
    background: var(--crt-surface-1);
    border: 2px solid var(--crt-border);
    border-radius: var(--crt-radius-lg);
  }
  .sw.off {
    border-style: dashed;
  }
  .top {
    display: flex;
    gap: var(--crt-space-3);
    align-items: center;
  }
  .seg button {
    text-transform: capitalize;
  }
</style>
