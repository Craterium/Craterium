<script lang="ts">
  // A player's face: the skin from the panel (which fetches it from Mojang),
  // or a pixel face drawn here from the UUID when skins are off, the UUID is an
  // offline-mode one, or the panel has no skin for it. The browser never talks
  // to a third party.
  import { hasSkin, placeholderFace } from '#lib/players.ts';

  let { uuid = '', name, skins = false, size = 36 }: { uuid?: string; name: string; skins?: boolean; size?: 24 | 36 | 48 } = $props();

  let failed = $state(false);
  const id = $derived(uuid.replaceAll('-', '').toLowerCase());
  const useSkin = $derived(skins && !!id && hasSkin(uuid) && !failed);
  const face = $derived(placeholderFace(id || name));
  $effect(() => {
    // a new player in the same slot gets a new chance
    void id;
    failed = false;
  });
</script>

<span class="head" style:--size="{size}px" title={name}>
  {#if useSkin}
    <img src="/api/v1/players/{id}/head" alt="" width={size} height={size} loading="lazy" onerror={() => (failed = true)} />
  {:else}
    <svg viewBox="0 0 8 8" width={size} height={size} shape-rendering="crispEdges" aria-hidden="true">
      {#each face as row, y (y)}
        {#each row as c, x (x)}
          <rect {x} {y} width="1" height="1" fill={c} />
        {/each}
      {/each}
    </svg>
  {/if}
</span>

<style>
  .head {
    display: inline-block;
    flex: none;
    width: calc(var(--size) + 4px);
    height: calc(var(--size) + 4px);
    border: 2px solid var(--crt-border-strong);
    background: var(--crt-surface-2);
    line-height: 0;
  }
  img,
  svg {
    display: block;
    width: var(--size);
    height: var(--size);
    image-rendering: pixelated;
  }
</style>
