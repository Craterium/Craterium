<script lang="ts">
  // First-run onboarding. Steps 1-3 run before any account exists and are guarded by
  // the setup code from the panel log. Steps 4-7 run signed in as the new admin and
  // resume if the browser is closed halfway.
  import { goto } from '$app/navigation';
  import { onMount } from 'svelte';
  import { fly, fade } from 'svelte/transition';
  import { get, post, put, message, type Me, type Node, type ApiTest } from '#lib/api.ts';
  import { session } from '#lib/session.svelte.ts';
  import { bytes } from '#lib/format.ts';
  import Icon from '#lib/components/Icon.svelte';
  import Mark from '#lib/components/Mark.svelte';
  import Status from '#lib/components/Status.svelte';
  import PasswordMeter from '#lib/components/PasswordMeter.svelte';
  import PasskeyDialog from '#lib/components/PasskeyDialog.svelte';
  import { passkeyProblem } from '#lib/webauthn.ts';
  import TotpDialog from '#lib/components/TotpDialog.svelte';
  import AddNodeDialog from '#lib/components/AddNodeDialog.svelte';

  type Step = 'welcome' | 'instance' | 'account' | 'security' | 'software' | 'nodes' | 'done';
  const steps: { id: Step; label: string }[] = [
    { id: 'welcome', label: 'Hello' },
    { id: 'instance', label: 'Panel' },
    { id: 'account', label: 'You' },
    { id: 'security', label: 'Security' },
    { id: 'software', label: 'Software' },
    { id: 'nodes', label: 'Nodes' },
    { id: 'done', label: 'Done' },
  ];

  let step = $state<Step>('welcome');
  let dir = $state(1);
  let busy = $state(false);
  let error = $state('');
  const index = $derived(steps.findIndex((s) => s.id === step));

  let code = $state('');
  let instanceName = $state('');
  let publicURL = $state('');
  let urlLocked = $state(false);
  let minPw = $state(10);
  let username = $state('');
  let displayName = $state('');
  let password = $state('');
  let password2 = $state('');

  onMount(async () => {
    try {
      const s = await get<{
        needed: boolean;
        suggested_url: string;
        public_url_locked: boolean;
        public_url: string;
        default_api_url: string;
        password_min_length: number;
      }>('/setup');
      publicURL = s.public_url_locked ? s.public_url : s.suggested_url;
      urlLocked = s.public_url_locked;
      minPw = s.password_min_length;
      apiURL = defaultAPI = s.default_api_url;
      if (!s.needed && session.me) {
        // the account exists already: resume after it
        const settings = await get<{ craterium_api_url: string }>('/settings');
        apiURL = settings.craterium_api_url;
        go('security');
      }
    } catch (e) {
      error = message(e);
    }
  });

  function go(to: Step) {
    dir = steps.findIndex((s) => s.id === to) >= index ? 1 : -1;
    error = '';
    step = to;
    if (to === 'nodes') loadNodes();
  }

  async function run(fn: () => Promise<void>) {
    busy = true;
    error = '';
    try {
      await fn();
    } catch (e) {
      error = message(e);
    } finally {
      busy = false;
    }
  }

  // ---- 1-3: code, instance, account ----
  function verifyCode(e: SubmitEvent) {
    e.preventDefault();
    run(async () => {
      await post('/setup/verify', { code });
      go('instance');
    });
  }

  function createAccount(e: SubmitEvent) {
    e.preventDefault();
    if (password !== password2) {
      error = 'The passwords do not match.';
      return;
    }
    run(async () => {
      session.me = await post<Me>('/setup', {
        code,
        instance_name: instanceName,
        public_url: publicURL,
        username,
        display_name: displayName,
        password,
      });
      if (session.instance) {
        session.instance.setup_needed = false;
        session.instance.name = instanceName;
      }
      password = password2 = code = '';
      go('security');
    });
  }

  // ---- 4: security ----
  let passkeyOpen = $state(false);
  const urlElsewhere = $derived.by(() => {
    try {
      return typeof location !== 'undefined' && new URL(publicURL).host !== location.host;
    } catch {
      return false;
    }
  });
  const passkeyBlocked = $derived(step === 'security' ? passkeyProblem(publicURL) : '');
  let totpOpen = $state(false);
  let passkeys = $state(0);
  let totpOn = $state(false);

  // ---- 5: software ----
  let apiURL = $state('');
  let defaultAPI = $state('');
  let test = $state<ApiTest | null>(null);
  let testing = $state(false);

  async function testAPI() {
    testing = true;
    test = null;
    try {
      test = await post<ApiTest>('/settings/craterium-api/test', { url: apiURL });
    } catch (e) {
      test = { ok: false, error: message(e) };
    } finally {
      testing = false;
    }
  }
  $effect(() => {
    if (step === 'software' && !test && !testing && apiURL) testAPI();
  });
  function saveSoftware() {
    run(async () => {
      await put('/settings', { craterium_api_url: apiURL });
      go('nodes');
    });
  }

  // ---- 6: nodes ----
  let nodes = $state<Node[]>([]);
  let addOpen = $state(false);
  async function loadNodes() {
    try {
      nodes = await get<Node[]>('/nodes');
    } catch (e) {
      error = message(e);
    }
  }

  // ---- 7: done ----
  function finish() {
    run(async () => {
      await post('/onboarding/complete');
      if (session.instance) {
        session.instance.onboarding_done = true;
        if (!urlLocked) session.instance.public_url = publicURL;
      }
      goto('/');
    });
  }
</script>

<main class="setup">
  <div class="frame">
    <ol class="progress" aria-label="Setup progress">
      {#each steps as s, i (s.id)}
        <li class:done={i < index} class:current={i === index} aria-current={i === index ? 'step' : undefined}>
          <span class="dot"></span>
          <span class="name">{s.label}</span>
        </li>
      {/each}
    </ol>

    {#key step}
      <section class="card step" in:fly={{ x: 24 * dir, duration: 200, delay: 100 }} out:fade={{ duration: 90 }}>
        {#if step === 'welcome'}
          <div class="hero">
            <Mark size={96} />
            <div>
              <p class="eyebrow">Welcome to</p>
              <h1>Craterium</h1>
            </div>
          </div>
          <p class="lead">Your own Minecraft server panel, on your own hardware. Let's get it ready. This takes about two minutes.</p>
          <form class="stack" onsubmit={verifyCode}>
            <label class="field">
              <span>Setup code</span>
              <input class="mono" bind:value={code} placeholder="XXXX-XXXX-XXXX" autocomplete="off" spellcheck="false" required />
              <span class="hint">
                Printed in the panel log at startup, so only someone with access to the machine can claim this panel.
                With Docker: <code>docker compose logs craterium</code>
              </span>
            </label>
            {#if error}<p class="error" role="alert"><Icon name="alert" size={24} /> {error}</p>{/if}
            <div class="actions">
              <button class="btn btn--primary" disabled={busy || !code}>Let's go <Icon name="arrow-right" /></button>
            </div>
          </form>
        {:else if step === 'instance'}
          <header>
            <Icon name="flag" size={48} duotone />
            <div>
              <h2>Name your panel</h2>
              <p class="muted">Shown in the browser tab, on the sign-in page and in authenticator apps.</p>
            </div>
          </header>
          <form class="stack" onsubmit={(e) => (e.preventDefault(), go('account'))}>
            <label class="field">
              <span>Panel name</span>
              <input bind:value={instanceName} placeholder="e.g. Blocky Friends" maxlength="48" required />
            </label>
            <label class="field">
              <span>Panel URL</span>
              <input type="url" bind:value={publicURL} disabled={urlLocked} required />
              <span class="hint">
                {#if urlLocked}
                  Set in the config file (<code>server.public_url</code>).
                {:else}
                  The address you and your agents use to reach this panel. Passkeys are tied to it, so use the final domain if
                  you have one.
                {/if}
                {#if urlElsewhere}
                  <br />You're on {location.host} now. That's fine for setup; passkeys only work at the address above.
                {/if}
              </span>
            </label>
            <div class="actions">
              <button type="button" class="btn btn--ghost" onclick={() => go('welcome')}>Back</button>
              <button class="btn btn--primary">Continue <Icon name="arrow-right" /></button>
            </div>
          </form>
        {:else if step === 'account'}
          <header>
            <Icon name="player" size={48} duotone />
            <div>
              <h2>Create your admin account</h2>
              <p class="muted">You can invite more people later.</p>
            </div>
          </header>
          <form class="stack" onsubmit={createAccount}>
            <div class="grid2">
              <label class="field">
                <span>Username</span>
                <input bind:value={username} autocomplete="username" required />
              </label>
              <label class="field">
                <span>Display name <span class="muted">(optional)</span></span>
                <input bind:value={displayName} autocomplete="nickname" maxlength="64" />
              </label>
            </div>
            <label class="field">
              <span>Password</span>
              <input type="password" bind:value={password} autocomplete="new-password" minlength={minPw} required />
            </label>
            <PasswordMeter value={password} min={minPw} />
            <label class="field">
              <span>Repeat password</span>
              <input type="password" bind:value={password2} autocomplete="new-password" required />
            </label>
            {#if error}<p class="error" role="alert"><Icon name="alert" size={24} /> {error}</p>{/if}
            <div class="actions">
              <button type="button" class="btn btn--ghost" onclick={() => go('instance')}>Back</button>
              <button class="btn btn--primary" disabled={busy}>Create account <Icon name="arrow-right" /></button>
            </div>
          </form>
        {:else if step === 'security'}
          <header>
            <Icon name="shield" size={48} duotone />
            <div>
              <h2>Lock it down</h2>
              <p class="muted">This panel controls your servers. Add a passkey, an authenticator app, or both. You can also do it later under Account.</p>
            </div>
          </header>

          <div class="options">
            <div class="option" class:on={passkeys > 0}>
              <Icon name="key" size={36} duotone />
              <div>
                <h3>Passkey</h3>
                <p class="small muted">Fingerprint, face or security key. No password needed.</p>
              </div>
              {#if passkeys > 0}
                <Status state="running" label={passkeys === 1 ? 'Added' : `${passkeys} added`} />
              {:else}
                <button class="btn btn--secondary btn--sm" onclick={() => (passkeyOpen = true)} disabled={!!passkeyBlocked}>Add</button>
              {/if}
              {#if passkeyBlocked && passkeys === 0}<p class="small muted wide">{passkeyBlocked}</p>{/if}
            </div>
            <div class="option" class:on={totpOn}>
              <Icon name="clock" size={36} duotone />
              <div>
                <h3>Authenticator app</h3>
                <p class="small muted">A 6-digit code after your password.</p>
              </div>
              {#if totpOn}
                <Status state="running" label="On" />
              {:else}
                <button class="btn btn--secondary btn--sm" onclick={() => (totpOpen = true)}>Set up</button>
              {/if}
            </div>
          </div>

          <div class="actions">
            <span class="spacer"></span>
            <button class="btn {passkeys > 0 || totpOn ? 'btn--primary' : 'btn--ghost'}" onclick={() => go('software')}>
              {passkeys > 0 || totpOn ? 'Continue' : 'Skip for now'}
              <Icon name="arrow-right" />
            </button>
          </div>
        {:else if step === 'software'}
          <header>
            <Icon name="package" size={48} duotone />
            <div>
              <h2>Where server software comes from</h2>
              <p class="muted">
                Craterium installs Paper, Fabric, NeoForge and more through a Craterium API. The public instance works out of the
                box; run your own if you prefer.
              </p>
            </div>
          </header>

          <div class="stack">
            <label class="field">
              <span>Craterium API</span>
              <div class="url-row">
                <input type="url" bind:value={apiURL} onchange={() => (test = null)} />
                <button class="btn btn--secondary" onclick={testAPI} disabled={testing}>Test</button>
              </div>
            </label>
            {#if apiURL !== defaultAPI}
              <button class="linkish small" onclick={() => ((apiURL = defaultAPI), (test = null))}>Use the public instance</button>
            {/if}

            <div class="probe" aria-live="polite">
              {#if testing}
                <Status state="starting" label="Checking {apiURL}" />
              {:else if test?.ok}
                <div class="row small">
                  <Status state="running" label="Connected" />
                  <span class="muted">version {test.version} · {test.latency_ms} ms · {test.software?.length} projects</span>
                </div>
                <ul class="chips">
                  {#each test.software ?? [] as sw (sw.id)}
                    <li class:off={!sw.downloadable} title={sw.downloadable ? sw.category : `${sw.category}, not downloadable here`}>{sw.name}</li>
                  {/each}
                </ul>
              {:else if test}
                <p class="error"><Icon name="alert" size={24} /> {test.error}</p>
              {/if}
            </div>
          </div>

          {#if error}<p class="error" role="alert"><Icon name="alert" size={24} /> {error}</p>{/if}
          <div class="actions">
            <button class="btn btn--ghost" onclick={() => go('security')}>Back</button>
            <button class="btn btn--primary" onclick={saveSoftware} disabled={busy || testing}>
              {test?.ok ? 'Continue' : 'Save anyway'} <Icon name="arrow-right" />
            </button>
          </div>
        {:else if step === 'nodes'}
          <header>
            <Icon name="nodes" size={48} duotone />
            <div>
              <h2>Your machines</h2>
              <p class="muted">
                Servers run on nodes. This machine is a node already, so you can start right away. Add more machines any time;
                their agent dials out to this panel, so they need no open ports.
              </p>
            </div>
          </header>

          <ul class="nodes">
            {#each nodes as n (n.id)}
              <li>
                <Icon name={n.local ? 'home' : 'server'} size={36} duotone />
                <div>
                  <strong>{n.name}</strong>
                  {#if n.local}<span class="tag">This machine</span>{/if}
                  <p class="small muted">
                    {n.info.hostname ?? ''} · {n.info.os}/{n.info.arch} · {n.info.cpus} CPUs · {bytes(n.info.memory_bytes)} RAM ·
                    {n.info.docker?.available ? `Docker ${n.info.docker.version}` : 'no Docker (native Java only)'}
                  </p>
                </div>
                {#if n.online}<Status state="running" label="Online" />{:else}<Status state="stopped" label="Offline" />{/if}
              </li>
            {:else}
              <li class="muted">No nodes yet.</li>
            {/each}
          </ul>
          <button class="btn btn--secondary add" onclick={() => (addOpen = true)}><Icon name="plus" /> Add another machine</button>

          {#if error}<p class="error" role="alert"><Icon name="alert" size={24} /> {error}</p>{/if}
          <div class="actions">
            <button class="btn btn--ghost" onclick={() => go('software')}>Back</button>
            <button class="btn btn--primary" onclick={() => go('done')}>Continue <Icon name="arrow-right" /></button>
          </div>
        {:else if step === 'done'}
          <div class="finale">
            <Mark size={96} />
            <h1>Touchdown.</h1>
            <p class="lead">{instanceName || session.instance?.name} is ready. Next up: your first server.</p>
            {#if error}<p class="error" role="alert"><Icon name="alert" size={24} /> {error}</p>{/if}
            <button class="btn btn--primary" onclick={finish} disabled={busy}>Open my panel <Icon name="arrow-right" /></button>
          </div>
        {/if}
      </section>
    {/key}

    <p class="foot small muted">Craterium is free software under the AGPL-3.0. Not an official Minecraft product.</p>
  </div>
</main>

<PasskeyDialog bind:open={passkeyOpen} onadded={() => passkeys++} {publicURL} />
<TotpDialog bind:open={totpOpen} onenabled={() => (totpOn = true)} />
<AddNodeDialog bind:open={addOpen} oncreated={loadNodes} />

<style>
  .setup {
    min-height: 100vh;
    display: grid;
    place-items: center;
    padding: var(--crt-space-6) var(--crt-space-4);
    background: var(--crt-bg);
  }
  .frame {
    width: min(640px, 100%);
    display: grid;
    gap: var(--crt-space-5);
    min-width: 0;
  }

  .progress {
    list-style: none;
    margin: 0;
    padding: 0;
    display: grid;
    grid-template-columns: repeat(7, 1fr);
    gap: 4px;
  }
  .progress li {
    display: grid;
    gap: 6px;
    font-size: var(--crt-type-label-size);
    color: var(--crt-text-3);
  }
  .progress .dot {
    height: 8px;
    background: var(--crt-surface-3);
  }
  .progress .done .dot {
    background: var(--crt-palette-moldavite-deep);
  }
  .progress .current .dot {
    background: var(--crt-accent);
  }
  .progress .current {
    color: var(--crt-text);
    font-weight: 600;
  }
  @media (max-width: 520px) {
    .progress .name {
      display: none;
    }
  }

  .step {
    padding: var(--crt-space-6);
    gap: var(--crt-space-5);
    box-shadow: var(--crt-shadow-pop);
  }
  .step header {
    display: flex;
    gap: var(--crt-space-4);
    align-items: center;
  }
  .step header div {
    display: grid;
    gap: var(--crt-space-1);
  }

  .hero {
    display: flex;
    gap: var(--crt-space-5);
    align-items: center;
  }
  .hero h1 {
    font-size: var(--crt-type-display-size);
    line-height: var(--crt-type-display-line);
  }
  .eyebrow {
    font-family: var(--crt-font-mono);
    color: var(--crt-accent);
    font-size: var(--crt-type-small-size);
  }
  .lead {
    font-size: 18px;
    line-height: 28px;
    color: var(--crt-text-2);
  }

  .actions {
    display: flex;
    gap: var(--crt-space-3);
    justify-content: flex-end;
    align-items: center;
    flex-wrap: wrap;
  }
  .actions > .btn--ghost:first-child {
    margin-right: auto;
  }
  .grid2 {
    display: grid;
    gap: var(--crt-space-4);
    grid-template-columns: repeat(auto-fit, minmax(200px, 1fr));
  }
  .url-row {
    display: grid;
    grid-template-columns: minmax(0, 1fr) auto;
    gap: var(--crt-space-3);
  }

  .options {
    display: grid;
    gap: var(--crt-space-3);
  }
  .option {
    display: grid;
    grid-template-columns: auto minmax(0, 1fr) auto;
    gap: var(--crt-space-4);
    align-items: center;
    padding: var(--crt-space-4);
    border: 2px solid var(--crt-border);
    border-radius: var(--crt-radius-md);
    background: var(--crt-surface-2);
  }
  .option.on {
    border-color: var(--crt-status-running);
  }
  .option .wide {
    grid-column: 1 / -1;
    margin: 0;
  }

  .linkish {
    justify-self: start;
    background: none;
    border: 0;
    padding: 0;
    color: var(--crt-accent);
    text-decoration: underline;
    text-decoration-thickness: 2px;
    cursor: pointer;
    font: inherit;
  }
  .probe {
    min-height: 48px;
    display: grid;
    gap: var(--crt-space-3);
  }
  .chips {
    list-style: none;
    margin: 0;
    padding: 0;
    display: flex;
    flex-wrap: wrap;
    gap: 6px;
  }
  .chips li {
    padding: 2px 10px;
    border: 2px solid var(--crt-border-strong);
    border-radius: var(--crt-radius-sm);
    font-size: var(--crt-type-small-size);
    background: var(--crt-surface-2);
  }
  .chips li.off {
    opacity: 0.5;
    border-style: dashed;
  }

  .nodes {
    list-style: none;
    margin: 0;
    padding: 0;
    display: grid;
    gap: var(--crt-space-3);
  }
  .nodes li {
    display: grid;
    grid-template-columns: auto minmax(0, 1fr) auto;
    gap: var(--crt-space-4);
    align-items: center;
    padding: var(--crt-space-4);
    background: var(--crt-surface-2);
    border: 2px solid var(--crt-border);
    border-radius: var(--crt-radius-md);
  }
  .tag {
    margin-left: 8px;
    padding: 0 6px;
    font-size: var(--crt-type-label-size);
    font-weight: 600;
    background: var(--crt-palette-moss);
    color: var(--crt-palette-moldavite);
    border-radius: var(--crt-radius-sm);
  }
  .add {
    justify-self: start;
  }

  .finale {
    display: grid;
    justify-items: center;
    text-align: center;
    gap: var(--crt-space-4);
    padding-block: var(--crt-space-5);
  }
  .foot {
    text-align: center;
  }
</style>
