<script lang="ts">
  // Live server console: xterm.js for output, a plain input for commands.
  import { onMount } from 'svelte';
  import { Terminal } from '@xterm/xterm';
  import { FitAddon } from '@xterm/addon-fit';
  import '@xterm/xterm/css/xterm.css';
  import type { ServerState } from '#lib/api.ts';
  import type { InstallStep } from './InstallProgress.svelte';
  import Icon from './Icon.svelte';

  let {
    serverID,
    onstate,
    oninstall,
  }: { serverID: string; onstate?: (s: ServerState) => void; oninstall?: (steps: InstallStep[]) => void } = $props();

  let host = $state<HTMLDivElement>();
  let input = $state('');
  let connected = $state(false);
  let canWrite = $state(false);
  let canCommand = $state(true);
  let history: string[] = [];
  let hpos = -1;
  let ws: WebSocket | undefined;

  function token(name: string): string {
    return getComputedStyle(document.documentElement).getPropertyValue(name).trim();
  }

  onMount(() => {
    const term = new Terminal({
      convertEol: true,
      disableStdin: true,
      cursorBlink: false,
      cursorStyle: 'bar',
      cursorInactiveStyle: 'none',
      fontFamily: '"Fragment Mono", ui-monospace, monospace',
      fontSize: 13,
      lineHeight: 1.35,
      scrollback: 5000,
      theme: {
        background: token('--crt-surface-1'),
        foreground: token('--crt-text'),
        selectionBackground: token('--crt-selection'),
        cursor: token('--crt-surface-1'),
        green: token('--crt-accent'),
        yellow: token('--crt-secondary'),
        red: token('--crt-status-error'),
        blue: token('--crt-status-info'),
      },
    });
    const fit = new FitAddon();
    term.loadAddon(fit);
    term.open(host!);
    // fit, but keep a little room for the scrollbar so lines never hide under it
    const resize = () => {
      const d = fit.proposeDimensions();
      if (d && d.cols > 4 && d.rows > 2) term.resize(d.cols - 2, d.rows);
    };
    resize();
    const ro = new ResizeObserver(resize);
    ro.observe(host!);

    let closed = false;
    let retry: ReturnType<typeof setTimeout>;
    const connect = () => {
      const proto = location.protocol === 'https:' ? 'wss:' : 'ws:';
      ws = new WebSocket(`${proto}//${location.host}/api/v1/servers/${serverID}/console`);
      ws.onopen = () => (connected = true);
      ws.onmessage = (e) => {
        const msg = JSON.parse(e.data);
        if (msg.type === 'history') {
          term.reset();
          for (const l of msg.lines ?? []) term.writeln(l);
          canWrite = msg.can_write;
          canCommand = msg.can_command ?? true;
          onstate?.(msg.state);
          oninstall?.(msg.install ?? []);
        } else if (msg.type === 'line') {
          term.writeln(msg.line);
        } else if (msg.type === 'state') {
          onstate?.(msg.state);
          if (msg.state === 'stopped' || msg.state === 'starting') canCommand = true;
        } else if (msg.type === 'install') {
          oninstall?.(msg.install ?? []);
        }
      };
      ws.onclose = () => {
        connected = false;
        if (!closed) retry = setTimeout(connect, 2000);
      };
    };
    connect();

    return () => {
      closed = true;
      clearTimeout(retry);
      ws?.close();
      ro.disconnect();
      term.dispose();
    };
  });

  function send(e: SubmitEvent) {
    e.preventDefault();
    const line = input.trim();
    if (!line || !ws || ws.readyState !== WebSocket.OPEN) return;
    ws.send(JSON.stringify({ type: 'command', line }));
    if (history.at(-1) !== line) history.push(line);
    hpos = -1;
    input = '';
  }

  function keys(e: KeyboardEvent) {
    if (e.key === 'ArrowUp' && history.length) {
      e.preventDefault();
      hpos = hpos < 0 ? history.length - 1 : Math.max(0, hpos - 1);
      input = history[hpos];
    } else if (e.key === 'ArrowDown' && hpos >= 0) {
      e.preventDefault();
      hpos = hpos + 1 < history.length ? hpos + 1 : -1;
      input = hpos < 0 ? '' : history[hpos];
    }
  }
</script>

<div class="console" class:offline={!connected}>
  <div class="term"><div class="host" bind:this={host}></div></div>
  <form class="cmd" onsubmit={send}>
    <span class="prompt" aria-hidden="true">&gt;</span>
    <input
      bind:value={input}
      onkeydown={keys}
      placeholder={!connected
        ? 'Connecting…'
        : !canWrite
          ? 'Read-only: you cannot send commands on this server'
          : !canCommand
            ? 'Reconnected after a panel restart: restart the server to send commands'
            : 'Type a command, e.g. say hello'}
      disabled={!connected || !canWrite || !canCommand}
      autocomplete="off"
      spellcheck="false"
      aria-label="Console command"
    />
    <button class="btn btn--secondary btn--sm" disabled={!connected || !canWrite || !canCommand || !input.trim()}>
      <Icon name="arrow-right" /> Send
    </button>
  </form>
</div>

<style>
  .console {
    display: grid;
    grid-template-rows: minmax(0, 1fr) auto;
    height: 100%;
    min-height: 0;
    border: 2px solid var(--crt-border);
    border-radius: var(--crt-radius-lg);
    background: var(--crt-surface-1);
    overflow: hidden;
  }
  .term {
    min-height: 0;
    padding: var(--crt-space-3) var(--crt-space-2) var(--crt-space-3) var(--crt-space-4);
  }
  .host {
    height: 100%;
    width: 100%;
  }
  .term :global(.xterm-viewport) {
    background: var(--crt-surface-1) !important;
  }
  .cmd {
    display: flex;
    align-items: center;
    gap: var(--crt-space-2);
    padding: var(--crt-space-2);
    background: var(--crt-surface-2);
    border-top: 2px solid var(--crt-border);
  }
  .prompt {
    font-family: var(--crt-font-mono);
    color: var(--crt-accent);
    padding-left: var(--crt-space-2);
  }
  .cmd input {
    flex: 1;
    min-height: 36px;
    font-family: var(--crt-font-mono);
    font-size: var(--crt-type-code-size);
    border-color: transparent;
    background: transparent;
  }
  .cmd input:focus {
    border-color: var(--crt-accent);
    background: var(--crt-surface-1);
  }
  .offline .term {
    opacity: 0.6;
  }
</style>
