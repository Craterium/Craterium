<script lang="ts">
  import { page } from '$app/state';
  import Icon from '#lib/components/Icon.svelte';

  const copy: Record<number, { title: string; text: string; icon: string }> = {
    404: {
      title: 'Nothing here',
      text: "This page fell into a crater. It may have moved, or the link has a typo.",
      icon: 'map',
    },
    403: { title: 'Not for you', text: 'Your account cannot open this page. Ask an admin if you need access.', icon: 'lock' },
    500: { title: 'Something broke', text: 'The panel hit an error. Reload, and check the panel log if it keeps happening.', icon: 'bug' },
  };
  const info = $derived(copy[page.status] ?? copy[500]);
</script>

<svelte:head><title>{page.status} · {info.title}</title></svelte:head>

<main class="err">
  <div class="code" aria-hidden="true">{page.status}</div>
  <div class="card">
    <Icon name={info.icon} size={48} duotone />
    <h1>{info.title}</h1>
    <p class="muted">{info.text}</p>
    {#if page.error?.message && page.status !== 404}
      <pre>{page.error.message}</pre>
    {/if}
    <div class="row">
      <a class="btn btn--primary" href="/"><Icon name="home" /> Back to overview</a>
      <button class="btn btn--secondary" onclick={() => history.back()}><Icon name="arrow-left" /> Go back</button>
    </div>
  </div>
</main>

<style>
  .err {
    display: grid;
    place-items: center;
    align-content: center;
    gap: var(--crt-space-5);
    min-height: 70vh;
    padding: var(--crt-space-5);
  }
  .code {
    font-family: var(--crt-font-mono);
    font-size: 120px;
    line-height: 1;
    color: var(--crt-surface-3);
    text-shadow: 6px 6px 0 var(--crt-surface-1);
    user-select: none;
  }
  .card {
    max-width: 480px;
    box-shadow: var(--crt-shadow-pop);
  }
  .card > :global(.icon) {
    color: var(--crt-text-2);
  }
</style>
