<script lang="ts">
  // A small rich text editor for the MOTD. The text is a list of styled
  // characters (#lib/motd.ts); the contenteditable only shows it. Every edit is
  // caught in beforeinput, applied to the model and painted again, so the DOM
  // never holds anything the model does not. IME composition (phone keyboards)
  // is the exception: the browser edits the DOM and the model is read back.
  // value stays an & code string, as the config form expects.
  import { onDestroy, onMount, untrack } from 'svelte';
  import {
    colorOf,
    colors,
    formats,
    keepLines,
    layout,
    LIST_WIDTH,
    parse,
    plain,
    sameStyle,
    serialize,
    symbolGroups,
    type Ch,
    type Format,
    type Style,
  } from '#lib/motd.ts';
  import Icon from '../Icon.svelte';

  let {
    id,
    value = $bindable(),
    disabled = false,
    describedby,
  }: { id: string; value: unknown; disabled?: boolean; describedby?: string } = $props();

  let root = $state<HTMLDivElement>();
  let doc = $state.raw<Ch[]>([]);
  // selection as model indexes, a <= b
  let sel = $state({ a: 0, b: 0 });
  // the style for the next typed text after a toolbar click with nothing selected
  let pending = $state<Style | null>(null);
  let codeView = $state(false);
  let raw = $state('');
  let hint = $state('');
  let symbolsOpen = $state(false);
  let symQuery = $state('');
  let lastEmitted: string | undefined;
  let undoStack: { doc: Ch[]; a: number; b: number }[] = [];
  let redoStack: { doc: Ch[]; a: number; b: number }[] = [];
  let lastTyping = 0;
  let hintTimer: ReturnType<typeof setTimeout> | undefined;

  const lay = $derived(layout(doc));
  const lines = $derived(doc.filter((x) => x.ch === '\n').length + 1);
  const empty = $derived(doc.length === 0);

  // ---- value in and out ----

  $effect(() => {
    const v = typeof value === 'string' ? value : '';
    untrack(() => {
      if (v === lastEmitted) return;
      lastEmitted = v;
      doc = parse(keepLines(v));
      sel = { a: Math.min(sel.a, doc.length), b: Math.min(sel.b, doc.length) };
      raw = v;
      undoStack = [];
      redoStack = [];
      paint(false);
    });
  });

  // paint once the editable element exists (also after leaving the code view)
  $effect(() => {
    if (root) untrack(() => paint(false));
  });

  function emit() {
    const s = serialize(doc);
    lastEmitted = s;
    value = s;
  }

  function say(text: string) {
    hint = text;
    clearTimeout(hintTimer);
    hintTimer = setTimeout(() => (hint = ''), 4000);
  }

  // ---- painting ----

  const styleKey = (st: Style) => (st.c || '-') + formats.filter((f) => st[f.key]).map((f) => f.code).join('');
  function keyStyle(k: string): Style {
    const st: Style = { ...plain, c: k[0] === '-' ? '' : k[0] };
    for (const f of formats) if (k.slice(1).includes(f.code)) st[f.key] = true;
    return st;
  }

  function paint(keepCaret = true) {
    if (!root) return;
    const hidden = layout(doc).hidden;
    const out: HTMLDivElement[] = [];
    let line = document.createElement('div');
    let span: HTMLSpanElement | null = null;
    let key = '';
    const finish = () => {
      if (!line.childNodes.length) line.append(document.createElement('br'));
      out.push(line);
    };
    doc.forEach((x, i) => {
      if (x.ch === '\n') {
        finish();
        line = document.createElement('div');
        span = null;
        return;
      }
      const k = styleKey(x.st) + (hidden.has(i) ? '!' : '');
      if (!span || k !== key) {
        span = document.createElement('span');
        span.dataset.st = styleKey(x.st);
        span.style.color = colorOf(x.st);
        for (const f of formats) if (x.st[f.key]) span.classList.add('f' + f.code);
        if (hidden.has(i)) {
          span.classList.add('cut');
          span.title = 'Not shown in the server list';
        }
        span.append(document.createTextNode(''));
        line.append(span);
        key = k;
      }
      (span.firstChild as Text).appendData(x.ch);
    });
    finish();
    for (const l of out) l.className = 'ln';
    root.replaceChildren(...out);
    if (keepCaret && document.activeElement === root) place(sel.a, sel.b);
  }

  // ---- model index <-> DOM position ----

  // utf16 offset in the flat text (lines joined with \n) of each model index
  function flatOf(i: number) {
    let n = 0;
    for (let j = 0; j < i && j < doc.length; j++) n += doc[j].ch.length;
    return n;
  }
  function indexOfFlat(flat: number) {
    let n = 0;
    for (let j = 0; j < doc.length; j++) {
      if (n >= flat) return j;
      n += doc[j].ch.length;
    }
    return doc.length;
  }
  function lineStarts() {
    const out = [0];
    let n = 0;
    for (const x of doc) {
      n += x.ch.length;
      if (x.ch === '\n') out.push(n);
    }
    return out;
  }

  function toIndex(node: Node, offset: number): number {
    if (!root) return 0;
    const starts = lineStarts();
    if (node === root) return offset >= starts.length ? doc.length : indexOfFlat(starts[offset]);
    let lineEl: Node | null = node;
    while (lineEl && lineEl.parentNode !== root) lineEl = lineEl.parentNode;
    if (!lineEl) return sel.a;
    const li = Array.prototype.indexOf.call(root.childNodes, lineEl);
    const r = document.createRange();
    r.setStart(lineEl, 0);
    r.setEnd(node, offset);
    return indexOfFlat((starts[li] ?? 0) + r.toString().length);
  }

  function toDom(i: number): [Node, number] {
    const flat = flatOf(i);
    const starts = lineStarts();
    let li = 0;
    while (li + 1 < starts.length && starts[li + 1] <= flat) li++;
    const lineEl = root!.childNodes[li];
    if (!lineEl) return [root!, root!.childNodes.length];
    let left = flat - starts[li];
    const walk = document.createTreeWalker(lineEl, NodeFilter.SHOW_TEXT);
    let t: Text | null = null;
    while ((t = walk.nextNode() as Text | null)) {
      if (left <= t.length) return [t, left];
      left -= t.length;
    }
    return [lineEl, 0];
  }

  function place(a: number, b = a) {
    if (!root) return;
    sel = { a, b };
    const s = getSelection();
    const [an, ao] = toDom(a);
    const [bn, bo] = toDom(b);
    s?.setBaseAndExtent(an, ao, bn, bo);
  }

  function readSelection() {
    const s = getSelection();
    if (!root || !s || !s.rangeCount || !root.contains(s.anchorNode)) return null;
    const a = toIndex(s.anchorNode!, s.anchorOffset);
    const b = toIndex(s.focusNode!, s.focusOffset);
    return { a: Math.min(a, b), b: Math.max(a, b) };
  }

  // selectionchange arrives a little later than key and click events: read the
  // selection directly before acting on it
  function syncSel() {
    if (document.activeElement !== root) return;
    const r = readSelection();
    if (!r) return;
    if (r.a !== sel.a || r.b !== sel.b) pending = null;
    sel = r;
  }

  function onSelectionChange() {
    if (codeView) return;
    const r = readSelection();
    if (!r) return;
    if (r.a !== sel.a || r.b !== sel.b) pending = null;
    sel = r;
  }
  onMount(() => document.addEventListener('selectionchange', onSelectionChange));
  onDestroy(() => {
    document.removeEventListener('selectionchange', onSelectionChange);
    clearTimeout(hintTimer);
  });

  // ---- styles at the caret ----

  function styleAt(a: number, b: number): Style {
    a = Math.min(a, doc.length);
    b = Math.min(b, doc.length);
    if (a < b) return doc.slice(a, b).find((x) => x.ch !== '\n')?.st ?? plain;
    for (let j = a - 1; j >= 0; j--) if (doc[j].ch !== '\n') return doc[j].st;
    return doc.find((x) => x.ch !== '\n')?.st ?? plain;
  }

  // what the toolbar shows as pressed
  const active = $derived.by(() => {
    if (pending) return { st: pending, color: pending.c, all: pending };
    const a = Math.min(sel.a, doc.length);
    const b = Math.min(sel.b, doc.length);
    if (a === b) {
      const st = styleAt(a, b);
      return { st, color: st.c, all: st };
    }
    const chars = doc.slice(a, b).filter((x) => x.ch !== '\n');
    const all = { ...plain };
    for (const f of formats) all[f.key] = chars.length > 0 && chars.every((x) => x.st[f.key]);
    const c = chars.length && chars.every((x) => x.st.c === chars[0].st.c) ? chars[0].st.c : null;
    return { st: chars[0]?.st ?? plain, color: c, all };
  });

  // ---- edits ----

  function snapshot(kind: 'type' | 'other', boundary = false) {
    const now = Date.now();
    if (kind === 'type' && !boundary && now - lastTyping < 1000 && undoStack.length) {
      lastTyping = now;
      return;
    }
    lastTyping = kind === 'type' ? now : 0;
    undoStack.push({ doc, a: sel.a, b: sel.b });
    if (undoStack.length > 100) undoStack.shift();
    redoStack = [];
  }

  function commit(next: Ch[], a: number, b = a) {
    doc = next;
    sel = { a, b };
    paint(false);
    root?.focus();
    place(a, b);
    emit();
  }

  const clean = (text: string) => text.replace(/\r\n?/g, '\n').replace(/[§\u0000-\u0009\u000b-\u001f\u007f]/g, '');

  // insert puts text at the selection. Pasted text may carry & or § codes.
  function insert(text: string, codes = false, kind: 'type' | 'other' = 'type') {
    const { a, b } = sel;
    const st = pending ?? styleAt(a, b);
    let chars: Ch[] = codes && /[&§][0-9a-fk-or]/i.test(text) ? parse(text) : Array.from(clean(text)).map((ch) => ({ ch, st }));
    chars = chars.filter((x) => x.ch !== '§');
    const outside = doc.slice(0, a).concat(doc.slice(b)).filter((x) => x.ch === '\n').length;
    const room = Math.max(0, 1 - outside);
    let nl = 0;
    const kept: Ch[] = [];
    for (const x of chars) {
      if (x.ch === '\n' && ++nl > room) break;
      kept.push(x);
    }
    if (kept.length < chars.length) say(room ? 'Only the first two lines were kept: the server list shows two.' : 'The server list shows two lines; the rest was left out.');
    if (!kept.length) return;
    // a new undo step starts at each word and at each style change
    snapshot(kind, !!pending || /\s/.test(text));
    commit([...doc.slice(0, a), ...kept, ...doc.slice(b)], a + kept.length);
    pending = null;
  }

  function remove(a: number, b: number) {
    if (a >= b) return;
    snapshot('other');
    commit([...doc.slice(0, a), ...doc.slice(b)], a);
  }

  function newline() {
    const { a, b } = sel;
    const outside = doc.slice(0, a).concat(doc.slice(b)).filter((x) => x.ch === '\n').length;
    if (outside >= 1) {
      say('The server list shows two lines, so there is no third one.');
      return;
    }
    insert('\n', false, 'other');
  }

  const isWord = (ch: string) => /[\p{L}\p{N}_]/u.test(ch);
  function wordBack(i: number) {
    let j = i;
    while (j > 0 && !isWord(doc[j - 1].ch) && doc[j - 1].ch !== '\n') j--;
    while (j > 0 && isWord(doc[j - 1].ch)) j--;
    return j === i && j > 0 ? j - 1 : j;
  }
  function wordFwd(i: number) {
    let j = i;
    while (j < doc.length && !isWord(doc[j].ch) && doc[j].ch !== '\n') j++;
    while (j < doc.length && isWord(doc[j].ch)) j++;
    return j === i && j < doc.length ? j + 1 : j;
  }
  function lineStartOf(i: number) {
    let j = i;
    while (j > 0 && doc[j - 1].ch !== '\n') j--;
    return j;
  }
  function lineEndOf(i: number) {
    let j = i;
    while (j < doc.length && doc[j].ch !== '\n') j++;
    return j;
  }

  function onBeforeInput(e: InputEvent) {
    if (disabled) return;
    // phone keyboards compose words; the DOM is read back when they finish
    if (e.isComposing || e.inputType === 'insertCompositionText') return;
    e.preventDefault();
    const r = readSelection();
    if (r) sel = r;
    const { a, b } = sel;
    switch (e.inputType) {
      case 'insertText':
      case 'insertReplacementText':
        insert(e.data ?? e.dataTransfer?.getData('text/plain') ?? '');
        break;
      case 'insertParagraph':
      case 'insertLineBreak':
        newline();
        break;
      case 'insertFromPaste':
      case 'insertFromDrop':
      case 'insertFromYank':
        insert(e.dataTransfer?.getData('text/plain') ?? '', true, 'other');
        break;
      case 'deleteContentBackward':
        remove(a < b ? a : Math.max(0, a - 1), b);
        break;
      case 'deleteContentForward':
        remove(a, a < b ? b : Math.min(doc.length, a + 1));
        break;
      case 'deleteWordBackward':
        remove(a < b ? a : wordBack(a), b);
        break;
      case 'deleteWordForward':
        remove(a, a < b ? b : wordFwd(a));
        break;
      case 'deleteSoftLineBackward':
      case 'deleteHardLineBackward':
        remove(a < b ? a : lineStartOf(a), b);
        break;
      case 'deleteSoftLineForward':
      case 'deleteHardLineForward':
        remove(a, a < b ? b : lineEndOf(a));
        break;
      case 'deleteByCut':
      case 'deleteByDrag':
      case 'deleteContent':
        remove(a, b);
        break;
      case 'historyUndo':
        undo();
        break;
      case 'historyRedo':
        redo();
        break;
      case 'formatBold':
        toggle('b');
        break;
      case 'formatItalic':
        toggle('i');
        break;
      case 'formatUnderline':
        toggle('u');
        break;
      case 'formatStrikeThrough':
        toggle('s');
        break;
    }
  }

  // composition and anything else the browser changed: read the DOM back
  function readBack() {
    if (!root) return;
    const s = getSelection();
    const st0 = pending ?? styleAt(sel.a, sel.a);
    const next: Ch[] = [];
    let caret = -1;
    const lineEls = Array.from(root.childNodes);
    lineEls.forEach((lineEl, li) => {
      if (li > 0) next.push({ ch: '\n', st: next.at(-1)?.st ?? plain });
      const walk = document.createTreeWalker(lineEl, NodeFilter.SHOW_TEXT);
      const texts: Text[] = lineEl.nodeType === Node.TEXT_NODE ? [lineEl as Text] : [];
      let t: Text | null;
      while ((t = walk.nextNode() as Text | null)) texts.push(t);
      if (s?.focusNode === lineEl || (s?.focusNode && lineEl.contains(s.focusNode) && s.focusNode.nodeType !== Node.TEXT_NODE)) caret = next.length;
      for (const tn of texts) {
        const holder = tn.parentElement?.closest('span[data-st]') as HTMLElement | null;
        const st = holder ? keyStyle(holder.dataset.st!) : st0;
        let off = 0;
        for (const ch of Array.from(tn.data)) {
          if (s?.focusNode === tn && s.focusOffset === off) caret = next.length;
          if (ch !== '§' && ch !== '\n') next.push({ ch, st });
          off += ch.length;
        }
        if (s?.focusNode === tn && s.focusOffset >= tn.length) caret = next.length;
      }
    });
    // two lines at most
    let nl = 0;
    const kept = next.filter((x) => x.ch !== '\n' || ++nl <= 1);
    if (caret < 0 || caret > kept.length) caret = kept.length;
    snapshot('type');
    commit(kept, caret);
  }

  function onInput(e: Event) {
    if ((e as InputEvent).isComposing) return;
    readBack();
  }

  // ---- formatting ----

  function focusBack() {
    root?.focus();
    place(sel.a, sel.b);
  }

  function restyle(fn: (st: Style) => Style) {
    const { a, b } = sel;
    snapshot('other');
    commit(
      doc.map((x, i) => (i >= a && i < b && x.ch !== '\n' ? { ch: x.ch, st: fn(x.st) } : x)),
      a,
      b,
    );
  }

  function toggle(f: Format) {
    if (disabled) return;
    syncSel();
    const { a, b } = sel;
    if (a === b) {
      const base = pending ?? styleAt(a, b);
      focusBack();
      pending = { ...base, [f]: !base[f] };
      return;
    }
    const on = !active.all[f];
    restyle((st) => ({ ...st, [f]: on }));
  }

  function setColor(c: string) {
    if (disabled) return;
    syncSel();
    const { a, b } = sel;
    if (a === b) {
      const base = pending ?? styleAt(a, b);
      focusBack();
      pending = { ...base, c };
      return;
    }
    restyle((st) => ({ ...st, c }));
  }

  function resetStyle() {
    if (disabled) return;
    syncSel();
    if (sel.a === sel.b) {
      focusBack();
      pending = { ...plain };
      return;
    }
    restyle(() => ({ ...plain }));
  }

  function undo() {
    const s = undoStack.pop();
    if (!s) return;
    redoStack.push({ doc, a: sel.a, b: sel.b });
    lastTyping = 0;
    commit(s.doc, s.a, s.b);
  }
  function redo() {
    const s = redoStack.pop();
    if (!s) return;
    undoStack.push({ doc, a: sel.a, b: sel.b });
    commit(s.doc, s.a, s.b);
  }

  function onKeydown(e: KeyboardEvent) {
    if (!(e.ctrlKey || e.metaKey) || e.altKey) return;
    const k = e.key.toLowerCase();
    const map: Record<string, Format> = { b: 'b', i: 'i', u: 'u' };
    if (map[k]) {
      e.preventDefault();
      toggle(map[k]);
    } else if (k === 'z' && !e.shiftKey) {
      e.preventDefault();
      undo();
    } else if ((k === 'z' && e.shiftKey) || k === 'y') {
      e.preventDefault();
      redo();
    }
  }

  // toolbar buttons must not take the selection away from the text
  const keep = (e: MouseEvent) => e.preventDefault();

  // ---- symbols ----

  const symbolHits = $derived.by(() => {
    const q = symQuery.trim().toLowerCase();
    return symbolGroups
      .map((g) => {
        const hits = g.items.filter(([s, n]) => !q || n.includes(q) || s === q);
        // "music" finds the whole group when no symbol name matches
        return { name: g.name, items: hits.length || !g.name.toLowerCase().includes(q) ? hits : g.items };
      })
      .filter((g) => g.items.length);
  });
  function pickSymbol(s: string) {
    syncSel();
    focusBack();
    insert(s, false, 'other');
  }
  let symwrap = $state<HTMLDivElement>();
  // the picker closes on Escape anywhere and on a click outside it
  function windowKey(e: KeyboardEvent) {
    if (symbolsOpen && e.key === 'Escape') {
      symbolsOpen = false;
      focusBack();
    }
  }
  function windowDown(e: PointerEvent) {
    if (symbolsOpen && symwrap && !symwrap.contains(e.target as Node)) symbolsOpen = false;
  }
  function closeSymbols(e: KeyboardEvent) {
    if (e.key === 'Escape') {
      e.stopPropagation();
      symbolsOpen = false;
      focusBack();
    }
  }

  // ---- code view ----

  function toggleCode() {
    if (codeView) {
      codeView = false;
    } else {
      raw = serialize(doc);
      lastEmitted = raw;
      codeView = true;
    }
  }
  function onRawInput(e: Event) {
    const ta = e.currentTarget as HTMLTextAreaElement;
    const kept = keepLines(ta.value);
    if (kept !== ta.value) {
      const pos = Math.min(ta.selectionStart, kept.length);
      ta.value = kept;
      ta.setSelectionRange(pos, pos);
      say('Only the first two lines were kept: the server list shows two.');
    }
    raw = kept;
    doc = parse(kept);
    sel = { a: doc.length, b: doc.length };
    lastEmitted = kept;
    value = kept;
  }
  function onRawKeydown(e: KeyboardEvent) {
    const ta = e.currentTarget as HTMLTextAreaElement;
    if (e.key === 'Enter') {
      const before = ta.value.slice(0, ta.selectionStart) + ta.value.slice(ta.selectionEnd);
      if (before.includes('\n')) {
        e.preventDefault();
        say('The server list shows two lines, so there is no third one.');
      }
    }
  }

  const widthNote = $derived.by(() => {
    const wide = lay.widths.map((w, i) => ({ w, i })).filter((x) => x.w > LIST_WIDTH);
    if (!wide.length) return '';
    const which = wide.map((x) => `line ${x.i + 1} (about ${x.w} px)`).join(' and ');
    return `${which[0].toUpperCase()}${which.slice(1)} ${wide.length > 1 ? 'are' : 'is'} wider than the server list (about ${LIST_WIDTH} px) and wraps.${lay.hidden.size ? ' Marked text is cut off in game.' : ''}`;
  });
</script>

<svelte:window onkeydown={windowKey} onpointerdown={windowDown} />

<div class="me" class:off={disabled}>
  <div class="bar" role="toolbar" aria-label="MOTD formatting" aria-controls={id}>
    <div class="swatches" role="group" aria-label="Color">
      {#each colors as c (c.code)}
        <button
          type="button"
          class="sw"
          style:--sw={c.hex}
          aria-pressed={active.color === c.code}
          aria-label={c.name}
          title="{c.name} (&{c.code})"
          disabled={disabled || codeView}
          onmousedown={keep}
          onclick={() => setColor(c.code)}
        ></button>
      {/each}
    </div>
    <div class="fmt" role="group" aria-label="Format">
      {#each formats as f (f.key)}
        <button
          type="button"
          class="fb f{f.code}"
          aria-pressed={active.all[f.key]}
          aria-label={f.label}
          title="{f.label} (&{f.code}){f.key === 'b' ? ', Ctrl+B' : f.key === 'i' ? ', Ctrl+I' : f.key === 'u' ? ', Ctrl+U' : ''}"
          disabled={disabled || codeView}
          onmousedown={keep}
          onclick={() => toggle(f.key)}>{f.key === 'b' ? 'B' : f.key === 'i' ? 'I' : f.key === 'u' ? 'U' : f.key === 's' ? 'S' : '?'}</button
        >
      {/each}
      <button type="button" class="fb wide" aria-label="Reset formatting" title="Reset color and formats (&r)" disabled={disabled || codeView} onmousedown={keep} onclick={resetStyle}>
        <Icon name="close" size={12} /> Reset
      </button>
      <div class="symwrap" bind:this={symwrap}>
        <button
          type="button"
          class="fb wide"
          aria-expanded={symbolsOpen}
          aria-haspopup="dialog"
          disabled={disabled || codeView}
          onmousedown={keep}
          onclick={() => (symbolsOpen = !symbolsOpen)}
        >
          <Icon name="star" size={12} /> Symbols
        </button>
        {#if symbolsOpen}
          <!-- svelte-ignore a11y_no_noninteractive_element_interactions -->
          <div class="pop" role="dialog" aria-label="Insert a symbol" tabindex="-1" onkeydown={closeSymbols}>
            <input type="search" placeholder="Search symbols, e.g. heart" bind:value={symQuery} aria-label="Search symbols" />
            <div class="groups">
              {#each symbolHits as g (g.name)}
                <div class="grp">
                  <span class="label">{g.name}</span>
                  <div class="grid">
                    {#each g.items as [s, n] (s)}
                      <button type="button" class="sym" title={n} aria-label={n} onmousedown={keep} onclick={() => pickSymbol(s)}>{s}</button>
                    {/each}
                  </div>
                </div>
              {:else}
                <p class="small muted">No symbol matches.</p>
              {/each}
            </div>
          </div>
        {/if}
      </div>
      <span class="spacer"></span>
      <button type="button" class="fb wide" aria-pressed={codeView} title="Show and edit the & codes" disabled={disabled} onclick={toggleCode}>
        <Icon name="code" size={12} /> Codes
      </button>
    </div>
  </div>

  {#if codeView}
    <textarea
      {id}
      class="raw"
      rows="2"
      maxlength="512"
      spellcheck="false"
      autocomplete="off"
      aria-describedby={describedby}
      {disabled}
      value={raw}
      oninput={onRawInput}
      onkeydown={onRawKeydown}
    ></textarea>
  {:else}
    <div
      {id}
      bind:this={root}
      class="ed"
      class:empty
      contenteditable={disabled ? 'false' : 'true'}
      role="textbox"
      tabindex="0"
      aria-multiline="true"
      aria-label="Message of the day"
      aria-describedby={describedby}
      aria-disabled={disabled || undefined}
      spellcheck="false"
      autocapitalize="off"
      data-placeholder="A Minecraft Server"
      onbeforeinput={onBeforeInput}
      oninput={onInput}
      oncompositionend={readBack}
      onkeydown={onKeydown}
    ></div>
  {/if}

  <div class="foot small">
    <span class="meter" aria-hidden="true">
      {#each lay.widths as w, i}
        <span class:over={w > LIST_WIDTH}>L{i + 1} {w}/{LIST_WIDTH} px</span>
      {/each}
      <span>{lines}/2 lines</span>
    </span>
    {#if pending && !codeView}<span class="pend">Next text: <span style:color={colorOf(pending)} class:fl={pending.b} class:fo={pending.i}>Aa</span></span>{/if}
  </div>
  {#if widthNote}<span class="warn small">{widthNote}</span>{/if}
  <span class="live small" aria-live="polite">{hint}</span>
</div>

<style>
  .me {
    display: grid;
    gap: 6px;
    min-width: 0;
  }
  .bar {
    position: relative; /* the symbol picker opens under the toolbar */
    display: grid;
    gap: 6px;
  }
  .swatches,
  .fmt {
    display: flex;
    flex-wrap: wrap;
    gap: 4px;
    align-items: center;
  }
  button {
    font: inherit;
    cursor: pointer;
  }
  button:disabled {
    cursor: not-allowed;
    opacity: 0.5;
  }
  .sw {
    width: 26px;
    height: 26px;
    padding: 0;
    background: var(--sw);
    border: 2px solid var(--crt-border-strong);
    border-radius: 0;
  }
  .sw:hover:not(:disabled) {
    border-color: var(--crt-text);
  }
  .sw[aria-pressed='true'] {
    border-color: var(--crt-text);
    box-shadow: inset 0 0 0 2px var(--crt-bg);
    transform: translate(-1px, -1px);
    outline: 2px solid var(--crt-accent);
    outline-offset: 1px;
  }
  .fb {
    display: inline-flex;
    align-items: center;
    justify-content: center;
    gap: 4px;
    min-width: 32px;
    height: 32px;
    padding: 0 8px;
    font-family: 'Monocraft', var(--crt-font-mono);
    font-variant-ligatures: none;
    font-size: 14px;
    color: var(--crt-text);
    background: var(--crt-surface-2);
    border: 2px solid var(--crt-border-strong);
    border-radius: var(--crt-radius-sm);
  }
  .fb.wide {
    font-family: inherit;
    font-size: var(--crt-type-label-size);
    font-weight: 500;
  }
  .fb:hover:not(:disabled) {
    background: var(--crt-surface-3);
  }
  .fb[aria-pressed='true'] {
    color: var(--crt-on-accent);
    background: var(--crt-accent);
    border-color: var(--crt-accent);
    box-shadow: 2px 2px 0 0 var(--crt-border-strong);
  }
  .sw:focus-visible,
  .fb:focus-visible,
  .sym:focus-visible {
    outline: 2px solid var(--crt-focus);
    outline-offset: 2px;
  }
  .fb.fl {
    font-weight: 700;
  }
  .fb.fo {
    font-style: italic;
  }
  .fb.fn {
    text-decoration: underline;
  }
  .fb.fm {
    text-decoration: line-through;
  }
  .spacer {
    flex: 1;
  }

  /* the editor looks like the in-game list: black, Monocraft, game colors */
  .ed,
  .raw {
    position: relative;
    box-sizing: border-box;
    width: 100%;
    min-height: 64px;
    padding: 8px 10px;
    font-family: 'Monocraft', var(--crt-font-mono);
    font-variant-ligatures: none;
    font-size: 16px;
    line-height: 22px;
    color: #aaa;
    caret-color: #fff;
    background: #000;
    border: 2px solid var(--crt-border-strong);
    border-radius: 0;
    white-space: pre-wrap;
    overflow-wrap: anywhere;
  }
  .raw {
    resize: none;
    color: #ddd;
  }
  .ed:focus,
  .raw:focus {
    outline: 0;
    border-color: var(--crt-focus);
    box-shadow: var(--crt-shadow-pop);
  }
  .off .ed {
    opacity: 0.7;
    cursor: not-allowed;
  }
  .ed.empty::before {
    content: attr(data-placeholder);
    position: absolute;
    color: #555;
    pointer-events: none;
  }
  .ed :global(.fl) {
    font-weight: 700;
  }
  .ed :global(.fo) {
    font-style: italic;
  }
  .ed :global(.fn) {
    text-decoration: underline;
  }
  .ed :global(.fm) {
    text-decoration: line-through;
  }
  .ed :global(.fn.fm) {
    text-decoration: underline line-through;
  }
  /* obfuscated text flickers in steps here; the preview scrambles it as the game does */
  .ed :global(.fk) {
    animation: obf 0.5s steps(2, jump-none) infinite;
    text-decoration: underline dotted;
  }
  .ed :global(.cut) {
    background: rgba(255, 85, 85, 0.3);
  }
  @keyframes obf {
    to {
      opacity: 0.35;
    }
  }

  .foot {
    display: flex;
    flex-wrap: wrap;
    gap: 4px var(--crt-space-3);
    justify-content: space-between;
    color: var(--crt-text-3);
  }
  .meter {
    display: flex;
    flex-wrap: wrap;
    gap: 4px 12px;
    font-family: var(--crt-font-mono);
    font-size: var(--crt-type-code-size);
  }
  .meter .over {
    color: var(--crt-status-error);
  }
  .pend {
    display: inline-flex;
    gap: 6px;
    align-items: center;
  }
  .pend > span {
    padding: 0 6px;
    font-family: 'Monocraft', var(--crt-font-mono);
    background: #000;
  }
  .fl {
    font-weight: 700;
  }
  .fo {
    font-style: italic;
  }
  .warn {
    color: var(--crt-status-starting);
  }
  .live {
    color: var(--crt-status-starting);
  }
  .live:empty {
    display: none;
  }

  /* symbol picker */
  .symwrap {
    display: contents;
  }
  .pop {
    position: absolute;
    z-index: 20;
    top: calc(100% + 6px);
    left: 0;
    width: min(340px, 100%);
    box-sizing: border-box;
    max-height: 320px;
    display: grid;
    grid-template-rows: auto minmax(0, 1fr);
    gap: 8px;
    padding: 10px;
    background: var(--crt-surface-1);
    border: 2px solid var(--crt-border-strong);
    border-radius: var(--crt-radius-md);
    box-shadow: var(--crt-shadow-pop);
  }
  .pop input {
    min-height: 36px;
    padding: 4px 10px;
  }
  .groups {
    overflow-y: auto;
    display: grid;
    gap: 8px;
    align-content: start;
  }
  .grp {
    display: grid;
    gap: 4px;
  }
  .grid {
    display: grid;
    grid-template-columns: repeat(auto-fill, minmax(32px, 1fr));
    gap: 2px;
  }
  .sym {
    height: 32px;
    padding: 0;
    font-size: 18px;
    line-height: 28px;
    color: #fff;
    background: #000;
    border: 2px solid transparent;
    border-radius: 0;
  }
  .sym:hover {
    border-color: var(--crt-accent);
  }
</style>
