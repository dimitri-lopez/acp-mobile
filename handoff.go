package main

import (
	"fmt"
	"html"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
)

// androidPackage is the Agent app that should open links to this server:
// the beta build for the test instance, else the stable one.
// ACP_MOBILE_ANDROID_PKG overrides.
func androidPackage() string {
	if p := os.Getenv("ACP_MOBILE_ANDROID_PKG"); p != "" {
		return p
	}
	if strings.Contains(stateDir(), "-test") {
		return "dev.dimitri.agent.beta"
	}
	return "dev.dimitri.agent"
}

// serveAppHandoff answers a file link opened in a phone browser with a page
// that hands the link to the Agent app (an intent: URL naming the package, so
// no Android "open supported links" setting is needed) and falls back to the
// browser view.
func serveAppHandoff(w http.ResponseWriter, r *http.Request, q url.Values) {
	host := r.Host
	// Try this server's app first, then the other build, then the browser.
	pkgs := []string{androidPackage(), "dev.dimitri.agent.beta"}
	if pkgs[0] == pkgs[1] {
		pkgs[1] = "dev.dimitri.agent"
	}
	step := 0
	if q.Get("try") == "1" {
		step = 1
	}
	next := url.Values{}
	for k, v := range q {
		if k != "try" {
			next[k] = v
		}
	}
	if step == 0 {
		next.Set("try", "1")
	} else {
		next.Set("stay", "1")
	}
	fallback := "https://" + host + r.URL.Path + "?" + next.Encode()
	clean := url.Values{}
	for k, v := range q {
		if k != "try" {
			clean[k] = v
		}
	}
	// Each build only claims links to its own server (stable :8443, beta :8445).
	appHost := host
	if h, _, err := net.SplitHostPort(host); err == nil {
		port := "8443"
		if strings.HasSuffix(pkgs[step], ".beta") {
			port = "8445"
		}
		appHost = net.JoinHostPort(h, port)
	}
	intent := "intent://" + appHost + "/?" + clean.Encode() + "#Intent;scheme=https;package=" + pkgs[step] +
		";S.browser_fallback_url=" + url.QueryEscape(fallback) + ";end"
	name := q.Get("doc")
	if i := strings.LastIndex(name, "/"); i >= 0 {
		name = name[i+1:]
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	fmt.Fprintf(w, `<!doctype html><meta name="viewport" content="width=device-width,initial-scale=1">
<title>Open in Agent</title>
<style>body{margin:0;min-height:100vh;display:grid;place-items:center;background:#1a1214;color:#efe6dc;font:16px system-ui,sans-serif}
main{max-width:320px;padding:24px;text-align:center}a{display:block;margin:12px 0;padding:14px;border-radius:10px;text-decoration:none}
.p{background:#6e1f2c;color:#efe6dc;font-weight:600}.s{color:#c9b8a8}</style>
<main><p>%s</p><a class="p" href="%s">Open in Agent</a><a class="s" href="%s">Keep reading in the browser</a></main>
<script>location.replace(%q)</script>`,
		html.EscapeString(name), html.EscapeString(intent), html.EscapeString(fallback), intent)
}
