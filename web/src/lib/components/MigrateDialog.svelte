<script lang="ts">
  // "Change version or software": pick a target, read what the change means
  // (the plan), confirm, then follow the job. See internal/httpapi/migrate.go.
  import { get, post, message, type Server, type Software, type Version } from '#lib/api.ts';
  import {
    blockedBy,
    sideLabel,
    sortConsequences,
    statusLabel,
    statusTone,
    updatable,
    type MigratePlan,
    type MigrationView,
  } from '#lib/migrate.ts';
  import Modal from './Modal.svelte';
  import Icon from './Icon.svelte';
  import Status from './Status.svelte';
  import InstallProgress from './InstallProgress.svelte';
  import UnverifiedConfirm from './UnverifiedConfirm.svelte';

  let {
    open = $bindable(false),
    server,
    job = $bindable(null),
    onfinished,
  }: {
    open?: boolean;
    server: Server;
    /** the running or last change; set while the dialog follows it */
    job?: MigrationView | null;
    /** the change ended (done or failed); reload the server */
    onfinished?: () => void;
  } = $props();

  type Phase = 'pick' | 'plan' | 'progress';
  let phase = $state<Phase>('pick');
  let error = $state('');
  let busy = $state(false);

  // ---- pick ----
  let software = $state<Software[]>([]);
  let swID = $state('');
  let versions = $state<Version[]>([]);
  let versionsLoading = $state(false);
  let showUnstable = $state(false);
  let version = $state('');
  let build = $state('');

  const isProxy = $derived(server.kind === 'proxy');
  // proxies change to proxies, game servers to game servers
  const choices = $derived(software.filter((s) => s.downloads_available && (s.category === 'proxy') === isProxy));
  const shownVersions = $derived(versions.filter((v) => showUnstable || v.stable || v.id === version));
  const latestStable = $derived(versions.find((v) => v.stable));

  $effect(() => {
    if (!open) return;
    if (job?.migration && (job.running || job.migration.status === 'failed') && phase === 'pick') {
      phase = 'progress';
      poll();
      return;
    }
    if (!software.length) {
      get<{ items: Software[] }>('/software')
        .then((r) => {
          software = r.items;
          if (!swID) pickSoftware(server.software);
        })
        .catch((e) => (error = message(e)));
    }
  });

  function pickSoftware(id: string) {
    swID = id;
    versions = [];
    version = '';
    versionsLoading = true;
    get<{ items: Version[] }>(`/catalog/software/${encodeURIComponent(id)}/versions?limit=100`)
      .then((r) => {
        versions = r.items;
        version = latestStable?.id ?? versions[0]?.id ?? '';
      })
      .catch((e) => (error = message(e)))
      .finally(() => (versionsLoading = false));
  }

  // ---- plan ----
  let plan = $state<MigratePlan | null>(null);
  let eula = $state(false);
  let confirmDowngrade = $state(false);
  let confirmRisks = $state(false);
  let allowUnverified = $state(false);
  let updatePlugins = $state(true);
  let startAfter = $state(false);

  async function check() {
    busy = true;
    error = '';
    try {
      plan = await post<MigratePlan>(`/servers/${server.id}/migrate/plan`, { software: swID, version, build: build.trim() || 'latest' });
      eula = confirmDowngrade = confirmRisks = allowUnverified = false;
      updatePlugins = true;
      startAfter = plan.running;
      phase = 'plan';
    } catch (e) {
      error = message(e);
    } finally {
      busy = false;
    }
  }

  const sorted = $derived(plan ? sortConsequences(plan.consequences) : []);
  const why = $derived(plan ? blockedBy(plan, { eula, downgrade: confirmDowngrade, risks: confirmRisks, unverified: allowUnverified }) : '');
  const nUpdates = $derived(plan ? updatable(plan) : 0);
  const levelIcon: Record<string, string> = { danger: 'alert', warning: 'alert', info: 'info' };

  async function apply() {
    if (!plan) return;
    busy = true;
    error = '';
    try {
      job = await post<MigrationView>(`/servers/${server.id}/migrate`, {
        software: plan.to.software,
        version: plan.to.version,
        build: plan.to.build,
        update_plugins: updatePlugins && nUpdates > 0,
        accept_eula: eula,
        allow_unverified: allowUnverified,
        confirm_downgrade: confirmDowngrade,
        confirm_risks: confirmRisks,
        start_after: startAfter,
      });
      phase = 'progress';
      poll();
    } catch (e) {
      error = message(e);
    } finally {
      busy = false;
    }
  }

  // ---- progress ----
  let timer: ReturnType<typeof setTimeout> | undefined;
  async function poll() {
    clearTimeout(timer);
    try {
      const was = job?.running;
      job = await get<MigrationView>(`/servers/${server.id}/migrate`);
      if (job.running) timer = setTimeout(poll, 1000);
      else if (was) onfinished?.();
    } catch (e) {
      error = message(e);
      timer = setTimeout(poll, 3000);
    }
  }
  $effect(() => () => clearTimeout(timer));

  const failed = $derived(job?.migration?.status === 'failed');
  const done = $derived(job?.migration?.status === 'done');
  let restoring = $state(false);
  async function restore() {
    if (!job?.migration?.backup_id) return;
    restoring = true;
    error = '';
    try {
      await post(`/servers/${server.id}/backups/${job.migration.backup_id}/restore`);
      open = false;
      onfinished?.();
    } catch (e) {
      error = message(e);
    } finally {
      restoring = false;
    }
  }

  function closed() {
    clearTimeout(timer);
    if (!job?.running) {
      phase = 'pick';
      plan = null;
    }
    error = '';
  }
  const title = $derived(
    phase === 'progress'
      ? job?.running
        ? 'Changing the software'
        : failed
          ? 'The change failed'
          : 'Software changed'
      : 'Change version or software',
  );
</script>

<Modal bind:open {title} icon="transfer" wide onclose={closed}>
  {#if phase === 'pick'}
    <p class="muted small">
      Now: <strong>{server.software} {server.mc_version}</strong>{server.build ? ` (build ${server.build})` : ''}, Java {server.java_major || '–'}. Nothing changes until you
      confirm on the next page.
    </p>
    <div class="grid2">
      <label class="field">
        <span>Software</span>
        <select value={swID} onchange={(e) => pickSoftware((e.currentTarget as HTMLSelectElement).value)}>
          {#each choices as s (s.id)}
            <option value={s.id}>{s.name}{s.id === server.software ? ' (current)' : ''}</option>
          {/each}
        </select>
      </label>
      <label class="field">
        <span>Version</span>
        {#if versionsLoading}
          <Status state="starting" label="Loading versions" />
        {:else}
          <select bind:value={version}>
            {#each shownVersions as v (v.id)}
              <option value={v.id}>
                {v.id}{v.id === latestStable?.id ? ' (latest stable)' : ''}{!v.stable ? ` (${v.type})` : ''}{v.id === server.mc_version && swID === server.software ? ' (current)' : ''}
              </option>
            {/each}
          </select>
        {/if}
      </label>
    </div>
    <div class="row between">
      <label class="toggle small"><input type="checkbox" bind:checked={showUnstable} /> Show snapshots and pre-releases</label>
    </div>
    <label class="field build">
      <span>Build <span class="muted">(optional)</span></span>
      <input bind:value={build} placeholder="latest" spellcheck="false" />
      <span class="hint">Leave empty for the newest stable build of this version.</span>
    </label>
    {#if error}<p class="error"><Icon name="alert" size={24} /> {error}</p>{/if}
  {:else if phase === 'plan' && plan}
    <div class="route">
      <span>{sideLabel(plan.from)}</span>
      <Icon name="arrow-right" />
      <strong>{sideLabel(plan.to)}</strong>
      {#if plan.direction === 'downgrade'}<span class="tag bad">Downgrade</span>{:else if plan.direction === 'upgrade'}<span class="tag">Upgrade</span>{/if}
    </div>

    {#each plan.blockers as b (b)}
      <p class="error"><Icon name="alert" size={24} /> {b}</p>
    {/each}

    {#if sorted.length}
      <ul class="consequences">
        {#each sorted as c (c.code)}
          <li class={c.level}>
            <Icon name={levelIcon[c.level]} size={24} />
            <div>
              <strong>{c.title}</strong>
              <p class="small">{c.detail}</p>
            </div>
          </li>
        {/each}
      </ul>
    {/if}

    <dl class="facts">
      <dt>Java</dt>
      <dd>
        {plan.java.detail}
        {#if plan.java.problem}<span class="warn block">{plan.java.problem}</span>{/if}
      </dd>
      <dt>Backup</dt>
      <dd>
        {#if plan.backup.available}
          A backup of the whole server is taken first and kept as a safety backup. It is the way back if anything goes wrong.
        {:else}
          <span class="warn">{plan.backup.problem}</span>
        {/if}
      </dd>
      <dt>Server</dt>
      <dd>{plan.running ? 'Running: it is stopped before the backup.' : 'Stopped.'}</dd>
    </dl>

    {#if plan.addons && plan.addons.items.length}
      <section class="addons">
        <h3>{plan.addons.label} in {plan.addons.dir}/</h3>
        {#if plan.addons.lookup_error}<p class="note small"><Icon name="alert" /> {plan.addons.lookup_error}</p>{/if}
        {#if !plan.addons.checked}
          <p class="small muted">{plan.to.name} does not load these; they stay on disk.</p>
        {/if}
        <div class="table-wrap">
          <table class="table">
            <thead><tr><th>Name</th><th>Installed</th><th>Status</th><th>For {plan.to.version}</th></tr></thead>
            <tbody>
              {#each plan.addons.items as it (it.file)}
                <tr class:off={!it.enabled}>
                  <td>
                    {#if it.url}<a href={it.url} target="_blank" rel="noreferrer">{it.title || it.file}</a>{:else}{it.title || it.file}{/if}
                    {#if it.title}<span class="block hint mono">{it.file}</span>{/if}
                    {#if !it.enabled}<span class="block hint">disabled</span>{/if}
                  </td>
                  <td class="mono">{it.version || '–'}</td>
                  <td><span class="tag {statusTone(it.status)}">{statusLabel[it.status]}</span></td>
                  <td>
                    {#if it.target_version}<span class="mono">{it.target_version}</span>{/if}
                    {#if it.note}<span class="block hint">{it.note}</span>{/if}
                  </td>
                </tr>
              {/each}
            </tbody>
          </table>
        </div>
        {#if plan.addons.truncated}<p class="hint">Only the first jars were checked.</p>{/if}
        {#if nUpdates > 0}
          <label class="toggle">
            <input type="checkbox" role="switch" bind:checked={updatePlugins} />
            <span>
              <strong>Update {nUpdates} {plan.addons.label.toLowerCase()} to their versions for {plan.to.version}</strong>
              <span class="hint block">Downloaded from Modrinth or Hangar and checked by hash, like updates in the {plan.addons.label} tab. The others stay as they are.</span>
            </span>
          </label>
        {/if}
      </section>
    {/if}

    {#if plan.running}
      <label class="toggle">
        <input type="checkbox" role="switch" bind:checked={startAfter} />
        <span><strong>Start the server again when done</strong></span>
      </label>
    {/if}

    {#if !plan.blockers.length}
      <div class="confirms">
        {#if plan.downgrade}
          <label class="confirm danger-box">
            <input type="checkbox" bind:checked={confirmDowngrade} />
            <span>
              <strong>I understand this is a downgrade.</strong> The world was saved by {plan.from.version}; {plan.to.version} may refuse to load it or lose data. To go back,
              I restore the backup instead of changing the version again.
            </span>
          </label>
        {/if}
        {#if plan.risky}
          <label class="confirm danger-box">
            <input type="checkbox" bind:checked={confirmRisks} />
            <span>I have read the consequences above. Undoing them needs the backup.</span>
          </label>
        {/if}
        {#if plan.eula_required}
          <label class="confirm">
            <input type="checkbox" bind:checked={eula} />
            <span>I accept the <a href="https://aka.ms/MinecraftEULA" target="_blank" rel="noreferrer">Minecraft EULA</a>.</span>
          </label>
        {/if}
        {#if plan.unverified}<UnverifiedConfirm bind:checked={allowUnverified} />{/if}
      </div>
    {/if}
    {#if error}<p class="error"><Icon name="alert" size={24} /> {error}</p>{/if}
  {:else if phase === 'progress' && job?.migration}
    {@const m = job.migration}
    <InstallProgress
      steps={job.report?.steps ?? []}
      title={job.running ? `${m.from_software} ${m.from_version} to ${m.to_software} ${m.to_version}` : failed ? 'Nothing more was changed' : `Now ${m.to_software} ${m.to_version}`}
      subtitle={job.running ? 'The console shows the details of each step.' : failed ? m.error : `The backup "${job.report?.backup_note ?? ''}" holds the files from before.`}
      failed={failed}
      finished={done}
    />
    {#if job.report?.plugins?.length}
      <section class="addons">
        <h3>Plugins and mods</h3>
        <div class="table-wrap">
          <table class="table">
            <thead><tr><th>Name</th><th>Result</th><th>Version</th></tr></thead>
            <tbody>
              {#each job.report.plugins as r (r.file)}
                <tr>
                  <td>{r.title || r.file}</td>
                  <td>
                    <span class="tag {r.status === 'updated' ? 'good' : r.status === 'failed' ? 'bad' : ''}">{r.status}</span>
                    {#if r.detail}<span class="block hint">{r.detail}</span>{/if}
                  </td>
                  <td class="mono">{r.to ? `${r.from || '?'} → ${r.to}` : r.from || '–'}</td>
                </tr>
              {/each}
            </tbody>
          </table>
        </div>
      </section>
    {/if}
    {#each job.report?.warnings ?? [] as w (w)}
      <p class="note small"><Icon name="alert" /> {w}</p>
    {/each}
    {#if failed && m.backup_id}
      <p class="small">
        The backup taken before the change holds the server exactly as it was. Restoring it also switches the server back to {m.from_software}
        {m.from_version}.
      </p>
    {/if}
    {#if error}<p class="error"><Icon name="alert" size={24} /> {error}</p>{/if}
  {/if}

  {#snippet actions()}
    {#if phase === 'pick'}
      <button class="btn btn--ghost" onclick={() => (open = false)}>Cancel</button>
      <button class="btn btn--primary" disabled={busy || !swID || !version} onclick={check}>
        {busy ? 'Checking…' : 'Check what changes'} <Icon name="arrow-right" />
      </button>
    {:else if phase === 'plan' && plan}
      <span class="why small muted">{why}</span>
      <button class="btn btn--ghost" onclick={() => ((phase = 'pick'), (error = ''))}>Back</button>
      <button class="btn {plan.downgrade || plan.risky ? 'btn--danger' : 'btn--primary'}" disabled={busy || !!why} onclick={apply}>
        <Icon name="transfer" /> {busy ? 'Starting…' : `Change to ${plan.to.name} ${plan.to.version}`}
      </button>
    {:else}
      {#if failed && job?.migration?.backup_id}
        <button class="btn btn--secondary" disabled={restoring} onclick={restore}><Icon name="restore" /> Restore the backup</button>
      {/if}
      {#if !job?.running}
        <button class="btn btn--ghost" onclick={() => ((phase = 'pick'), (plan = null), (job = null))}>Change again</button>
      {/if}
      <button class="btn btn--primary" onclick={() => (open = false)}>{job?.running ? 'Hide' : 'Close'}</button>
    {/if}
  {/snippet}
</Modal>

<style>
  .grid2 {
    display: grid;
    gap: var(--crt-space-4);
    grid-template-columns: repeat(auto-fit, minmax(220px, 1fr));
  }
  .build {
    max-width: 260px;
  }
  .between {
    justify-content: space-between;
  }
  .route {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: var(--crt-space-2);
    font-family: var(--crt-font-mono);
  }
  .consequences {
    list-style: none;
    margin: 0;
    padding: 0;
    display: grid;
    gap: var(--crt-space-2);
  }
  .consequences li {
    display: flex;
    gap: var(--crt-space-3);
    align-items: flex-start;
    padding: var(--crt-space-3);
    border: 2px solid var(--crt-border);
    border-left-width: 6px;
    border-radius: var(--crt-radius-md);
  }
  .consequences li > div {
    display: grid;
    gap: 2px;
    min-width: 0;
  }
  .consequences p {
    margin: 0;
    color: var(--crt-text-2);
  }
  .consequences li.danger {
    border-color: var(--crt-status-error);
  }
  .consequences li.danger :global(svg) {
    color: var(--crt-status-error);
    flex: none;
  }
  .consequences li.warning {
    border-color: var(--crt-status-warning);
  }
  .consequences li.warning :global(svg) {
    color: var(--crt-status-warning);
    flex: none;
  }
  .consequences li.info {
    border-left-color: var(--crt-status-info);
  }
  .consequences li.info :global(svg) {
    color: var(--crt-status-info);
    flex: none;
  }
  .facts {
    display: grid;
    grid-template-columns: max-content minmax(0, 1fr);
    gap: var(--crt-space-2) var(--crt-space-4);
    margin: 0;
  }
  .facts dt {
    color: var(--crt-text-3);
    font-size: var(--crt-type-label-size);
  }
  .facts dd {
    margin: 0;
    font-size: var(--crt-type-small-size);
  }
  .warn {
    color: var(--crt-status-warning);
  }
  .addons {
    display: grid;
    gap: var(--crt-space-2);
  }
  .addons h3 {
    font-size: var(--crt-type-body-size, 16px);
  }
  .table-wrap {
    overflow-x: auto;
  }
  .table td {
    padding: 8px 12px;
    vertical-align: top;
  }
  tr.off {
    opacity: 0.6;
  }
  .mono {
    font-family: var(--crt-font-mono);
    overflow-wrap: anywhere;
  }
  .tag {
    display: inline-flex;
    padding: 0 6px;
    font-size: var(--crt-type-label-size);
    font-weight: 600;
    border: 2px solid var(--crt-border);
    border-radius: var(--crt-radius-sm);
    color: var(--crt-text-2);
    white-space: nowrap;
  }
  .tag.good {
    border-color: var(--crt-status-running);
    color: var(--crt-status-running);
  }
  .tag.warn {
    border-color: var(--crt-status-warning);
    color: var(--crt-status-warning);
  }
  .tag.bad {
    border-color: var(--crt-status-error);
    color: var(--crt-status-error);
  }
  .confirms {
    display: grid;
    gap: var(--crt-space-3);
  }
  .confirm {
    display: flex;
    gap: 10px;
    align-items: flex-start;
  }
  .confirm input {
    flex: none;
    margin-top: 3px;
    accent-color: var(--crt-accent);
    width: 18px;
    height: 18px;
  }
  .danger-box {
    padding: var(--crt-space-3);
    border: 2px solid var(--crt-status-error);
    border-radius: var(--crt-radius-md);
    background: color-mix(in srgb, var(--crt-status-error) 10%, transparent);
  }
  .why {
    flex: 1;
    align-self: center;
  }
</style>
