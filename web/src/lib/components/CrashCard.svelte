<script lang="ts">
  // "Why it crashed": the panel's analysis of the latest crash (cause,
  // culprit, fix), above the console (internal/crashwatch, pkg/crashinfo).
  import { get, type Server } from '#lib/api.ts';
  import { has } from '#lib/access.ts';
  import { ago } from '#lib/format.ts';
  import { culpritLabel, sourceLabel, type CrashAnalysis, type CrashView } from '#lib/crash.ts';
  import Icon from './Icon.svelte';

  let { server, onopen }: { server: Server; onopen?: (path: string) => void } = $props();

  let analysis = $state<CrashAnalysis | null>(null);
  let dismissed = $state('');
  const storeKey = $derived('crt.crash.dismissed.' + server.id);

  // fetch when a new crash was analysed; a crashed server without one (the
  // panel restarted since) is read once on demand
  const key = $derived(server.last_crash?.at ?? (server.state === 'crashed' ? 'crashed' : ''));
  let loadedKey = '';
  $effect(() => {
    const k = key;
    const id = server.id;
    if (!k || k === loadedKey) return;
    loadedKey = k;
    try {
      dismissed = localStorage.getItem(storeKey) ?? '';
    } catch {
      dismissed = '';
    }
    get<CrashView>(`/servers/${id}/crash`)
      .then((v) => {
        if (id === server.id) analysis = v.analysis;
      })
      .catch(() => {});
  });

  function dismiss() {
    if (!analysis) return;
    dismissed = analysis.at;
    try {
      localStorage.setItem(storeKey, analysis.at);
    } catch {
      // private mode: dismissed until the page reloads
    }
  }

  const cause = $derived(analysis?.matches[0] ?? null);
  const others = $derived(analysis ? analysis.matches.slice(1).filter((m) => !m.minor || cause?.minor) : []);
  const canRead = $derived(has(server, 'files.read'));
</script>

{#if analysis && dismissed !== analysis.at}
  <section class="card crash" aria-labelledby="crash-title">
    <div class="head">
      <h2 id="crash-title"><Icon name="alert" /> Why it crashed</h2>
      <span class="muted small grow">{ago(analysis.at)}, from {sourceLabel(analysis)}</span>
      <button type="button" class="btn btn--ghost btn--sm" onclick={dismiss} title="Hide until the next crash"><Icon name="close" /> Hide</button>
    </div>

    {#if cause}
      <p class="title"><strong>{cause.title}</strong></p>
      <p>{cause.explanation}</p>
    {:else}
      <p>No known cause matched. The error is below{analysis.culprit ? ', with the code it came from' : ''}.</p>
    {/if}
    <dl>
      {#if analysis.culprit}
        <dt>Likely culprit</dt>
        <dd>{culpritLabel(analysis.culprit)} <span class="muted small">(from the {analysis.culprit.via})</span></dd>
      {/if}
      {#if cause}
        <dt>What to do</dt>
        <dd>{cause.fix}</dd>
      {/if}
      {#if cause?.line || analysis.exception}
        <dt>{cause ? 'Line' : 'Error'}</dt>
        <dd><code class="line">{cause?.line || analysis.exception}</code></dd>
      {/if}
      {#if others.length}
        <dt>Also found</dt>
        <dd>{others.map((m) => m.title).join('; ')}</dd>
      {/if}
    </dl>
    {#if cause?.permanent}
      <p class="small muted">This comes back on every start, so the server is not restarted automatically until it is fixed.</p>
    {/if}
    {#if analysis.note}<p class="small muted">{analysis.note}</p>{/if}
    {#if analysis.file && canRead && onopen}
      <div class="row">
        <button type="button" class="btn btn--secondary btn--sm open" onclick={() => onopen?.(analysis!.file!)}>
          <Icon name="logs" /> Open {analysis.file.split('/').pop()}
        </button>
      </div>
    {/if}
  </section>
{/if}

<style>
  .crash {
    border-color: var(--crt-status-error);
    gap: var(--crt-space-3);
  }
  .crash > * {
    min-width: 0;
  }
  .head {
    display: flex;
    align-items: center;
    gap: var(--crt-space-3);
    flex-wrap: wrap;
  }
  h2 {
    display: flex;
    align-items: center;
    gap: 8px;
    margin: 0;
  }
  h2 :global(.icon) {
    color: var(--crt-status-error);
  }
  .grow {
    flex: 1;
  }
  p {
    margin: 0;
  }
  dl {
    display: grid;
    grid-template-columns: max-content minmax(0, 1fr);
    gap: var(--crt-space-2) var(--crt-space-4);
    margin: 0;
  }
  dt {
    font-weight: 600;
    color: var(--crt-text-2);
  }
  dd {
    margin: 0;
    min-width: 0;
  }
  .open {
    max-width: 100%;
    white-space: normal;
    overflow-wrap: anywhere;
    text-align: left;
  }
  .line {
    display: block;
    box-sizing: border-box;
    max-width: 100%;
    font-family: var(--crt-font-mono);
    font-size: var(--crt-type-small-size);
    white-space: pre-wrap;
    overflow-wrap: anywhere;
  }
  @media (max-width: 560px) {
    dl {
      grid-template-columns: minmax(0, 1fr);
    }
    dd {
      margin-bottom: var(--crt-space-2);
    }
  }
</style>
