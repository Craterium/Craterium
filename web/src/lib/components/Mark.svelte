<script lang="ts">
  // The Craterium mark (crater ring + moon), inline so it follows the theme.
  // Paths are from brand/logo/craterium-mark.svg.
  let { size = 48, label = 'Craterium' }: { size?: 12 | 24 | 36 | 48 | 96; label?: string } = $props();
</script>

<svg class="mark" viewBox="0 0 12 12" width={size} height={size} shape-rendering="crispEdges" role="img" aria-label={label}>
  <path
    fill="currentColor"
    d="M4 0h4v1h-4zM2 1h6v1h-6zM1 2h3v1h-3zM1 3h2v1h-2zM0 4h2v1h-2zM10 4h2v1h-2zM0 5h2v1h-2zM10 5h2v1h-2zM0 6h2v1h-2zM10 6h2v1h-2zM0 7h2v1h-2zM10 7h2v1h-2zM1 8h2v1h-2zM9 8h2v1h-2zM1 9h3v1h-3zM8 9h3v1h-3zM2 10h8v1h-8zM4 11h4v1h-4z"
  />
  <path class="moon" d="M9 0h3v1h-3zM9 1h3v1h-3zM9 2h3v1h-3z" />
</svg>

<style>
  .mark {
    display: block;
    flex: none;
    color: var(--crt-text);
  }
  .moon {
    fill: var(--crt-moon, var(--crt-accent));
  }
</style>
