<script lang="ts">
  // "Find a player": opens the player profile for a name or UUID.
  import { goto } from '$app/navigation';
  import { profileHref, validQuery } from '#lib/profile.ts';
  import Icon from './Icon.svelte';

  let { compact = false }: { compact?: boolean } = $props();
  let q = $state('');
  let error = $state('');

  function submit(e: SubmitEvent) {
    e.preventDefault();
    if (!validQuery(q)) {
      error = 'Enter a Minecraft name (letters, digits and _, Bedrock players with their prefix like .Steve) or a UUID.';
      return;
    }
    error = '';
    goto(profileHref(q));
  }
</script>

<form class="find" class:compact role="search" onsubmit={submit}>
  <label class="field grow">
    <span class:visually-hidden={compact}>Find a player</span>
    <input bind:value={q} maxlength="36" autocomplete="off" spellcheck="false" placeholder="Name or UUID" aria-invalid={!!error} />
  </label>
  <button class="btn btn--secondary"><Icon name="search" /> Find</button>
</form>
{#if error}<p class="error" role="alert"><Icon name="alert" size={24} /> {error}</p>{/if}

<style>
  .find {
    display: flex;
    gap: var(--crt-space-3);
    align-items: flex-end;
    flex-wrap: wrap;
  }
  .grow {
    flex: 1;
    min-width: 180px;
  }
</style>
