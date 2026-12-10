// Single sign-on: OpenID Connect and LDAP (internal/httpapi/sso.go).

export interface AuthMethods {
  /** who may sign in with a password or passkey */
  local: 'everyone' | 'admins';
  oidc: { enabled: boolean; label?: string };
  ldap: boolean;
}

export interface Accounts {
  auto_create: boolean;
  default_role: 'operator' | 'viewer';
  default_restricted: boolean;
  required_group: string;
  admin_group: string;
  operator_group: string;
}

export interface OIDCConfig extends Accounts {
  enabled: boolean;
  issuer: string;
  client_id: string;
  /** write-only: "" keeps the saved secret */
  client_secret: string;
  scopes: string[];
  label: string;
  username_claim: string;
  groups_claim: string;
  trust_mfa: boolean;
}

export interface LDAPConfig extends Accounts {
  enabled: boolean;
  url: string;
  security: 'ldaps' | 'starttls' | 'none';
  ca_cert: string;
  bind_dn: string;
  /** write-only: "" keeps the saved password */
  bind_password: string;
  base_dn: string;
  user_filter: string;
  dn_template: string;
  username_attr: string;
  id_attr: string;
  display_name_attr: string;
  email_attr: string;
  group_base_dn: string;
  group_filter: string;
  order: 'local_first' | 'ldap_first';
}

export interface SSOSettings {
  local_login: 'everyone' | 'admins';
  oidc: OIDCConfig;
  ldap: LDAPConfig;
}

export interface SSOSettingsResponse {
  settings: SSOSettings & {
    oidc_client_secret_set: boolean;
    ldap_bind_password_set: boolean;
  };
  /** where the identity server sends the browser back; enter it there */
  redirect_url: string;
  public_url_set: boolean;
  ldap_issuer: string;
}

export interface Identity {
  id: string;
  user_id: string;
  provider: 'oidc' | 'ldap';
  issuer: string;
  subject: string;
  username: string;
  email: string;
  created_at: string;
  last_login_at: string | null;
  /** the provider is on and still the same server */
  active: boolean;
}

export interface MyIdentities {
  identities: Identity[];
  oidc: { enabled: boolean; label: string };
  ldap: boolean;
  /** password and passkey sign-in allowed for this user */
  local: boolean;
  password: boolean;
}

export interface UsersSSO {
  users: Record<string, { identities: Identity[]; invite: string }>;
  no_password: string[];
  oidc: boolean;
  ldap: boolean;
}

export interface OIDCTest {
  ok: boolean;
  error?: string;
  discovery?: { issuer: string; token_endpoint: string; userinfo_endpoint: string; scopes_supported?: string[]; warnings: string[] };
}

export interface LDAPTest {
  ok: boolean;
  steps: string[] | null;
  error?: string;
  user?: string;
  groups?: string[];
  role?: string;
}

/** text for ?sso_error= codes after a redirect from the identity server */
export function ssoErrorText(code: string, label = 'single sign-on'): string {
  switch (code) {
    case 'state':
      return 'That sign-in expired or was started in another browser. Try again.';
    case 'denied':
      return `Sign-in with ${label} was cancelled.`;
    case 'failed':
      return `Sign-in with ${label} failed. Try again; if it keeps failing, an admin finds the reason in the panel log.`;
    case 'unknown':
      return `Your ${label} account is not linked to a panel account. Ask an admin to invite you, or sign in with your password and link it under Account.`;
    case 'group':
      return `Your ${label} account is not in the group that may use this panel. Ask an admin.`;
    case 'off':
      return 'Single sign-on was turned off. Sign in with your password.';
    case 'taken':
      return 'This account is linked to another panel user already, or you have one linked from this server. Unlink it there first.';
    case 'session':
      return 'You were signed out while linking. Sign in and try again.';
  }
  return code ? 'Sign-in failed. Try again.' : '';
}

export function providerName(i: Pick<Identity, 'provider'>, oidcLabel = 'OpenID Connect'): string {
  return i.provider === 'ldap' ? 'Directory (LDAP)' : oidcLabel;
}
