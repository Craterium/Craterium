<script lang="ts">
  // Online/max players with the pixel player icon. Renders nothing when the proxy is off.
  import Icon from './Icon.svelte';
  import { playerCount } from '../network.ts';

  let { players, max = -1, dim = false }: { players: number; max?: number; dim?: boolean } = $props();
  const text = $derived(playerCount(players, max));
</script>

{#if text}
  <span class="players" class:dim={dim || players === 0} title={max >= 0 ? `${players} of ${max} players online` : `${players} players online`}>
    <Icon name="player" size={12} />
    <span>{text}</span>
    <span class="visually-hidden">players</span>
  </span>
{/if}

<style>
  .players {
    display: inline-flex;
    align-items: center;
    gap: 6px;
    font-family: var(--crt-font-mono);
    font-size: var(--crt-type-code-size);
    line-height: var(--crt-type-code-line);
    color: var(--crt-text);
    white-space: nowrap;
  }
  .players :global(.icon) {
    color: var(--crt-accent);
    vertical-align: 0;
  }
  .dim,
  .dim :global(.icon) {
    color: var(--crt-text-3);
  }
</style>
