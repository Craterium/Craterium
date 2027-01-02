<script lang="ts">
  import { page } from '$app/state';
  import { goto } from '$app/navigation';
  import { onMount } from 'svelte';
  import { get, patch, post, del, message, isUnverified, type Node, type Server, type ServerState } from '#lib/api.ts';
  import { sounds } from '#lib/sounds.svelte.ts';
  import { session } from '#lib/session.svelte.ts';
  import { stateInfo, mb, isUp, ramAdvice } from '#lib/servers.ts';
  import { ago } from '#lib/format.ts';
  import UnverifiedConfirm from '#lib/components/UnverifiedConfirm.svelte';
  import Icon from '#lib/components/Icon.svelte';
  import Status from '#lib/components/Status.svelte';
  import Console from '#lib/components/Console.svelte';
  import Chat from '#lib/components/Chat.svelte';
  import { hasChat } from '#lib/chat.ts';
  import PowerButtons from '#lib/components/PowerButtons.svelte';
  import Modal from '#lib/components/Modal.svelte';
  import InstallProgress, { type InstallStep } from '#lib/components/InstallProgress.svelte';
  import ProgressRing from '#lib/components/ProgressRing.svelte';
  import { stepProgress, percentText, type Progress } from '#lib/progress.ts';
  import FileManager from '#lib/components/FileManager.svelte';
  import SftpCard from '#lib/components/SftpCard.svelte';
  import { uploadQueue } from '#lib/uploads.svelte.ts';
  import ConfigTab from '#lib/components/ConfigTab.svelte';
  import CodeOfConduct from '#lib/components/CodeOfConduct.svelte';
  import SleepSettings from '#lib/components/SleepSettings.svelte';
  import BedrockSettings from '#lib/components/BedrockSettings.svelte';
  import RuntimeSettings from '#lib/components/RuntimeSettings.svelte';
  import ExtraPorts from '#lib/components/ExtraPorts.svelte';
  import JavaFlags from '#lib/components/JavaFlags.svelte';
  import RamSlider from '#lib/components/RamSlider.svelte';
  import CopyText from '#lib/components/CopyText.svelte';
  import Players from '#lib/components/Players.svelte';
  import BackupsTab from '#lib/components/BackupsTab.svelte';
  import WorldsTab from '#lib/components/WorldsTab.svelte';
  import SchedulesTab from '#lib/components/SchedulesTab.svelte';
  import StatsTab from '#lib/components/StatsTab.svelte';
  import PluginsTab from '#lib/components/PluginsTab.svelte';
  import { addonLabel } from '#lib/plugins.ts';
  import PlayersTab from '#lib/components/PlayersTab.svelte';
  import DatabaseTab from '#lib/components/DatabaseTab.svelte';
  import AccessSettings from '#lib/components/AccessSettings.svelte';
  import DiskQuota from '#lib/components/DiskQuota.svelte';
  import CrashRestart from '#lib/components/CrashRestart.svelte';
  import CrashCard from '#lib/components/CrashCard.svelte';
  import RestartChip from '#lib/components/RestartChip.svelte';
  import CountdownChip from '#lib/components/CountdownChip.svelte';
  import { usageLabel } from '#lib/quota.ts';
  import { has } from '#lib/access.ts';
  import ServerNotices from '#lib/components/ServerNotices.svelte';
  import ActivityTab from '#lib/components/ActivityTab.svelte';
  import MigrateDialog from '#lib/components/MigrateDialog.svelte';
  import type { MigrationView } from '#lib/migrate.ts';
  import SharedServerCard from '#lib/components/SharedServerCard.svelte';
  import ShareSettings from '#lib/components/ShareSettings.svelte';
  import { sharedStatusLabel } from '#lib/sharing.ts';
  import TransferDialog from '#lib/components/TransferDialog.svelte';
  import { activeStep, headline, type TransferKind, type TransferView } from '#lib/transfer.ts';
  import { percentText as pct } from '#lib/progress.ts';

  const id = $derived(page.params.id!);
  let server = $state<Server | null>(null);
  let error = $state('');
  // what a power request did instead of what was asked (PowerButtons)
  let notice = $state('');
  type Tab = 'console' | 'chat' | 'players' | 'files' | 'sftp' | 'worlds' | 'config' | 'coc' | 'backups' | 'schedules' | 'plugins' | 'stats' | 'database' | 'activity' | 'settings';
  let tab = $state<Tab>('console');
  // uploads keep going in other tabs; the Files tab shows how many are left
  const uploads = $derived(server ? uploadQueue(server.id) : null);
  // another panel runs this server and shares it: only some tabs work here (sharing.ts)
  const shared = $derived(server?.shared);
  const canSftp = $derived(!!server && !shared && (session.canOperate || server.rights.includes('sftp')));
  let openFile = $state('');
  // files, config and the Code of Conduct need the server's files: not while it installs
  let node = $state<Node | null>(null);
  // a remote node keeps the backups of its servers on its own disk
  const remote = $derived(!!node && !node.local);
  const hasFiles = $derived(!!server && server.install_state === 'installed');
  const wide = $derived(tab === 'players' || tab === 'files' || tab === 'worlds' || tab === 'config' || tab === 'coc' || tab === 'backups' || tab === 'schedules' || tab === 'plugins' || tab === 'activity');

  // settings form
  let fName = $state('');
  let fHost = $state('');
  let fCat = $state('');
  let fMem = $state(0);
  // the other servers on the node, for the memory slider (admins and the
  // resources right; a restricted user sees only the servers they may see)
  const canResources = $derived(has(server, 'resources'));
  const canSettings = $derived(has(server, 'settings'));
  let others = $state<Server[]>([]);
  $effect(() => {
    if (tab !== 'settings' || !canResources) return;
    get<Server[]>('/servers')
      .then((l) => (others = l))
      .catch(() => {});
  });
  const neighbors = $derived(
    others
      .filter((s) => s.node_id === server?.node_id && s.id !== server?.id)
      .map((s) => ({ id: s.id, name: s.name, memory_mb: s.memory_mb, running: isUp(s.state) })),
  );
  let fAuto = $state(false);
  let fDefault = $state(false);
  let saved = $state(false);
  let busy = $state(false);
  let deleteOpen = $state(false);
  let reinstallOpen = $state(false);
  let eula = $state(false);
  let unverified = $state(false);
  let allowUnverified = $state(false);
  let dialogError = $state('');
  let steps = $state<InstallStep[]>([]);
  let showLog = $state(false);
  let dismissed = $state(false);
  let starting = $state(false);
  // changing the software or version (admins; MigrateDialog)
  let migrateOpen = $state(false);
  let migration = $state<MigrationView | null>(null);
  let migrationLoaded = false;
  // clone, refresh from the main server, move to another node (admins; TransferDialog)
  let transferOpen = $state(false);
  let transferKind = $state<TransferKind>('clone');
  let transfer = $state<TransferView | null>(null);
  let transferLoaded = false;
  let unlinkOpen = $state(false);
  const transferStep = $derived(activeStep(transfer));
  function openTransfer(k: TransferKind) {
    transferKind = k;
    transferOpen = true;
  }

  // the install screen shows while installing, on failure, and once right after a fresh install
  const installView = $derived(
    !!server &&
      (server.state === 'installing' ||
        server.state === 'install_failed' ||
        (!dismissed && steps.length > 0 && server.state === 'stopped' && steps.every((s) => s.status === 'done' || s.status === 'skipped'))),
  );

  async function startNow() {
    starting = true;
    try {
      server = await post<Server>(`/servers/${id}/power`, { action: 'start' });
      dismissed = true;
    } catch (e) {
      error = message(e);
    } finally {
      starting = false;
    }
  }

  async function load() {
    try {
      server = await get<Server>('/servers/' + id);
      sounds.observe([server], false);
      if (server.shared) return; // no node or migration here: the owner panel has them
      if (!node || node.id !== server.node_id) node = await get<Node>('/nodes/' + server.node_id).catch(() => null);
      if (!fName) resetForm();
      if (session.isAdmin && (!migrationLoaded || migration?.running)) {
        migrationLoaded = true;
        migration = await get<MigrationView>(`/servers/${id}/migrate`).catch(() => migration);
      }
      if (!transferLoaded || transfer?.running) {
        transferLoaded = true;
        transfer = await get<TransferView>(`/servers/${id}/transfer`).catch(() => transfer);
      }
    } catch (e) {
      error = message(e);
    }
  }
  function resetForm() {
    if (!server) return;
    fName = server.name;
    fHost = server.hostname;
    fCat = server.category;
    fMem = server.memory_mb;
    fAuto = server.autostart;
    fDefault = server.default_server;
  }
  // another server's page in the same component (a clone opens its copy)
  let shownID = '';
  $effect(() => {
    const cur = id;
    if (shownID && shownID !== cur) {
      server = null;
      node = null;
      fName = '';
      migration = null;
      migrationLoaded = false;
      transfer = null;
      transferLoaded = false;
      steps = [];
      tab = 'console';
      load();
    }
    shownID = cur;
  });
  onMount(() => {
    // a link straight to a tab (the player profile links to #players)
    if (location.hash === '#players' || location.hash === '#chat') tab = location.hash.slice(1) as Tab;
    load();
    const t = setInterval(load, 5000);
    return () => clearInterval(t);
  });

  // the header shows a long job while the server installs or starts (an image
  // pull): GET /servers/{id}/progress, polled only then
  let job = $state<{ label: string; progress: Progress | null } | null>(null);
  const jobWanted = $derived(!!server && (server.state === 'installing' || server.state === 'starting'));
  $effect(() => {
    if (!jobWanted) {
      job = null;
      return;
    }
    let stop = false;
    let t: ReturnType<typeof setTimeout>;
    const poll = async () => {
      try {
        const r = await get<{ task: Progress | null; step: InstallStep | null }>(`/servers/${id}/progress`);
        if (r.task) job = { label: r.task.label ?? 'Working', progress: r.task };
        else if (r.step) job = { label: r.step.label, progress: stepProgress(r.step) };
        else job = null;
      } catch {
        job = null;
      }
      if (!stop) t = setTimeout(poll, 1000);
    };
    poll();
    return () => {
      stop = true;
      clearTimeout(t);
    };
  });

  function onstate(s: ServerState) {
    if (server && server.state !== s) {
      server.state = s;
      // refresh install state, started_at etc.
      load();
    }
  }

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

  async function save(e: SubmitEvent) {
    e.preventDefault();
    busy = true;
    error = '';
    try {
      // memory needs resources, the default server admin, the rest settings
      const body: Record<string, unknown> = {};
      if (canSettings) Object.assign(body, { name: fName, hostname: fHost, category: fCat, autostart: fAuto });
      if (canResources) body.memory_mb = fMem;
      if (session.isAdmin) body.default_server = fDefault;
      server = await patch<Server>('/servers/' + id, body);
      saved = true;
      setTimeout(() => (saved = false), 2000);
    } catch (e) {
      error = message(e);
    } finally {
      busy = false;
    }
  }
</script>

{#if server}
  {@const info =
    server.shared && server.shared.status !== 'ok'
      ? { status: (server.shared.status === 'unreachable' || server.shared.status === 'paused' ? 'info' : 'error') as 'info' | 'error', label: sharedStatusLabel[server.shared.status] }
      : stateInfo[server.state]}
  <div class="page-head">
    <div>
      <p class="crumb small">
        <a href="/servers">Servers</a> /{#if server.category} {server.category} /{/if}{#if shared}
          <span class="shared-tag"><Icon name="share" size={12} /> shared from {shared.owner_name}</span>{/if}
      </p>
      <h1>{server.name}</h1>
      <p class="row muted small">
        <Status state={info.status} label={info.label} />
        {#if job}
          <span class="job" aria-live="polite"><ProgressRing progress={job.progress} label={job.label} /> {job.label}{job.progress && percentText(job.progress) ? ` · ${percentText(job.progress)}` : ''}</span>
        {/if}
        <RestartChip {server} onchange={(s) => (server = s)} onerror={(m) => (error = m)} />
        <CountdownChip {server} onchange={(s) => (server = s)} onerror={(m) => (error = m)} />
        <span>{server.software} {server.mc_version}{server.build ? ` · build ${server.build}` : ''}</span>
        {#if server.started_at}<span>· up since {ago(server.started_at)}</span>{/if}
        {#if server.players >= 0 && isUp(server.state)}<span>·</span> <Players players={server.players} max={server.max_players} />{/if}
        {#if server.sleep}<span class="sleep-tag"><Icon name="moon" size={12} /> sleeps when idle</span>{/if}
        {#if server.copy_of}
          <span class="copy-tag">
            <Icon name="flask" size={12} />
            {#if server.copy_of_name}Test copy of <a href="/servers/{server.copy_of}">{server.copy_of_name}</a>{:else}Test copy of a deleted server{/if}
          </span>
        {/if}
      </p>
    </div>
    <PowerButtons {server} onchange={(s) => ((server = s), (error = ''), (notice = ''))} onerror={(m) => (error = m)} onnotice={(m) => (notice = m)} />
  </div>

  {#if error}<p class="error" role="alert"><Icon name="alert" size={24} /> {error}</p>{/if}
  {#if notice}<p class="note" role="status"><Icon name="info" /> <span>{notice}</span></p>{/if}
  {#if shared && shared.status !== 'ok'}
    <p class={shared.status === 'unreachable' || shared.status === 'paused' ? 'note' : 'error'} role="status">
      <Icon name={shared.status === 'unreachable' ? 'wifi' : 'alert'} size={24} />
      <span>{shared.message}</span>
    </p>
  {/if}
  {#if server.install_state === 'installed'}<ServerNotices {server} />{/if}
  {#if migration?.running && !migrateOpen}
    <p class="note migrating" role="status">
      <Icon name="transfer" />
      <span>Changing to {migration.migration?.to_software} {migration.migration?.to_version}…</span>
      <button class="btn btn--ghost btn--sm" onclick={() => (migrateOpen = true)}>Show progress</button>
    </p>
  {:else if migration?.migration?.status === 'failed' && server.install_state === 'failed' && !migrateOpen}
    <p class="error">
      <Icon name="alert" size={24} />
      <span class="grow">Changing to {migration.migration.to_software} {migration.migration.to_version} failed. The backup taken first can put everything back.</span>
      <button class="btn btn--ghost btn--sm" onclick={() => (migrateOpen = true)}>Details</button>
    </p>
  {/if}
  {#if transfer?.running && !transferOpen}
    <p class="note migrating" role="status">
      <Icon name="transfer" />
      <span>{headline(transfer)}{transferStep ? `: ${transferStep.label}` : ''}{transferStep?.progress && pct(transferStep.progress) ? ` · ${pct(transferStep.progress)}` : ''}</span>
      {#if session.isAdmin}<button class="btn btn--ghost btn--sm" onclick={() => openTransfer(transfer!.transfer!.kind)}>Show progress</button>{/if}
    </p>
  {:else if transfer?.transfer?.status === 'failed' && !transferOpen && Date.now() - new Date(transfer.transfer.created_at).getTime() < 86400000}
    <p class="error">
      <Icon name="alert" size={24} />
      <span class="grow">{headline(transfer)}: {transfer.transfer.error}</span>
      {#if session.isAdmin}<button class="btn btn--ghost btn--sm" onclick={() => openTransfer(transfer!.transfer!.kind)}>Details</button>{/if}
    </p>
  {/if}
  {#if server.install_state === 'failed' && server.install_error && transfer?.transfer?.kind !== 'clone'}
    <p class="error"><Icon name="alert" size={24} /> Install failed: {server.install_error}</p>
  {/if}

  <div class="tabs" role="tablist">
    <button role="tab" aria-selected={tab === 'console'} class:on={tab === 'console'} onclick={() => (tab = 'console')}>
      <Icon name="console" /> Console
    </button>
    {#if hasChat(server)}
      <button role="tab" aria-selected={tab === 'chat'} class:on={tab === 'chat'} onclick={() => (tab = 'chat')}><Icon name="chat" /> Chat</button>
    {/if}
    {#if hasFiles}
      <button role="tab" aria-selected={tab === 'players'} class:on={tab === 'players'} onclick={() => (tab = 'players')}><Icon name="users" /> Players</button>
    {/if}
    {#if hasFiles && has(server, 'files.read')}
      <button role="tab" aria-selected={tab === 'files'} class:on={tab === 'files'} onclick={() => (tab = 'files')}>
        <Icon name="folder" /> Files{#if uploads?.active}<span class="badge" title="{uploads.active} upload{uploads.active === 1 ? '' : 's'} running">{uploads.active}</span>{/if}
      </button>
    {/if}
    {#if hasFiles}
      {#if canSftp}
        <button role="tab" aria-selected={tab === 'sftp'} class:on={tab === 'sftp'} onclick={() => (tab = 'sftp')}><Icon name="transfer" /> SFTP</button>
      {/if}
      {#if server.kind !== 'proxy' && !shared}
        <!-- its own tab: the most common admin task after the console; proxies have no worlds -->
        <button role="tab" aria-selected={tab === 'worlds'} class:on={tab === 'worlds'} onclick={() => (tab = 'worlds')}>
          <Icon name="world" /> Worlds
        </button>
      {/if}
      {#if has(server, 'config') || has(server, 'files.read')}
        <button role="tab" aria-selected={tab === 'config'} class:on={tab === 'config'} onclick={() => (tab = 'config')}>
          <Icon name="sliders" /> Config
        </button>
      {/if}
      {#if server.software !== 'vanilla'}
        <!-- vanilla loads neither plugins nor mods -->
        <button role="tab" aria-selected={tab === 'plugins'} class:on={tab === 'plugins'} onclick={() => (tab = 'plugins')}>
          <Icon name={addonLabel(server.software) === 'Mods' ? 'mods' : 'plugin'} /> {addonLabel(server.software)}
        </button>
      {/if}
      {#if server.kind !== 'proxy'}
        <button role="tab" aria-selected={tab === 'coc'} class:on={tab === 'coc'} onclick={() => (tab = 'coc')}>
          <Icon name="shield" /> Code of Conduct
        </button>
      {/if}
    {/if}
    {#if hasFiles && !shared}
      <button role="tab" aria-selected={tab === 'backups'} class:on={tab === 'backups'} onclick={() => (tab = 'backups')}>
        <Icon name="backup" /> Backups
      </button>
      <button role="tab" aria-selected={tab === 'schedules'} class:on={tab === 'schedules'} onclick={() => (tab = 'schedules')}>
        <Icon name="calendar" /> Schedules
      </button>
    {/if}
    <button role="tab" aria-selected={tab === 'stats'} class:on={tab === 'stats'} onclick={() => (tab = 'stats')}>
      <Icon name="charts" /> Stats
    </button>
    {#if !shared}
      <button role="tab" aria-selected={tab === 'database'} class:on={tab === 'database'} onclick={() => (tab = 'database')}><Icon name="database" /> Database</button>
    {/if}
    {#if !shared}
      <button role="tab" aria-selected={tab === 'activity'} class:on={tab === 'activity'} onclick={() => (tab = 'activity')}><Icon name="activity" /> Activity</button>
    {/if}
    {#if shared || has(server, 'settings') || has(server, 'resources')}
      <button role="tab" aria-selected={tab === 'settings'} class:on={tab === 'settings'} onclick={() => ((tab = 'settings'), resetForm())}>
        <Icon name="settings" /> Settings
      </button>
    {/if}
  </div>

  <div class="cols" class:wide>
    <div class="main" class:fixed={tab === 'console' || tab === 'chat'} class:fill={tab === 'files'}>
      {#if tab === 'console'}
        {#if installView}
          <InstallProgress
            {steps}
            title={server.state === 'installing'
              ? `Setting up ${server.name}`
              : server.state === 'install_failed'
                ? 'The install did not finish'
                : `${server.name} is ready`}
            subtitle={server.state === 'installing'
              ? `${server.software} ${server.mc_version} on ${server.node_name}. This usually takes under a minute.`
              : server.state === 'install_failed'
                ? server.install_error || 'See the log below for details.'
                : `${server.software} ${server.mc_version} with ${mb(server.memory_mb)} RAM. Start it whenever you like.`}
            failed={server.state === 'install_failed'}
            finished={server.state === 'stopped'}
          >
            {#snippet actions()}
              {#if server!.state === 'stopped'}
                {#if has(server, 'power')}<button class="btn btn--primary" onclick={startNow} disabled={starting}><Icon name="play" /> Start server</button>{/if}
                <button class="btn btn--ghost" onclick={() => (dismissed = true)}>Open the console</button>
              {:else if server!.state === 'install_failed' && session.isAdmin}
                <button class="btn btn--primary" onclick={() => ((eula = false), (unverified = allowUnverified = false), (dialogError = ''), (reinstallOpen = true))}><Icon name="refresh" /> Try again</button>
              {/if}
              <button class="btn btn--ghost" onclick={() => (showLog = !showLog)} aria-expanded={showLog}>
                <Icon name="logs" /> {showLog ? 'Hide' : 'Show'} log
              </button>
            {/snippet}
          </InstallProgress>
        {/if}
        {#if !installView}
          <CrashCard {server} onopen={hasFiles ? (p) => ((openFile = p), (tab = 'files')) : undefined} />
          <StatsTab serverID={server.id} running={isUp(server.state)} compact />
        {/if}
        <div class="console-wrap" class:hidden={installView && !showLog} class:short={installView}>
          <Console serverID={server.id} {onstate} oninstall={(s) => (steps = s)} noShare={!!shared} />
        </div>
      {:else if tab === 'chat'}
        <Chat serverID={server.id} />
      {:else if tab === 'players'}
        <PlayersTab serverID={server.id} serverState={server.state} kind={server.kind} rights={server.rights} bedrock={server.bedrock} />
      {:else if tab === 'files'}
        <FileManager serverID={server.id} running={isUp(server.state)} bind:openFile onsftp={canSftp ? () => (tab = 'sftp') : undefined} />
      {:else if tab === 'sftp'}
        <SftpCard serverID={server.id} />
      {:else if tab === 'worlds'}
        <WorldsTab serverID={server.id} running={isUp(server.state)} />
      {:else if tab === 'config'}
        <ConfigTab serverID={server.id} running={isUp(server.state)} onraw={(p) => ((openFile = p), (tab = 'files'))} />
      {:else if tab === 'coc'}
        <CodeOfConduct serverID={server.id} />
      {:else if tab === 'backups'}
        <BackupsTab serverID={server.id} running={isUp(server.state)} nodeName={remote ? server.node_name : ''} rights={server.rights} />
      {:else if tab === 'schedules'}
        <SchedulesTab serverID={server.id} isProxy={server.kind === 'proxy'} rights={server.rights} />
      {:else if tab === 'plugins'}
        <PluginsTab serverID={server.id} running={isUp(server.state)} rights={server.rights} />
      {:else if tab === 'stats'}
        <StatsTab serverID={server.id} running={isUp(server.state)} />
      {:else if tab === 'database'}
        <DatabaseTab serverID={server.id} serverName={server.name} />
      {:else if tab === 'activity'}
        <ActivityTab serverID={server.id} />
      {:else if shared}
        <SharedServerCard {server} onsaved={load} />
        {#if session.isAdmin}<AccessSettings {server} />{/if}
      {:else}
        <form class="card" onsubmit={save}>
          {#if canSettings}
          <label class="field"><span>Name</span><input bind:value={fName} maxlength="48" required /></label>
          <label class="field">
            <span>Hostname</span>
            <input bind:value={fHost} placeholder="survival.example.com" spellcheck="false" />
          </label>
          <label class="field">
            <span>Category</span>
            <input bind:value={fCat} maxlength="40" placeholder="None" autocomplete="off" />
            <span class="hint">Groups servers in the server list, for example Survival or Events.</span>
          </label>
          {/if}
          {#if canResources}
          <div class="field">
            <RamSlider
              bind:value={fMem}
              nodeMB={Math.floor((node?.info.memory_bytes ?? 0) / 1048576)}
              nodeName={node?.name}
              {neighbors}
              advice={ramAdvice(server.kind, server.software)}
              proxy={server.kind === 'proxy'}
              modded={ramAdvice(server.kind, server.software).min >= 4096}
              serverID={server.install_state === 'installed' ? server.id : undefined}
            />
            <span class="hint">Takes effect on the next start.</span>
            {#if !session.isAdmin}
              <span class="hint"><Icon name="alert" size={12} /> RAM comes out of what the node has. Giving this server more leaves less for the other servers on {node?.name ?? 'the node'}.</span>
            {/if}
          </div>
          {/if}
          {#if canSettings}
          <label class="toggle">
            <input type="checkbox" role="switch" bind:checked={fAuto} />
            <span>
              <strong>Start with the panel</strong>
              <span class="hint block">When the panel starts (for example after a reboot), it starts this server unless it is already running. Servers start one after another.</span>
            </span>
          </label>
          {/if}
          {#if session.isAdmin}
          <label class="toggle">
            <input type="checkbox" role="switch" bind:checked={fDefault} />
            <span>
              <strong>Default server</strong>
              <span class="hint block">Players who connect by the panel's IP address (or a name no server uses) join this server. Only one server can be the default; others need a hostname.</span>
            </span>
          </label>
          {/if}
          <div class="row">
            <button class="btn btn--primary" disabled={busy}>Save</button>
            {#if saved}<Status state="running" label="Saved" />{/if}
          </div>
        </form>

        {#if session.isAdmin}
          <section class="card">
            <div class="row">
              <div class="grow">
                <h2>Software</h2>
                <p class="small muted">
                  {server.software} {server.mc_version}{server.build ? ` · build ${server.build}` : ''}{server.java_major ? ` · Java ${server.java_major}` : ''}
                </p>
                <p class="small muted">
                  Move to another Minecraft version, or from Paper to Purpur, Fabric to a newer Fabric and so on. Craterium shows what changes first and backs the
                  server up before it changes anything.
                </p>
              </div>
              <button
                class="btn btn--secondary"
                disabled={server.state === 'installing' || server.install_state !== 'installed' || !!migration?.running}
                onclick={() => (migrateOpen = true)}
              >
                <Icon name="transfer" /> Change version or software
              </button>
            </div>
          </section>
        {/if}
        {#if session.isAdmin}
          <section class="card">
            <h2>Copies and nodes</h2>
            {#if server.copy_of}
              <div class="row">
                <div class="grow">
                  <strong>Refresh from {server.copy_of_name || 'the main server'}</strong>
                  <p class="small muted">
                    Takes a fresh copy of the main server's files, everything or only configs and plugins. Nothing goes back to the main server.
                  </p>
                </div>
                <button
                  class="btn btn--secondary"
                  disabled={!server.copy_of_name || server.state !== 'stopped' || !!transfer?.running}
                  title={server.state !== 'stopped' ? 'Stop this test copy first' : undefined}
                  onclick={() => openTransfer('refresh')}
                >
                  <Icon name="refresh" /> Refresh
                </button>
              </div>
              <div class="row">
                <div class="grow">
                  <strong>Keep as its own server</strong>
                  <p class="small muted">Removes the link to {server.copy_of_name || 'the main server'}. It can no longer be refreshed.</p>
                </div>
                <button class="btn btn--ghost" onclick={() => ((dialogError = ''), (unlinkOpen = true))}><Icon name="link" /> Unlink</button>
              </div>
            {/if}
            <div class="row">
              <div class="grow">
                <strong>Clone</strong>
                <p class="small muted">A test copy on this or another node, with or without the worlds, to try an update before it reaches this server.</p>
              </div>
              <button class="btn btn--secondary" disabled={server.install_state !== 'installed' || !!transfer?.running} onclick={() => openTransfer('clone')}>
                <Icon name="copy" /> Clone
              </button>
            </div>
            <div class="row">
              <div class="grow">
                <strong>Move to another node</strong>
                <p class="small muted">Stops the server, moves its files and backups, checks them and starts it there. On {server.node_name} now.</p>
              </div>
              <button class="btn btn--secondary" disabled={server.install_state !== 'installed' || !!transfer?.running} onclick={() => openTransfer('move')}>
                <Icon name="transfer" /> Move
              </button>
            </div>
          </section>
        {/if}
        {#if session.isAdmin}<RuntimeSettings {server} hasDocker={!!node?.info.docker?.available} cpus={node?.info.cpus} onsaved={(s) => (server = s)} />{/if}
        {#if session.isAdmin}<JavaFlags {server} onsaved={(s) => (server = s)} />{/if}
        {#if session.isAdmin}<ExtraPorts {server} onsaved={(s) => (server = s)} />{/if}
        {#if server.install_state === 'installed'}<DiskQuota {server} onsaved={(s) => (server = s)} />{/if}
        <CrashRestart {server} onsaved={(s) => (server = s)} />

        {#if server.kind !== 'proxy'}
          <SleepSettings {server} onsaved={(s) => (server = s)} />
        {/if}
        {#if session.isAdmin}
        <BedrockSettings {server} />

        <AccessSettings {server} />

        <ShareSettings {server} />

        <section class="card danger">
          <h2>Danger zone</h2>
          <div class="row">
            <div class="grow">
              <strong>Reinstall</strong>
              <p class="small muted">Downloads the server software again. Worlds and configs stay.</p>
            </div>
            <button class="btn btn--secondary" disabled={isUp(server.state) || server.state === 'installing'} onclick={() => ((eula = false), (unverified = allowUnverified = false), (dialogError = ''), (reinstallOpen = true))}>
              <Icon name="refresh" /> Reinstall
            </button>
          </div>
          <div class="row">
            <div class="grow">
              <strong>Delete server</strong>
              <p class="small muted">Stops it and deletes all its files, including worlds and backups. There is no undo.</p>
            </div>
            <button class="btn btn--danger" onclick={() => (deleteOpen = true)}><Icon name="trash" /> Delete</button>
          </div>
        </section>
        {/if}
      {/if}
    </div>

    {#if !wide}
    <aside class="card side">
      <h3>Details</h3>
      <dl>
        <dt>Address</dt>
        <dd>
          {#if server.address}<CopyText text={server.address} />{:else if server.hostname}{server.hostname}{:else}no hostname yet{/if}
        </dd>
        {#if server.players >= 0 || server.max_players >= 0}
          <dt>Players</dt>
          <dd title={server.max_players >= 0 ? 'Online / max-players from the server config' : 'Online now'}>
            {server.players >= 0 && isUp(server.state) ? server.players : '–'}{server.max_players >= 0 ? ` / ${server.max_players}` : ''}
          </dd>
        {/if}
        <dt>{shared ? 'Runs on' : 'Node'}</dt>
        <dd>{server.node_name}</dd>
        <dt>Software</dt>
        <dd>{server.software} {server.mc_version}</dd>
        <dt>Memory</dt>
        <dd>{mb(server.memory_mb)}</dd>
        <dt>Java</dt>
        <dd>{server.java_major || '–'}</dd>
        <dt>Runtime</dt>
        <dd>
          {server.runtime === 'native' ? 'Native Java' : 'Docker'}{server.runtime === 'docker' && server.cpu_limit > 0 ? `, ${server.cpu_limit} CPUs` : ''}
        </dd>
        {#if server.disk && (server.disk.used_bytes >= 0 || server.disk.quota_bytes > 0)}
          <dt>Disk</dt>
          <dd class:disk-warn={server.disk.state === 'warning'} class:disk-over={server.disk.state === 'over'}>
            {usageLabel(server.disk)}{server.disk.state === 'over' ? ' (over the quota)' : ''}
          </dd>
        {/if}
        <dt>Internal port</dt>
        <dd>{server.port}</dd>
        {#if server.extra_ports?.length}
          <dt>Extra ports</dt>
          <dd>{server.extra_ports.map((p) => `${p.port}/${p.protocol}${p.name ? ` (${p.name})` : ''}`).join(', ')}</dd>
        {/if}
        <dt>Created</dt>
        <dd>{ago(server.created_at)}</dd>
      </dl>
    </aside>
    {/if}
  </div>

  <Modal bind:open={reinstallOpen} title="Reinstall {server.name}?" icon="refresh">
    <p>Craterium downloads {server.software} {server.mc_version} again and replaces the server JAR. Worlds, plugins and configs stay.</p>
    {#if server.kind !== 'proxy'}
      <label class="eula">
        <input type="checkbox" bind:checked={eula} />
        <span>I accept the <a href="https://aka.ms/MinecraftEULA" target="_blank" rel="noreferrer">Minecraft EULA</a>.</span>
      </label>
    {/if}
    {#if unverified}<UnverifiedConfirm bind:checked={allowUnverified} />{/if}
    {#if dialogError}<p class="error"><Icon name="alert" size={24} /> {dialogError}</p>{/if}
    {#snippet actions()}
      <button class="btn btn--ghost" onclick={() => (reinstallOpen = false)}>Cancel</button>
      <button
        class="btn btn--primary"
        disabled={busy || (server!.kind !== 'proxy' && !eula) || (unverified && !allowUnverified)}
        onclick={() =>
          act(async () => {
            try {
              await post(`/servers/${id}/reinstall`, { accept_eula: eula, allow_unverified: unverified && allowUnverified });
            } catch (e) {
              if (!isUnverified(e)) throw e;
              unverified = true;
              return;
            }
            reinstallOpen = false;
            tab = 'console';
            await load();
          })}
      >
        Reinstall
      </button>
    {/snippet}
  </Modal>

  {#if session.isAdmin}
    <MigrateDialog bind:open={migrateOpen} bind:job={migration} {server} onfinished={() => ((tab = 'console'), load())} />
  {/if}

  {#if session.isAdmin}
    <TransferDialog
      bind:open={transferOpen}
      bind:job={transfer}
      kind={transferKind}
      {server}
      onstarted={(nid) => goto(`/servers/${nid}`)}
      onfinished={() => load()}
    />
    <Modal bind:open={unlinkOpen} title="Unlink from {server.copy_of_name || 'the main server'}?" icon="link">
      <p>{server.name} stays as it is, as a server of its own. It can no longer be refreshed from {server.copy_of_name || 'the main server'}.</p>
      {#if dialogError}<p class="error"><Icon name="alert" size={24} /> {dialogError}</p>{/if}
      {#snippet actions()}
        <button class="btn btn--ghost" onclick={() => (unlinkOpen = false)}>Cancel</button>
        <button
          class="btn btn--primary"
          disabled={busy}
          onclick={() =>
            act(async () => {
              await del(`/servers/${id}/copy-of`);
              unlinkOpen = false;
              await load();
            })}
        >
          Unlink
        </button>
      {/snippet}
    </Modal>
  {/if}

  <Modal bind:open={deleteOpen} title="Delete {server.name}?" icon="trash">
    <p>This stops the server and deletes all of its files, including every world, every backup and its database, if it has one. There is no undo.</p>
    {#if dialogError}<p class="error"><Icon name="alert" size={24} /> {dialogError}</p>{/if}
    {#snippet actions()}
      <button class="btn btn--ghost" onclick={() => (deleteOpen = false)}>Cancel</button>
      <button
        class="btn btn--danger"
        disabled={busy}
        onclick={() =>
          act(async () => {
            await del('/servers/' + id);
            goto('/servers');
          })}
      >
        Delete forever
      </button>
    {/snippet}
  </Modal>
{:else if error}
  <p class="error"><Icon name="alert" size={24} /> {error}</p>
{/if}

<style>
  .migrating {
    border-color: var(--crt-status-info);
  }
  .migrating span {
    flex: 1;
  }
  .copy-tag {
    display: inline-flex;
    align-items: center;
    gap: 4px;
  }
  .copy-tag a {
    color: inherit;
  }
  .disk-warn {
    color: var(--crt-status-warning);
  }
  .disk-over {
    color: var(--crt-status-error);
  }
  .crumb a {
    color: var(--crt-text-2);
  }
  .tabs {
    display: flex;
    gap: 4px;
    margin-bottom: var(--crt-space-4);
    border-bottom: 2px solid var(--crt-border);
    /* wider screens wrap (below); a phone scrolls, with a visible scrollbar
       so the tabs past the edge are not hidden */
    overflow-x: auto;
    scrollbar-width: thin;
  }
  :global(.error) + .tabs,
  :global(.note) + .tabs {
    margin-top: var(--crt-space-3);
  }
  .tabs button {
    flex: none;
    white-space: nowrap;
  }
  .tabs button {
    display: inline-flex;
    align-items: center;
    gap: 6px;
    padding: 8px 10px;
    margin-bottom: -2px;
    font: inherit;
    font-weight: 600;
    color: var(--crt-text-2);
    background: none;
    border: 2px solid transparent;
    border-bottom: 0;
    border-radius: var(--crt-radius-md) var(--crt-radius-md) 0 0;
    cursor: pointer;
  }
  /* up to thirteen tabs: below wide screens the icons go to save room; beyond
     a phone they always wrap, since the width they get depends on the page
     layout, not just the window (a hidden overflow once hid Settings) */
  @media (max-width: 1540px) and (min-width: 701px) {
    .tabs button :global(svg) {
      display: none;
    }
    .tabs {
      gap: 0;
    }
    .tabs button {
      padding: 8px 8px;
    }
  }
  @media (min-width: 701px) {
    .tabs {
      flex-wrap: wrap;
      overflow-x: visible;
    }
  }
  .badge {
    min-width: 20px;
    padding: 0 5px;
    font-size: var(--crt-type-label-size);
    line-height: 18px;
    text-align: center;
    color: var(--crt-on-accent, #fff);
    background: var(--crt-accent);
    border-radius: var(--crt-radius-sm);
  }
  .tabs button.on {
    color: var(--crt-text);
    background: var(--crt-surface-1);
    border-color: var(--crt-border);
    border-bottom: 2px solid var(--crt-surface-1);
  }
  .cols {
    display: grid;
    grid-template-columns: minmax(0, 1fr) 280px;
    gap: var(--crt-space-5);
    align-items: start;
  }
  .cols.wide {
    grid-template-columns: minmax(0, 1fr);
  }
  .main {
    display: grid;
    gap: var(--crt-space-4);
    min-height: 460px;
  }
  .main.fixed {
    height: calc(100vh - 300px);
  }
  .main.fixed:has(:global(.install)),
  .main.fixed:has(:global(.crash)) {
    height: auto;
  }
  /* the file editor fills the viewport; the file list grows with its content */
  .main.fill:has(:global(.editor)) {
    height: calc(100vh - 300px);
  }
  .main.fill:has(:global(.editor)) > :global(.sftp) {
    display: none;
  }
  .console-wrap {
    height: 100%;
    min-height: 460px;
  }
  .console-wrap.short {
    height: 360px;
    min-height: 0;
  }
  .console-wrap.hidden {
    /* stays mounted so it keeps receiving events */
    position: absolute;
    width: 1px;
    height: 1px;
    overflow: hidden;
    clip: rect(0 0 0 0);
  }
  @media (max-width: 1000px) {
    .cols {
      grid-template-columns: minmax(0, 1fr);
    }
  }
  .side dl {
    margin: 0;
    display: grid;
    gap: 2px;
  }
  .side dt {
    font-size: var(--crt-type-label-size);
    color: var(--crt-text-3);
    margin-top: var(--crt-space-2);
  }
  .side dd {
    margin: 0;
    font-family: var(--crt-font-mono);
    font-size: var(--crt-type-code-size);
    overflow-wrap: anywhere;
  }
  .shared-tag {
    display: inline-flex;
    align-items: center;
    gap: 4px;
    margin-left: 4px;
  }
  .sleep-tag,
  .job {
    display: inline-flex;
    align-items: center;
    gap: 4px;
  }
  .danger {
    border-color: color-mix(in srgb, var(--crt-status-error) 50%, var(--crt-border));
  }
  .danger .row {
    padding-top: var(--crt-space-3);
    border-top: 2px solid var(--crt-border);
  }
  .grow {
    flex: 1;
    min-width: 0;
  }
  .eula {
    display: flex;
    gap: 10px;
    align-items: center;
  }
  .eula input {
    flex: none;
    accent-color: var(--crt-accent);
    width: 18px;
    height: 18px;
  }
</style>
