<script lang="ts">
  // Account page: identity server accounts (OIDC, LDAP) linked to this user.
  import { onMount } from 'svelte';
  import { page } from '$app/state';
  import { goto } from '$app/navigation';
  import { get, post, del, message } from '#lib/api.ts';
  import { ago } from '#lib/format.ts';
  import { ssoErrorText, providerName, type MyIdentities, type Identity } from '#lib/sso.ts';
  import Icon from './Icon.svelte';
  import Status from './Status.svelte';
  import Modal from './Modal.svelte';

  let data = $state<MyIdentities | null>(null);
  let error = $state('');
  let notice = $state('');
  let busy = $state(false);
  let ldapOpen = $state(false);
  let ldapUser = $state('');
  let ldapPassword = $state('');
  let dialogError = $state('');

  const label = $derived(data?.oidc.label || 'single sign-on');
  const hasOIDC = $derived(!!data?.identities.some((i) => i.provider === 'oidc' && i.active));
  const hasLDAP = $derived(!!data?.identities.some((i) => i.provider === 'ldap' && i.active));
  const shown = $derived(!!data && (data.oidc.enabled || data.ldap || data.identities.length > 0));

  async function load() {
    try {
      data = await get<MyIdentities>('/account/identities');
    } catch (e) {
      error = message(e);
    }
  }

  onMount(async () => {
    await load();
    const q = page.url.searchParams;
    if (q.get('linked')) notice = `Linked your ${label} account`;
    if (q.get('sso_error')) error = ssoErrorText(q.get('sso_error')!, label);
    if (q.get('linked') || q.get('sso_error')) goto('/account', { replaceState: true });
  });

  async function linkOIDC() {
    busy = true;
    error = '';
    try {
      const res = await post<{ url: string }>('/account/identities/oidc', {});
      location.href = res.url;
    } catch (e) {
      error = message(e);
      busy = false;
    }
  }

  async function linkLDAP(e: SubmitEvent) {
    e.preventDefault();
    busy = true;
    dialogError = '';
    try {
      await post('/account/identities/ldap', { username: ldapUser, password: ldapPassword });
      ldapOpen = false;
      notice = 'Linked your directory account';
      await load();
    } catch (err) {
      dialogError = message(err);
    } finally {
      ldapPassword = '';
      busy = false;
    }
  }

  async function unlink(i: Identity) {
    error = notice = '';
    try {
      await del('/account/identities/' + i.id);
      notice = 'Unlinked';
      await load();
    } catch (e) {
      error = message(e);
    }
  }
</script>

{#if shown && data}
  <section class="card">
    <header class="row">
      <Icon name="link" size={36} duotone />
      <div class="grow">
        <h2>Linked accounts</h2>
        <p class="small muted">Sign in to this panel with your account on {data.oidc.enabled ? label : 'your directory'}.</p>
      </div>
    </header>
    {#if error}<p class="error"><Icon name="alert" size={24} /> {error}</p>{/if}
    {#if notice}<p class="row"><Status state="running" label={notice} /></p>{/if}
    {#if data.identities.length}
      <ul class="list">
        {#each data.identities as i (i.id)}
          <li>
            <Icon name={i.provider === 'ldap' ? 'users' : 'login'} />
            <div class="grow">
              <strong>{providerName(i, label)}{i.username ? ': ' + i.username : ''}</strong>
              <span class="small muted">
                {i.email ? i.email + ' · ' : ''}linked {ago(i.created_at)} · last used {ago(i.last_login_at)}
                {#if !i.active}· <span class="warn">not in use: this server is off or was replaced</span>{/if}
              </span>
            </div>
            <button class="btn btn--ghost btn--sm" onclick={() => unlink(i)} aria-label="Unlink {providerName(i, label)}"><Icon name="trash" /></button>
          </li>
        {/each}
      </ul>
    {:else}
      <p class="small muted">Nothing linked yet.</p>
    {/if}
    {#if (data.oidc.enabled && !hasOIDC) || (data.ldap && !hasLDAP)}
      <div class="row">
        {#if data.oidc.enabled && !hasOIDC}
          <button class="btn btn--secondary btn--sm" onclick={linkOIDC} disabled={busy}><Icon name="link" /> Link {label}</button>
        {/if}
        {#if data.ldap && !hasLDAP}
          <button class="btn btn--secondary btn--sm" onclick={() => ((ldapUser = ldapPassword = dialogError = ''), (ldapOpen = true))} disabled={busy}>
            <Icon name="link" /> Link directory account
          </button>
        {/if}
      </div>
    {/if}
    {#if !data.local}
      <p class="small muted">Passwords and passkeys are for admins only here: keep one account linked to be able to sign in.</p>
    {/if}
  </section>
{/if}

<Modal bind:open={ldapOpen} title="Link your directory account" icon="users">
  <form id="ldap-link" class="stack" onsubmit={linkLDAP}>
    <p class="small muted">Enter your directory (LDAP) username and password once. Afterwards you can sign in with them on the sign-in page.</p>
    <label class="field"><span>Directory username</span><input bind:value={ldapUser} autocomplete="off" required /></label>
    <label class="field"><span>Directory password</span><input type="password" bind:value={ldapPassword} autocomplete="off" required /></label>
  </form>
  {#if dialogError}<p class="error"><Icon name="alert" size={24} /> {dialogError}</p>{/if}
  {#snippet actions()}
    <button class="btn btn--ghost" onclick={() => (ldapOpen = false)}>Cancel</button>
    <button form="ldap-link" class="btn btn--primary" disabled={busy}>Link</button>
  {/snippet}
</Modal>

<style>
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
  .warn {
    color: var(--crt-status-warning);
  }
</style>
