<script lang="ts">
  // Disk usage and quota of the server's folder. Everyone with the settings
  // right sees the usage; only admins change the quota (internal/quota).
  import { get, post, patch, message, type Server } from '#lib/api.ts';
  import { session } from '#lib/session.svelte.ts';
  import { ago } from '#lib/format.ts';
  import { formatBytes, joinQuota, percent, splitQuota, type DiskView, type QuotaUnit } from '#lib/quota.ts';
  import Icon from '#lib/components/Icon.svelte';
  import Status from '#lib/components/Status.svelte';

  let { server, onsaved }: { server: Server; onsaved: (s: Server) => void } = $props();

  let disk = $state<DiskView | null>(null);
  let value = $state(0);
  let unit = $state<QuotaUnit>('GB');
  let stopOn = $state(false);
  let stopMin = $state(30);
  let busy = $state(false);
  let measuring = $state(false);
  let saved = $state(false);
  let error = $state('');
  let loadedFor = '';
  $effect.pre(() => {
    if (loadedFor === server.id) return;
    loadedFor = server.id;
    ({ value, unit } = splitQuota(server.disk_quota_mb));
    if (server.disk_quota_mb === 0) unit = 'GB';
    stopOn = server.disk_stop_minutes > 0;
    stopMin = server.disk_stop_minutes || 30;
    get<DiskView>(`/servers/${server.id}/disk`)
      .then((d) => (disk = d))
      .catch(() => {});
  });

  // the page reloads the server every few seconds; its usage comes with it
  const live = $derived(disk ? { ...disk, ...server.disk } : { ...server.disk, stop_minutes: server.disk_stop_minutes });
  const pct = $derived(percent(live));
  const quotaMB = $derived(joinQuota(Number(value), unit));
  const stopValue = $derived(stopOn ? Math.round(Number(stopMin)) : 0);
  const dirty = $derived(quotaMB !== server.disk_quota_mb || stopValue !== server.disk_stop_minutes);
  const valid = $derived(quotaMB !== null && (!stopOn || (stopValue >= 1 && stopValue <= 10080)));

  async function refresh() {
    measuring = true;
    error = '';
    try {
      disk = await post<DiskView>(`/servers/${server.id}/disk/refresh`);
      onsaved({ ...server, disk: { ...disk } });
    } catch (err) {
      error = message(err);
    } finally {
      measuring = false;
    }
  }

  async function save(e: SubmitEvent) {
    e.preventDefault();
    if (quotaMB === null) return;
    busy = true;
    error = '';
    try {
      onsaved(await patch<Server>('/servers/' + server.id, { disk_quota_mb: quotaMB, disk_stop_minutes: stopValue }));
      saved = true;
      setTimeout(() => (saved = false), 2000);
    } catch (err) {
      error = message(err);
    } finally {
      busy = false;
    }
  }
</script>

<form class="card" onsubmit={save}>
  <h2><Icon name="archive" /> Disk</h2>

  <div class="usage">
    <div class="line">
      <strong class="mono">
        {live.used_bytes >= 0 ? formatBytes(live.used_bytes) : 'Not measured yet'}
        {#if live.quota_bytes > 0}<span class="muted"> of {formatBytes(live.quota_bytes)}</span>{/if}
      </strong>
      {#if live.state === 'over'}
        <Status state="error" label="Over the quota" />
      {:else if live.state === 'warning'}
        <Status state="starting" label="Almost full" />
      {/if}
      <span class="grow"></span>
      <button type="button" class="btn btn--ghost btn--sm" onclick={refresh} disabled={measuring} title="Measure the folder now">
        <Icon name="refresh" /> {measuring ? 'Measuring…' : 'Measure now'}
      </button>
    </div>
    {#if live.quota_bytes > 0}
      <div
        class="bar"
        role="meter"
        aria-label="Disk quota used"
        aria-valuemin="0"
        aria-valuemax="100"
        aria-valuenow={pct === null ? undefined : Math.min(100, Math.round(pct))}
      >
        {#if pct !== null}
          <span class:warn={live.state === 'warning'} class:over={live.state === 'over'} style:width="{Math.min(100, pct)}%"></span>
        {/if}
        <i style:left="{live.warn_percent}%" title="Warning at {live.warn_percent}%"></i>
      </div>
    {/if}
    <p class="hint">
      {#if live.note}{live.note}{:else if live.measured_at}The whole server folder (worlds, plugins, logs). Measured {ago(live.measured_at)}, plus what the panel wrote since. Backups do not count.{:else}The whole server folder (worlds, plugins, logs) is measured in the background. Backups do not count.{/if}
    </p>
    {#if live.state === 'over'}
      <p class="error" role="alert">
        <Icon name="alert" size={24} />
        The server cannot be started until files are deleted or the quota is raised.{#if live.stop_at}
          A running server is stopped {ago(live.stop_at)}.{/if}
      </p>
    {/if}
  </div>

  {#if session.isAdmin}
    <div class="field">
      <span>Quota</span>
      <div class="quota">
        <input type="number" min="0" step="any" bind:value aria-label="Quota" />
        <select bind:value={unit} aria-label="Unit">
          <option value="MB">MB</option>
          <option value="GB">GB</option>
        </select>
      </div>
      <span class="hint">0 = unlimited. The panel refuses uploads, saves, plugin installs, extracted archives and restores that would go over it, and refuses to start the server while it is over. It notifies at {live.warn_percent}%.</span>
    </div>
    <label class="toggle">
      <input type="checkbox" role="switch" bind:checked={stopOn} />
      <span>
        <strong>Stop the server when it stays over the quota</strong>
        <span class="hint block">Off by default: the world grows while people play, and a stop in the middle of a session is disruptive. A stop saves the world first.</span>
      </span>
    </label>
    {#if stopOn}
      <label class="field">
        <span>After (minutes over the quota)</span>
        <input class="minutes" type="number" min="1" max="10080" bind:value={stopMin} />
      </label>
    {/if}
    {#if live.fs}
      <details class="adv">
        <summary>Hard limits</summary>
        <p class="hint">
          This quota is enforced by the panel: the game server itself can still write past it until it is stopped or
          measured. A hard limit needs file system project quotas, set up by hand on the host.
          {#if live.fs.project_quota}
            The data folder is on {live.fs.type} ({live.fs.mount}) with project quotas on, so this is possible (<code>xfs_quota</code> or <code>setquota -P</code>).
          {:else if live.fs.capable}
            The data folder is on {live.fs.type} ({live.fs.mount}), which supports project quotas once mounted with <code>prjquota</code>.
          {:else if live.fs.type}
            The data folder is on {live.fs.type} ({live.fs.mount}), which Craterium does not know project quotas for (XFS and ext4 have them).
          {:else}
            The file system of the data folder could not be detected.
          {/if}
        </p>
      </details>
    {/if}
    {#if error}<p class="error" role="alert"><Icon name="alert" size={24} /> {error}</p>{/if}
    <div class="row">
      <button class="btn btn--primary" disabled={busy || !dirty || !valid}>Save</button>
      {#if saved}<Status state="running" label="Saved" />{/if}
    </div>
  {:else}
    <p class="small muted">
      {server.disk_quota_mb > 0 ? `The quota is ${formatBytes(server.disk_quota_mb * 1048576)}.` : 'No quota is set.'} Admins change it.
    </p>
    {#if error}<p class="error" role="alert"><Icon name="alert" size={24} /> {error}</p>{/if}
  {/if}
</form>

<style>
  form {
    display: grid;
    gap: var(--crt-space-4);
  }
  h2 {
    display: flex;
    align-items: center;
    gap: 8px;
    margin: 0;
  }
  .usage {
    display: grid;
    gap: var(--crt-space-2);
  }
  .line {
    display: flex;
    align-items: center;
    gap: var(--crt-space-3);
    flex-wrap: wrap;
  }
  .grow {
    flex: 1;
  }
  .mono {
    font-family: var(--crt-font-mono);
    font-weight: 400;
  }
  .bar {
    position: relative;
    height: 20px;
    background: var(--crt-surface-3);
    border: 2px solid var(--crt-border-strong);
    border-radius: var(--crt-radius-sm);
    overflow: hidden;
  }
  .bar span {
    display: block;
    height: 100%;
    background: var(--crt-status-running);
  }
  .bar span.warn {
    background: var(--crt-status-warning);
  }
  .bar span.over {
    background: var(--crt-status-error);
  }
  .bar i {
    position: absolute;
    top: 0;
    bottom: 0;
    width: 2px;
    background: var(--crt-border-strong);
  }
  .quota {
    display: flex;
    gap: var(--crt-space-2);
    align-items: stretch;
  }
  .quota input {
    width: 10em;
    font-family: var(--crt-font-mono);
  }
  .minutes {
    width: 10em;
    font-family: var(--crt-font-mono);
  }
  .quota select {
    width: auto;
  }
  .block {
    display: block;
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
</style>
