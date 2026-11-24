<script lang="ts">
  import { ampToSection, parseCodes } from '#lib/mctext.ts';

  // text may use & or § codes; only the first two lines show, as in the server list
  let { text, name = 'Minecraft Server' }: { text: string; name?: string } = $props();
</script>

<div class="motd" aria-label="Preview">
  <span class="motd-icon" aria-hidden="true"></span>
  <div class="motd-body">
    <strong class="motd-name">{name}</strong>
    {#each ampToSection(text).split('\n').slice(0, 2) as line}
      <div class="motd-line">
        {#each parseCodes(line) as seg}
          <span style:color={seg.color} class:b={seg.bold} class:i={seg.italic} class:u={seg.underline} class:s={seg.strike}
            >{seg.obfuscated ? seg.text.replace(/\S/g, '▒') : seg.text}</span
          >
        {/each}
      </div>
    {/each}
  </div>
</div>

<style>
  .motd {
    display: flex;
    gap: 10px;
    max-width: 520px;
    padding: 8px;
    background: #000;
    border: 2px solid var(--crt-border-strong);
    font-family: 'Monocraft', var(--crt-font-mono);
    font-variant-ligatures: none;
    font-size: 13px;
    line-height: 18px;
  }
  .motd-body {
    min-width: 0;
  }
  .motd-icon {
    flex: none;
    width: 40px;
    height: 40px;
    background: var(--crt-palette-moss);
    border: 2px solid #333;
  }
  .motd-name {
    color: #fff;
    font-weight: 400;
  }
  .motd-line {
    white-space: pre;
    overflow: hidden;
    color: #aaa;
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
