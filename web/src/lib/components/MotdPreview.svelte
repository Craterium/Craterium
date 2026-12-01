<script lang="ts">
  import { onDestroy } from 'svelte';
  import { colorOf, layout, parse, sameStyle, widthOf, type Ch } from '#lib/motd.ts';

  // An entry of the in-game multiplayer list. text may use & or § codes; only
  // the first two lines show, as in game. icon is a data: URL of the 64×64
  // server-icon.png; players adds the "online/max" count and the ping bars.
  let {
    text,
    name = 'Minecraft Server',
    icon = '',
    players,
    offline = false,
  }: { text: string; name?: string; icon?: string; players?: { online: number; max: number }; offline?: boolean } = $props();

  // wrapped as the client wraps it: rows past the second are cut off
  const doc = $derived(parse(text));
  const lay = $derived(layout(doc));
  const rows = $derived(
    lay.rows.slice(0, 2).map((row) => {
      const runs: { chars: Ch[] }[] = [];
      for (const i of row) {
        const last = runs.at(-1);
        if (last && sameStyle(last.chars[0].st, doc[i].st)) last.chars.push(doc[i]);
        else runs.push({ chars: [doc[i]] });
      }
      return runs;
    }),
  );

  // obfuscated text: random characters of the same width, every few frames
  const pools = new Map<number, string[]>();
  for (let cp = 33; cp < 127; cp++) {
    const ch = String.fromCharCode(cp);
    const w = widthOf(ch);
    if (!pools.has(w)) pools.set(w, []);
    pools.get(w)!.push(ch);
  }
  const scramble = (ch: string) => {
    const pool = pools.get(widthOf(ch)) ?? pools.get(6)!;
    return pool[Math.floor(Math.random() * pool.length)];
  };
  let tick = $state(0);
  const obf = $derived(doc.some((x) => x.st.k));
  let timer: ReturnType<typeof setInterval> | undefined;
  $effect(() => {
    clearInterval(timer);
    const still = typeof matchMedia === 'function' && matchMedia('(prefers-reduced-motion: reduce)').matches;
    if (obf && !still) timer = setInterval(() => tick++, 80);
  });
  onDestroy(() => clearInterval(timer));
  const show = (chars: Ch[], _t: number) => chars.map((x) => (x.st.k ? scramble(x.ch) : x.ch)).join('');
</script>

<div class="motd" aria-label="Preview">
  {#if icon}
    <img class="motd-icon" src={icon} alt="" width="64" height="64" />
  {:else}
    <span class="motd-icon motd-default" aria-hidden="true"></span>
  {/if}
  <div class="motd-body">
    <div class="motd-top">
      <strong class="motd-name">{name}</strong>
      {#if players || offline}
        {#if players && !offline}
          <span class="motd-count">{players.online}<span class="dim">/</span>{players.max}</span>
        {/if}
        <svg class="ping" width="20" height="16" viewBox="0 0 10 8" shape-rendering="crispEdges" aria-label={offline ? 'No connection' : 'Good connection'} role="img">
          {#if offline}
            <path class="x" d="M1 1h2v1h1v1h2V2h1V1h2v2H8v1H7v1h1v1h1v2H7V7H6V6H4v1H3v1H1V6h1V5h1V4H2V3H1z" />
          {:else}
            {#each [0, 1, 2, 3, 4] as i}<rect class="bar" x={i * 2} y={6 - i * 1.5} width="1" height={2 + i * 1.5} />{/each}
          {/if}
        </svg>
      {/if}
    </div>
    {#if offline}
      <div class="motd-line"><span style:color="#AA0000">Can't connect to server</span></div>
    {:else}
      {#each rows as runs}
        <div class="motd-line">
          {#each runs as r}
            <span style:color={colorOf(r.chars[0].st)} class:b={r.chars[0].st.b} class:i={r.chars[0].st.i} class:u={r.chars[0].st.u} class:s={r.chars[0].st.s}
              >{r.chars[0].st.k ? show(r.chars, tick) : r.chars.map((x) => x.ch).join('')}</span
            >
          {/each}
        </div>
      {/each}
      {#if lay.hidden.size}
        <span class="motd-cut" title="The server list wraps long lines and shows two rows">Cut off in game: {lay.hidden.size} {lay.hidden.size === 1 ? 'character' : 'characters'}</span>
      {/if}
    {/if}
  </div>
</div>

<style>
  .motd {
    position: relative;
    display: flex;
    gap: 6px;
    max-width: 620px;
    padding: 4px 6px 4px 4px;
    background: #000;
    border: 2px solid #808080;
    font-family: 'Monocraft', var(--crt-font-mono);
    font-variant-ligatures: none;
    font-size: 14px;
    line-height: 18px;
    color: #aaa;
  }
  .motd-body {
    flex: 1;
    min-width: 0;
  }
  .motd-icon {
    flex: none;
    width: 64px;
    height: 64px;
    image-rendering: pixelated;
  }
  .motd-default {
    background: var(--crt-palette-moss);
    border: 2px solid #333;
    box-sizing: border-box;
  }
  .motd-top {
    display: flex;
    align-items: center;
    gap: 8px;
    min-height: 20px;
  }
  .motd-name {
    flex: 1;
    min-width: 0;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
    color: #fff;
    font-weight: 400;
  }
  .motd-count {
    flex: none;
    color: #aaa;
  }
  .dim {
    color: #555;
  }
  .ping {
    flex: none;
  }
  .bar {
    fill: #00ff21;
  }
  .x {
    fill: #aa0000;
  }
  .motd-line {
    white-space: pre;
    overflow: hidden;
  }
  .motd-cut {
    position: absolute;
    right: -2px;
    bottom: -2px;
    padding: 0 6px;
    font-family: var(--crt-font-ui);
    font-size: 12px;
    line-height: 18px;
    color: #fff;
    background: #aa0000;
  }
  .b {
    font-weight: 700;
  }
  .i {
    font-style: italic;
  }
  .u {
    text-decoration: underline;
  }
  .s {
    text-decoration: line-through;
  }
  .u.s {
    text-decoration: underline line-through;
  }
</style>
