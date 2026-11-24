<script lang="ts">
  // Rough strength hint. Only length is enforced by the panel (NIST 800-63B);
  // this just nudges people toward passphrases.
  let { value, min = 10 }: { value: string; min?: number } = $props();

  const score = $derived.by(() => {
    if (value.length < min) return 0;
    let s = 1;
    if (value.length >= 14) s++;
    if (value.length >= 20) s++;
    const kinds = [/[a-z]/, /[A-Z]/, /[0-9]/, /[^a-zA-Z0-9]/].filter((r) => r.test(value)).length;
    if (kinds >= 3) s++;
    if (/^(.)\1+$/.test(value) || /password|123456|qwerty|minecraft/i.test(value)) s = 1;
    return Math.min(s, 4);
  });
  const words = ['Too short', 'Okay', 'Good', 'Strong', 'Excellent'];
</script>

<div class="meter" aria-live="polite">
  <div class="bars">
    {#each [1, 2, 3, 4] as i (i)}
      <span class:on={score >= i} style:--c={score <= 1 ? 'var(--crt-status-starting)' : 'var(--crt-accent)'}></span>
    {/each}
  </div>
  <span class="hint">
    {value.length === 0 ? `At least ${min} characters. A few random words work great.` : words[score]}
  </span>
</div>

<style>
  .meter {
    display: grid;
    gap: 6px;
  }
  .bars {
    display: grid;
    grid-template-columns: repeat(4, 1fr);
    gap: 4px;
  }
  .bars span {
    height: 4px;
    background: var(--crt-surface-3);
    transition: background-color var(--crt-duration-base) var(--crt-ease-pixel);
  }
  .bars span.on {
    background: var(--c);
  }
</style>
