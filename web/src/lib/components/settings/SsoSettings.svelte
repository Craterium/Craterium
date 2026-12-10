<script lang="ts">
  // Settings, Single sign-on: OpenID Connect, LDAP and who may still use a
  // password (internal/httpapi/sso.go). Admins only.
  import { onMount } from 'svelte';
  import { get, put, post, message } from '#lib/api.ts';
  import type { SSOSettings, SSOSettingsResponse, Accounts, OIDCTest, LDAPTest } from '#lib/sso.ts';
  import Icon from '../Icon.svelte';
  import Status from '../Status.svelte';
  import CopyText from '../CopyText.svelte';
  import Segmented from '../config/Segmented.svelte';

  let res = $state<SSOSettingsResponse | null>(null);
  let s = $state<SSOSettings | null>(null);
  let scopes = $state('');
  let clearOIDC = $state(false);
  let clearLDAP = $state(false);
  let ldapMode = $state<'search' | 'template'>('search');
  let error = $state('');
  let saved = $state(false);
  let busy = $state(false);

  let oidcTest = $state<OIDCTest | null>(null);
  let oidcTesting = $state(false);
  let ldapTest = $state<LDAPTest | null>(null);
  let ldapTesting = $state(false);
  let testUser = $state('');
  let testPassword = $state('');

  function fill(r: SSOSettingsResponse) {
    res = r;
    const { oidc_client_secret_set: _o, ldap_bind_password_set: _l, ...rest } = r.settings;
    s = { ...rest, oidc: { ...rest.oidc, client_secret: '' }, ldap: { ...rest.ldap, bind_password: '' } };
    scopes = rest.oidc.scopes.join(' ');
    ldapMode = rest.ldap.dn_template ? 'template' : 'search';
    clearOIDC = clearLDAP = false;
  }

  onMount(async () => {
    try {
      fill(await get<SSOSettingsResponse>('/settings/sso'));
    } catch (e) {
      error = message(e);
    }
  });

  function body() {
    const v = $state.snapshot(s)!;
    v.oidc.scopes = scopes.split(/[\s,]+/).filter(Boolean);
    if (ldapMode === 'template') {
      v.ldap.bind_dn = '';
      v.ldap.base_dn = '';
    } else v.ldap.dn_template = '';
    return v;
  }

  async function save(e: SubmitEvent) {
    e.preventDefault();
    busy = true;
    error = '';
    saved = false;
    try {
      fill(await put<SSOSettingsResponse>('/settings/sso', { ...body(), clear_oidc_client_secret: clearOIDC, clear_ldap_bind_password: clearLDAP }));
      saved = true;
      setTimeout(() => (saved = false), 2000);
    } catch (err) {
      error = message(err);
    } finally {
      busy = false;
    }
  }

  async function testOIDC() {
    oidcTesting = true;
    oidcTest = null;
    try {
      oidcTest = await post<OIDCTest>('/settings/sso/oidc/test', { issuer: s!.oidc.issuer });
    } catch (e) {
      oidcTest = { ok: false, error: message(e) };
    } finally {
      oidcTesting = false;
    }
  }

  async function testLDAP() {
    ldapTesting = true;
    ldapTest = null;
    try {
      ldapTest = await post<LDAPTest>('/settings/sso/ldap/test', {
        ldap: body().ldap,
        clear_ldap_bind_password: clearLDAP,
        username: testUser,
        password: testPassword,
      });
    } catch (e) {
      ldapTest = { ok: false, steps: null, error: message(e) };
    } finally {
      testPassword = '';
      ldapTesting = false;
    }
  }

  const roleOptions = [
    { value: 'viewer', label: 'Viewer' },
    { value: 'operator', label: 'Operator' },
  ];
</script>

{#snippet accounts(a: Accounts, id: string, groupHint: string)}
  <h4 class="sub">New accounts and roles</h4>
  <label class="toggle">
    <input type="checkbox" role="switch" bind:checked={a.auto_create} />
    <span
      >Create an account at the first sign-in
      <span class="hint block"
        >Off: only users an admin invited (Users, by email or directory username) or who linked their account under Account can sign in this way.</span
      ></span
    >
  </label>
  {#if a.auto_create}
    <div class="grid2">
      <div class="field">
        <span>Role of new accounts</span>
        <Segmented id="{id}-role" label="Role of new accounts" options={roleOptions} bind:value={a.default_role} />
      </div>
      <label class="toggle">
        <input type="checkbox" role="switch" bind:checked={a.default_restricted} />
        <span>Only servers assigned to them <span class="hint block">New accounts see no server until you assign one in Users.</span></span>
      </label>
    </div>
  {/if}
  <label class="field">
    <span>Only members of this group may sign in</span>
    <input bind:value={a.required_group} placeholder="Empty: everyone" spellcheck="false" />
    <span class="hint">{groupHint}</span>
  </label>
  <div class="grid2">
    <label class="field">
      <span>Admin group</span>
      <input bind:value={a.admin_group} placeholder="Empty: not mapped" spellcheck="false" />
    </label>
    <label class="field">
      <span>Operator group</span>
      <input bind:value={a.operator_group} placeholder="Empty: not mapped" spellcheck="false" />
    </label>
  </div>
  {#if a.admin_group || a.operator_group}
    <p class="hint">
      With a group set, the role follows the groups at every sign-in this way, also for existing accounts: members of neither group get the role for new
      accounts ({a.default_role}). The last admin is never demoted.
    </p>
  {/if}
{/snippet}

{#if error && !s}<p class="error"><Icon name="alert" size={24} /> {error}</p>{/if}

{#if s && res}
  <form class="card" onsubmit={save}>
    <header class="row">
      <Icon name="login" size={36} duotone />
      <div class="grow">
        <h2>Single sign-on</h2>
        <p class="small muted">Sign in with your own identity server: Authentik, Authelia, Keycloak or any OpenID Connect provider, or an LDAP directory.</p>
      </div>
    </header>

    <div class="field">
      <span>Password and passkey sign-in</span>
      <Segmented
        id="sso-local"
        label="Password and passkey sign-in"
        options={[
          { value: 'everyone', label: 'Everyone' },
          { value: 'admins', label: 'Admins only' },
        ]}
        bind:value={s.local_login}
      />
      <span class="hint">
        Admins can always sign in with their password, so a broken identity server cannot lock you out. On the host,
        <code>craterium -set-password &lt;user&gt;</code> sets a new one.
      </span>
    </div>

    <h3 class="sub"><Icon name="login" /> OpenID Connect</h3>
    <label class="toggle">
      <input type="checkbox" role="switch" bind:checked={s.oidc.enabled} />
      <span>Sign in with OpenID Connect</span>
    </label>
    <fieldset disabled={!s.oidc.enabled}>
      <div class="field">
        <span>Redirect URL</span>
        <span class="redirect"><CopyText text={res.redirect_url} /></span>
        <span class="hint">
          Enter this at your identity server as the redirect (callback) URL of a confidential client.
          {#if !res.public_url_set}<strong>Set the panel URL under General first: this one comes from the address you opened the panel at.</strong>{/if}
        </span>
      </div>
      <label class="field">
        <span>Issuer URL</span>
        <div class="url-row">
          <input
            type="url"
            bind:value={s.oidc.issuer}
            placeholder="https://auth.example.com/application/o/craterium/"
            spellcheck="false"
            oninput={() => (oidcTest = null)}
          />
          <button type="button" class="btn btn--secondary" onclick={testOIDC} disabled={oidcTesting || !s.oidc.issuer}>Test</button>
        </div>
        <span class="hint">The panel reads &lt;issuer&gt;/.well-known/openid-configuration. https only (http for localhost).</span>
      </label>
      {#if oidcTesting}
        <Status state="starting" label="Checking" />
      {:else if oidcTest?.ok && oidcTest.discovery}
        <p class="row small"><Status state="running" label="Found the provider" /><span class="muted">{oidcTest.discovery.token_endpoint}</span></p>
        {#each oidcTest.discovery.warnings as w (w)}<p class="error"><Icon name="alert" size={24} /> {w}</p>{/each}
      {:else if oidcTest}
        <p class="error"><Icon name="alert" size={24} /> {oidcTest.error}</p>
      {/if}
      <div class="grid2">
        <label class="field"><span>Client ID</span><input bind:value={s.oidc.client_id} spellcheck="false" autocomplete="off" /></label>
        <div class="field">
          <span>Client secret</span>
          <input
            aria-label="Client secret"
            type="password"
            bind:value={s.oidc.client_secret}
            autocomplete="new-password"
            disabled={clearOIDC}
            placeholder={res.settings.oidc_client_secret_set ? 'Saved; type to replace' : 'Empty for a public client'}
          />
          {#if res.settings.oidc_client_secret_set}
            <label class="inline small"><input type="checkbox" bind:checked={clearOIDC} /> Remove the saved secret</label>
          {/if}
        </div>
      </div>
      <div class="grid2">
        <label class="field">
          <span>Button label</span>
          <input bind:value={s.oidc.label} maxlength="40" placeholder="Authentik" />
          <span class="hint">The sign-in page shows "Sign in with {s.oidc.label || 'single sign-on'}".</span>
        </label>
        <label class="field">
          <span>Scopes</span>
          <input bind:value={scopes} spellcheck="false" />
          <span class="hint">openid is always sent. Add groups if your provider needs it for the groups claim.</span>
        </label>
      </div>
      <label class="toggle">
        <input type="checkbox" role="switch" bind:checked={s.oidc.trust_mfa} />
        <span
          >The identity server asks for a second factor
          <span class="hint block"
            >On: users who set up the panel's authenticator app are not asked for its code after signing in this way. Off: they are, as after a password.</span
          ></span
        >
      </label>
      <details class="adv">
        <summary>Claims</summary>
        <div class="grid2">
          <label class="field"><span>Username claim</span><input bind:value={s.oidc.username_claim} spellcheck="false" /></label>
          <label class="field"><span>Groups claim</span><input bind:value={s.oidc.groups_claim} spellcheck="false" /></label>
        </div>
      </details>
      {@render accounts(s.oidc, 'oidc', 'A group name as the groups claim lists it.')}
    </fieldset>

    <h3 class="sub"><Icon name="users" /> LDAP</h3>
    <label class="toggle">
      <input type="checkbox" role="switch" bind:checked={s.ldap.enabled} />
      <span>Sign in with a directory account <span class="hint block">The sign-in form checks panel passwords and the directory.</span></span>
    </label>
    <fieldset disabled={!s.ldap.enabled}>
      <div class="grid2">
        <label class="field">
          <span>Server URL</span>
          <input bind:value={s.ldap.url} placeholder="ldaps://ldap.example.com" spellcheck="false" oninput={() => (ldapTest = null)} />
        </label>
        <div class="field">
          <span>Security</span>
          <Segmented
            id="ldap-sec"
            label="Security"
            options={[
              { value: 'ldaps', label: 'LDAPS' },
              { value: 'starttls', label: 'StartTLS' },
              { value: 'none', label: 'None' },
            ]}
            bind:value={s.ldap.security}
          />
          <span class="hint">LDAPS needs an ldaps:// URL. None only for a directory on this host.</span>
        </div>
      </div>
      <label class="field">
        <span>CA certificate</span>
        <textarea bind:value={s.ldap.ca_cert} rows="3" spellcheck="false" placeholder="-----BEGIN CERTIFICATE-----"></textarea>
        <span class="hint">PEM, for a directory with its own CA. Empty uses the system's certificates. Certificates are always checked.</span>
      </label>
      <div class="field">
        <span>Find users</span>
        <Segmented
          id="ldap-mode"
          label="Find users"
          options={[
            { value: 'search', label: 'Search with a service account' },
            { value: 'template', label: 'Bind DN template' },
          ]}
          bind:value={ldapMode}
        />
      </div>
      {#if ldapMode === 'search'}
        <div class="grid2">
          <label class="field"><span>Service account DN</span><input bind:value={s.ldap.bind_dn} placeholder="cn=craterium,ou=services,dc=example,dc=com" spellcheck="false" /></label>
          <div class="field">
            <span>Service account password</span>
            <input
              aria-label="Service account password"
              type="password"
              bind:value={s.ldap.bind_password}
              autocomplete="new-password"
              disabled={clearLDAP}
              placeholder={res.settings.ldap_bind_password_set ? 'Saved; type to replace' : ''}
            />
            {#if res.settings.ldap_bind_password_set}
              <label class="inline small"><input type="checkbox" bind:checked={clearLDAP} /> Remove the saved password</label>
            {/if}
          </div>
        </div>
        <div class="grid2">
          <label class="field"><span>Search base</span><input bind:value={s.ldap.base_dn} placeholder="ou=people,dc=example,dc=com" spellcheck="false" /></label>
          <label class="field"><span>User filter</span><input bind:value={s.ldap.user_filter} spellcheck="false" /></label>
        </div>
      {:else}
        <label class="field">
          <span>Bind DN template</span>
          <input bind:value={s.ldap.dn_template} placeholder={'uid={username},ou=people,dc=example,dc=com'} spellcheck="false" />
          <span class="hint">{'{username}'} is replaced by what the user types, escaped.</span>
        </label>
      {/if}
      <div class="grid2">
        <label class="field">
          <span>Username attribute</span>
          <input bind:value={s.ldap.username_attr} spellcheck="false" />
          <span class="hint">uid for OpenLDAP and lldap, sAMAccountName for Active Directory.</span>
        </label>
        <div class="field">
          <span>Order in the sign-in form</span>
          <Segmented
            id="ldap-order"
            label="Order in the sign-in form"
            options={[
              { value: 'local_first', label: 'Panel first' },
              { value: 'ldap_first', label: 'Directory first' },
            ]}
            bind:value={s.ldap.order}
          />
        </div>
      </div>
      <details class="adv">
        <summary>Attributes and groups</summary>
        <div class="grid2">
          <label class="field">
            <span>ID attribute</span>
            <input bind:value={s.ldap.id_attr} spellcheck="false" />
            <span class="hint">Never changes for an entry: entryUUID, objectGUID for Active Directory. Missing: the DN is used.</span>
          </label>
          <label class="field"><span>Display name attribute</span><input bind:value={s.ldap.display_name_attr} spellcheck="false" /></label>
          <label class="field"><span>Email attribute</span><input bind:value={s.ldap.email_attr} spellcheck="false" /></label>
        </div>
        <div class="grid2">
          <label class="field">
            <span>Group search base</span>
            <input bind:value={s.ldap.group_base_dn} placeholder="Empty: use memberOf" spellcheck="false" />
          </label>
          <label class="field">
            <span>Group filter</span>
            <input bind:value={s.ldap.group_filter} spellcheck="false" />
            <span class="hint">{'{dn}'} is the user's DN.</span>
          </label>
        </div>
      </details>
      <div class="test">
        <div class="grid2">
          <label class="field"><span>Test user (optional)</span><input bind:value={testUser} autocomplete="off" spellcheck="false" /></label>
          <label class="field"><span>Their password (optional)</span><input type="password" bind:value={testPassword} autocomplete="off" /></label>
        </div>
        <div class="row">
          <button type="button" class="btn btn--secondary" onclick={testLDAP} disabled={ldapTesting || !s.ldap.url}>Test connection</button>
          {#if ldapTesting}<Status state="starting" label="Checking" />{/if}
        </div>
        {#if ldapTest}
          {#each ldapTest.steps ?? [] as st (st)}<p class="row small"><Status state="running" label={st} /></p>{/each}
          {#if ldapTest.ok && ldapTest.groups}
            <p class="small muted">
              Groups: {ldapTest.groups.length ? ldapTest.groups.join(', ') : 'none'}{ldapTest.role ? ` · role from groups: ${ldapTest.role}` : ''}
            </p>
          {/if}
          {#if ldapTest.error}<p class="error"><Icon name="alert" size={24} /> {ldapTest.error}</p>{/if}
        {/if}
      </div>
      {@render accounts(s.ldap, 'ldap', 'A group DN or its name (the cn), e.g. craterium-admins.')}
    </fieldset>

    {#if error}<p class="error"><Icon name="alert" size={24} /> {error}</p>{/if}
    <div class="row">
      <button class="btn btn--primary" disabled={busy}>Save</button>
      {#if saved}<Status state="running" label="Saved" />{/if}
    </div>
  </form>
{/if}

<style>
  .grow {
    flex: 1;
    display: grid;
    min-width: 0;
  }
  .grid2 {
    display: grid;
    gap: var(--crt-space-4);
    grid-template-columns: repeat(auto-fit, minmax(200px, 1fr));
  }
  .sub {
    display: flex;
    align-items: center;
    gap: 8px;
    margin: var(--crt-space-2) 0 0;
  }
  h4.sub {
    font-size: var(--crt-type-body-size);
  }
  .block {
    display: block;
  }
  fieldset {
    display: grid;
    gap: var(--crt-space-4);
    margin: 0;
    padding: 0;
    border: 0;
    min-width: 0;
  }
  fieldset:disabled {
    opacity: 0.5;
  }
  .url-row {
    display: grid;
    grid-template-columns: minmax(0, 1fr) auto;
    gap: var(--crt-space-3);
  }
  .redirect {
    overflow-wrap: anywhere;
  }
  .inline {
    display: inline-flex;
    gap: 6px;
    align-items: center;
  }
  .inline input {
    accent-color: var(--crt-accent);
  }
  .adv[open] {
    display: grid;
    gap: var(--crt-space-3);
  }
  .adv summary {
    cursor: pointer;
    font-weight: 600;
    color: var(--crt-text-2);
  }
  .test {
    display: grid;
    gap: var(--crt-space-3);
    padding: var(--crt-space-4);
    background: var(--crt-surface-2);
    border-radius: var(--crt-radius-md);
  }
</style>
