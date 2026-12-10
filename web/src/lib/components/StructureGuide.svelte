<script lang="ts">
  // How to make a limbo structure, opened from the upload field (SleepSettings).
  import Modal from './Modal.svelte';
  import Icon from './Icon.svelte';

  let { open = $bindable(false) }: { open?: boolean } = $props();
  let how = $state<'block' | 'worldedit'>('block');
</script>

<Modal bind:open title="Make a waiting room" icon="help" wide>
  <p>
    Players who join while the server sleeps or starts wait in this build. Anything up to <strong>48 × 48 × 48 blocks</strong> works; a closed room of
    15 × 8 × 15 or so feels best.
  </p>

  <h3>1. Build it</h3>
  <ul>
    <li>Build in any world: a creative singleplayer world is easiest, or a test server.</li>
    <li>
      Give it a solid floor and close it in. Players spawn in the column nearest the middle, on the lowest block with two free blocks above; in the void
      around it they would fall.
    </li>
    <li>Light it with blocks that glow (lanterns, glowstone, sea lanterns). Only blocks are kept: sign texts, chest contents, item frames and mobs are left out.</li>
  </ul>

  <h3>2. Save it</h3>
  <div class="seg" role="group" aria-label="How to save">
    <button type="button" class:on={how === 'block'} onclick={() => (how = 'block')}>Structure block</button>
    <button type="button" class:on={how === 'worldedit'} onclick={() => (how = 'worldedit')}>WorldEdit</button>
  </div>
  {#if how === 'block'}
    <ol>
      <li>Get one with <code>/give @s minecraft:structure_block</code> (needs cheats or operator) and place it at a corner of the build.</li>
      <li>Right-click it, switch the mode to <strong>Save</strong> and give it a name, for example <code>limbo</code>.</li>
      <li>
        Set <em>relative position</em> and <em>structure size</em> so the outline covers the build (each side at most 48). Or put a structure block in
        <strong>Corner</strong> mode with the same name at the opposite corner, then press <strong>Detect</strong> on the first one.
      </li>
      <li>Press <strong>Save</strong>. Minecraft says “Structure saved as minecraft:limbo”.</li>
    </ol>
    <p class="small">
      <Icon name="folder" /> The file is in the world folder, at <code>generated/minecraft/structure/limbo.nbt</code> (<code>structures</code> before
      1.21). Singleplayer: <code>.minecraft/saves/&lt;world&gt;/…</code>. On a server: open its Files tab, go to <code>world/generated/…</code> and download it.
    </p>
  {:else}
    <ol>
      <li><code>//wand</code>, then left-click one corner and right-click the opposite corner.</li>
      <li>Stand where you like and run <code>//copy</code>, then <code>//schem save limbo</code>.</li>
    </ol>
    <p class="small">
      <Icon name="folder" /> The file is <code>plugins/WorldEdit/schematics/limbo.schem</code> (FastAsyncWorldEdit: <code>plugins/FastAsyncWorldEdit/schematics</code>;
      singleplayer mods: <code>config/worldedit/schematics</code>). On a Craterium server, download it from the Files tab.
    </p>
  {/if}

  <h3>3. Upload it</h3>
  <p>
    Choose the <code>.nbt</code> or <code>.schem</code> file in the Structure field (at most 2 MB). The panel shows its size and block count; the next player
    who joins while the server is down sees it.
  </p>
  <p class="small muted">
    Blocks a player's game version does not know show as stone. Mods' blocks are not supported. Players are in adventure mode and cannot change anything.
  </p>

  {#snippet actions()}
    <button class="btn btn--primary" onclick={() => (open = false)}>Got it</button>
  {/snippet}
</Modal>

<style>
  h3 {
    margin: var(--crt-space-4) 0 var(--crt-space-2);
  }
  ul,
  ol {
    margin: 0;
    padding-left: 1.4em;
    display: grid;
    gap: 6px;
  }
  .seg {
    margin-bottom: var(--crt-space-3);
  }
  code {
    overflow-wrap: anywhere;
  }
</style>
