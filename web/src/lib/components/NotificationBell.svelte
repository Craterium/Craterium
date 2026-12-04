<script lang="ts">
  // The bell: unread count, and a dropdown with the newest notifications.
  import { onMount, tick } from 'svelte';
  import { goto } from '$app/navigation';
  import { inbox } from '#lib/inbox.svelte.ts';
  import { session } from '#lib/session.svelte.ts';
  import { ago } from '#lib/format.ts';
  import { severityState, type InboxItem } from '#lib/notifications.ts';
  import Icon from './Icon.svelte';

  let open = $state(false);
  let button = $state<HTMLButtonElement>();
  let panel = $state<HTMLDivElement>();
  let pos = $state({ top: 0, left: 0 });

  onMount(() => inbox.attach());

  function place() {
    if (!button) return;
    const r = button.getBoundingClientRect();
    const w = Math.min(400, window.innerWidth - 32);
    // under the bell, kept on screen with a 16 px margin
    pos = { top: r.bottom + 8, left: Math.max(16, Math.min(r.left, window.innerWidth - w - 16)) };
  }

  async function toggle() {
    open = !open;
    if (open) {
      place();
      inbox.load();
      await tick();
      panel?.focus();
    }
  }

  function close() {
    open = false;
  }

  function onWindowClick(e: MouseEvent) {
    if (!open) return;
    const t = e.target as Node;
    if (panel?.contains(t) || button?.contains(t)) return;
    close();
  }

  function onKey(e: KeyboardEvent) {
    if (open && e.key === 'Escape') {
      close();
      button?.focus();
    }
  }

  function openItem(n: InboxItem) {
    if (!n.read_at) inbox.markRead([n.id]);
    if (n.link) {
      close();
      goto(n.link);
    }
  }

  // the sidebar is its own stacking context: render the dropdown at the end of body
  function portal(node: HTMLElement) {
    document.body.appendChild(node);
    return { destroy: () => node.remove() };
  }

  const label = $derived(inbox.unread ? `Notifications, ${inbox.unread} unread` : 'Notifications');
</script>

<svelte:window onclick={onWindowClick} onkeydown={onKey} onresize={() => open && place()} />

<button
  bind:this={button}
  class="btn btn--ghost bell"
  class:on={open}
  onclick={toggle}
  aria-label={label}
  aria-expanded={open}
  aria-haspopup="dialog"
  title={label}
>
  <Icon name="bell" size={24} />
  {#if inbox.unread}<span class="count" aria-hidden="true">{inbox.unread > 99 ? '99+' : inbox.unread}</span>{/if}
</button>

{#if open}
  <div class="panel" use:portal bind:this={panel} role="dialog" aria-label="Notifications" tabindex="-1" style:top="{pos.top}px" style:left="{pos.left}px">
    <header>
      <h2>Notifications</h2>
      <button class="btn btn--ghost btn--sm" onclick={() => inbox.markAllRead()} disabled={!inbox.unread}>
        <Icon name="check" size={24} /> Mark all read
      </button>
    </header>
    <div class="list">
      {#if inbox.error}
        <p class="error"><Icon name="alert" size={24} /> {inbox.error}</p>
      {:else if !inbox.items.length && inbox.loading}
        <p class="none muted">Loading…</p>
      {:else if !inbox.items.length}
        <div class="none">
          <Icon name="bell" size={36} duotone />
          <p class="muted">Nothing yet. Crashes, failed backups and offline nodes show up here.</p>
        </div>
      {:else}
        <ul>
          {#each inbox.items as n (n.id)}
            <li class:unread={!n.read_at}>
              <button class="item" onclick={() => openItem(n)} style:--c="var(--crt-status-{severityState(n.severity)})">
                <span class="glyph"><Icon name="status-{severityState(n.severity)}" size={12} /></span>
                <span class="text">
                  <strong>{n.title}</strong>
                  {#if n.body}<span class="body small muted">{n.body}</span>{/if}
                  <span class="meta small">{ago(n.created_at)}{#if n.count > 1}{' · '}{n.count} times{/if}</span>
                </span>
                {#if !n.read_at}<span class="dot" title="Unread"></span>{/if}
              </button>
            </li>
          {/each}
        </ul>
        {#if inbox.more}
          <button class="btn btn--ghost btn--sm more" onclick={() => inbox.loadMore()} disabled={inbox.loading}>Show older</button>
        {/if}
      {/if}
    </div>
    {#if session.isAdmin}
      <footer>
        <a href="/settings#notifications" onclick={close}><Icon name="settings" size={24} /> Notification settings</a>
      </footer>
    {/if}
  </div>
{/if}

<style>
  .bell {
    position: relative;
    min-height: 40px;
    padding: 4px 8px;
  }
  .bell.on {
    background: var(--crt-surface-2);
    border-color: var(--crt-border);
  }
  .count {
    position: absolute;
    top: 0;
    right: -2px;
    min-width: 20px;
    height: 20px;
    padding: 0 4px;
    display: grid;
    place-items: center;
    background: var(--crt-status-error);
    color: var(--crt-bg);
    border: 2px solid var(--crt-surface-1);
    font-family: var(--crt-font-mono);
    font-size: 11px;
    font-weight: 700;
    line-height: 1;
  }
  .panel {
    position: fixed;
    z-index: 50;
    width: min(400px, calc(100vw - 32px));
    max-height: min(560px, calc(100vh - 96px));
    display: flex;
    flex-direction: column;
    background: var(--crt-surface-1);
    border: 2px solid var(--crt-border-strong);
    border-radius: var(--crt-radius-lg);
    box-shadow: 8px 8px 0 0 rgba(0, 0, 0, 0.45);
    overflow: hidden;
  }
  .panel:focus {
    outline: none;
  }
  header {
    display: flex;
    align-items: center;
    gap: var(--crt-space-2);
    padding: var(--crt-space-2) var(--crt-space-2) var(--crt-space-2) var(--crt-space-4);
    background: var(--crt-surface-2);
    border-bottom: 2px solid var(--crt-border);
  }
  header h2 {
    flex: 1;
    font-size: var(--crt-type-h3-size);
    line-height: var(--crt-type-h3-line);
  }
  .list {
    overflow-y: auto;
    min-height: 0;
  }
  ul {
    list-style: none;
    margin: 0;
    padding: 0;
  }
  li + li {
    border-top: 2px solid var(--crt-border);
  }
  .item {
    width: 100%;
    display: grid;
    grid-template-columns: 12px minmax(0, 1fr) auto;
    gap: var(--crt-space-3);
    align-items: start;
    padding: var(--crt-space-3) var(--crt-space-4);
    background: none;
    border: 0;
    color: var(--crt-text);
    font: inherit;
    text-align: left;
    cursor: pointer;
  }
  .item:hover {
    background: var(--crt-surface-2);
  }
  .item:focus-visible {
    outline-offset: -2px;
  }
  .unread .item {
    box-shadow: inset 4px 0 0 0 var(--c);
  }
  .glyph {
    padding-top: 5px;
    color: var(--c);
  }
  .text {
    display: grid;
    gap: 2px;
    min-width: 0;
  }
  .text strong {
    font-weight: 500;
    overflow-wrap: anywhere;
  }
  .unread .text strong {
    font-weight: 700;
  }
  .body {
    display: -webkit-box;
    -webkit-line-clamp: 2;
    line-clamp: 2;
    -webkit-box-orient: vertical;
    overflow: hidden;
    white-space: pre-line;
    overflow-wrap: anywhere;
  }
  .meta {
    color: var(--crt-text-3);
  }
  .dot {
    width: 8px;
    height: 8px;
    margin-top: 7px;
    background: var(--crt-accent);
  }
  .none {
    display: grid;
    justify-items: center;
    gap: var(--crt-space-3);
    padding: var(--crt-space-6) var(--crt-space-5);
    text-align: center;
  }
  .error {
    margin: var(--crt-space-3);
  }
  .more {
    width: 100%;
    border-top: 2px solid var(--crt-border);
    border-radius: 0;
  }
  footer {
    padding: var(--crt-space-2) var(--crt-space-4);
    border-top: 2px solid var(--crt-border);
    background: var(--crt-surface-2);
  }
  footer a {
    display: inline-flex;
    align-items: center;
    gap: 8px;
    font-weight: 500;
    font-size: var(--crt-type-small-size);
  }
</style>
