<script lang="ts">
  // Shown when the Craterium API publishes no checksum for a server jar (the
  // API answered 409 with code "unverified_download"): the admin may confirm
  // this one install anyway. Security review L8.
  import Icon from './Icon.svelte';

  let { checked = $bindable(false) }: { checked?: boolean } = $props();
</script>

<div class="unverified" role="alert">
  <p class="head"><Icon name="shield" size={24} /> <strong>No checksum for this download</strong></p>
  <p class="small">
    The Craterium API publishes no checksum for this server jar, so Craterium cannot check that the file it downloads is the one the API meant. The jar runs with the
    server's rights. Install it only if you trust the download source.
  </p>
  <label class="confirm">
    <input type="checkbox" bind:checked />
    <span>Install this jar without a checksum (only this time)</span>
  </label>
</div>

<style>
  .unverified {
    display: grid;
    gap: var(--crt-space-2);
    padding: var(--crt-space-3);
    border: 2px solid var(--crt-status-starting);
    border-radius: var(--crt-radius-md);
  }
  .head {
    display: flex;
    align-items: center;
    gap: 8px;
    margin: 0;
  }
  .unverified p {
    margin: 0;
  }
  .confirm {
    display: flex;
    gap: var(--crt-space-2);
    align-items: center;
    cursor: pointer;
  }
  .confirm input {
    accent-color: var(--crt-status-starting);
  }
</style>
