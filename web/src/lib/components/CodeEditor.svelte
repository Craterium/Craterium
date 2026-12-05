<script lang="ts">
  // Monaco, lazy-loaded the first time an editor is shown.
  import { onMount } from 'svelte';
  import { loadMonaco } from '#lib/monaco.ts';
  import Icon from './Icon.svelte';

  let {
    value = $bindable(''),
    language = 'plaintext',
    readonly = false,
    onsave,
    label = 'File contents',
    fontSize = 13,
    wrap = false,
  }: {
    value?: string;
    language?: string;
    readonly?: boolean;
    onsave?: () => void;
    label?: string;
    fontSize?: number;
    wrap?: boolean;
  } = $props();

  let host = $state<HTMLDivElement>();
  let failed = $state('');
  let ready = $state(false);
  // the editor instance; typed loosely so this component does not pull Monaco's types into every page
  let editor: import('monaco-editor/editor/editor.api').editor.IStandaloneCodeEditor | undefined;
  let applying = false;

  onMount(() => {
    let disposed = false;
    loadMonaco()
      .then((monaco) => {
        if (disposed || !host) return;
        editor = monaco.editor.create(host, {
          value,
          language,
          readOnly: readonly,
          theme: 'craterium',
          automaticLayout: true,
          fontFamily: '"Fragment Mono", ui-monospace, monospace',
          fontSize,
          lineHeight: Math.round(fontSize * 1.55),
          minimap: { enabled: false },
          scrollBeyondLastLine: false,
          renderLineHighlight: 'line',
          tabSize: 2,
          insertSpaces: true,
          detectIndentation: true,
          wordWrap: wrap ? 'on' : 'off',
          ariaLabel: label,
          padding: { top: 8, bottom: 8 },
          fixedOverflowWidgets: true,
        });
        editor.onDidChangeModelContent(() => {
          if (!applying) value = editor!.getValue();
        });
        editor.addCommand(monaco.KeyMod.CtrlCmd | monaco.KeyCode.KeyS, () => onsave?.());
        ready = true;
      })
      .catch((e) => (failed = String(e)));
    return () => {
      disposed = true;
      editor?.getModel()?.dispose();
      editor?.dispose();
    };
  });

  // outside changes (reload, reset) replace the text
  $effect(() => {
    const v = value;
    if (editor && v !== editor.getValue()) {
      applying = true;
      editor.setValue(v);
      applying = false;
    }
  });
  // read the props before the editor check: `editor?.` would skip reading
  // them while Monaco loads, and the effect would never run again
  $effect(() => {
    const opts = { readOnly: readonly, fontSize, lineHeight: Math.round(fontSize * 1.55), wordWrap: (wrap ? 'on' : 'off') as 'on' | 'off' };
    if (ready) editor?.updateOptions(opts);
  });
</script>

<div class="code" class:ready>
  {#if failed}
    <p class="error"><Icon name="alert" size={24} /> The editor did not load: {failed}</p>
  {:else if !ready}
    <p class="muted small loading">Loading editor…</p>
  {/if}
  <div class="host" bind:this={host}></div>
</div>

<style>
  .code {
    position: relative;
    height: 100%;
    min-height: 320px;
    border: 2px solid var(--crt-border);
    border-radius: var(--crt-radius-md);
    background: var(--crt-surface-1);
    overflow: hidden;
  }
  .code:focus-within {
    border-color: var(--crt-focus);
  }
  .host {
    position: absolute;
    inset: 0;
  }
  .loading {
    position: absolute;
    inset: auto 0 0 0;
    top: 0;
    display: grid;
    place-items: center;
    margin: 0;
  }
  .error {
    margin: var(--crt-space-4);
  }
</style>
