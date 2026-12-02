<script lang="ts">
  import { onMount } from 'svelte';
  import { get, message, type Server } from '#lib/api.ts';
  import { session } from '#lib/session.svelte.ts';
  import { stateInfo, mb, isUp } from '#lib/servers.ts';
  import { ago } from '#lib/format.ts';
  import Icon from '#lib/components/Icon.svelte';
  import Status from '#lib/components/Status.svelte';
  import PowerButtons from '#lib/components/PowerButtons.svelte';
  import Players from '#lib/components/Players.svelte';
  import BedrockBadge from '#lib/components/BedrockBadge.svelte';
  import { acceptsBedrock } from '#lib/bedrock.ts';

  let servers = $state<Server[]>([]);
  let error = $state('');
  let loaded = $state(false);

  async function load() {
    try {
      servers = await get<Server[]>('/servers');
    } catch (e) {
      error = message(e);
    } finally {
      loaded = true;
    }
  }
  onMount(() => {
    load();
    const t = setInterval(load, 4000);
    return () => clearInterval(t);
  });

  function replace(s: Server) {
    servers = servers.map((x) => (x.id === s.id ? s : x));
  }
</script>

<div class="page-head">
  <div>
    <h1>Servers</h1>
    <p class="muted">Every Minecraft server on every node.</p>
  </div>
  {#if session.isAdmin}
    <div class="row">
      <a class="btn btn--secondary" href="/servers/import"><Icon name="download" /> Import</a>
      <a class="btn btn--primary" href="/servers/new"><Icon name="plus" /> New server</a>
    </div>
  {/if}
</div>

{#if error}<p class="error"><Icon name="alert" size={24} /> {error}</p>{/if}

{#if loaded && servers.length === 0}
  <div class="empty">
    <Icon name="server" size={96} duotone />
    <h2>No servers yet</h2>
    <p>Pick a software, a version and some RAM. It takes about a minute.</p>
    {#if session.isAdmin}<a class="btn btn--primary" href="/servers/new"><Icon name="plus" /> Create your first server</a>{/if}
  </div>
{:else}
  <div class="list">
    {#each servers as s (s.id)}
      <article class="srv" data-state={s.state}>
        <a class="main" href="/servers/{s.id}">
          <Icon name={s.kind === 'proxy' ? 'network' : 'server'} size={36} duotone />
          <div class="title">
            <strong>{s.name} {#if acceptsBedrock(s)}<BedrockBadge short />{/if}</strong>
            <span class="small muted">{s.hostname || 'no hostname'} · {s.node_name}</span>
          </div>
        </a>
        <div class="meta">
          <span class="chip">{s.software} {s.mc_version}</span>
          <span class="chip">{mb(s.memory_mb)}</span>
        </div>
        <div class="state">
          <Status state={stateInfo[s.state].status} label={stateInfo[s.state].label} />
          <span class="sub">
            <Players players={s.players} max={s.max_players} dim={!isUp(s.state)} />
            {#if s.started_at}<span class="small muted">{ago(s.started_at)}</span>{/if}
          </span>
        </div>
        <PowerButtons server={s} compact onchange={replace} onerror={(m) => (error = m)} />
      </article>
    {/each}
  </div>
{/if}

<style>
  .list {
    display: grid;
    gap: var(--crt-space-3);
  }
  .srv {
    display: grid;
    grid-template-columns: minmax(0, 2fr) minmax(0, 1.4fr) minmax(0, 1fr) auto;
    gap: var(--crt-space-4);
    align-items: center;
    padding: var(--crt-space-4) var(--crt-space-5);
    background: var(--crt-surface-1);
    border: 2px solid var(--crt-border);
    border-left-width: 6px;
    border-radius: var(--crt-radius-lg);
  }
  .srv[data-state='running'] {
    border-left-color: var(--crt-status-running);
  }
  .srv[data-state='starting'],
  .srv[data-state='stopping'],
  .srv[data-state='installing'] {
    border-left-color: var(--crt-status-starting);
  }
  .srv[data-state='crashed'],
  .srv[data-state='install_failed'] {
    border-left-color: var(--crt-status-error);
  }
  .main {
    display: flex;
    align-items: center;
    gap: var(--crt-space-3);
    color: var(--crt-text);
    text-decoration: none;
    min-width: 0;
  }
  .main:hover strong {
    text-decoration: underline;
    text-decoration-thickness: 2px;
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
  .meta {
    display: flex;
    gap: 6px;
    flex-wrap: wrap;
  }
  .chip {
    padding: 2px 8px;
    font-family: var(--crt-font-mono);
    font-size: var(--crt-type-code-size);
    background: var(--crt-surface-2);
    border: 2px solid var(--crt-border);
    border-radius: var(--crt-radius-sm);
  }
  .state {
    display: grid;
    gap: 2px;
  }
  .sub {
    display: flex;
    align-items: center;
    gap: var(--crt-space-3);
    flex-wrap: wrap;
  }
  @media (max-width: 900px) {
    .srv {
      grid-template-columns: minmax(0, 1fr) auto;
    }
    .meta {
      display: none;
    }
  }
</style>
