<script lang="ts">
  import { post, message } from '#lib/api.ts';
  import Modal from './Modal.svelte';
  import Icon from './Icon.svelte';

  let { open = $bindable(false), onenabled }: { open?: boolean; onenabled?: () => void } = $props();

  let enrollment = $state<{ secret: string; url: string; qr: string } | null>(null);
  let code = $state('');
  let busy = $state(false);
  let error = $state('');

  $effect(() => {
    if (open && !enrollment && !busy && !error) start();
  });

  async function start() {
    busy = true;
    error = '';
    try {
      enrollment = await post('/account/totp/begin');
    } catch (e) {
      error = message(e);
    } finally {
      busy = false;
    }
  }

  async function enable(e: SubmitEvent) {
    e.preventDefault();
    busy = true;
    error = '';
    try {
      await post('/account/totp/enable', { code });
      open = false;
      onenabled?.();
    } catch (e) {
      error = message(e);
    } finally {
      busy = false;
    }
  }

  function reset() {
    enrollment = null;
    code = '';
    error = '';
  }
</script>

<Modal bind:open title="Set up an authenticator app" icon="clock" onclose={reset}>
  {#if enrollment}
    <form id="totp-form" class="totp" onsubmit={enable}>
      <img src={enrollment.qr} alt="QR code for your authenticator app" width="192" height="192" />
      <div class="stack">
        <p class="small">Scan the code with an app like Aegis, 2FAS, Ente Auth or 1Password. No camera? Enter this key:</p>
        <code class="secret">{enrollment.secret.match(/.{1,4}/g)?.join(' ')}</code>
        <label class="field">
          <span>6-digit code from the app</span>
          <input class="mono" inputmode="numeric" autocomplete="one-time-code" maxlength="7" bind:value={code} required />
        </label>
      </div>
    </form>
  {:else if !error}
    <p class="muted">Preparing…</p>
  {/if}
  {#if error}<p class="error" role="alert"><Icon name="alert" size={24} /> {error}</p>{/if}

  {#snippet actions()}
    <button type="button" class="btn btn--ghost" onclick={() => (open = false)}>Cancel</button>
    <button form="totp-form" class="btn btn--primary" disabled={busy || !enrollment}>Turn on</button>
  {/snippet}
</Modal>

<style>
  .totp {
    display: grid;
    grid-template-columns: auto minmax(0, 1fr);
    gap: var(--crt-space-5);
    align-items: start;
  }
  img {
    image-rendering: pixelated;
    background: #fff;
    padding: 8px;
    border: 2px solid var(--crt-border-strong);
    border-radius: var(--crt-radius-md);
  }
  .secret {
    justify-self: start;
    padding: 4px 8px;
    word-spacing: 4px;
  }
  @media (max-width: 560px) {
    .totp {
      grid-template-columns: minmax(0, 1fr);
      justify-items: center;
    }
  }
</style>
