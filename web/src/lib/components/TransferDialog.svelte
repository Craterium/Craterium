<script lang="ts">
  // Clone a server, refresh a test copy from its main server, or move a server
  // to another node: a form, a check of what would happen (a dry run), then
  // the job's steps. See internal/httpapi/transfer.go.
  import { get, post, message, type Node, type Server } from '#lib/api.ts';
  import { headline, installSteps, notAnonymised, scopeText, type TransferKind, type TransferPlan, type TransferView } from '#lib/transfer.ts';
  import Modal from './Modal.svelte';
  import Icon from './Icon.svelte';
  import InstallProgress from './InstallProgress.svelte';

  let {
    open = $bindable(false),
    kind,
    server,
    job = $bindable(null),
    onstarted,
    onfinished,
  }: {
    open?: boolean;
    kind: TransferKind;
    server: Server;
    /** the running or last job of this server; set while the dialog follows it */
    job?: TransferView | null;
    /** a clone started: the new server's id (its page follows the job) */
    onstarted?: (serverID: string) => void;
    /** the job ended; reload the server */
    onfinished?: () => void;
  } = $props();

  let phase = $state<'form' | 'progress'>('form');
  let error = $state('');
  let busy = $state(false);
  let plan = $state<TransferPlan | null>(null);

  // form
  let nodes = $state<Node[]>([]);
  let name = $state('');
  let nodeID = $state('');
  let worlds = $state(true);
  let plugins = $state(true);
  let scope = $state<'all' | 'configs'>('configs');
  let anonymise = $state(false);
  let keepSource = $state(false);

  const targets = $derived(kind === 'move' ? nodes.filter((n) => n.id !== server.node_id) : nodes);
  const followsJob = $derived(kind !== 'clone' && !!job?.transfer && job.transfer.kind === kind && (job.running || job.transfer.status === 'failed'));

  // the page reuses one dialog for all three: a new kind starts a new form
  let shownKind: TransferKind | '' = '';
  $effect(() => {
    if (kind === shownKind) return;
    shownKind = kind;
    nodeID = kind === 'move' ? (targets.find((n) => n.online)?.id ?? '') : server.node_id;
    phase = 'form';
    error = '';
  });
  const noTarget = $derived(kind === 'move' && nodes.length > 0 && !targets.some((n) => n.online));

  $effect(() => {
    if (!open) return;
    if (followsJob && phase === 'form') {
      phase = 'progress';
      poll();
      return;
    }
    if (kind !== 'refresh' && !nodes.length) {
      get<Node[]>('/nodes')
        .then((l) => {
          nodes = l;
          if (!nodeID) nodeID = kind === 'move' ? (targets.find((n) => n.online)?.id ?? '') : server.node_id;
        })
        .catch((e) => (error = message(e)));
    }
    if (kind === 'clone' && !name) name = `${server.name} test`.slice(0, 48);
  });

  function body(dryRun: boolean): Record<string, unknown> {
    if (kind === 'clone') return { name: name.trim(), node_id: nodeID, worlds, plugins, dry_run: dryRun };
    if (kind === 'refresh') return { scope, anonymise, dry_run: dryRun };
    return { node_id: nodeID, keep_source: keepSource, dry_run: dryRun };
  }

  // any change to the form asks for a new check
  $effect(() => {
    void [name, nodeID, worlds, plugins, scope, anonymise, keepSource];
    plan = null;
  });

  async function check() {
    busy = true;
    error = '';
    try {
      plan = await post<TransferPlan>(`/servers/${server.id}/${kind}`, body(true));
    } catch (e) {
      error = message(e);
    } finally {
      busy = false;
    }
  }

  async function start() {
    busy = true;
    error = '';
    try {
      const v = await post<TransferView>(`/servers/${server.id}/${kind}`, body(false));
      if (kind === 'clone' && v.server) {
        open = false;
        reset();
        onstarted?.(v.server.id);
        return;
      }
      job = v;
      phase = 'progress';
      poll();
    } catch (e) {
      error = message(e);
    } finally {
      busy = false;
    }
  }

  let timer: ReturnType<typeof setTimeout> | undefined;
  async function poll() {
    clearTimeout(timer);
    try {
      const was = job?.running;
      job = await get<TransferView>(`/servers/${server.id}/transfer`);
      if (job.running) timer = setTimeout(poll, 1000);
      else if (was) onfinished?.();
    } catch (e) {
      error = message(e);
      timer = setTimeout(poll, 3000);
    }
  }
  $effect(() => () => clearTimeout(timer));

  function reset() {
    phase = 'form';
    plan = null;
    error = '';
  }
  function closed() {
    clearTimeout(timer);
    if (!job?.running) reset();
  }

  const failed = $derived(job?.transfer?.status === 'failed');
  const title = $derived(
    phase === 'progress'
      ? headline(job)
      : kind === 'clone'
        ? `Clone ${server.name}`
        : kind === 'refresh'
          ? `Refresh from ${server.copy_of_name || 'the main server'}`
          : `Move ${server.name} to another node`,
  );
  const icon = $derived(kind === 'clone' ? 'copy' : kind === 'refresh' ? 'refresh' : 'transfer');
  const startLabel = $derived(kind === 'clone' ? 'Clone' : kind === 'refresh' ? 'Refresh' : 'Move');
  const canCheck = $derived(kind === 'refresh' || (!!nodeID && (kind !== 'clone' || !!name.trim())));
</script>

<Modal bind:open {title} {icon} wide onclose={closed}>
  {#if phase === 'form'}
    {#if kind === 'clone'}
      <p class="muted small">
        A new server with a copy of {server.name}'s files, to try a version or plugin update first. {server.name} keeps running; the copy is taken like a backup.
      </p>
      <div class="grid2">
        <label class="field"><span>Name</span><input bind:value={name} maxlength="48" required /></label>
        <label class="field">
          <span>Node</span>
          <select bind:value={nodeID}>
            {#each targets as n (n.id)}
              <option value={n.id} disabled={!n.online}>{n.name}{n.id === server.node_id ? ' (same node)' : ''}{n.online ? '' : ' (offline)'}</option>
            {/each}
          </select>
        </label>
      </div>
      <label class="toggle">
        <input type="checkbox" role="switch" bind:checked={worlds} />
        <span>
          <strong>Copy the worlds</strong>
          <span class="hint block">Off: the copy creates a new world when it starts.</span>
        </span>
      </label>
      <label class="toggle">
        <input type="checkbox" role="switch" bind:checked={plugins} />
        <span><strong>Copy plugins and mods</strong></span>
      </label>
      <p class="hint">
        The copy gets its own port, no hostname, RCON off, and does not start with the panel. It is marked as a test copy of {server.name}, so you can refresh it later.
        Databases are not copied.
      </p>
    {:else if kind === 'refresh'}
      <p class="muted small">
        Replaces files of this test copy with a fresh copy from {server.copy_of_name || 'the main server'}. {server.copy_of_name || 'The main server'} keeps running and
        is only read. Nothing goes back from the test copy.
      </p>
      <fieldset class="choices">
        <legend class="small">What to take</legend>
        <label class="choice">
          <input type="radio" name="scope" value="configs" bind:group={scope} />
          <span><strong>Configs and plugins</strong><span class="hint block">{scopeText('configs')}</span></span>
        </label>
        <label class="choice">
          <input type="radio" name="scope" value="all" bind:group={scope} />
          <span><strong>Everything</strong><span class="hint block">{scopeText('all')} This test copy's world is replaced.</span></span>
        </label>
      </fieldset>
      <label class="toggle">
        <input type="checkbox" role="switch" bind:checked={anonymise} />
        <span>
          <strong>Anonymise players</strong>
          <span class="hint block">
            Player UUIDs are replaced and names become Player1, Player2 and so on, in the player lists, player data, statistics and plugin files named by UUID.
            Banned IPs and logs are removed.
          </span>
        </span>
      </label>
      {#if anonymise}
        <div class="note small">
          <Icon name="info" />
          <div>
            <strong>Not anonymised:</strong>
            <ul>
              {#each notAnonymised as n (n)}<li>{n}</li>{/each}
            </ul>
          </div>
        </div>
      {/if}
      {#if server.state !== 'stopped'}<p class="note small"><Icon name="alert" /> Stop this test copy first.</p>{/if}
    {:else}
      <p class="muted small">
        The server stops, its files go to the other node and are checked there, then it starts again if it was running. If anything fails, it stays on {server.node_name}
        unchanged.
      </p>
      {#if noTarget}
        <p class="note small"><Icon name="info" /> No other node is online. Add a node under Nodes, or start its agent, then try again.</p>
      {/if}
      <label class="field">
        <span>Move to</span>
        <select bind:value={nodeID}>
          {#if !targets.length}<option value="">No other node</option>{/if}
          {#each targets as n (n.id)}
            <option value={n.id} disabled={!n.online}>{n.name}{n.online ? '' : ' (offline)'}</option>
          {/each}
        </select>
      </label>
      <label class="toggle">
        <input type="checkbox" role="switch" bind:checked={keepSource} />
        <span>
          <strong>Keep the old folder on {server.node_name}</strong>
          <span class="hint block">Off: it is deleted once the files are checked on the new node.</span>
        </span>
      </label>
    {/if}

    {#if plan}
      <dl class="facts">
        <dt>Node</dt>
        <dd>{plan.node_name}</dd>
        <dt>Port</dt>
        <dd>
          {plan.port}
          {#if plan.port_note}<span class="warn block">{plan.port_note}</span>{/if}
        </dd>
      </dl>
      {#each plan.warnings ?? [] as w (w)}
        <p class="note small"><Icon name="alert" /> {w}</p>
      {/each}
    {/if}
    {#if error}<p class="error" role="alert"><Icon name="alert" size={24} /> {error}</p>{/if}
  {:else if job?.transfer}
    <InstallProgress
      steps={installSteps(job.report?.steps)}
      title={job.running ? title : failed ? 'Nothing more was changed' : (job.report?.result ?? 'Done')}
      subtitle={job.running ? 'You can close this window; it keeps going.' : failed ? job.transfer.error : ''}
      {failed}
      finished={!job.running && !failed}
    />
    {#each job.report?.warnings ?? [] as w (w)}
      <p class="note small"><Icon name="alert" /> {w}</p>
    {/each}
    {#if error}<p class="error" role="alert"><Icon name="alert" size={24} /> {error}</p>{/if}
  {/if}

  {#snippet actions()}
    {#if phase === 'form'}
      <button class="btn btn--ghost" onclick={() => (open = false)}>Cancel</button>
      {#if plan}
        <button class="btn btn--primary" disabled={busy} onclick={start}><Icon name={icon} /> {busy ? 'Starting…' : startLabel}</button>
      {:else}
        <button class="btn btn--primary" disabled={busy || !canCheck} onclick={check}>{busy ? 'Checking…' : 'Check'} <Icon name="arrow-right" /></button>
      {/if}
    {:else}
      {#if !job?.running}
        <button class="btn btn--ghost" onclick={() => ((job = null), reset())}>Start over</button>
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
  .choices {
    border: 0;
    margin: 0;
    padding: 0;
    display: grid;
    gap: var(--crt-space-3);
  }
  .choices legend {
    color: var(--crt-text-3);
    margin-bottom: var(--crt-space-2);
  }
  .choice {
    display: flex;
    gap: 10px;
    align-items: flex-start;
    padding: var(--crt-space-3);
    border: 2px solid var(--crt-border);
    border-radius: var(--crt-radius-md);
    cursor: pointer;
  }
  .choice:has(input:checked) {
    border-color: var(--crt-accent);
  }
  .choice input {
    flex: none;
    margin-top: 3px;
    accent-color: var(--crt-accent);
    width: 18px;
    height: 18px;
  }
  .note ul {
    margin: var(--crt-space-1) 0 0;
    padding-left: 18px;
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
</style>
