<script lang="ts">
  // server-icon.png in the server folder: the 64×64 picture in the server list.
  // Pictures are cropped and scaled in the browser and uploaded through the
  // files API, which works the same for local and remote nodes.
  import { message } from '#lib/api.ts';
  import { files } from '#lib/files.ts';
  import Icon from '../Icon.svelte';
  import Modal from '../Modal.svelte';

  const PATH = 'server-icon.png';
  const VIEW = 256; // crop view in CSS pixels; the icon is a quarter of it

  let {
    serverID,
    canWrite = false,
    icon = $bindable(''),
  }: { serverID: string; canWrite?: boolean; icon?: string } = $props();

  const api = $derived(files(serverID));

  let open = $state(false);
  let error = $state('');
  let busy = $state(false);
  let picked = $state<HTMLImageElement | null>(null);
  let pickedName = $state('');
  let zoom = $state(1);
  let cx = $state(0);
  let cy = $state(0);
  let sharp = $state(false);
  let view = $state<HTMLCanvasElement>();
  let out = $state<HTMLCanvasElement>();
  let input = $state<HTMLInputElement>();
  let drag: { x: number; y: number; cx: number; cy: number } | null = null;

  // the img-src policy allows data: URLs only, so files are read as data URLs
  const readDataURL = (b: Blob) =>
    new Promise<string>((resolve, reject) => {
      const r = new FileReader();
      r.onload = () => resolve(String(r.result));
      r.onerror = () => reject(r.error);
      r.readAsDataURL(b);
    });

  async function load() {
    icon = '';
    try {
      const list = await api.list('.');
      if (!list.entries.some((e) => e.name === PATH && e.type === 'file')) return;
      const res = await fetch(api.downloadURL([PATH]), { headers: { Accept: 'application/octet-stream' } });
      if (!res.ok) return;
      const blob = await res.blob();
      icon = await readDataURL(new Blob([blob], { type: 'image/png' }));
    } catch {
      // no icon is fine; the preview shows the default one
    }
  }
  $effect(() => {
    serverID;
    load();
  });

  function choose() {
    error = '';
    input?.click();
  }

  async function picked_(e: Event) {
    const file = (e.currentTarget as HTMLInputElement).files?.[0];
    (e.currentTarget as HTMLInputElement).value = '';
    if (!file) return;
    if (!file.type.startsWith('image/')) {
      error = 'Pick a picture (PNG, JPEG, GIF or WebP).';
      return;
    }
    try {
      const img = new Image();
      img.src = await readDataURL(file);
      await img.decode();
      picked = img;
      pickedName = file.name;
      zoom = 1;
      cx = img.naturalWidth / 2;
      cy = img.naturalHeight / 2;
      // small pictures are most likely pixel art: keep their pixels sharp
      sharp = Math.min(img.naturalWidth, img.naturalHeight) <= 128;
      open = true;
    } catch {
      error = 'This picture cannot be read.';
    }
  }

  // the square cut out of the picture, in picture pixels
  function region() {
    const img = picked!;
    const side = Math.min(img.naturalWidth, img.naturalHeight) / zoom;
    const x = Math.min(Math.max(cx - side / 2, 0), img.naturalWidth - side);
    const y = Math.min(Math.max(cy - side / 2, 0), img.naturalHeight - side);
    return { x, y, side };
  }

  function draw(c: HTMLCanvasElement | undefined, size: number) {
    if (!c || !picked) return;
    const ctx = c.getContext('2d')!;
    const r = region();
    ctx.clearRect(0, 0, size, size);
    ctx.imageSmoothingEnabled = !sharp;
    ctx.imageSmoothingQuality = 'high';
    ctx.drawImage(picked, r.x, r.y, r.side, r.side, 0, 0, size, size);
  }

  $effect(() => {
    // redraw on every change of these
    zoom;
    cx;
    cy;
    sharp;
    draw(out, 64);
    // the big view shows the icon's own pixels, as the game will
    if (view && out) {
      const ctx = view.getContext('2d')!;
      ctx.imageSmoothingEnabled = false;
      ctx.clearRect(0, 0, VIEW, VIEW);
      ctx.drawImage(out, 0, 0, VIEW, VIEW);
    }
  });

  function down(e: PointerEvent) {
    if (!picked) return;
    (e.currentTarget as HTMLElement).setPointerCapture(e.pointerId);
    const r = region();
    drag = { x: e.clientX, y: e.clientY, cx: r.x + r.side / 2, cy: r.y + r.side / 2 };
  }
  function move(e: PointerEvent) {
    if (!drag || !picked) return;
    const scale = region().side / VIEW;
    cx = drag.cx - (e.clientX - drag.x) * scale;
    cy = drag.cy - (e.clientY - drag.y) * scale;
  }
  function up() {
    if (!drag) return;
    // keep the center inside the picture so the next drag starts from what is shown
    const r = region();
    cx = r.x + r.side / 2;
    cy = r.y + r.side / 2;
    drag = null;
  }
  function key(e: KeyboardEvent) {
    const step = region().side / 16;
    const d = { ArrowLeft: [-step, 0], ArrowRight: [step, 0], ArrowUp: [0, -step], ArrowDown: [0, step] }[e.key];
    if (!d) return;
    e.preventDefault();
    cx += d[0];
    cy += d[1];
    up();
  }
  function wheel(e: WheelEvent) {
    e.preventDefault();
    zoom = Math.min(8, Math.max(1, zoom * (e.deltaY < 0 ? 1.1 : 1 / 1.1)));
  }

  async function save() {
    if (!out) return;
    busy = true;
    error = '';
    try {
      const blob = await new Promise<Blob | null>((resolve) => out!.toBlob(resolve, 'image/png'));
      if (!blob) throw new Error('The picture could not be converted to PNG.');
      await api.upload(PATH, blob);
      icon = out.toDataURL('image/png');
      open = false;
    } catch (e) {
      error = message(e);
    } finally {
      busy = false;
    }
  }

  async function remove() {
    if (!confirm('Remove the server icon?')) return;
    error = '';
    try {
      await api.remove([PATH]);
      icon = '';
    } catch (e) {
      error = message(e);
    }
  }
</script>

<div class="srvicon">
  <span class="frame">
    {#if icon}<img src={icon} alt="Current server icon" width="64" height="64" />{:else}<Icon name="image" size={36} />{/if}
  </span>
  <div class="txt">
    <strong class="small">Server icon</strong>
    <span class="hint">{icon ? 'server-icon.png, 64×64.' : 'None yet. Any picture works; it is cropped to a square.'} Shown after a restart.</span>
    {#if canWrite}
      <div class="row btns">
        <button type="button" class="btn btn--secondary btn--sm" onclick={choose}><Icon name="upload" /> {icon ? 'Change' : 'Upload'}</button>
        {#if icon}<button type="button" class="btn btn--ghost btn--sm" onclick={remove}><Icon name="trash" /> Remove</button>{/if}
      </div>
    {/if}
    {#if error && !open}<span class="err small" role="alert">{error}</span>{/if}
  </div>
  <input bind:this={input} class="visually-hidden" type="file" accept="image/png,image/jpeg,image/gif,image/webp" onchange={picked_} tabindex="-1" aria-hidden="true" />
</div>

<Modal bind:open title="Server icon" icon="image" onclose={() => (picked = null)}>
  <p class="small muted">Drag to move, scroll or use the slider to zoom. The big square shows the 64×64 pixels the game will show.</p>
  <div class="crop">
    <canvas
      bind:this={view}
      width={VIEW}
      height={VIEW}
      tabindex="0"
      aria-label="Crop of {pickedName}; arrow keys move it"
      onpointerdown={down}
      onpointermove={move}
      onpointerup={up}
      onpointercancel={up}
      onkeydown={key}
      onwheel={wheel}
    ></canvas>
    <div class="side">
      <span class="label">Actual size</span>
      <canvas bind:this={out} width="64" height="64" class="actual"></canvas>
      <label class="field">
        <span>Zoom</span>
        <input type="range" min="1" max="8" step="0.05" bind:value={zoom} style:--p="{((zoom - 1) / 7) * 100}%" />
      </label>
      <label class="toggle small">
        <input type="checkbox" role="switch" bind:checked={sharp} />
        Sharp pixels
      </label>
      <span class="hint">On for pixel art, off for photos and logos.</span>
    </div>
  </div>
  {#if error}<p class="error" role="alert"><Icon name="alert" size={24} /> {error}</p>{/if}
  {#snippet actions()}
    <button type="button" class="btn btn--ghost" onclick={() => (open = false)}>Cancel</button>
    <button type="button" class="btn btn--primary" disabled={busy} onclick={save}><Icon name="save" /> {busy ? 'Uploading…' : 'Save icon'}</button>
  {/snippet}
</Modal>

<style>
  .srvicon {
    display: flex;
    gap: var(--crt-space-3);
    align-items: center;
  }
  .frame {
    flex: none;
    display: grid;
    place-items: center;
    width: 68px;
    height: 68px;
    color: var(--crt-text-3);
    background: var(--crt-surface-2);
    border: 2px solid var(--crt-border-strong);
    box-shadow: var(--crt-shadow-pop);
  }
  .frame img {
    image-rendering: pixelated;
  }
  .txt {
    display: grid;
    gap: 4px;
    min-width: 0;
  }
  .btns {
    gap: var(--crt-space-2);
    margin-top: 4px;
  }
  .err {
    color: var(--crt-status-error);
  }
  .crop {
    display: flex;
    flex-wrap: wrap;
    gap: var(--crt-space-4);
    align-items: flex-start;
  }
  .crop > canvas {
    width: 256px;
    height: 256px;
    max-width: 100%;
    image-rendering: pixelated;
    border: 2px solid var(--crt-border-strong);
    box-shadow: var(--crt-shadow-pop);
    cursor: grab;
    touch-action: none;
    background: var(--crt-surface-3);
  }
  .crop > canvas:active {
    cursor: grabbing;
  }
  .crop > canvas:focus-visible {
    outline: 2px solid var(--crt-focus);
    outline-offset: 2px;
  }
  .side {
    flex: 1 1 160px;
    display: grid;
    gap: var(--crt-space-3);
    align-content: start;
  }
  .actual {
    width: 64px;
    height: 64px;
    border: 2px solid var(--crt-border-strong);
    background: #000;
  }
  input[type='range'] {
    width: 100%;
    height: 12px;
    margin: 0;
    appearance: none;
    background: linear-gradient(to right, var(--crt-accent) var(--p), var(--crt-surface-3) var(--p));
    border: 2px solid var(--crt-border-strong);
    border-radius: 0;
  }
  input[type='range']::-webkit-slider-thumb {
    appearance: none;
    width: 14px;
    height: 24px;
    background: var(--crt-text);
    border: 2px solid var(--crt-bg);
    border-radius: 0;
  }
  input[type='range']::-moz-range-thumb {
    width: 12px;
    height: 22px;
    background: var(--crt-text);
    border: 2px solid var(--crt-bg);
    border-radius: 0;
  }
</style>
