// Monaco, loaded on demand. Only the editor core, the contributions a config
// editor needs and five languages (YAML, JSON, properties/INI, TOML, shell) are
// bundled; editor.main would pull in every language and the TS/CSS/HTML services.
// Everything is served by the panel: no CDN, workers are same-origin files.

import type * as Monaco from 'monaco-editor/editor/editor.api';

export type MonacoAPI = typeof Monaco;

let loading: Promise<MonacoAPI> | null = null;

export function loadMonaco(): Promise<MonacoAPI> {
  loading ??= (async () => {
    const [monaco, { default: EditorWorker }, { default: JsonWorker }] = await Promise.all([
      import('monaco-editor/editor/editor.api'),
      import('monaco-editor/editor/editor.worker?worker'),
      import('monaco-editor/language/json/json.worker?worker'),
      import('./monaco-contribs.ts'),
    ]);
    self.MonacoEnvironment = {
      getWorker: (_id: string, label: string) => (label === 'json' ? new JsonWorker() : new EditorWorker()),
    };
    registerTOML(monaco);
    applyTheme(monaco);
    watchTheme(monaco);
    // Monaco measures glyphs once; measure again when the mono font has loaded
    document.fonts?.load('13px "Fragment Mono"').then(() => monaco.editor.remeasureFonts());
    return monaco;
  })();
  loading.catch(() => (loading = null));
  return loading;
}

function token(name: string): string {
  return getComputedStyle(document.documentElement).getPropertyValue(name).trim();
}

const hex = (c: string) => c.replace('#', '');

// applyTheme derives the editor colors from the brand tokens: flat, no glow.
function applyTheme(monaco: MonacoAPI) {
  const light = matchesLight();
  const fg = token('--crt-text');
  const accent = token('--crt-accent');
  const secondary = token('--crt-secondary');
  const muted = token('--crt-text-3');
  monaco.editor.defineTheme('craterium', {
    base: light ? 'vs' : 'vs-dark',
    inherit: true,
    rules: [
      { token: '', foreground: hex(fg) },
      { token: 'comment', foreground: hex(muted), fontStyle: 'italic' },
      { token: 'key', foreground: hex(accent) },
      { token: 'type', foreground: hex(accent) },
      { token: 'attribute.name', foreground: hex(accent) },
      { token: 'string', foreground: hex(secondary) },
      { token: 'number', foreground: hex(token('--crt-status-info')) },
      { token: 'keyword', foreground: hex(token('--crt-status-running')) },
      { token: 'operators', foreground: hex(muted) },
      { token: 'delimiter', foreground: hex(muted) },
    ],
    colors: {
      'editor.background': token('--crt-surface-1'),
      'editor.foreground': fg,
      'editorLineNumber.foreground': muted,
      'editorLineNumber.activeForeground': fg,
      'editor.lineHighlightBackground': token('--crt-surface-2'),
      'editor.lineHighlightBorder': token('--crt-surface-2'),
      'editor.selectionBackground': token('--crt-selection'),
      'editorCursor.foreground': accent,
      'editorIndentGuide.background1': token('--crt-border'),
      'editorWidget.background': token('--crt-surface-2'),
      'editorWidget.border': token('--crt-border-strong'),
      'focusBorder': token('--crt-focus'),
      'scrollbarSlider.background': token('--crt-border') + 'cc',
      'scrollbarSlider.hoverBackground': token('--crt-border-strong'),
      'scrollbar.shadow': '#00000000',
      'widget.shadow': '#00000000',
    },
  });
  monaco.editor.setTheme('craterium');
}

function matchesLight(): boolean {
  const t = document.documentElement.dataset.theme;
  if (t) return t === 'light';
  return matchMedia('(prefers-color-scheme: light)').matches;
}

function watchTheme(monaco: MonacoAPI) {
  const rebuild = () => applyTheme(monaco);
  new MutationObserver(rebuild).observe(document.documentElement, { attributes: true, attributeFilter: ['data-theme'] });
  matchMedia('(prefers-color-scheme: light)').addEventListener('change', rebuild);
}

// Monaco has no TOML grammar; this covers what velocity.toml and mod configs use.
function registerTOML(monaco: MonacoAPI) {
  if (monaco.languages.getLanguages().some((l) => l.id === 'toml')) return;
  monaco.languages.register({ id: 'toml', extensions: ['.toml'], aliases: ['TOML'] });
  monaco.languages.setLanguageConfiguration('toml', {
    comments: { lineComment: '#' },
    brackets: [
      ['[', ']'],
      ['{', '}'],
    ],
    autoClosingPairs: [
      { open: '[', close: ']' },
      { open: '{', close: '}' },
      { open: '"', close: '"', notIn: ['string'] },
      { open: "'", close: "'", notIn: ['string'] },
    ],
  });
  monaco.languages.setMonarchTokensProvider('toml', {
    tokenizer: {
      root: [
        [/#.*$/, 'comment'],
        [/^\s*\[\[[^\]]*\]\]/, 'type'],
        [/^\s*\[[^\]]*\]/, 'type'],
        [/[A-Za-z0-9_-]+(?=\s*=)/, 'key'],
        [/"[^"]+"(?=\s*=)/, 'key'],
        [/"""/, 'string', '@mlBasic'],
        [/'''/, 'string', '@mlLiteral'],
        [/"([^"\\]|\\.)*"/, 'string'],
        [/'[^']*'/, 'string'],
        [/\b(true|false|inf|nan)\b/, 'keyword'],
        [/\d{4}-\d{2}-\d{2}([Tt ]\d{2}:\d{2}:\d{2}(\.\d+)?([Zz]|[+-]\d{2}:\d{2})?)?/, 'number'],
        [/[+-]?(0x[0-9a-fA-F_]+|0o[0-7_]+|0b[01_]+|\d[\d_]*(\.\d[\d_]*)?([eE][+-]?\d+)?)/, 'number'],
        [/[=,.]/, 'delimiter'],
        [/[[\]{}]/, '@brackets'],
      ],
      mlBasic: [
        [/"""/, 'string', '@pop'],
        [/./, 'string'],
      ],
      mlLiteral: [
        [/'''/, 'string', '@pop'],
        [/./, 'string'],
      ],
    },
  });
}
