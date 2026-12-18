package main

// Dev mode for UI work: with ACP_MOBILE_DEV_WEB=<path to web/> the server
// reads the web UI from disk instead of the embedded copy, disables the
// service worker and caching, and pushes a reload to open pages whenever a
// file under that directory changes (CSS changes swap stylesheets in place).
// Unset (the default, and the live service), nothing here is active.

import (
	"bytes"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"time"
)

var devWebDir = os.Getenv("ACP_MOBILE_DEV_WEB")

func init() {
	if devWebDir != "" {
		webFS = os.DirFS(devWebDir)
	}
}

// devSW replaces the service worker in dev mode: it clears every cache and
// unregisters itself, so a stale shell never hides an edit.
const devSW = `self.addEventListener('install', () => self.skipWaiting());
self.addEventListener('activate', e => e.waitUntil(
  caches.keys().then(ks => Promise.all(ks.map(k => caches.delete(k))))
    .then(() => self.registration.unregister())));
`

// devClient listens for change events; "css" re-fetches stylesheets in
// place (scroll and state survive), anything else reloads the page.
const devClient = `<script nonce="__CSP_NONCE__">(function () {
  var es = new EventSource('dev/reload');
  es.onmessage = function (e) {
    if (e.data === 'css') {
      document.querySelectorAll('link[rel=stylesheet]').forEach(function (l) {
        var u = new URL(l.href); u.searchParams.set('dev', Date.now()); l.href = u.toString();
      });
    } else location.reload();
  };
})();</script>`

// devIndex returns index.html from disk with the reload client injected.
func devIndex() []byte {
	b := mustRead("index.html")
	return bytes.Replace(b, []byte("</body>"), []byte(devClient+"</body>"), 1)
}

// webSnapshot maps every file under dir to its modification time.
func webSnapshot(dir string) map[string]time.Time {
	m := map[string]time.Time{}
	filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if fi, err := d.Info(); err == nil {
			m[p] = fi.ModTime()
		}
		return nil
	})
	return m
}

// webChange compares two snapshots: "" (none), "css" (only stylesheets), "reload".
func webChange(old, cur map[string]time.Time) string {
	kind := ""
	note := func(p string) {
		if filepath.Ext(p) == ".css" {
			if kind == "" {
				kind = "css"
			}
		} else {
			kind = "reload"
		}
	}
	for p, t := range cur {
		if ot, ok := old[p]; !ok || !ot.Equal(t) {
			note(p)
		}
	}
	for p := range old {
		if _, ok := cur[p]; !ok {
			note(p)
		}
	}
	return kind
}

// handleDevReload streams change events (server-sent events) to the page.
func handleDevReload(w http.ResponseWriter, r *http.Request) {
	fl, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.Write([]byte(": connected\n\n"))
	fl.Flush()
	snap := webSnapshot(devWebDir)
	tick := time.NewTicker(300 * time.Millisecond)
	defer tick.Stop()
	ping := time.NewTicker(25 * time.Second)
	defer ping.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-ping.C:
			w.Write([]byte(": ping\n\n"))
			fl.Flush()
		case <-tick.C:
			cur := webSnapshot(devWebDir)
			if kind := webChange(snap, cur); kind != "" {
				// let an editor finish writing a burst of files
				time.Sleep(150 * time.Millisecond)
				cur = webSnapshot(devWebDir)
				w.Write([]byte("data: " + kind + "\n\n"))
				fl.Flush()
			}
			snap = cur
		}
	}
}
