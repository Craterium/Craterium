<script lang="ts">
  // Users table: a user's linked identity server accounts and invitation.
  import { del, put, message } from '#lib/api.ts';
  import type { Identity } from '#lib/sso.ts';
  import Icon from './Icon.svelte';

  let {
    userId,
    identities,
    invite,
    noPassword,
    onchange,
  }: { userId: string; identities: Identity[]; invite: string; noPassword: boolean; onchange: () => void } = $props();
  let error = $state('');

  async function run(fn: () => Promise<unknown>) {
    error = '';
    try {
      await fn();
      onchange();
    } catch (e) {
      error = message(e);
    }
  }
</script>

{#each identities as i (i.id)}
  <span class="sso small" class:off={!i.active}>
    <Icon name={i.provider === 'ldap' ? 'users' : 'login'} size={12} />
    {i.provider === 'ldap' ? 'LDAP' : 'SSO'}: {i.username || i.email || i.subject}
    <button
      class="btn btn--ghost btn--sm x"
      title="Unlink"
      aria-label="Unlink {i.username || i.subject}"
      onclick={() => run(() => del(`/users/${userId}/identities/${i.id}`))}><Icon name="close" size={12} /></button
    >
  </span>
{/each}
{#if invite}
  <span class="sso small">
    <Icon name="mail" size={12} /> invited as {invite}
    <button class="btn btn--ghost btn--sm x" title="Withdraw" aria-label="Withdraw the invitation" onclick={() => run(() => put(`/users/${userId}/sso`, { invite: '' }))}
      ><Icon name="close" size={12} /></button
    >
  </span>
{/if}
{#if noPassword}<span class="sso small muted">no password</span>{/if}
{#if error}<span class="error small">{error}</span>{/if}

<style>
  .sso {
    display: inline-flex;
    gap: 4px;
    align-items: center;
    margin: 2px 6px 0 0;
    color: var(--crt-text-2);
  }
  .off {
    text-decoration: line-through;
  }
  .x {
    min-height: 24px;
    padding: 2px 4px;
  }
</style>
