// entry.js — the CodeMirror 6 bundle behind acp-mobile's org view.
// Built into web/vendor/codemirror.bundle.js by scripts/build-editor.sh and
// exposed as window.AcpEditor. One view reads and edits: org/markdown are
// rendered in place (orglive.js) and the line under the caret shows its raw
// text. Every colour, size and font is a CSS variable from app.css (the
// "org view" section), so themes restyle it without a rebuild.
import { EditorView, keymap, drawSelection, highlightActiveLine, placeholder } from '@codemirror/view';
import { EditorState, Compartment } from '@codemirror/state';
import { defaultKeymap, history, historyKeymap, undo, redo, indentWithTab } from '@codemirror/commands';
import { indentUnit, foldAll, unfoldAll, foldKeymap } from '@codemirror/language';
import { search, searchKeymap, openSearchPanel } from '@codemirror/search';
import { orgLive, headings, findAnchor, revealPos, toggleFoldAt, isMathLine, isVerbatimLine, forceRender, info, K } from './orglive.js';
import { snippets, SNIPPETS } from './snippets.js';

const theme = EditorView.theme({
  '&': { height: '100%', backgroundColor: 'var(--ed-bg)', color: 'var(--ed-text)' },
  '.cm-scroller': { fontFamily: 'var(--ed-font)', fontSize: 'var(--ed-size)', lineHeight: '1.6', overscrollBehavior: 'contain' },
  '.cm-content': { padding: 'calc(var(--bar-h, 56px) + 6px) 0 45vh', caretColor: 'var(--ed-caret)' },
  '.cm-line': { padding: '0 var(--ed-pad)' },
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
  '.cm-foldPlaceholder': { background: 'none', border: '0', color: 'var(--faint)' },
}, { dark: true });

const isMd = path => /\.(md|markdown)$/i.test(path || '');

// create(parent, {doc, path, readOnly, onChange, onSave, onLink(target, path),
//                 resolveImage(target, path) → url|null, onSnippet(key, text)}) → handle
function create(parent, opts) {
  opts = opts || {};
  const lang = new Compartment(), ro = new Compartment();
  let path = opts.path;
  const roExt = r => [EditorState.readOnly.of(!!r), EditorView.editable.of(!r)];
  const langExt = p => {
    const md = isMd(p);
    return [
      // Class on .cm-editor via the facet: CodeMirror rewrites the class
      // attribute on focus, so a classList.add would be lost.
      EditorView.editorAttributes.of({ class: 'orgview ' + (md ? 'orgview-md' : 'orgview-org') }),
      orgLive({ md, resolveImage: t => (opts.resolveImage ? opts.resolveImage(t, path) : null), onLink: t => opts.onLink && opts.onLink(t, path), onAbout: () => opts.onAbout && opts.onAbout(path) }),
      snippets({ md, isMathLine, isVerbatimLine, onExpand: opts.onSnippet }),
    ];
  };
  const extensions = () => [
    history(),
    drawSelection(),
    highlightActiveLine(),
    EditorView.lineWrapping,
    indentUnit.of('  '),
    search({ top: true }),
    theme,
    lang.of(langExt(path)),
    ro.of(roExt(opts.readOnly)),
    placeholder('Empty file'),
    EditorView.contentAttributes.of({ autocapitalize: 'sentences', autocorrect: 'on', spellcheck: 'true' }),
    keymap.of([
      { key: 'Mod-s', preventDefault: true, run: () => { opts.onSave && opts.onSave(); return true; } },
      { key: 'Tab', run: v => { // org-cycle on a heading, indent elsewhere
        const line = v.state.doc.lineAt(v.state.selection.main.head);
        const inf = info(v.state);
        if (inf && inf.kind[line.number] === K.HEAD) return toggleFoldAt(v, line);
        return false;
      } },
      indentWithTab, ...defaultKeymap, ...historyKeymap, ...foldKeymap, ...searchKeymap,
    ]),
    EditorView.updateListener.of(u => { if (u.docChanged && opts.onChange) opts.onChange(); }),
  ];
  const view = new EditorView({ parent, state: EditorState.create({ doc: opts.doc || '', extensions: extensions() }) });
  return {
    view,
    getText: () => view.state.doc.toString(),
    // setText replaces the whole document (history is reset for a new file).
    setText(text, p) {
      if (p) path = p;
      view.setState(EditorState.create({ doc: text || '', extensions: extensions() }));
    },
    setReadOnly: r => { opts.readOnly = !!r; view.dispatch({ effects: ro.reconfigure(roExt(r)) }); },
    focus: () => view.focus(),
    undo: () => undo(view),
    redo: () => redo(view),
    search: () => openSearchPanel(view),
    foldAll: () => foldAll(view),
    unfoldAll: () => unfoldAll(view),
    headings: () => headings(view.state),
    // jump(anchor | pos) → true when found; unfolds and scrolls it to the top.
    jump(anchor) {
      const pos = typeof anchor === 'number' ? anchor : findAnchor(view.state, anchor);
      if (pos < 0) return false;
      revealPos(view, pos);
      return true;
    },
    rerender: () => view.dispatch({ effects: forceRender.of(null) }),
    // Reading position helpers for the jump list and breadcrumbs.
    topPos() {
      const r = view.scrollDOM.getBoundingClientRect(), c = view.contentDOM.getBoundingClientRect();
      const blk = view.lineBlockAtHeight(Math.max(0, r.top - c.top + 8));
      return blk ? blk.from : 0;
    },
    scrollToPos(pos) {
      pos = Math.max(0, Math.min(pos, view.state.doc.length));
      view.dispatch({ effects: EditorView.scrollIntoView(pos, { y: 'start', yMargin: 8 }) });
    },
    // Heading trail at pos: [{title, pos, level}], outermost first.
    crumbs(pos) {
      const hs = headings(view.state);
      const trail = [];
      for (const h of hs) {
        if (h.pos > pos) break;
        while (trail.length && trail[trail.length - 1].level >= h.level) trail.pop();
        trail.push(h);
      }
      return trail;
    },
    destroy: () => view.destroy(),
  };
}

window.AcpEditor = { create, snippets: SNIPPETS };
