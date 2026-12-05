<script lang="ts">
  import { patch, message, type Server, type WakeMode } from '#lib/api.ts';
  import Icon from '#lib/components/Icon.svelte';
  import Status from '#lib/components/Status.svelte';
  import MotdPreview from '#lib/components/MotdPreview.svelte';

  let { server, onsaved }: { server: Server; onsaved: (s: Server) => void } = $props();

  // a form copy, filled once: the page reloads the server every 5 s
  let sleep = $state(false);
  let wake = $state<WakeMode>('limbo');
  let idle = $state(30);
  let motd = $state('');
  let opLogs = $state(true);
  let mark = $state(true);
  let busy = $state(false);
  let saved = $state(false);
  let error = $state('');
  let loadedFor = '';
  $effect.pre(() => {
    if (loadedFor === server.id) return;
    loadedFor = server.id;
    sleep = server.sleep;
    wake = server.wake_mode;
    idle = server.idle_minutes;
    motd = server.offline_motd;
    opLogs = server.limbo_op_logs;
    mark = server.limbo_watermark;
  });

  const proxyOff = $derived(server.players < 0);
  // the limbo is a vanilla server: Forge and NeoForge clients with server-side mods refuse it
  // (gameproxy.LimboUnsupported); the proxy holds those players instead
  const noLimbo = $derived(server.software === 'forge' || server.software === 'neoforge');
  const loaderName = $derived(server.software === 'forge' ? 'Forge' : 'NeoForge');
  const dirty = $derived(sleep !== server.sleep || wake !== server.wake_mode || idle !== server.idle_minutes || motd !== server.offline_motd || opLogs !== server.limbo_op_logs || mark !== server.limbo_watermark);
  const defaultMotd = $derived(sleep ? `&7${server.name} is sleeping.\n&aJoin to wake it up.` : `&c${server.name} is offline.`);

  const modes: { id: WakeMode; label: string; text: string }[] = [
    {
      id: 'limbo',
      label: 'Limbo world',
      text: 'Players wait in an empty world with the start-up progress on screen and move to the server once it is up. Needs Minecraft 1.20.5 or newer; older clients and Bedrock players wait like Hold.',
    },
    { id: 'hold', label: 'Hold', text: 'The client shows "Joining world…" until the server is up. Simple, but the client gives up after about 30 seconds.' },
    { id: 'kick', label: 'Kick', text: 'Players are disconnected with "starting, join again in a moment" and rejoin by hand.' },
  ];

  async function save(e: SubmitEvent) {
    e.preventDefault();
    busy = true;
    error = '';
    try {
      const s = await patch<Server>('/servers/' + server.id, { sleep, wake_mode: wake, idle_minutes: idle, offline_motd: motd, limbo_op_logs: opLogs, limbo_watermark: mark });
      onsaved(s);
      saved = true;
      setTimeout(() => (saved = false), 2000);
    } catch (err) {
      error = message(err);
    } finally {
      busy = false;
    }
  }
</script>

<form class="card" onsubmit={save}>
  <h2><Icon name="moon" /> Sleep</h2>
  {#if proxyOff}
    <p class="note small"><Icon name="info" /> The built-in proxy is off (<code>[proxy] enabled</code> in the panel config). Sleep needs it.</p>
  {/if}

  <label class="toggle">
    <input type="checkbox" role="switch" bind:checked={sleep} />
    <span>
      <strong>Stop when nobody plays, start when someone joins</strong>
      <span class="hint block">Saves memory and CPU for servers that are empty most of the time. With the whitelist on, only whitelisted players and operators can wake the server.</span>
    </span>
  </label>

  <fieldset disabled={!sleep}>
    <label class="field">
      <span>Stop after</span>
      <div class="row">
        <input type="number" bind:value={idle} min="1" max="1440" required class="mins" />
        <span class="muted">minutes without players</span>
      </div>
    </label>

    <div class="field" role="radiogroup" aria-label="When a player joins a sleeping server">
      <span>When a player joins</span>
      {#each modes as m (m.id)}
        <label class="mode" class:on={wake === m.id} class:off={m.id === 'limbo' && noLimbo}>
          <input type="radio" name="wake" value={m.id} bind:group={wake} disabled={m.id === 'limbo' && noLimbo && wake !== 'limbo'} />
          <span>
            <strong>{m.label}</strong>{#if m.id === 'limbo'} <span class="tag">{noLimbo ? 'Not for ' + loaderName : 'Default'}</span>{/if}
            <span class="hint block">{m.text}</span>
            {#if m.id === 'limbo' && noLimbo}
              <span class="hint block warn"
                >{loaderName} clients with mods that need {loaderName} on the server refuse the limbo, which is a vanilla server.
                Players of this server are held instead{wake === 'limbo' ? ' (this setting acts like Hold)' : ''}.</span>
            {/if}
          </span>
        </label>
      {/each}
    </div>

    <label class="toggle" class:off={wake !== 'limbo' || noLimbo}>
      <input type="checkbox" role="switch" bind:checked={opLogs} disabled={wake !== 'limbo' || noLimbo} />
      <span>
        <strong>Show ops the console while they wait</strong>
        <span class="hint block"
          >Operators (level 4 in <code>ops.json</code>) waiting in the limbo see the start-up log in chat. The limbo first checks their Minecraft account with
          Mojang, so someone using an op's name sees nothing. Only for online-mode servers.</span
        >
      </span>
    </label>
    <label class="toggle" class:off={wake !== 'limbo' || noLimbo}>
      <input type="checkbox" role="switch" bind:checked={mark} disabled={wake !== 'limbo' || noLimbo} />
      <span>
        <strong>Show "craterium.app" in the limbo</strong>
        <span class="hint block">A small line in the tab list and the waiting dialog.</span>
      </span>
    </label>
  </fieldset>

  <label class="field">
    <span>Server list message while stopped</span>
    <textarea rows="2" maxlength="256" spellcheck="false" bind:value={motd} placeholder={defaultMotd}></textarea>
    <span class="hint">Two lines at most. Use &amp; codes for colors (&amp;a green, &amp;7 gray). Leave empty for the default.</span>
  </label>
  <MotdPreview text={motd || defaultMotd} name={server.address || server.name} />

  {#if error}<p class="error" role="alert"><Icon name="alert" size={24} /> {error}</p>{/if}
  <div class="row">
    <button class="btn btn--primary" disabled={busy || !dirty}>Save</button>
    {#if saved}<Status state="running" label="Saved" />{/if}
  </div>
</form>

<style>
  h2 {
    display: flex;
    align-items: center;
    gap: 8px;
    margin: 0;
  }
  form {
    display: grid;
    gap: var(--crt-space-4);
  }
  fieldset {
    display: grid;
    gap: var(--crt-space-4);
    margin: 0;
    padding: 0;
    border: 0;
    min-width: 0;
  }
  fieldset:disabled {
    opacity: 0.5;
  }
  .toggle.off {
    opacity: 0.5;
  }
  .mins {
    width: 96px;
  }
  .mode {
    display: flex;
    gap: 10px;
    align-items: flex-start;
    padding: 10px 12px;
    border: 2px solid var(--crt-border);
    border-radius: var(--crt-radius-md);
    cursor: pointer;
  }
  .mode.off strong {
    opacity: 0.6;
  }
  .hint.warn {
    margin-top: 4px;
    color: var(--crt-status-warning);
  }
  .mode.on {
    border-color: var(--crt-accent);
  }
  .mode input {
    flex: none;
    margin: 3px 0 0;
    width: 16px;
    height: 16px;
    accent-color: var(--crt-accent);
  }
  fieldset:disabled .mode {
    cursor: default;
  }
  .tag {
    font-size: var(--crt-type-label-size);
    padding: 0 6px;
    margin-left: 4px;
    border: 2px solid var(--crt-border);
    color: var(--crt-text-2);
  }
  textarea {
    font-family: var(--crt-font-mono);
  }
</style>
