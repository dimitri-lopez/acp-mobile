// md.js — markdown + LaTeX rendering for acp-mobile.
//
// Markdown goes through marked (with a math extension), the HTML through
// DOMPurify, and math placeholders are then filled in with KaTeX. KaTeX
// output is produced from the math source with trust:false, so it never
// passes user HTML through.
//
// renderInto(el, text) renders incrementally: the text is split into
// top-level blocks and only blocks whose source changed are re-rendered,
// so streaming a long answer re-renders just the last paragraph.
(function () {
  'use strict';

  const katexCache = new Map();
  function katexHTML(tex, display) {
    const key = (display ? 'D' : 'I') + tex;
    let html = katexCache.get(key);
    if (html === undefined) {
      try {
        html = katex.renderToString(tex, {
          displayMode: display, throwOnError: false, trust: false, strict: 'ignore', output: 'html',
        });
      } catch (e) {
        html = '<span class="math-error">' + escapeHTML(tex) + '</span>';
      }
      if (katexCache.size > 2000) katexCache.clear();
      katexCache.set(key, html);
    }
    return html;
  }

  function escapeHTML(s) {
    return String(s).replace(/[&<>"']/g, c => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c]));
  }

  // Math lives in a side table during a render; the HTML only carries an
  // index, so DOMPurify never sees KaTeX markup and math source can't
  // smuggle markup through.
  let mathTable = [];
  function placeholder(tex, display) {
    mathTable.push({ tex, display });
    return '<span class="math-ph" data-m="' + (mathTable.length - 1) + '"></span>';
  }

  const inlineDollar = /^\$(?![\s$])((?:\\.|[^\\$\n])+?)(?<!\s)\$(?![\d$])/;
  const mathExtension = {
    extensions: [
      {
        name: 'mathBlock', level: 'block',
        start(src) { const m = src.match(/(^|\n)[ \t]*(\$\$|\\\[)/); return m ? m.index + m[1].length : undefined; },
        tokenizer(src) {
          const m = /^[ \t]*\$\$([\s\S]+?)\$\$[ \t]*(?:\n+|$)/.exec(src) ||
                    /^[ \t]*\\\[([\s\S]+?)\\\][ \t]*(?:\n+|$)/.exec(src);
          if (m) return { type: 'mathBlock', raw: m[0], text: m[1].trim() };
        },
        renderer(t) { return '<div class="math-display">' + placeholder(t.text, true) + '</div>\n'; },
      },
      {
        name: 'mathInline', level: 'inline',
        start(src) { const m = src.match(/\$|\\\(|\\\[/); return m ? m.index : undefined; },
        tokenizer(src) {
          let m;
          if ((m = /^\$\$([\s\S]+?)\$\$/.exec(src))) return { type: 'mathInline', raw: m[0], text: m[1].trim(), display: true };
          if ((m = /^\\\[([\s\S]+?)\\\]/.exec(src))) return { type: 'mathInline', raw: m[0], text: m[1].trim(), display: true };
          if ((m = /^\\\(([\s\S]+?)\\\)/.exec(src))) return { type: 'mathInline', raw: m[0], text: m[1].trim(), display: false };
          if ((m = inlineDollar.exec(src))) return { type: 'mathInline', raw: m[0], text: m[1], display: false };
        },
        renderer(t) {
          return t.display ? '<span class="math-display">' + placeholder(t.text, true) + '</span>' : placeholder(t.text, false);
        },
      },
    ],
  };

  const md = new marked.Marked({ gfm: true, breaks: false });
  md.use(mathExtension);
  md.use({
    renderer: {
      code(token) {
        const lang = (token.lang || '').split(/\s/)[0];
        return '<pre>' + (lang ? '<span class="lang">' + escapeHTML(lang) + '</span>' : '') +
          '<button class="copy" type="button">copy</button><code>' + escapeHTML(token.text) + '</code></pre>\n';
      },
      table(token) {
        // Default table rendering, wrapped for horizontal scrolling.
        return '<div class="table-wrap">' + marked.Renderer.prototype.table.call(this, token) + '</div>';
      },
      html(token) { return escapeHTML(token.text); }, // raw HTML shows as text
      codespan(token) {
        // token.text is already escaped by marked; mark file paths that the
        // document viewer can open.
        const plain = token.text.replace(/&amp;/g, '&');
        const cls = /^(~|\/|\.{1,2}\/)?[^\s`]+\.(org|md)$/.test(plain) ? ' class="org-path"'
          : /^(~|\/|\.{1,2}\/)?[^\s`]+\.(png|jpe?g|gif|webp|svg)$/i.test(plain) ? ' class="org-path img-path"' : '';
        return '<code' + cls + '>' + token.text + '</code>';
      },
    },
  });

  DOMPurify.addHook('afterSanitizeAttributes', node => {
    if (node.tagName === 'A' && node.getAttribute('href')) {
      const href = node.getAttribute('href');
      if (/^https?:/i.test(href)) {
        node.setAttribute('target', '_blank');
        node.setAttribute('rel', 'noopener noreferrer');
      }
    }
  });
  const PURIFY = {
    ADD_ATTR: ['target'],
    ALLOWED_URI_REGEXP: /^(?:(?:(?:f|ht)tps?|mailto|tel|file):|[^a-z]|[a-z+.\-]+(?:[^a-z+.\-:]|$))/i,
   FORBID_TAGS: ['style', 'form', 'input', 'textarea', 'select', 'button', 'iframe'], ALLOW_DATA_ATTR: true };
  const PURIFY_MD = Object.assign({}, PURIFY, { FORBID_TAGS: ['style', 'form', 'textarea', 'select', 'iframe'] });

  function fillMath(root, table) {
    root.querySelectorAll('span.math-ph').forEach(ph => {
      const m = table[+ph.dataset.m];
      if (!m) return;
      const tmp = document.createElement('span');
      tmp.innerHTML = katexHTML(m.tex, m.display);
      ph.replaceWith(...tmp.childNodes);
    });
  }

  function renderBlockHTML(tokens, links) {
    mathTable = [];
    const arr = tokens.slice();
    arr.links = links;
    const raw = md.parser(arr);
    const table = mathTable;
    mathTable = [];
    return { html: DOMPurify.sanitize(raw, PURIFY_MD), table };
  }

  function toHTMLElement(html, table, cls) {
    const div = document.createElement('div');
    if (cls) div.className = cls;
    div.innerHTML = html;
    fillMath(div, table);
    linkifyPaths(div);
    return div;
  }

  // linkifyPaths wraps bare .org/.md paths in plain text (~/notes/x.org,
  // /abs/y.md, ./z.org, docs/plan.org, README.md) in span.org-path so a tap
  // can open them. Code, links and math are left alone (code spans are
  // marked by the codespan renderer instead). A trailing :line is not part
  // of the path; a sentence-ending period is not either.
  const PATH_RE = /(?<![^\s(\[{"'\u201c\u2018*_])((?:~|\.{1,2})?\/?(?:[\p{L}\p{N}_@%+=.-]+\/)*[\p{L}\p{N}_@%+=-][\p{L}\p{N}_@%+=.-]*\.(?:org|md|png|jpe?g|gif|webp|svg))(?=$|[\s)\]}"'\u201d\u2019,;:!?*_]|\.(?:$|\s))/gu;
  function linkifyPaths(root) {
    const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT, {
      acceptNode(n) {
        const p = n.parentElement;
        if (!p || p.closest('pre, code, a, .katex, .math-display, .org-path, button')) return NodeFilter.FILTER_REJECT;
        return /\.(org|md|png|jpe?g|gif|webp|svg)\b/i.test(n.nodeValue) ? NodeFilter.FILTER_ACCEPT : NodeFilter.FILTER_SKIP;
      },
    });
    const nodes = [];
    while (walker.nextNode()) nodes.push(walker.currentNode);
    for (const n of nodes) {
      const s = n.nodeValue;
      PATH_RE.lastIndex = 0;
      let last = 0, m, frag = null;
      while ((m = PATH_RE.exec(s))) {
        frag = frag || document.createDocumentFragment();
        frag.appendChild(document.createTextNode(s.slice(last, m.index)));
        const span = document.createElement('span');
        span.className = /\.(org|md)$/.test(m[1]) ? 'org-path' : 'org-path img-path';
        span.setAttribute('role', 'link');
        span.textContent = m[1];
        frag.appendChild(span);
        last = m.index + m[0].length;
      }
      if (!frag) continue;
      frag.appendChild(document.createTextNode(s.slice(last)));
      n.parentNode.replaceChild(frag, n);
    }
  }

  // renderInto renders markdown text into el, reusing unchanged blocks.
  function renderInto(el, text) {
    let tokens;
    try { tokens = md.lexer(text || ''); } catch (e) { el.textContent = text; return; }
    const links = tokens.links;
    const blocks = tokens.filter(t => t.type !== 'space');
    const prev = el._mdBlocks || [];
    if (!el.classList.contains('md')) el.classList.add('md');
    // Drop children that aren't ours (first render).
    if (!el._mdBlocks) el.textContent = '';
    const kids = el.children;
    for (let i = 0; i < blocks.length; i++) {
      const raw = blocks[i].raw;
      if (prev[i] === raw && kids[i]) continue;
      const r = renderBlockHTML([blocks[i]], links);
      const node = toHTMLElement(r.html, r.table, 'b');
      if (kids[i]) el.replaceChild(node, kids[i]); else el.appendChild(node);
    }
    while (el.children.length > blocks.length) el.lastElementChild.remove();
    el._mdBlocks = blocks.map(b => b.raw);
  }

  // renderMathInText finds TeX delimiters in text nodes of an already
  // sanitized tree (used for Emacs' org HTML export) and typesets them.
  const TEX_RE = /\\\[([\s\S]+?)\\\]|\$\$([\s\S]+?)\$\$|\\\(([\s\S]+?)\\\)|(?<![\\$\w])\$(?![\s$])((?:\\.|[^\\$\n])+?)(?<!\s)\$(?![\d$])|\\begin\{(equation\*?|align\*?|gather\*?|multline\*?)\}([\s\S]+?)\\end\{\5\}/g;
  function renderMathInText(root) {
    const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT, {
      acceptNode(n) {
        const p = n.parentElement;
        if (!p || p.closest('pre, code, .katex, script, style')) return NodeFilter.FILTER_REJECT;
        return /[$\\]/.test(n.nodeValue) ? NodeFilter.FILTER_ACCEPT : NodeFilter.FILTER_SKIP;
      },
    });
    const nodes = [];
    while (walker.nextNode()) nodes.push(walker.currentNode);
    // Org splits display math over <br>/<p> rarely; handle per text node.
    for (const n of nodes) {
      const s = n.nodeValue;
      TEX_RE.lastIndex = 0;
      if (!TEX_RE.test(s)) continue;
      TEX_RE.lastIndex = 0;
      const frag = document.createDocumentFragment();
      let last = 0, m;
      while ((m = TEX_RE.exec(s))) {
        frag.appendChild(document.createTextNode(s.slice(last, m.index)));
        let tex, display;
        if (m[1] !== undefined) { tex = m[1]; display = true; }
        else if (m[2] !== undefined) { tex = m[2]; display = true; }
        else if (m[3] !== undefined) { tex = m[3]; display = false; }
        else if (m[4] !== undefined) { tex = m[4]; display = false; }
        else { tex = '\\begin{' + m[5] + '}' + m[6] + '\\end{' + m[5] + '}'; display = true; }
        const span = document.createElement(display ? 'div' : 'span');
        if (display) span.className = 'math-display';
        span.innerHTML = katexHTML(tex.trim(), display);
        frag.appendChild(span);
        last = TEX_RE.lastIndex;
      }
      frag.appendChild(document.createTextNode(s.slice(last)));
      n.parentNode.replaceChild(frag, n);
    }
  }

  function sanitize(html) { return DOMPurify.sanitize(html, PURIFY); }

  window.AcpMd = { renderInto, renderMathInText, sanitize, escapeHTML, linkifyPaths };
})();
