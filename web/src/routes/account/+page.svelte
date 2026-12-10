<script lang="ts">
  import { onMount } from 'svelte';
  import { get, post, del, message, type Passkey, type Me } from '#lib/api.ts';
  import { session } from '#lib/session.svelte.ts';
  import { ago } from '#lib/format.ts';
  import Icon from '#lib/components/Icon.svelte';
  import Status from '#lib/components/Status.svelte';
  import Modal from '#lib/components/Modal.svelte';
  import PasskeyDialog from '#lib/components/PasskeyDialog.svelte';
  import TotpDialog from '#lib/components/TotpDialog.svelte';
  import PasswordMeter from '#lib/components/PasswordMeter.svelte';
  import ApiTokens from '#lib/components/ApiTokens.svelte';
  import LinkedAccounts from '#lib/components/LinkedAccounts.svelte';
  import SoundSettings from '#lib/components/SoundSettings.svelte';

  let passkeys = $state<Passkey[]>([]);
  let error = $state('');
  let passkeyOpen = $state(false);
  let totpOpen = $state(false);
  let disableOpen = $state(false);
  let pwOpen = $state(false);
  let current = $state('');
  let next = $state('');
  let busy = $state(false);
  let dialogError = $state('');
  let notice = $state('');
  let totpCode = $state('');

  async function load() {
    try {
      passkeys = await get<Passkey[]>('/account/passkeys');
      session.me = await get<Me>('/auth/me');
    } catch (e) {
      error = message(e);
    }
  }
  onMount(load);

  async function act(fn: () => Promise<void>) {
    busy = true;
    dialogError = '';
    try {
      await fn();
    } catch (e) {
      dialogError = message(e);
    } finally {
      busy = false;
    }
  }

  async function removePasskey(p: Passkey) {
    try {
      await del('/account/passkeys/' + p.id);
      await load();
    } catch (e) {
      error = message(e);
    }
  }
</script>

<div class="page-head">
  <div>
    <h1>Account</h1>
    <p class="muted">Signed in as <strong>{session.me?.user.username}</strong> · {session.me?.user.role}</p>
  </div>
</div>

{#if error}<p class="error"><Icon name="alert" size={24} /> {error}</p>{/if}
{#if notice}<p class="row"><Status state="running" label={notice} /></p>{/if}

<div class="stack wide">
  <LinkedAccounts />

  <section class="card">
    <header class="row">
      <Icon name="key" size={36} duotone />
      <div class="grow">
        <h2>Passkeys</h2>
        <p class="small muted">Sign in with your fingerprint, face or a security key.</p>
      </div>
      <button class="btn btn--secondary btn--sm" onclick={() => (passkeyOpen = true)}><Icon name="plus" /> Add</button>
    </header>
    {#if passkeys.length}
      <ul class="list">
        {#each passkeys as p (p.id)}
          <li>
            <Icon name="key" />
            <div class="grow">
              <strong>{p.name}</strong>
              <span class="small muted">added {ago(p.created_at)} · last used {ago(p.last_used_at)}</span>
            </div>
            <button class="btn btn--ghost btn--sm" onclick={() => removePasskey(p)} aria-label="Remove {p.name}"><Icon name="trash" /></button>
          </li>
        {/each}
      </ul>
    {:else}
      <p class="small muted">No passkeys yet.</p>
    {/if}
  </section>

  <section class="card">
    <header class="row">
      <Icon name="clock" size={36} duotone />
      <div class="grow">
        <h2>Authenticator app</h2>
        <p class="small muted">A 6-digit code after your password.</p>
      </div>
      {#if session.me?.totp}
        <Status state="running" label="On" />
        <button class="btn btn--secondary btn--sm" onclick={() => ((current = totpCode = ''), (dialogError = ''), (disableOpen = true))}>Turn off</button>
      {:else}
        <button class="btn btn--secondary btn--sm" onclick={() => (totpOpen = true)}>Set up</button>
      {/if}
    </header>
  </section>

  {#if session.me?.password !== false}
    <section class="card">
      <header class="row">
        <Icon name="lock" size={36} duotone />
        <div class="grow">
          <h2>Password</h2>
          <p class="small muted">Changing it signs you out on all other devices.</p>
        </div>
        <button class="btn btn--secondary btn--sm" onclick={() => ((current = next = ''), (pwOpen = true))}>Change</button>
      </header>
    </section>
  {/if}

  <SoundSettings />

  <ApiTokens />

  <section class="card">
    <header class="row">
      <Icon name="download" size={36} duotone />
      <div class="grow">
        <h2>Your data</h2>
        <p class="small muted">Everything the panel keeps about your account as a JSON file: profile, sign-ins, passkeys, API tokens, rights and activity.</p>
      </div>
      <a class="btn btn--secondary btn--sm" href="/api/v1/account/export" download>Download</a>
    </header>
  </section>
</div>

<PasskeyDialog bind:open={passkeyOpen} onadded={load} />
<TotpDialog bind:open={totpOpen} onenabled={load} />

<Modal bind:open={disableOpen} title="Turn off the authenticator app?" icon="clock">
  <form
    id="totp-off"
    class="stack"
    onsubmit={(e) => (
      e.preventDefault(),
      act(async () => {
        await post('/account/totp/disable', { password: current, code: totpCode });
        disableOpen = false;
        await load();
      })
    )}
  >
    {#if session.me?.password !== false}
      <label class="field"><span>Your password</span><input type="password" bind:value={current} autocomplete="current-password" required /></label>
    {/if}
    <label class="field">
      <span>Current code from the app</span>
      <input bind:value={totpCode} inputmode="numeric" autocomplete="one-time-code" pattern="[0-9 ]*" maxlength="7" required />
      <span class="hint">Lost your phone? An admin can reset your authenticator app in Users.</span>
    </label>
  </form>
  {#if dialogError}<p class="error"><Icon name="alert" size={24} /> {dialogError}</p>{/if}
  {#snippet actions()}
    <button class="btn btn--ghost" onclick={() => (disableOpen = false)}>Cancel</button>
    <button form="totp-off" class="btn btn--danger" disabled={busy}>Turn off</button>
  {/snippet}
</Modal>

<Modal bind:open={pwOpen} title="Change password" icon="lock">
  <form
    id="pw-form"
    class="stack"
    onsubmit={(e) => (
      e.preventDefault(),
      act(async () => {
        await post('/account/password', { current, new: next });
        pwOpen = false;
        notice = 'Password changed';
      })
    )}
  >
    <label class="field"><span>Current password</span><input type="password" bind:value={current} autocomplete="current-password" required /></label>
    <label class="field"><span>New password</span><input type="password" bind:value={next} autocomplete="new-password" required /></label>
    <PasswordMeter value={next} />
  </form>
  {#if dialogError}<p class="error"><Icon name="alert" size={24} /> {dialogError}</p>{/if}
  {#snippet actions()}
    <button class="btn btn--ghost" onclick={() => (pwOpen = false)}>Cancel</button>
    <button form="pw-form" class="btn btn--primary" disabled={busy}>Change password</button>
  {/snippet}
</Modal>

<style>
  .wide {
    max-width: 720px;
  }
  .grow {
    flex: 1;
    display: grid;
    min-width: 0;
  }
  .list {
    list-style: none;
    margin: 0;
    padding: 0;
    display: grid;
    gap: var(--crt-space-2);
  }
  .list li {
    display: flex;
    gap: var(--crt-space-3);
    align-items: center;
    padding: 8px 8px 8px 12px;
    background: var(--crt-surface-2);
    border-radius: var(--crt-radius-md);
  }
</style>
