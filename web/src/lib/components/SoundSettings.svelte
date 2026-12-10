<script lang="ts">
  // Account, Sounds: per-browser switches for the server sounds (lib/sounds.svelte.ts).
  import { sounds, SOUND_EVENTS, type SoundEvent } from '#lib/sounds.svelte.ts';
  import Icon from './Icon.svelte';

  const p = $derived(sounds.prefs);
  const pct = $derived(Math.round(p.volume * 100));
</script>

<section class="card">
  <header class="row">
    <Icon name="broadcast" size={36} duotone />
    <div class="grow">
      <h2>Sounds</h2>
      <p class="small muted">A short sound when a server you can see starts, stops, crashes or finishes installing, while the panel is open. Saved in this browser only.</p>
    </div>
  </header>

  <div class="stack">
    <label class="toggle">
      <input type="checkbox" role="switch" checked={p.enabled} onchange={(e) => sounds.set({ enabled: e.currentTarget.checked })} />
      <span><strong>Play sounds</strong></span>
    </label>

    {#if p.enabled}
      <label class="volume">
        <span class="small">Volume</span>
        <input
          type="range"
          min="0"
          max="100"
          step="5"
          value={pct}
          oninput={(e) => sounds.set({ volume: Number(e.currentTarget.value) / 100 })}
          onchange={() => sounds.preview('started')}
          aria-label="Volume in percent"
        />
        <span class="pct small">{pct}%</span>
      </label>

      <ul class="events">
        {#each SOUND_EVENTS as ev (ev.id)}
          <li>
            <label class="toggle">
              <input
                type="checkbox"
                role="switch"
                checked={p.events[ev.id]}
                onchange={(e) => sounds.setEvent(ev.id as SoundEvent, e.currentTarget.checked)}
              />
              <span>{ev.label}</span>
            </label>
            <button class="btn btn--ghost btn--sm" onclick={() => sounds.preview(ev.id)} aria-label="Play the sound for: {ev.label}">
              <Icon name="play" size={12} /> Play
            </button>
          </li>
        {/each}
      </ul>

      <fieldset class="install">
        <legend class="small">Sound when a server finishes installing</legend>
        <div class="seg" role="radiogroup">
          <button class:on={p.install === 'short'} role="radio" aria-checked={p.install === 'short'} onclick={() => (sounds.set({ install: 'short' }), sounds.preview('installed', 'short'))}>Short</button>
          <button class:on={p.install === 'melody'} role="radio" aria-checked={p.install === 'melody'} onclick={() => (sounds.set({ install: 'melody' }), sounds.preview('installed', 'melody'))}>Melody</button>
        </div>
      </fieldset>

      <label class="toggle">
        <input type="checkbox" role="switch" checked={p.sleepers} onchange={(e) => sounds.set({ sleepers: e.currentTarget.checked })} />
        <span>
          <strong>Also for servers that sleep when idle</strong>
          <span class="hint block">They stop when nobody plays and start when someone joins, which can be often. Crashes and installs play either way.</span>
        </span>
      </label>
    {/if}
  </div>
</section>

<style>
  header {
    flex-wrap: nowrap;
    align-items: flex-start;
  }
  header .grow {
    min-width: 0;
  }
  input[type='range'] {
    accent-color: var(--crt-accent);
  }
  .volume {
    display: grid;
    grid-template-columns: auto minmax(0, 1fr) 4ch;
    align-items: center;
    gap: var(--crt-space-3);
    max-width: 420px;
  }
  .pct {
    font-family: var(--crt-font-mono);
    text-align: right;
  }
  .events {
    list-style: none;
    margin: 0;
    padding: 0;
    display: grid;
    gap: var(--crt-space-2);
  }
  .events li {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: var(--crt-space-3);
    max-width: 420px;
  }
  .install {
    border: 0;
    margin: 0;
    padding: 0;
    display: grid;
    gap: var(--crt-space-2);
  }
  .install .seg {
    justify-self: start;
  }
  .install legend {
    padding: 0;
    margin-bottom: var(--crt-space-2);
  }
</style>
