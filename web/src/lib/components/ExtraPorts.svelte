<script lang="ts">
  import { patch, message, type Server, type ExtraPort } from '#lib/api.ts';
  import Icon from '#lib/components/Icon.svelte';
  import Status from '#lib/components/Status.svelte';

  let { server, onsaved }: { server: Server; onsaved: (s: Server) => void } = $props();

  // a form copy, filled once: the page reloads the server every 5 s
  let rows = $state<ExtraPort[]>([]);
  let busy = $state(false);
  let saved = $state(false);
  let error = $state('');
  let loadedFor = '';
  $effect.pre(() => {
    if (loadedFor === server.id) return;
    loadedFor = server.id;
    rows = (server.extra_ports ?? []).map((p) => ({ ...p }));
  });

  const key = (l: ExtraPort[]) => JSON.stringify(l.map((p) => [Number(p.port), p.protocol, (p.name ?? '').trim()]));
  const dirty = $derived(key(rows) !== key(server.extra_ports ?? []));
  const running = $derived(server.state === 'running' || server.state === 'starting');
  // where players reach a port: the server's hostname, else this panel's host
  const host = $derived(server.hostname || (typeof location !== 'undefined' ? location.hostname : ''));

  const presets: ExtraPort[] = [
    { port: 8123, protocol: 'tcp', name: 'Dynmap' },
    { port: 8100, protocol: 'tcp', name: 'BlueMap' },
    { port: 24454, protocol: 'udp', name: 'Simple Voice Chat' },
  ];

  function add(p: ExtraPort = { port: 8080, protocol: 'tcp', name: '' }) {
    rows.push({ ...p });
  }

  async function save(e: SubmitEvent) {
    e.preventDefault();
    busy = true;
    error = '';
    try {
      const s = await patch<Server>('/servers/' + server.id, {
        extra_ports: rows.map((p) => ({ port: Number(p.port), protocol: p.protocol, name: (p.name ?? '').trim() })),
      });
      onsaved(s);
      rows = s.extra_ports.map((p) => ({ ...p }));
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
  <h2><Icon name="network" /> Extra ports</h2>
  <p class="small muted">
    For plugins and mods that open their own port, like a web map or voice chat. Players reach them directly, not through the
    Minecraft proxy. Set the same port in the plugin's config.
  </p>

  {#if rows.length}
    <div class="ports">
      {#each rows as p, i (i)}
        <div class="port">
          <label class="field">
            <span>Port</span>
            <input type="number" min="1024" max="65535" bind:value={p.port} required />
          </label>
          <label class="field">
            <span>Protocol</span>
            <select bind:value={p.protocol}>
              <option value="tcp">TCP</option>
              <option value="udp">UDP</option>
            </select>
          </label>
          <label class="field grow">
            <span>Name <span class="muted">(optional)</span></span>
            <input bind:value={p.name} maxlength="32" placeholder="e.g. Dynmap" />
          </label>
          <button type="button" class="btn btn--ghost btn--sm" onclick={() => rows.splice(i, 1)} aria-label="Remove port {p.port}">
            <Icon name="trash" />
          </button>
          {#if p.protocol === 'tcp' && host && p.port}
            <span class="small muted reach">Web pages: <code>http://{host}:{p.port}</code></span>
          {/if}
        </div>
      {/each}
    </div>
  {:else}
    <p class="small muted">No extra ports.</p>
  {/if}

  <div class="row wrap">
    <button type="button" class="btn btn--secondary btn--sm" onclick={() => add()}><Icon name="plus" /> Add port</button>
    {#each presets.filter((x) => !rows.some((r) => Number(r.port) === x.port && r.protocol === x.protocol)) as x (x.port)}
      <button type="button" class="btn btn--ghost btn--sm" onclick={() => add(x)}>+ {x.name} ({x.port}/{x.protocol.toUpperCase()})</button>
    {/each}
  </div>

  <p class="note small">
    <Icon name="info" />
    <span>
      {#if server.runtime === 'docker'}
        Docker publishes these ports on all of the node's addresses at the next start{running ? ' (restart the server)' : ''}.
      {:else}
        A native server opens its ports itself; this list keeps other servers off them.
      {/if}
      Open them in the node's firewall and, from outside your network, forward them on your router.
    </span>
  </p>

  {#if error}<p class="error" role="alert"><Icon name="alert" size={24} /> {error}</p>{/if}
  <div class="row">
    <button class="btn btn--primary" disabled={busy || !dirty}>Save</button>
    {#if saved}<Status state="running" label="Saved" />{/if}
  </div>
</form>

<style>
  .ports {
    display: grid;
    gap: var(--crt-space-3);
    margin-bottom: var(--crt-space-3);
  }
  .port {
    display: grid;
    grid-template-columns: 7rem 6rem minmax(0, 1fr) auto;
    gap: var(--crt-space-2);
    align-items: end;
  }
  .port .reach {
    grid-column: 1 / -1;
    margin-top: -4px;
  }
  .row.wrap {
    flex-wrap: wrap;
    gap: var(--crt-space-2);
    margin-bottom: var(--crt-space-3);
  }
  .note {
    display: flex;
    gap: var(--crt-space-2);
    align-items: flex-start;
  }
  @media (max-width: 560px) {
    .port {
      grid-template-columns: 1fr 1fr auto;
    }
    .port .grow {
      grid-column: 1 / -1;
      order: 3;
    }
  }
</style>
