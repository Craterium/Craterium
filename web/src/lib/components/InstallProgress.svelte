<script lang="ts" module>
  export interface InstallStep {
    id: string;
    label: string;
    status: 'pending' | 'active' | 'done' | 'failed' | 'skipped';
    detail?: string;
    progress: number; // 0-1, or -1 when unknown
    /** a measured job on the step (download, image pull): amount, total (0 = unknown) and rate */
    done?: number;
    total?: number;
    unit?: string;
    rate?: number;
  }
</script>

<script lang="ts">
  // Step list shown while a server installs. The download uses a segmented bar
  // in the style of Minecraft's XP bar.
  import type { Snippet } from 'svelte';
  import Icon from './Icon.svelte';
  import ProgressBar from './ProgressBar.svelte';
  import { detailText, stepProgress } from '#lib/progress.ts';

  let {
    steps,
    title,
    subtitle,
    failed = false,
    finished = false,
    actions,
  }: {
    steps: InstallStep[];
    title: string;
    subtitle?: string;
    failed?: boolean;
    finished?: boolean;
    actions?: Snippet;
  } = $props();

  const SEGMENTS = 24;
  const shown = $derived(steps.filter((s) => s.status !== 'skipped'));
  const doneCount = $derived(shown.filter((s) => s.status === 'done').length);
  const overall = $derived(shown.length ? (finished ? 1 : doneCount / shown.length) : 0);
</script>

<section class="install" class:failed class:finished>
  <header>
    <div class="badge" aria-hidden="true">
      <Icon name={failed ? 'alert' : finished ? 'check' : 'package'} size={48} duotone />
    </div>
    <div>
      <h2>{title}</h2>
      {#if subtitle}<p class="muted">{subtitle}</p>{/if}
    </div>
  </header>

  <div class="overall" role="progressbar" aria-valuemin="0" aria-valuemax="100" aria-valuenow={Math.round(overall * 100)}>
    {#each Array(SEGMENTS) as _, k (k)}
      <span class:on={k < Math.round(overall * SEGMENTS)}></span>
    {/each}
  </div>

  <ol>
    {#each shown as s (s.id)}
      <li data-status={s.status}>
        <span class="mark" aria-hidden="true">
          {#if s.status === 'done'}<Icon name="check" size={24} />
          {:else if s.status === 'failed'}<Icon name="close" size={24} />
          {:else if s.status === 'active'}<span class="blink"></span>
          {:else}<span class="box"></span>{/if}
        </span>
        <div class="text">
          <strong>{s.label}</strong>
          {#if s.detail}<span class="detail">{s.detail}</span>{/if}
          {#if s.status === 'active' && s.progress >= 0}
            <div class="xp" aria-label="{Math.round(s.progress * 100)}%">
              {#each Array(SEGMENTS) as _, k (k)}
                <span class:on={k < Math.floor(s.progress * SEGMENTS)}></span>
              {/each}
              <em>{Math.round(s.progress * 100)}%</em>
            </div>
            {#if detailText(stepProgress(s))}<span class="eta">{detailText(stepProgress(s))}</span>{/if}
          {:else if s.status === 'active' && s.unit}
            <!-- measured, but the size is not known yet (an image whose layers are still listed) -->
            <div class="xp-indet"><ProgressBar progress={stepProgress(s)} label="" /></div>
          {/if}
        </div>
        <span class="state small">
          {#if s.status === 'done'}Done{:else if s.status === 'active'}Working{:else if s.status === 'failed'}Failed{:else}Waiting{/if}
        </span>
      </li>
    {/each}
  </ol>

  {#if actions}<footer>{@render actions()}</footer>{/if}
</section>

<style>
  .install {
    display: grid;
    gap: var(--crt-space-5);
    padding: var(--crt-space-6);
    background: var(--crt-surface-1);
    border: 2px solid var(--crt-border);
    border-radius: var(--crt-radius-lg);
    box-shadow: var(--crt-shadow-pop);
  }
  .install.failed {
    border-color: var(--crt-status-error);
  }
  .install.finished {
    border-color: var(--crt-status-running);
  }
  header {
    display: flex;
    gap: var(--crt-space-4);
    align-items: center;
  }
  header > div:last-child {
    display: grid;
    gap: var(--crt-space-1);
  }
  .badge {
    display: grid;
    place-items: center;
    width: 72px;
    height: 72px;
    flex: none;
    background: var(--crt-surface-2);
    border: 2px solid var(--crt-border-strong);
    border-radius: var(--crt-radius-md);
  }
  .failed .badge {
    color: var(--crt-status-error);
  }
  .finished .badge {
    color: var(--crt-status-running);
  }

  /* segmented bars, like the XP bar */
  .overall,
  .xp {
    display: grid;
    grid-template-columns: repeat(24, 1fr);
    gap: 2px;
    padding: 2px;
    background: var(--crt-bg);
    border: 2px solid var(--crt-border-strong);
    border-radius: var(--crt-radius-sm);
  }
  .overall span,
  .xp span {
    height: 10px;
    background: var(--crt-surface-3);
  }
  .overall span.on,
  .xp span.on {
    background: var(--crt-accent);
  }
  .failed .overall span.on {
    background: var(--crt-status-error);
  }
  .xp {
    position: relative;
    margin-top: 6px;
    max-width: 520px;
  }
  .xp span {
    height: 8px;
  }
  .xp em {
    position: absolute;
    right: -48px;
    top: -4px;
    font-style: normal;
    font-family: var(--crt-font-mono);
    font-size: var(--crt-type-code-size);
    color: var(--crt-accent);
  }

  .eta {
    font-family: var(--crt-font-mono);
    font-size: var(--crt-type-code-size);
    color: var(--crt-text-2);
  }
  .xp-indet {
    margin-top: 6px;
    max-width: 520px;
  }

  ol {
    list-style: none;
    margin: 0;
    padding: 0;
    display: grid;
    gap: 2px;
  }
  li {
    display: grid;
    grid-template-columns: 32px minmax(0, 1fr) auto;
    gap: var(--crt-space-3);
    align-items: start;
    padding: var(--crt-space-3);
    border-radius: var(--crt-radius-md);
  }
  li[data-status='active'] {
    background: var(--crt-surface-2);
  }
  li[data-status='pending'] {
    color: var(--crt-text-3);
  }
  .mark {
    display: grid;
    place-items: center;
    width: 24px;
    height: 24px;
  }
  li[data-status='done'] .mark {
    color: var(--crt-status-running);
  }
  li[data-status='failed'] .mark {
    color: var(--crt-status-error);
  }
  .box {
    width: 12px;
    height: 12px;
    border: 2px solid var(--crt-border-strong);
  }
  .blink {
    width: 12px;
    height: 12px;
    background: var(--crt-status-starting);
    animation: blink 1s steps(2, jump-none) infinite;
  }
  @keyframes blink {
    50% {
      opacity: 0.2;
    }
  }
  .text {
    display: grid;
    gap: 2px;
    min-width: 0;
    padding-right: 56px;
  }
  .detail {
    font-family: var(--crt-font-mono);
    font-size: var(--crt-type-code-size);
    color: var(--crt-text-2);
    overflow-wrap: anywhere;
  }
  li[data-status='failed'] .detail {
    color: var(--crt-status-error);
  }
  .state {
    color: var(--crt-text-3);
    padding-top: 2px;
  }
  li[data-status='active'] .state {
    color: var(--crt-status-starting);
  }
  li[data-status='done'] .state {
    color: var(--crt-status-running);
  }
  li[data-status='failed'] .state {
    color: var(--crt-status-error);
  }
  footer {
    display: flex;
    gap: var(--crt-space-3);
    flex-wrap: wrap;
  }
</style>
