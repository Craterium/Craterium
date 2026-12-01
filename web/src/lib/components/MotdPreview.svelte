<script lang="ts">
  import { ampToSection, parseCodes } from '#lib/mctext.ts';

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
      {#each ampToSection(text).split('\n').slice(0, 2) as line}
        <div class="motd-line">
          {#each parseCodes(line) as seg}
            <span style:color={seg.color} class:b={seg.bold} class:i={seg.italic} class:u={seg.underline} class:s={seg.strike}
              >{seg.obfuscated ? seg.text.replace(/\S/g, '▒') : seg.text}</span
            >
          {/each}
        </div>
      {/each}
    {/if}
  </div>
</div>

<style>
  .motd {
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
