<script lang="ts">
  import { goto } from '$app/navigation';
  import { page } from '$app/state';
  import { onMount } from 'svelte';
  import { post, message, type Me } from '#lib/api.ts';
  import { session } from '#lib/session.svelte.ts';
  import { loginWithPasskey, passkeyProblem } from '#lib/webauthn.ts';
  import Icon from '#lib/components/Icon.svelte';
  import Mark from '#lib/components/Mark.svelte';

  let username = $state('');
  let password = $state('');
  let code = $state('');
  let step = $state<'password' | 'totp'>('password');
  let busy = $state(false);
  let error = $state('');
  let mounted = $state(false);
  // the session's instance info arrives after mount
  const passkeyIssue = $derived(mounted ? passkeyProblem(session.instance?.public_url) : 'not yet');
  const canPasskey = $derived(!passkeyIssue);
  let codeInput = $state<HTMLInputElement>();

  onMount(() => (mounted = true));

  function done(me: Me) {
    session.me = me;
    const next = page.url.searchParams.get('next');
    goto(next && next.startsWith('/') && !next.startsWith('//') ? next : '/');
  }

  async function submit(e: SubmitEvent) {
    e.preventDefault();
    busy = true;
    error = '';
    try {
      if (step === 'password') {
        const res = await post<Me & { mfa_required?: string }>('/auth/login', { username, password });
        if (res.mfa_required) {
          step = 'totp';
          password = '';
          queueMicrotask(() => codeInput?.focus());
        } else done(res);
      } else {
        done(await post<Me>('/auth/login/totp', { code }));
      }
    } catch (e) {
      error = message(e);
    } finally {
      busy = false;
    }
  }

  async function passkey() {
    busy = true;
    error = '';
    try {
      done(await loginWithPasskey<Me>());
    } catch (e) {
      error = message(e);
    } finally {
      busy = false;
    }
  }
</script>

<main class="auth">
  <div class="panel">
    <div class="head">
      <Mark size={48} />
      <div>
        <h1>Sign in</h1>
        <p class="muted">{session.instance?.name ?? 'Craterium'}</p>
      </div>
    </div>

    <form class="stack" onsubmit={submit}>
      {#if step === 'password'}
        <label class="field">
          <span>Username</span>
          <input name="username" autocomplete="username webauthn" bind:value={username} required />
        </label>
        <label class="field">
          <span>Password</span>
          <input type="password" name="password" autocomplete="current-password" bind:value={password} required />
        </label>
      {:else}
        <p class="muted">Enter the 6-digit code from your authenticator app.</p>
        <label class="field">
          <span>Code</span>
          <input
            bind:this={codeInput}
            class="mono"
            inputmode="numeric"
            autocomplete="one-time-code"
            pattern="[0-9 ]*"
            maxlength="7"
            bind:value={code}
            required
          />
        </label>
      {/if}

      {#if error}<p class="error" role="alert"><Icon name="alert" size={24} /> {error}</p>{/if}

      <button class="btn btn--primary" disabled={busy}>
        {step === 'password' ? 'Sign in' : 'Verify'}
        <Icon name="arrow-right" />
      </button>
    </form>

    {#if step === 'password' && canPasskey}
      <div class="or"><span>or</span></div>
      <button class="btn btn--secondary" onclick={passkey} disabled={busy}>
        <Icon name="key" /> Sign in with a passkey
      </button>
    {:else if step === 'password' && mounted && session.instance?.public_url}
      <p class="small muted hint">{passkeyIssue}</p>
    {:else if step === 'totp'}
      <button class="btn btn--ghost" onclick={() => ((step = 'password'), (error = ''))}>Back</button>
    {/if}
  </div>
</main>

<style>
  .hint {
    text-align: center;
    margin: 0;
  }
  .auth {
    min-height: 100vh;
    display: grid;
    place-items: center;
    padding: var(--crt-space-5);
    background: var(--crt-bg);
  }
  .panel {
    width: min(420px, 100%);
    display: grid;
    gap: var(--crt-space-5);
    padding: var(--crt-space-6);
    background: var(--crt-surface-1);
    border: 2px solid var(--crt-border);
    border-radius: var(--crt-radius-lg);
    box-shadow: var(--crt-shadow-pop);
  }
  .head {
    display: flex;
    gap: var(--crt-space-4);
    align-items: center;
  }
  .or {
    display: flex;
    align-items: center;
    gap: var(--crt-space-3);
    color: var(--crt-text-3);
    font-size: var(--crt-type-small-size);
  }
  .or::before,
  .or::after {
    content: '';
    flex: 1;
    height: 4px;
    background: var(--crt-surface-3);
  }
</style>
