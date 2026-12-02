<script lang="ts">
  // Marks a server that takes Bedrock players (Floodgate, through the panel's Geyser).
  import Icon from './Icon.svelte';
  let { short = false }: { short?: boolean } = $props();
</script>

<span class="be" title="Bedrock players can join (Floodgate through the panel's Geyser)">
  <Icon name="phone" size={12} />{short ? 'BE' : 'Bedrock'}
</span>

<style>
  .be {
    display: inline-flex;
    align-items: center;
    gap: 4px;
    padding: 0 6px;
    font-family: var(--crt-font-ui);
    font-size: var(--crt-type-label-size);
    font-weight: 600;
    line-height: 20px;
    color: var(--crt-text);
    background: var(--crt-surface-2);
    border: 2px solid var(--crt-border);
    border-radius: var(--crt-radius-sm);
    white-space: nowrap;
    vertical-align: middle;
  }
</style>
