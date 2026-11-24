<script lang="ts" module>
  // Pixel icons from the Craterium/icons submodule (web/icons). Vite hashes the
  // sprites, so they are cached forever and shipped with the binary.
  import monoSprite from '../../../icons/svg/sprite-mono.svg?url';
  import duoSprite from '../../../icons/svg/sprite-duotone.svg?url';
</script>

<script lang="ts">
  // Render only at multiples of 12 px. Duotone uses --crt-accent for the second color.
  // "status-*" are the brand status glyphs (static/brand/status), not part of the icon set.
  let {
    name,
    size = 24,
    duotone = false,
    label,
  }: { name: string; size?: 12 | 24 | 36 | 48 | 96; duotone?: boolean; label?: string } = $props();

  const status = $derived(name.startsWith('status-') ? name.slice(7) : '');
</script>

{#if status}
  <span
    class="icon mask"
    style:--icon="url(/brand/status/{status}.svg)"
    style:--size="{size}px"
    role={label ? 'img' : undefined}
    aria-label={label}
    aria-hidden={label ? undefined : 'true'}
  ></span>
{:else}
  <svg
    class="icon"
    width={size}
    height={size}
    shape-rendering="crispEdges"
    role={label ? 'img' : undefined}
    aria-label={label}
    aria-hidden={label ? undefined : 'true'}
  >
    <use href="{duotone ? duoSprite : monoSprite}#crt-{name}" />
  </svg>
{/if}

<style>
  .icon {
    display: inline-block;
    flex: none;
    vertical-align: middle;
  }
  .mask {
    width: var(--size);
    height: var(--size);
    background-color: currentColor;
    -webkit-mask: var(--icon) center / 100% 100% no-repeat;
    mask: var(--icon) center / 100% 100% no-repeat;
  }
  @media (forced-colors: active) {
    .icon {
      color: CanvasText;
    }
    .mask {
      background-color: CanvasText;
    }
  }
</style>
