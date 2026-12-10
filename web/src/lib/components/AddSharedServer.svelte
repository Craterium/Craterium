<script lang="ts">
  // Pasting a share code from another panel's admin (server list, admins).
  import { goto } from '$app/navigation';
  import { post, message } from '#lib/api.ts';
  import { looksLikeCode, type RemoteServer } from '#lib/sharing.ts';
  import Icon from './Icon.svelte';
  import Modal from './Modal.svelte';

  let { open = $bindable(false) }: { open?: boolean } = $props();

  let code = $state('');
  let allowPrivate = $state(false);
  let busy = $state(false);
  let error = $state('');

  const valid = $derived(looksLikeCode(code));

  $effect(() => {
    if (open) {
      code = '';
      allowPrivate = false;
      error = '';
    }
  });

  async function add(e: SubmitEvent) {
    e.preventDefault();
    busy = true;
    error = '';
    try {
      const rs = await post<RemoteServer>('/shared-servers', { code: code.trim(), allow_private: allowPrivate });
      open = false;
      goto('/servers/' + rs.id);
    } catch (err) {
      error = message(err);
    } finally {
      busy = false;
    }
  }
</script>

<Modal bind:open title="Add shared server" icon="share">
  <form id="add-shared" class="stack" onsubmit={add}>
    <p class="small">
      Another Craterium panel can share one of its servers with this one. Its admin makes a code and sends it to you. The server keeps running there; you
      see it in your list and decide which of your users may use it.
    </p>
    <label class="field">
      <span>Share code</span>
      <textarea bind:value={code} rows="3" required placeholder="crt-share:…" spellcheck="false" autocomplete="off"></textarea>
      {#if code.trim() && !valid}<span class="hint">A share code starts with crt-share: and has two dots. Paste all of it.</span>{/if}
    </label>
    <label class="toggle">
      <input type="checkbox" role="switch" bind:checked={allowPrivate} />
      <span>
        <strong>The owner is on my network</strong>
        <span class="hint block">
          Lets this panel connect to a private or local address, also without https. Leave it off for a panel on the internet.
        </span>
      </span>
    </label>
  </form>
  {#if error}<p class="error" role="alert"><Icon name="alert" size={24} /> {error}</p>{/if}
  {#snippet actions()}
    <button class="btn btn--ghost" onclick={() => (open = false)}>Cancel</button>
    <button form="add-shared" class="btn btn--primary" disabled={busy || !valid}>{busy ? 'Connecting…' : 'Add server'}</button>
  {/snippet}
</Modal>

<style>
  textarea {
    font-family: var(--crt-font-mono);
    font-size: var(--crt-type-code-size);
    word-break: break-all;
  }
  .block {
    display: block;
  }
</style>
