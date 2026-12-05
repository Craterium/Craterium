// Passkeys with the browser's built-in JSON helpers (no client library).
// parseCreationOptionsFromJSON / parseRequestOptionsFromJSON / toJSON are in all
// current browsers (Chrome 129, Firefox 119, Safari 18.4).

import { api, ApiError, post } from './api.ts';

export function passkeysSupported(): boolean {
  return (
    typeof window !== 'undefined' &&
    'PublicKeyCredential' in window &&
    typeof PublicKeyCredential.parseCreationOptionsFromJSON === 'function'
  );
}

/**
 * Why passkeys can't be used on this page, or "" when they can. publicURL is
 * the panel's saved address: passkeys are bound to its host.
 */
export function passkeyProblem(publicURL?: string): string {
  if (typeof window === 'undefined') return '';
  let host = '';
  try {
    host = publicURL ? new URL(publicURL).hostname : '';
  } catch {
    /* ignore a half-typed URL */
  }
  const here = location.hostname;
  const elsewhere = !!host && here !== host && !here.endsWith('.' + host);
  const where = publicURL && elsewhere ? ` Open the panel at ${publicURL} for passkeys.` : '';
  // browsers hide PublicKeyCredential entirely outside a secure context
  if (!window.isSecureContext)
    return `Passkeys need https, and this page is plain http.${where || ' Set up https for the panel to use them.'} The authenticator app works here.`;
  if (elsewhere) return `Passkeys belong to ${host}, and this page is ${here}.${where} The authenticator app works here.`;
  if (!passkeysSupported()) return 'This browser does not support passkeys.';
  return '';
}

function friendly(e: unknown): Error {
  if (e instanceof DOMException) {
    if (e.name === 'NotAllowedError') return new Error('Cancelled, or the request timed out.');
    if (e.name === 'InvalidStateError') return new Error('This device already has a passkey for your account.');
    if (e.name === 'SecurityError')
      return new Error('Passkeys need https (or localhost) and the panel URL must match this address.');
  }
  return e instanceof Error ? e : new Error(String(e));
}

export async function registerPasskey(name: string): Promise<void> {
  const options = await post<{ publicKey: PublicKeyCredentialCreationOptionsJSON }>('/account/passkeys/begin');
  let cred: Credential | null;
  try {
    cred = await navigator.credentials.create({
      publicKey: PublicKeyCredential.parseCreationOptionsFromJSON(options.publicKey),
    });
  } catch (e) {
    throw friendly(e);
  }
  if (!cred) throw new Error('No passkey was created.');
  await api('POST', '/account/passkeys/finish?name=' + encodeURIComponent(name), (cred as PublicKeyCredential).toJSON());
}

export async function loginWithPasskey<T>(): Promise<T> {
  const options = await post<{ publicKey: PublicKeyCredentialRequestOptionsJSON }>('/auth/passkey/begin');
  let cred: Credential | null;
  try {
    cred = await navigator.credentials.get({
      publicKey: PublicKeyCredential.parseRequestOptionsFromJSON(options.publicKey),
    });
  } catch (e) {
    throw friendly(e);
  }
  if (!cred) throw new ApiError(401, 'No passkey was selected.');
  return post<T>('/auth/passkey/finish', (cred as PublicKeyCredential).toJSON());
}

/** A sensible default name for a new passkey, e.g. "Firefox on Windows". */
export function guessDeviceName(): string {
  const ua = navigator.userAgent;
  const browser = /Edg\//.test(ua)
    ? 'Edge'
    : /Firefox\//.test(ua)
      ? 'Firefox'
      : /Chrome\//.test(ua)
        ? 'Chrome'
        : /Safari\//.test(ua)
          ? 'Safari'
          : 'Browser';
  const os = /Windows/.test(ua)
    ? 'Windows'
    : /iPhone|iPad/.test(ua)
      ? 'iOS'
      : /Mac OS X/.test(ua)
        ? 'macOS'
        : /Android/.test(ua)
          ? 'Android'
          : /Linux/.test(ua)
            ? 'Linux'
            : '';
  return os ? `${browser} on ${os}` : browser;
}
