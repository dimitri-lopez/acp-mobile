// entry.js — the CodeMirror 6 bundle behind acp-mobile's editor view.
// Built into web/vendor/codemirror.bundle.js by scripts/build-editor.sh and
// exposed as window.AcpEditor. Colours come from the app's CSS variables.
import { EditorView, keymap, drawSelection, highlightActiveLine, placeholder } from '@codemirror/view';
import { EditorState, Compartment } from '@codemirror/state';
import { defaultKeymap, history, historyKeymap, undo, redo, indentWithTab } from '@codemirror/commands';
import { StreamLanguage, syntaxHighlighting, HighlightStyle, indentUnit } from '@codemirror/language';
import { search, searchKeymap, openSearchPanel } from '@codemirror/search';
import { markdown } from '@codemirror/lang-markdown';
import { tags as t } from '@lezer/highlight';

// Minimal org highlighting: headings by level, keywords, comments, blocks.
const org = StreamLanguage.define({
  name: 'org',
  startState: () => ({ block: false }),
  token(stream, st) {
    if (stream.sol()) {
      if (st.block) {
        if (stream.match(/^\s*#\+end_\w+/i)) { st.block = false; stream.skipToEnd(); return 'meta'; }
        stream.skipToEnd(); return 'monospace';
      }
      if (stream.match(/^\s*#\+begin_\w+/i)) { st.block = true; stream.skipToEnd(); return 'meta'; }
      const h = stream.match(/^(\*+)\s/);
      if (h) {
        const lvl = h[1].length;
        stream.skipToEnd();
        return lvl === 1 ? 'heading1' : lvl === 2 ? 'heading2' : lvl === 3 ? 'heading3' : 'heading4';
      }
      if (stream.match(/^\s*#\+\w+:/)) { stream.skipToEnd(); return 'meta'; }
      if (stream.match(/^\s*#(\s|$)/)) { stream.skipToEnd(); return 'comment'; }
      if (stream.match(/^\s*:\w+:/)) { stream.skipToEnd(); return 'meta'; }
    }
    if (stream.match(/^\[\[[^\]]*\](\[[^\]]*\])?\]/)) return 'link';
    if (stream.match(/^[<\[]\d{4}-\d\d-\d\d[^>\]\n]*[>\]]/)) return 'string';
    if (stream.match(/^~[^~\n]+~/) || stream.match(/^=[^=\n]+=/)) return 'monospace';
    stream.next();
    stream.eatWhile(/[^\[<~=\s]/);
    return null;
  },
  tokenTable: {
    heading1: t.heading1, heading2: t.heading2, heading3: t.heading3, heading4: t.heading4,
    meta: t.meta, comment: t.comment, link: t.link, string: t.string, monospace: t.monospace,
  },
});

// Every colour, size and font is a CSS custom property from app.css
// (--ed-*, --font-mono), so themes restyle the editor without a rebuild.
const hl = HighlightStyle.define([
  { tag: t.heading1, color: 'var(--ed-h1)', fontWeight: '700' },
  { tag: t.heading2, color: 'var(--ed-h2)', fontWeight: '700' },
  { tag: t.heading3, color: 'var(--ed-h3)', fontWeight: '700' },
  { tag: [t.heading4, t.heading5, t.heading6, t.heading], color: 'var(--ed-h4)', fontWeight: '700' },
  { tag: [t.meta, t.comment, t.processingInstruction], color: 'var(--ed-meta)' },
  { tag: [t.link, t.url], color: 'var(--ed-link)', textDecoration: 'underline' },
  { tag: t.string, color: 'var(--ed-date)' },
  { tag: t.monospace, color: 'var(--ed-code)' },
  { tag: t.emphasis, fontStyle: 'italic' },
  { tag: t.strong, fontWeight: '700' },
  { tag: t.quote, color: 'var(--ed-quote)' },
]);

const theme = EditorView.theme({
  '&': { height: '100%', backgroundColor: 'var(--ed-bg)', color: 'var(--ed-text)', fontSize: 'var(--ed-size)' },
  '.cm-scroller': { fontFamily: 'var(--font-mono)', lineHeight: '1.55', overscrollBehavior: 'contain' },
  '.cm-content': { padding: '10px 0 40vh', caretColor: 'var(--ed-caret)' },
  '.cm-line': { padding: '0 12px' },
  '&.cm-focused': { outline: 'none' },
  '.cm-cursor, .cm-dropCursor': { borderLeftColor: 'var(--ed-caret)', borderLeftWidth: '2px' },
  '&.cm-focused .cm-selectionBackground, .cm-selectionBackground, ::selection': { backgroundColor: 'var(--ed-selection) !important' },
  '.cm-activeLine': { backgroundColor: 'var(--ed-active-line)' },
  '.cm-panels': { backgroundColor: 'var(--surface)', color: 'var(--text)', borderColor: 'var(--border)', fontFamily: 'var(--font-ui)' },
  '.cm-panels input, .cm-panels button': { fontSize: '15px' },
  '.cm-textfield': { borderRadius: 'var(--radius-btn)', borderColor: 'var(--border)' },
  '.cm-searchMatch': { backgroundColor: 'var(--ed-search-match)' },
  '.cm-searchMatch-selected': { backgroundColor: 'var(--ed-search-current)' },
  '.cm-placeholder': { color: 'var(--faint)' },
}, { dark: true });

function langFor(path) {
  return /\.md$/i.test(path || '') ? markdown() : org;
}

// create(parent, {doc, path, onChange, onSave}) → handle.
function create(parent, opts) {
  opts = opts || {};
  const lang = new Compartment();
  const extensions = [
    history(),
    drawSelection(),
    highlightActiveLine(),
    EditorView.lineWrapping,
    indentUnit.of('  '),
    search({ top: true }),
    syntaxHighlighting(hl),
    theme,
    lang.of(langFor(opts.path)),
    placeholder('Empty file'),
    EditorView.contentAttributes.of({ autocapitalize: 'sentences', autocorrect: 'on', spellcheck: 'true' }),
    keymap.of([
      { key: 'Mod-s', preventDefault: true, run: () => { opts.onSave && opts.onSave(); return true; } },
      indentWithTab, ...defaultKeymap, ...historyKeymap, ...searchKeymap,
    ]),
    EditorView.updateListener.of(u => { if (u.docChanged && opts.onChange) opts.onChange(); }),
  ];
  const view = new EditorView({ parent, state: EditorState.create({ doc: opts.doc || '', extensions }) });
  return {
    view,
    getText: () => view.state.doc.toString(),
    // setText replaces the whole document (history is reset for a new file).
    setText(text, path) {
      view.setState(EditorState.create({ doc: text || '', extensions }));
      view.dispatch({ effects: lang.reconfigure(langFor(path)) });
    },
    focus: () => view.focus(),
    undo: () => undo(view),
    redo: () => redo(view),
    search: () => openSearchPanel(view),
    destroy: () => view.destroy(),
  };
}

window.AcpEditor = { create };
