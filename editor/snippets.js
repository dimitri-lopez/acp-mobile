// snippets.js — auto-activating snippets ported from his laas config
// (~/.config/doom/modules/academic.org, aas-set-snippets 'laas-mode, plus
// the laas defaults he uses). Same table as the round-3 prototype.
//
// [key, expansion, where]: $0 marks the caret. where = 'any', 'text'
// (outside math) or 'math' (inside \( \), \[ \], $ $; texmathp-like).
// Prose word keys fire only at a word start. A key fires right after it is
// typed, or when a swipe/IME keyboard commits it as part of a word
// (compositionend), so it works with Gboard swipe too.
import { EditorView } from '@codemirror/view';

export const SNIPPETS = [
  ['mk', '\\( $0 \\)', 'text'], ['km', '\\[ $0 \\]', 'text'], ['MK', '\\[ $0 \\]', 'text'], ['mll', '[[$0][]]', 'text'],
  ['phd', 'PhD', 'text'], ['pgf', 'PGF', 'text'], ['xgf', 'XGF', 'text'], ['netsi', 'NetSI', 'text'], ['netsci', 'network science', 'text'],
  ['disi', 'distribution', 'text'], ['dng', 'dengue', 'text'], ['chg', 'chikungunya', 'text'], [',tr', ':research:', 'text'], ['@@', '@dl ', 'text'],
  [';r', '\\rho', 'any'],
  ['EE', '\\mathbb{E}', 'math'], ['RR', '\\mathbb{R}', 'math'], ['PP', '\\mathbb{P}', 'math'], ['NN', '\\mathbb{N}', 'math'], ['ZZ', '\\mathbb{Z}', 'math'],
  ['FF', '\\mathcal{F}', 'math'], ['ndt', '\\mathcal{N}', 'math'], ['grad', '\\nabla', 'math'], ['intg', '\\int', 'math'], ['t=', '^\\top', 'math'], ['t-', '^{-1}', 'math'],
  ['~p', '\\sim \\text{Poisson}(\\lambda$0)', 'math'], ['~g', '\\sim \\text{Gamma}(\\alpha, \\beta$0)', 'math'], ['~n', '\\sim \\text{Normal}(\\mu, \\sigma^2$0)', 'math'],
  ['--b', '\\sim \\text{NegBin}(n, p$0)', 'math'], [',iid', '\\overset{\\mathrm{iid}}{\\sim}', 'math'], ['nisum', '\\sum_{i=1}^n', 'math'], ['sum', '\\sum', 'math'],
  ['tp1', '_{t + 1}', 'math'], ['np1', '_{n + 1}', 'math'], ['kk', '_k', 'math'], ['nn', '_n', 'math'], ['tt', '_t', 'math'], ['cc', '\\subset', 'math'], ['c=', '\\subseteq', 'math'],
  ['abs', '|$0|', 'math'], ['boxed', '\\boxed{$0}', 'math'], ['argmin', '\\text{argmin}', 'math'], ['---', '\\ldots', 'math'],
  [';a', '\\alpha', 'math'], [';b', '\\beta', 'math'], [';g', '\\gamma', 'math'], [';d', '\\delta', 'math'], [';e', '\\epsilon', 'math'], [';l', '\\lambda', 'math'],
  [';m', '\\mu', 'math'], [';s', '\\sigma', 'math'], [';t', '\\theta', 'math'], [';p', '\\pi', 'math'], [';o', '\\omega', 'math'], [';D', '\\Delta', 'math'],
  ['sr', '^2', 'math'], ['cb', '^3', 'math'], ['//', '\\frac{$0}{}', 'math'], ['sqrt', '\\sqrt{$0}', 'math'], ['!=', '\\neq', 'math'], ['<=', '\\leq', 'math'],
  ['>=', '\\geq', 'math'], ['->', '\\to', 'math'], ['**', '\\cdot', 'math'], ['inf', '\\infty', 'math'],
].sort((a, b) => b[0].length - a[0].length);

// Markdown has no \( \) habit: mk/km insert dollar math there.
const MD_OVERRIDES = { mk: '$$0$', km: '$$\n$0\n$$', MK: '$$\n$0\n$$', mll: '[$0]()' };

// texmathp approximation: unclosed \( or \[, or an odd number of $.
export function inMathBefore(before) {
  const c = re => (before.match(re) || []).length;
  if (c(/\\\(/g) > c(/\\\)/g)) return true;
  if (c(/\\\[/g) > c(/\\\]/g)) return true;
  const dd = c(/\$\$/g);
  if (dd % 2 === 1) return true;
  return c(/(^|[^\\$])\$(?!\$)/g) % 2 === 1;
}

// isMathLine(state, lineNumber) → the line is inside a multi-line display
// math block (\[ … \] over several lines), supplied by orglive.
export function snippets({ md, isMathLine, isVerbatimLine, onExpand } = {}) {
  // trailing: the key may be followed by one just-typed space/punctuation
  // (an IME that commits the word and the space together).
  function check(view, trailing) {
    if (view.state.readOnly) return false;
    const sel = view.state.selection.main;
    if (!sel.empty) return false;
    const line = view.state.doc.lineAt(sel.head);
    if (isVerbatimLine && isVerbatimLine(view.state, line.number)) return false;
    let before = line.text.slice(0, sel.head - line.from);
    let tail = '';
    if (trailing && /[ \u00a0.,;:!?)]$/.test(before)) { tail = before.slice(-1); before = before.slice(0, -1); }
    if (!before) return false;
    const math = (isMathLine && isMathLine(view.state, line.number)) || inMathBefore(before);
    for (const [key, exp0, where] of SNIPPETS) {
      if (!before.endsWith(key)) continue;
      if (where === 'math' && !math) continue;
      if (where === 'text' && math) continue;
      if (tail && !/^[A-Za-z]+$/.test(key)) continue; // only word keys come from a word commit
      const pre = before.slice(0, -key.length);
      // Word snippets (phd, mk) only at a word start, so "remk" stays.
      if (where === 'text' && /^[a-z]/i.test(key) && /[A-Za-z0-9]$/.test(pre)) continue;
      // Math letter keys (RR, tt) must not eat the end of a longer word (\cdott).
      if (where === 'math' && /^[a-z]/i.test(key) && /\\[A-Za-z]*$/.test(pre)) continue;
      const exp = (md && MD_OVERRIDES[key]) || exp0;
      const at = exp.indexOf('$0');
      const ins = exp.replace('$0', '');
      const from = sel.head - tail.length - key.length;
      view.dispatch({
        changes: { from, to: sel.head - tail.length, insert: ins },
        selection: tail && at < 0 ? { anchor: from + ins.length + tail.length } : { anchor: from + (at < 0 ? ins.length : at) },
        userEvent: 'input.snippet',
        scrollIntoView: true,
      });
      if (onExpand) onExpand(key, ins);
      return true;
    }
    return false;
  }
  // Typed keys are checked as soon as the input lands. Swipe and predictive
  // keyboards type inside a composition; CodeMirror must not be changed
  // under an active composition, so those are checked once it has ended
  // (compositionend, or the next update with composing off).
  let timer = null, pendingCompose = false, tries = 0;
  const run = view => {
    if (view.composing) { if (++tries < 40) timer = setTimeout(() => run(view), 150); return; }
    tries = 0;
    const trailing = pendingCompose;
    pendingCompose = false;
    check(view, trailing);
  };
  const schedule = (view, ms) => { clearTimeout(timer); timer = setTimeout(() => run(view), ms); };
  return [
    EditorView.updateListener.of(u => {
      if (!u.docChanged) return;
      const typed = u.transactions.some(tr => tr.isUserEvent('input.type'));
      if (!typed) return;
      if (u.view.composing || u.transactions.some(tr => tr.isUserEvent('input.type.compose'))) pendingCompose = true;
      schedule(u.view, u.view.composing ? 150 : 0);
    }),
    EditorView.domEventHandlers({
      compositionend(_e, view) { pendingCompose = true; schedule(view, 40); return false; },
    }),
  ];
}
