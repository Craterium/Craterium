<script lang="ts">
  import '../app.css';
  import { goto } from '$app/navigation';
  import { page } from '$app/state';
  import { onMount } from 'svelte';
  import { post, message } from '#lib/api.ts';
  import { session, currentTheme, applyTheme, type Theme } from '#lib/session.svelte.ts';
  import Icon from '#lib/components/Icon.svelte';
  import Logo from '#lib/components/Logo.svelte';
  import Mark from '#lib/components/Mark.svelte';
  import NotificationBell from '#lib/components/NotificationBell.svelte';
  import { sounds } from '#lib/sounds.svelte.ts';

  let { children } = $props();
  let loadError = $state('');
  let theme = $state<Theme>('system');
  let navOpen = $state(false);
  // one bell: in the top bar on phones, next to the logo otherwise
  let narrow = $state(false);
  onMount(() => {
    const mq = window.matchMedia('(max-width: 860px)');
    narrow = mq.matches;
    const on = () => (narrow = mq.matches);
    mq.addEventListener('change', on);
    return () => mq.removeEventListener('change', on);
  });

  onMount(async () => {
    theme = currentTheme();
    applyTheme(theme);
    try {
      await session.refresh();
    } catch (e) {
      loadError = message(e);
    }
  });

  // server sounds: only while someone is signed in
  $effect(() => {
    if (session.me) return sounds.attach();
  });

  const path = $derived(page.url.pathname);
  const bare = $derived(path.startsWith('/setup') || path.startsWith('/login'));

  // route guards
  $effect(() => {
    if (!session.loaded || !session.instance) return;
    const inst = session.instance;
    const me = session.me;
    if (inst.setup_needed) {
      if (!path.startsWith('/setup')) goto('/setup', { replaceState: true });
    } else if (!me) {
      if (!path.startsWith('/login')) goto('/login?next=' + encodeURIComponent(path), { replaceState: true });
    } else if (me.user.role === 'admin' && !inst.onboarding_done) {
      if (!path.startsWith('/setup')) goto('/setup', { replaceState: true });
    } else if (bare) {
      goto('/', { replaceState: true });
    }
  });

  $effect(() => {
    // close the mobile nav after navigating
    path;
    navOpen = false;
  });

  const nav = [
    { href: '/', label: 'Dashboard', icon: 'home' },
    { href: '/servers', label: 'Servers', icon: 'server' },
    { href: '/players', label: 'Players', icon: 'player' },
    { href: '/network', label: 'Network', icon: 'network' },
    { href: '/nodes', label: 'Nodes', icon: 'nodes' },
    { href: '/software', label: 'Software', icon: 'package' },
  ];
  const adminNav = [
    { href: '/users', label: 'Users', icon: 'users' },
    { href: '/bans', label: 'IP bans', icon: 'ban' },
    { href: '/privacy', label: 'Privacy', icon: 'shield' },
    { href: '/settings', label: 'Settings', icon: 'settings' },
  ];

  function active(href: string) {
    return href === '/' ? path === '/' : path.startsWith(href);
  }

  function cycleTheme() {
    theme = theme === 'system' ? 'dark' : theme === 'dark' ? 'light' : 'system';
    applyTheme(theme);
  }

  // opened at another address than the saved panel URL (e.g. http://<LAN IP>)
  let elsewhereHidden = $state(true);
  const otherAddress = $derived.by(() => {
    const pub = session.instance?.public_url;
    if (!pub || typeof location === 'undefined') return '';
    try {
      return new URL(pub).origin === location.origin ? '' : pub;
    } catch {
      return '';
    }
  });
  onMount(() => {
    try {
      elsewhereHidden = localStorage.getItem('crt-elsewhere-hidden') === location.origin;
    } catch {
      elsewhereHidden = false;
    }
  });
  function hideElsewhere() {
    elsewhereHidden = true;
    try {
      localStorage.setItem('crt-elsewhere-hidden', location.origin);
    } catch {
      /* private mode: hidden until reload */
    }
  }

  async function dismissNotice() {
    try {
      await post('/account/notice/dismiss');
      if (session.me) session.me.notice = '';
    } catch (e) {
      loadError = message(e);
    }
  }

  async function logout() {
    await post('/auth/logout');
    session.me = null;
    goto('/login');
  }
</script>

<svelte:head>
  <title>{session.instance?.name ?? 'Craterium'}</title>
</svelte:head>

{#if loadError}
  <main class="center">
    <div class="card" style="max-width: 460px">
      <Mark size={48} />
      <h2>Cannot reach the panel</h2>
      <p class="muted">{loadError}</p>
      <button class="btn btn--primary" onclick={() => location.reload()}>Try again</button>
    </div>
  </main>
{:else if !session.loaded}
  <main class="center" aria-busy="true">
    <Mark size={48} label="Loading" />
  </main>
{:else if bare || !session.me}
  {@render children()}
{:else}
  <div class="shell" class:nav-open={navOpen}>
    <header class="topbar">
      <button class="btn btn--ghost menu" onclick={() => (navOpen = !navOpen)} aria-expanded={navOpen} aria-controls="sidebar">
        <Icon name="menu" />
        <span class="visually-hidden">Menu</span>
      </button>
      <a href="/" class="brand"><Logo size={24} /></a>
      <span class="spacer"></span>
      {#if narrow}<NotificationBell />{/if}
    </header>

    <aside id="sidebar" class="sidebar">
      <div class="brand-row desktop-only">
        <a href="/" class="brand"><Logo size={24} /></a>
        {#if !narrow}<NotificationBell />{/if}
      </div>
      <p class="instance small muted">{session.instance?.name}</p>
      <nav aria-label="Main">
        {#each nav as item (item.href)}
          <a href={item.href} class:active={active(item.href)} aria-current={active(item.href) ? 'page' : undefined}>
            <Icon name={item.icon} />
            {item.label}
          </a>
        {/each}
        {#if session.isAdmin}
          <span class="nav-label">Admin</span>
          {#each adminNav as item (item.href)}
            <a href={item.href} class:active={active(item.href)} aria-current={active(item.href) ? 'page' : undefined}>
              <Icon name={item.icon} />
              {item.label}
            </a>
          {/each}
        {/if}
      </nav>
      <div class="spacer"></div>
      <div class="user">
        <a href="/account" class="who" class:active={active('/account')}>
          <span class="avatar" aria-hidden="true">{(session.me.user.display_name || session.me.user.username)[0]}</span>
          <span>
            <strong>{session.me.user.display_name || session.me.user.username}</strong>
            <span class="small muted">{session.me.user.role}</span>
          </span>
        </a>
        <div class="row">
          <button class="btn btn--ghost btn--sm" onclick={cycleTheme} title="Theme: {theme}">
            <Icon name={theme === 'light' ? 'sun' : theme === 'dark' ? 'moon' : 'monitor'} size={24} />
            {theme === 'system' ? 'Auto' : theme === 'dark' ? 'Dark' : 'Light'}
          </button>
          <button class="btn btn--ghost btn--sm" onclick={logout}>
            <Icon name="power" size={24} /> Sign out
          </button>
        </div>
      </div>
    </aside>

    <main class="content">
      {#if session.me.notice}
        <p class="note security-notice" role="alert">
          <Icon name="shield" size={24} />
          <span>{session.me.notice} <a href="/account">Account</a></span>
          <button class="btn btn--ghost btn--sm" onclick={dismissNotice}>Dismiss</button>
        </p>
      {/if}
      {#if otherAddress && !elsewhereHidden}
        <p class="note elsewhere">
          <Icon name="alert" size={24} />
          <span>
            You're using the panel at {location.host}. Its address is <a href={otherAddress}>{otherAddress}</a>; passkeys and
            agent links use that one.
          </span>
          <button class="btn btn--ghost btn--sm" onclick={hideElsewhere}>Hide</button>
        </p>
      {/if}
      {@render children()}
    </main>
  </div>
{/if}

<style>
  .security-notice {
    margin-bottom: var(--crt-space-4);
    border: 2px solid var(--crt-status-starting);
  }
  .security-notice span,
  .elsewhere span {
    flex: 1;
  }
  .elsewhere {
    margin-bottom: var(--crt-space-4);
  }
  .center {
    min-height: 100vh;
    display: grid;
    place-items: center;
    padding: var(--crt-space-5);
  }

  .shell {
    min-height: 100vh;
    display: grid;
    grid-template-columns: var(--sidebar-w) 1fr;
  }

  .topbar {
    display: none;
  }

  .sidebar {
    position: sticky;
    top: 0;
    height: 100vh;
    display: flex;
    flex-direction: column;
    gap: var(--crt-space-2);
    padding: var(--crt-space-5) var(--crt-space-4);
    background: var(--crt-surface-1);
    border-right: 2px solid var(--crt-border);
    overflow-y: auto;
  }
  .brand {
    display: inline-flex;
    padding: 4px 8px;
  }
  .brand-row {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: var(--crt-space-2);
  }
  .instance {
    padding: 0 8px var(--crt-space-4);
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }

  nav {
    display: grid;
    gap: 2px;
  }
  nav a,
  .who {
    display: flex;
    align-items: center;
    gap: var(--crt-space-3);
    padding: 8px;
    border-radius: var(--crt-radius-md);
    color: var(--crt-text-2);
    text-decoration: none;
    font-weight: 500;
    border: 2px solid transparent;
  }
  nav a:hover,
  .who:hover {
    background: var(--crt-surface-2);
    color: var(--crt-text);
  }
  nav a.active,
  .who.active {
    background: var(--crt-surface-2);
    border-color: var(--crt-border);
    color: var(--crt-text);
  }
  nav a.active :global(.icon) {
    color: var(--crt-accent);
  }
  .nav-label {
    padding: var(--crt-space-4) 8px 4px;
    font-size: var(--crt-type-label-size);
    font-weight: 500;
    color: var(--crt-text-3);
    text-transform: uppercase;
    letter-spacing: 0.08em;
  }

  .user {
    display: grid;
    gap: var(--crt-space-2);
    padding-top: var(--crt-space-3);
    border-top: 2px solid var(--crt-border);
  }
  .who > span:last-child {
    display: grid;
    line-height: 1.2;
    min-width: 0;
  }
  .who strong {
    color: var(--crt-text);
    overflow: hidden;
    text-overflow: ellipsis;
  }
  .avatar {
    width: 36px;
    height: 36px;
    display: grid;
    place-items: center;
    flex: none;
    background: var(--crt-palette-moss);
    color: var(--crt-palette-moldavite);
    font-weight: 700;
    text-transform: uppercase;
    border-radius: var(--crt-radius-md);
  }

  .content {
    padding: var(--crt-space-7) clamp(16px, 4vw, 56px);
    max-width: 2400px;
    width: 100%;
    /* a grid item may not grow wider than the viewport because of wide content */
    min-width: 0;
  }

  @media (max-width: 860px) {
    .shell {
      grid-template-columns: 1fr;
    }
    .topbar {
      display: flex;
      align-items: center;
      gap: var(--crt-space-2);
      padding: var(--crt-space-2) var(--crt-space-3);
      border-bottom: 2px solid var(--crt-border);
      background: var(--crt-surface-1);
      position: sticky;
      top: 0;
      z-index: 20;
    }
    .desktop-only {
      display: none;
    }
    .sidebar {
      display: none;
      position: fixed;
      inset: 58px 0 0 0;
      height: auto;
      z-index: 10;
      border-right: 0;
    }
    .nav-open .sidebar {
      display: flex;
    }
    .content {
      padding-top: var(--crt-space-5);
    }
  }
</style>
