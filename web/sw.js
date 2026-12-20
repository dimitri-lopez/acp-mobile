// Service worker: caches the app shell only. API calls, WebSocket traffic
// and file/org content always go to the network.
const CACHE = 'acp-mobile-shell-v35';
const SHELL = [
  './',
  'static/app.css', 'static/app.js', 'static/md.js', 'static/gestures.js', 'static/markup.js',
  'static/vendor/marked.umd.js', 'static/vendor/purify.min.js',
  'static/vendor/katex/katex.min.js', 'static/vendor/katex/katex.min.css',
  'static/vendor/codemirror.bundle.js',
  'static/icons/icon.svg', 'manifest.json',
  'static/art/pomegranate.jpg', 'static/art/hermes-avatar.png',
  'static/vendor/fonts/figtree-latin-400-normal.woff2', 'static/vendor/fonts/figtree-latin-400-italic.woff2',
  'static/vendor/fonts/figtree-latin-500-normal.woff2', 'static/vendor/fonts/figtree-latin-600-normal.woff2',
  'static/vendor/fonts/figtree-latin-700-normal.woff2',
  'static/vendor/fonts/source-serif-4-latin-400-normal.woff2', 'static/vendor/fonts/source-serif-4-latin-400-italic.woff2',
  'static/vendor/fonts/source-serif-4-latin-600-normal.woff2',
  'static/vendor/fonts/jetbrains-mono-latin-400-normal.woff2', 'static/vendor/fonts/jetbrains-mono-latin-700-normal.woff2',
];

self.addEventListener('install', e => {
  e.waitUntil(caches.open(CACHE).then(c => c.addAll(SHELL)).catch(() => {}).then(() => self.skipWaiting()));
});

self.addEventListener('activate', e => {
  e.waitUntil(caches.keys().then(keys => Promise.all(keys.filter(k => k !== CACHE).map(k => caches.delete(k))))
    .then(() => self.clients.claim()));
});

function isShell(url) {
  const scope = new URL(self.registration.scope);
  if (url.origin !== scope.origin || !url.pathname.startsWith(scope.pathname)) return false;
  const rel = url.pathname.slice(scope.pathname.length);
  return rel === '' || rel === 'manifest.json' || rel.startsWith('static/');
}

self.addEventListener('fetch', e => {
  const req = e.request;
  if (req.method !== 'GET') return;
  const url = new URL(req.url);
  if (!isShell(url)) return; // api/, ws, files/: network only

  if (req.mode === 'navigate') {
    // Network first; the cached shell is only an offline fallback.
    e.respondWith(fetch(req).then(res => {
      if (res.ok && url.search === '') caches.open(CACHE).then(c => c.put('./', res.clone()));
      return res;
    }).catch(() => caches.match('./')));
    return;
  }
  // Static assets: stale-while-revalidate.
  e.respondWith(caches.open(CACHE).then(async c => {
    const hit = await c.match(req);
    const net = fetch(req).then(res => { if (res.ok) c.put(req, res.clone()); return res; }).catch(() => hit);
    return hit || net;
  }));
});
