<script lang="ts">
  import { message } from '#lib/api.ts';
  import { registerPasskey, guessDeviceName, passkeyProblem } from '#lib/webauthn.ts';
  import { session } from '#lib/session.svelte.ts';
  import Modal from './Modal.svelte';
  import Icon from './Icon.svelte';

  let {
    open = $bindable(false),
    onadded,
    publicURL,
  }: { open?: boolean; onadded?: () => void; /** defaults to the saved panel URL */ publicURL?: string } = $props();

  let name = $state('');
  let busy = $state(false);
  let error = $state('');
  const problem = $derived(passkeyProblem(publicURL ?? session.instance?.public_url));
  const supported = $derived(!problem);

  $effect(() => {
    if (open && !name) name = guessDeviceName();
  });

  async function add(e: SubmitEvent) {
    e.preventDefault();
    busy = true;
    error = '';
    try {
      await registerPasskey(name.trim() || guessDeviceName());
      open = false;
      onadded?.();
    } catch (e) {
      error = message(e);
    } finally {
      busy = false;
    }
  }
</script>

<Modal bind:open title="Add a passkey" icon="key" onclose={() => ((error = ''), (name = ''))}>
  {#if supported}
    <p class="muted">
      Sign in with your fingerprint, face, phone or a security key instead of a password. Your browser asks you to confirm.
    </p>
    <form id="passkey-form" class="stack" onsubmit={add}>
      <label class="field">
        <span>Name</span>
        <input bind:value={name} maxlength="64" placeholder="e.g. Laptop" />
        <span class="hint">Helps you recognise it later.</span>
      </label>
    </form>
  {:else}
    <p class="error"><Icon name="alert" size={24} /> {problem}</p>
  {/if}
  {#if error}<p class="error" role="alert"><Icon name="alert" size={24} /> {error}</p>{/if}

  {#snippet actions()}
    <button type="button" class="btn btn--ghost" onclick={() => (open = false)}>Cancel</button>
    <button form="passkey-form" class="btn btn--primary" disabled={busy || !supported}>
      <Icon name="key" size={24} /> Create passkey
    </button>
  {/snippet}
</Modal>
