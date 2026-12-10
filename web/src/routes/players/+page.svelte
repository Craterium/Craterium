<script lang="ts">
  import PlayerSearch from '#lib/components/PlayerSearch.svelte';
  import Icon from '#lib/components/Icon.svelte';
</script>

<div class="page-head">
  <div>
    <h1>Players</h1>
    <p class="muted">One page per player: the servers they played on, sessions, bans, whitelist and operators.</p>
  </div>
</div>

<section class="card">
  <PlayerSearch />
  <p class="small muted">
    <Icon name="info" size={12} /> Only servers you can see are searched. Names in the Players and Chat tabs link here too.
  </p>
</section>
