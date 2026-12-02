<script lang="ts">
  // Network page: the Bedrock endpoint (the panel's Geyser) and which routes take Bedrock players.
  import { onMount } from 'svelte';
  import { get } from '#lib/api.ts';
  import { session } from '#lib/session.svelte.ts';
  import { acceptsBedrock, firewallPorts, statusState, type BedrockInfo } from '#lib/bedrock.ts';
  import type { NetworkRoute } from '#lib/network.ts';
  import Icon from '#lib/components/Icon.svelte';
  import Status from '#lib/components/Status.svelte';
  import CopyText from '#lib/components/CopyText.svelte';

  let { routes }: { routes: NetworkRoute[] } = $props();

  let info = $state<BedrockInfo | null>(null);
  onMount(async () => {
    try {
      info = await get<BedrockInfo>('/bedrock');
    } catch {
      info = null;
    }
  });

  const named = $derived(routes.filter((r) => r.hostname && acceptsBedrock(r.server)));
  const canExport = $derived(session.canOperate);
</script>

{#if info && info.available}
  <section class="card be">
    <div class="head">
      <h2><Icon name="phone" /> Bedrock</h2>
      {#if info.enabled}
        <Status state={statusState(info.state)} label={info.state === 'running' ? 'Geyser running' : 'Geyser ' + info.state} />
      {:else}
        <Status state="stopped" label="Geyser off" />
      {/if}
    </div>
    {#if !info.enabled}
      <p class="small muted">
        Bedrock players can join servers with "Bedrock players" on once Geyser runs{session.isAdmin ? '' : ' (an admin turns it on)'}.
        {#if session.isAdmin}<a href="/settings">Settings, Bedrock (Geyser)</a>{/if}
      </p>
    {:else}
      <div class="grid">
        <div>
          <span class="small muted block">Bedrock endpoint</span>
          <strong class="mono">{info.host || 'this host'}:{info.port}</strong>
          <span class="small muted block">{firewallPorts({ port: info.port, transport: info.transport, webrtc_port: info.media_port })}</span>
        </div>
        <div>
          <span class="small muted block">Bedrock players type</span>
          {#if named.length}
            <ul class="names">
              {#each named as r (r.hostname)}
                <li><CopyText text={r.hostname} /> <span class="small muted">port {info.port}</span></li>
              {/each}
            </ul>
          {:else}
            <span class="small muted">No server with a hostname takes Bedrock players yet.</span>
          {/if}
        </div>
      </div>
      <p class="small">
        <Icon name="console" /> Consoles: use a BedrockConnect DNS, then enter the hostname and port <strong class="mono">{info.port}</strong>.
        {#if canExport}<a href="/api/v1/bedrock/bedrockconnect.json" download>BedrockConnect server list</a>{/if}
      </p>
    {/if}
  </section>
{/if}

<style>
  .be {
    margin-bottom: var(--crt-space-5);
  }
  .head {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: var(--crt-space-3);
    flex-wrap: wrap;
  }
  .head h2 {
    display: flex;
    align-items: center;
    gap: 8px;
    margin: 0;
  }
  .grid {
    display: grid;
    gap: var(--crt-space-4);
    grid-template-columns: repeat(auto-fit, minmax(220px, 1fr));
  }
  .mono {
    font-family: var(--crt-font-mono);
    overflow-wrap: anywhere;
  }
  .block {
    display: block;
  }
  .names {
    list-style: none;
    margin: 0;
    padding: 0;
    display: grid;
    gap: 4px;
  }
  p {
    margin: 0;
  }
</style>
