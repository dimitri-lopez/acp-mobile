package main

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"embed"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"io/fs"
	"net/http"
	"path"
	"strings"
)

// The web UI is fully self-contained: every script, stylesheet and font is
// vendored under web/ and embedded, because the CSP only allows 'self'.
//
//go:embed web
var webFiles embed.FS

var webFS, _ = fs.Sub(webFiles, "web")

func mustRead(name string) []byte {
	b, err := fs.ReadFile(webFS, name)
	if err != nil {
		panic(err)
	}
	return b
}

var indexHTML = mustRead("index.html")

// contentSecurityPolicy keeps the original policy: same-origin only, inline
// scripts need the per-request nonce. Inline style attributes stay allowed
// (KaTeX positions glyphs with them).
func contentSecurityPolicy(nonce string) string {
	return fmt.Sprintf("default-src 'self'; script-src 'self' 'nonce-%s'; "+
		"style-src 'self' 'unsafe-inline'; img-src 'self' data:; font-src 'self'; "+
		"connect-src 'self'; worker-src 'self'; manifest-src 'self'; "+
		"base-uri 'none'; form-action 'self'; frame-ancestors 'none'", nonce)
}

func securityHeaders(w http.ResponseWriter) {
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "strict-origin-when-cross-origin")
}

func serveIndex(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	nonceBytes := make([]byte, 16)
	rand.Read(nonceBytes)
	nonce := base64.StdEncoding.EncodeToString(nonceBytes)

	securityHeaders(w)
	w.Header().Set("Content-Security-Policy", contentSecurityPolicy(nonce))
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	html := indexHTML
	if devWebDir != "" {
		html = devIndex()
		w.Header().Set("Cache-Control", "no-store")
	}
	html = bytes.ReplaceAll(html, []byte("__CSP_NONCE__"), []byte(nonce))
	html = bytes.ReplaceAll(html, []byte("__EDITOR_VERSION__"), []byte(editorVersion()))
	w.Write(html)
}

// editorVersion is a short content hash of the editor bundle (editor/*.js
// built by scripts/build-editor.sh). The app loads the bundle with ?v=<hash>,
// so a phone with a stale cached copy (the service worker, the HTTP cache)
// fetches the new one as soon as the build changes, and markup reports carry
// the version that actually ran.
func editorVersion() string {
	b, err := fs.ReadFile(webFS, "vendor/codemirror.bundle.js")
	if err != nil {
		return "none"
	}
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:5])
}

// isPublicAsset reports paths served without the auth cookie: the web app
// manifest and icons, which browsers fetch in credential-less contexts.
func isPublicAsset(p string) bool {
	return p == "/manifest.json" || strings.HasPrefix(p, "/static/icons/")
}

func registerWebRoutes(mux *http.ServeMux) {
	mux.HandleFunc("/", serveIndex)

	static := http.StripPrefix("/static/", http.FileServer(http.FS(webFS)))
	mux.HandleFunc("/static/", func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimPrefix(path.Clean(r.URL.Path), "/static/")
		if name == "index.html" || name == "sw.js" || strings.HasSuffix(r.URL.Path, "/") {
			http.NotFound(w, r)
			return
		}
		securityHeaders(w)
		if devWebDir != "" {
			w.Header().Set("Cache-Control", "no-store")
		} else if strings.HasPrefix(name, "vendor/") || strings.HasPrefix(name, "icons/") {
			w.Header().Set("Cache-Control", "public, max-age=86400")
		} else {
			w.Header().Set("Cache-Control", "no-cache")
		}
		static.ServeHTTP(w, r)
	})

	// The service worker must live at the root to control the whole app.
	mux.HandleFunc("/sw.js", func(w http.ResponseWriter, r *http.Request) {
		securityHeaders(w)
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		if devWebDir != "" {
			w.Write([]byte(devSW))
			return
		}
		w.Write(mustRead("sw.js"))
	})
	if devWebDir != "" {
		mux.HandleFunc("/dev/reload", handleDevReload)
	}
	mux.HandleFunc("/manifest.json", func(w http.ResponseWriter, r *http.Request) {
		securityHeaders(w)
		w.Header().Set("Content-Type", "application/manifest+json")
		w.Header().Set("Cache-Control", "no-cache")
		w.Write(mustRead("manifest.json"))
	})
}

// requestIsHTTPS reports whether the client reached us over TLS, either
// directly or through a reverse proxy such as `tailscale serve`.
func requestIsHTTPS(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	return strings.EqualFold(strings.TrimSpace(strings.Split(r.Header.Get("X-Forwarded-Proto"), ",")[0]), "https")
}

// authCookie is Lax (not Strict) so that following the link from another
// app (Discord, a notification) sends the cookie on the top-level navigation.
func authCookie(r *http.Request, key string) *http.Cookie {
	return &http.Cookie{
		Name:     "authkey",
		Value:    key,
		Path:     "/",
		MaxAge:   400 * 24 * 3600,
		HttpOnly: true,
		Secure:   requestIsHTTPS(r),
		SameSite: http.SameSiteLaxMode,
	}
}
