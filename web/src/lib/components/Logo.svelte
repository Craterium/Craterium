<script lang="ts">
  // Lockup (mark + wordmark) from the brand package, one file per theme.
  let { size = 24 }: { size?: 24 | 36 | 48 } = $props();
  const width = $derived(Math.round((65.352 / 12) * size));
</script>

<span class="logo">
  <img class="on-dark" src="/brand/logo/craterium-lockup-on-dark.svg" alt="Craterium" {width} height={size} />
  <img class="on-light" src="/brand/logo/craterium-lockup-on-light.svg" alt="Craterium" {width} height={size} />
</span>

<style>
  .logo {
    display: inline-block;
    line-height: 0;
  }
  .on-light {
    display: none;
  }
  :global([data-theme='light']) .on-dark {
    display: none;
  }
  :global([data-theme='light']) .on-light {
    display: inline;
  }
  @media (prefers-color-scheme: light) {
    :global(:root:not([data-theme])) .on-dark {
      display: none;
    }
    :global(:root:not([data-theme])) .on-light {
      display: inline;
    }
  }
</style>
