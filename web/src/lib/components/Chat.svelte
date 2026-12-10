<script lang="ts">
  import { profileHref, validQuery } from '#lib/profile.ts';
  // In-game chat: read from the console on the panel, sent with tellraw as
  // "[Panel] <you> message". Separate from the raw console.
  import { onMount, tick } from 'svelte';
  import { post, message as errMessage } from '#lib/api.ts';
  import { append, isSystem, type ChatEvent, type ChatMessage } from '#lib/chat.ts';
  import Icon from './Icon.svelte';

  let { serverID }: { serverID: string } = $props();

  let messages = $state<ChatMessage[]>([]);
  let connected = $state(false);
  let canSend = $state(false);
  let canCommand = $state(true);
  let running = $state(false);
  let maxLength = $state(256);
  let input = $state('');
  let sending = $state(false);
  let error = $state('');
  let list = $state<HTMLOListElement>();
  // follow new messages unless the user scrolled up to read
  let follow = true;

  const up = (s: string) => s === 'running' || s === 'starting';

  async function scrollDown() {
    if (!follow) return;
    await tick();
    if (list) list.scrollTop = list.scrollHeight;
  }

  function onscroll() {
    if (!list) return;
    follow = list.scrollHeight - list.scrollTop - list.clientHeight < 24;
  }

  onMount(() => {
    let ws: WebSocket | undefined;
    let closed = false;
    let retry: ReturnType<typeof setTimeout>;
    let fails = 0;
    const connect = () => {
      const proto = location.protocol === 'https:' ? 'wss:' : 'ws:';
      ws = new WebSocket(`${proto}//${location.host}/api/v1/servers/${serverID}/chat`);
      ws.onopen = () => ((connected = true), (fails = 0));
      ws.onmessage = (e) => {
        const ev = JSON.parse(e.data) as ChatEvent;
        if (ev.type === 'history') {
          messages = ev.messages ?? [];
          canSend = ev.can_send;
          canCommand = ev.can_command ?? true;
          running = up(ev.state);
          maxLength = ev.max_length || 256;
          follow = true;
          scrollDown();
        } else if (ev.type === 'message') {
          messages = append(messages, ev.message);
          scrollDown();
        } else if (ev.type === 'state') {
          running = up(ev.state);
          canCommand = ev.can_command ?? true;
        }
      };
      ws.onclose = () => {
        connected = false;
        // 2 s, then slower while it keeps failing (an owner panel that is down), up to 30 s
        if (!closed) retry = setTimeout(connect, Math.min(2000 * 2 ** fails++, 30000));
      };
    };
    connect();
    return () => {
      closed = true;
      clearTimeout(retry);
      ws?.close();
    };
  });

  async function send(e: SubmitEvent) {
    e.preventDefault();
    const text = input.trim();
    if (!text || sending) return;
    sending = true;
    error = '';
    try {
      await post(`/servers/${serverID}/chat`, { text });
      input = '';
      follow = true;
    } catch (err) {
      error = errMessage(err);
    } finally {
      sending = false;
    }
  }

  const disabled = $derived(!connected || !canSend || !running || !canCommand);
  const placeholder = $derived(
    !connected
      ? 'Connecting…'
      : !canSend
        ? 'Read-only: you cannot send chat on this server'
        : !running
          ? 'The server is not running'
          : !canCommand
            ? 'Reconnected after a panel restart: restart the server to send messages'
            : 'Message everyone on the server',
  );
</script>

<div class="chat" class:offline={!connected}>
  <ol class="messages" bind:this={list} {onscroll} aria-live="polite" aria-label="Chat messages">
    {#each messages as m, i (i)}
      {#if isSystem(m)}
        <li class="system {m.kind}">
          <span class="time">{m.time ?? ''}</span>
          <span class="text">{m.text}</span>
        </li>
      {:else}
        <li class="msg {m.kind}">
          <span class="time">{m.time ?? ''}</span>
          <span class="body">
            {#if m.kind === 'panel'}<span class="tag">Panel</span>{/if}
            {#if m.kind === 'me'}
              <span class="text"><em>* {m.name} {m.text}</em></span>
            {:else}
              {#if m.kind === 'chat' && validQuery(m.name)}
                <a class="name" href={profileHref(m.name)} title="Profile of {m.name}">{m.name}</a>
              {:else}
                <span class="name" class:server={m.kind === 'say'}>{m.kind === 'say' ? `[${m.name}]` : m.name}</span>
              {/if}
              <span class="text">{m.text}</span>
            {/if}
            {#if m.unsigned}<span class="unsigned" title="The server logged this message as not secure (unsigned)">not secure</span>{/if}
          </span>
        </li>
      {/if}
    {:else}
      <li class="empty muted">
        {connected ? 'No chat yet. Messages from the console history and new ones show up here.' : 'Connecting…'}
      </li>
    {/each}
  </ol>
  {#if error}<p class="error small" role="alert"><Icon name="alert" size={12} /> {error}</p>{/if}
  <form class="send" onsubmit={send}>
    <input
      bind:value={input}
      maxlength={maxLength}
      {placeholder}
      {disabled}
      autocomplete="off"
      aria-label="Chat message"
    />
    {#if input.length > maxLength - 40}<span class="count small muted">{input.length}/{maxLength}</span>{/if}
    <button class="btn btn--secondary btn--sm" disabled={disabled || sending || !input.trim()}><Icon name="arrow-right" /> Send</button>
  </form>
</div>

<style>
  .chat {
    display: grid;
    grid-template-rows: minmax(0, 1fr) auto auto;
    height: 100%;
    min-height: 0;
    border: 2px solid var(--crt-border);
    border-radius: var(--crt-radius-lg);
    background: var(--crt-surface-1);
    overflow: hidden;
  }
  .messages {
    list-style: none;
    margin: 0;
    padding: var(--crt-space-3) var(--crt-space-4);
    overflow-y: auto;
    min-height: 0;
    display: flex;
    flex-direction: column;
    gap: var(--crt-space-1);
  }
  li {
    display: grid;
    grid-template-columns: 5.5em minmax(0, 1fr);
    gap: var(--crt-space-2);
    align-items: baseline;
    overflow-wrap: anywhere;
  }
  .time {
    font-family: var(--crt-font-mono);
    font-size: var(--crt-type-small-size);
    color: var(--crt-text-3);
  }
  .name {
    font-weight: 700;
    margin-right: var(--crt-space-1);
  }
  a.name {
    color: inherit;
    text-decoration: none;
  }
  a.name:hover {
    text-decoration: underline;
  }
  .name.server {
    color: var(--crt-secondary);
  }
  .msg.panel .name {
    color: var(--crt-status-info);
  }
  .tag {
    font-family: var(--crt-font-mono);
    font-size: var(--crt-type-small-size);
    color: var(--crt-status-info);
    border: 2px solid currentColor;
    border-radius: var(--crt-radius-sm);
    padding: 0 var(--crt-space-1);
    margin-right: var(--crt-space-1);
  }
  .unsigned {
    font-size: var(--crt-type-small-size);
    color: var(--crt-text-3);
    margin-left: var(--crt-space-1);
  }
  .system .text {
    font-size: var(--crt-type-small-size);
    color: var(--crt-text-2);
  }
  .system.death .text {
    color: var(--crt-status-error);
  }
  .system.advancement .text {
    color: var(--crt-accent);
  }
  .empty {
    display: block;
    padding: var(--crt-space-4) 0;
  }
  .error {
    margin: 0;
    padding: var(--crt-space-2) var(--crt-space-4);
    border-top: 2px solid var(--crt-border);
  }
  .send {
    display: flex;
    align-items: center;
    gap: var(--crt-space-2);
    padding: var(--crt-space-2);
    background: var(--crt-surface-2);
    border-top: 2px solid var(--crt-border);
  }
  .send input {
    flex: 1;
    min-height: 36px;
    border-color: transparent;
    background: transparent;
  }
  .send input:focus {
    border-color: var(--crt-accent);
    background: var(--crt-surface-1);
  }
  .offline .messages {
    opacity: 0.6;
  }
</style>
