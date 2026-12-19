package main

import (
	"context"
	"encoding/json"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// stubEmacs replaces runEmacs for the duration of a test.
func stubEmacs(t *testing.T, fn func(expr string) (string, error)) {
	t.Helper()
	orig, origBatch := runEmacs, runEmacsBatch
	runEmacs = func(ctx context.Context, expr string) ([]byte, error) {
		out, err := fn(expr)
		return []byte(out), err
	}
	runEmacsBatch = runEmacs
	t.Cleanup(func() { runEmacs, runEmacsBatch = orig, origBatch })
}

func postJSON(h http.HandlerFunc, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h(rec, req)
	return rec
}

var elispStr = regexp.MustCompile(`"((?:[^"\\]|\\.)*)"`)

func TestElispString(t *testing.T) {
	got := elispString(`a"b\c` + "\n")
	if got != `"a\"b\\c`+"\n"+`"` {
		t.Fatalf("elispString = %q", got)
	}
}

func TestSplitCapture(t *testing.T) {
	h, b := splitCapture("  * Buy milk\r\nand eggs\n* not a heading\n\n")
	if h != "Buy milk" {
		t.Errorf("heading = %q", h)
	}
	if b != "and eggs\n * not a heading" {
		t.Errorf("body = %q", b)
	}
	if h, _ := splitCapture("\n\n"); h != "(mobile capture)" {
		t.Errorf("empty heading = %q", h)
	}
}

func TestHandleCapture(t *testing.T) {
	var expr string
	var heading, body []byte
	stubEmacs(t, func(e string) (string, error) {
		expr = e
		// The form names the two temp files; read them while they exist.
		m := elispStr.FindAllStringSubmatch(e, -1)
		var files []string
		for _, s := range m {
			if strings.Contains(s[1], "acp-mobile-capture-") {
				files = append(files, s[1])
			}
		}
		if len(files) != 2 {
			t.Fatalf("expected 2 temp files in elisp, got %v", files)
		}
		heading, _ = os.ReadFile(files[0])
		body, _ = os.ReadFile(files[1])
		return `"/notes/0.org"`, nil
	})

	text := `Call "Bob" 50% %(shell-command "rm -rf ~")` + "\n" + `second \ line`
	b, _ := json.Marshal(map[string]string{"text": text})
	rec := postJSON(handleCapture, string(b))
	if rec.Code != 200 {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	if string(heading) != `Call "Bob" 50% %(shell-command "rm -rf ~")` || string(body) != `second \ line` {
		t.Errorf("temp files: heading=%q body=%q", heading, body)
	}
	// User text never appears in the elisp form itself.
	if strings.Contains(expr, "shell-command") || strings.Contains(expr, "Bob") {
		t.Errorf("user text leaked into elisp: %s", expr)
	}
	if !strings.Contains(expr, "(assoc "+elispString("\t")+" org-capture-templates)") || !strings.Contains(expr, ":immediate-finish t") {
		t.Errorf("unexpected elisp: %s", expr)
	}
	var resp map[string]interface{}
	json.Unmarshal(rec.Body.Bytes(), &resp)
	if resp["file"] != "/notes/0.org" || resp["ok"] != true {
		t.Errorf("response %v", resp)
	}

	if rec := postJSON(handleCapture, `{"text":"   "}`); rec.Code != 400 {
		t.Errorf("blank text: status %d", rec.Code)
	}
	if rec := postJSON(handleCapture, `{"text":"`+strings.Repeat("x", maxCaptureBytes+1)+`"}`); rec.Code != 413 {
		t.Errorf("huge text: status %d", rec.Code)
	}
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	rr := httptest.NewRecorder()
	handleCapture(rr, req)
	if rr.Code != 405 {
		t.Errorf("GET: status %d", rr.Code)
	}
}

func TestHandleSpawn(t *testing.T) {
	var expr string
	stubEmacs(t, func(e string) (string, error) { expr = e; return "t", nil })
	dir := t.TempDir()

	rec := postJSON(handleSpawn, `{"cwd":"`+dir+`"}`)
	if rec.Code != 200 {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	for _, want := range []string{"run-at-time 0 nil", "save-window-excursion", "agent-shell-hermes-make-agent-config", elispString(dir)} {
		if !strings.Contains(expr, want) {
			t.Errorf("spawn elisp lacks %q:\n%s", want, expr)
		}
	}

	expr = ""
	for _, bad := range []string{`{"cwd":"relative/path"}`, `{"cwd":"/nonexistent/xyz"}`, `{"cwd":"` + filepath.Join(dir, "missing") + `"}`, `not json`} {
		if rec := postJSON(handleSpawn, bad); rec.Code != 400 {
			t.Errorf("%s: status %d", bad, rec.Code)
		}
	}
	if expr != "" {
		t.Errorf("emacs called for invalid input")
	}
}

func TestHandleKill(t *testing.T) {
	var expr string
	result := "t"
	stubEmacs(t, func(e string) (string, error) { expr = e; return result, nil })
	if rec := postJSON(handleKill, `{"bufferName":"Hermes Agent @ proj<2>"}`); rec.Code != 200 {
		t.Fatalf("status %d", rec.Code)
	}
	if !strings.Contains(expr, `(get-buffer "Hermes Agent @ proj<2>")`) || !strings.Contains(expr, "kill-buffer-query-functions nil") {
		t.Errorf("kill elisp: %s", expr)
	}
	result = "nil"
	if rec := postJSON(handleKill, `{"bufferName":"gone"}`); rec.Code != 404 {
		t.Errorf("missing buffer: status %d", rec.Code)
	}
	if rec := postJSON(handleKill, `{"bufferName":"x\") (shell-command \"y"}`); rec.Code != 400 {
		t.Errorf("injection: status %d", rec.Code)
	}
}

func TestAuthCookie(t *testing.T) {
	r := httptest.NewRequest("GET", "http://vps:8090/?authkey=k", nil)
	c := authCookie(r, "k")
	if c.SameSite != http.SameSiteLaxMode || !c.HttpOnly || c.Secure {
		t.Errorf("plain http cookie: %+v", c)
	}
	r.Header.Set("X-Forwarded-Proto", "https")
	if c := authCookie(r, "k"); !c.Secure || c.SameSite != http.SameSiteLaxMode {
		t.Errorf("proxied https cookie: %+v", c)
	}
}

func TestWebRoutes(t *testing.T) {
	mux := http.NewServeMux()
	registerWebRoutes(mux)
	srv := httptest.NewServer(mux)
	defer srv.Close()

	resp, err := http.Get(srv.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	buf := new(strings.Builder)
	b := make([]byte, 1<<16)
	for {
		n, err := resp.Body.Read(b)
		buf.Write(b[:n])
		if err != nil {
			break
		}
	}
	resp.Body.Close()
	csp := resp.Header.Get("Content-Security-Policy")
	m := regexp.MustCompile(`'nonce-([^']+)'`).FindStringSubmatch(csp)
	if m == nil || !strings.Contains(buf.String(), `nonce="`+m[1]+`"`) || strings.Contains(buf.String(), "__CSP_NONCE__") {
		t.Errorf("nonce not applied; csp=%q", csp)
	}
	// The editor bundle URL is stamped with a content hash: the page carries
	// the version and app.js appends it as ?v=… when loading the bundle.
	ev := editorVersion()
	if ev == "" || ev == "none" || strings.Contains(buf.String(), "__EDITOR_VERSION__") || !strings.Contains(buf.String(), `window.ACP_EDITOR_V = "`+ev+`"`) {
		t.Errorf("editor version %q not stamped into index", ev)
	}
	appJS, _ := fs.ReadFile(webFS, "app.js")
	if !strings.Contains(string(appJS), "'?v='") {
		t.Error("app.js does not stamp the editor bundle URL with ?v=")
	}

	for path, ctype := range map[string]string{
		"/static/app.js":                                      "javascript",
		"/static/vendor/codemirror.bundle.js":                 "javascript",
		"/static/vendor/katex/katex.min.css":                  "text/css",
		"/static/vendor/katex/fonts/KaTeX_Main-Regular.woff2": "font/woff2",
		"/manifest.json":                                      "manifest",
		"/sw.js":                                              "javascript",
		"/static/icons/icon-192.png":                          "image/png",
	} {
		resp, err := http.Get(srv.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != 200 || !strings.Contains(resp.Header.Get("Content-Type"), ctype) {
			t.Errorf("%s: %d %s", path, resp.StatusCode, resp.Header.Get("Content-Type"))
		}
	}
	for _, path := range []string{"/static/index.html", "/static/", "/nope"} {
		resp, _ := http.Get(srv.URL + path)
		resp.Body.Close()
		if resp.StatusCode != 404 {
			t.Errorf("%s: want 404, got %d", path, resp.StatusCode)
		}
	}
	if !isPublicAsset("/manifest.json") || !isPublicAsset("/static/icons/icon.svg") || isPublicAsset("/static/app.js") || isPublicAsset("/api/sessions") {
		t.Error("isPublicAsset")
	}
}

func lines(msgs ...string) [][]byte {
	var out [][]byte
	for _, m := range msgs {
		out = append(out, []byte(m))
	}
	return out
}

func TestSummarizeReplay(t *testing.T) {
	meta := `{"jsonrpc":"2.0","method":"acp-multiplex/meta","params":{"name":"Hermes Agent @ p"}}`
	init := `{"jsonrpc":"2.0","id":0,"result":{"agentInfo":{"name":"hermes-agent"}}}`
	user := `{"jsonrpc":"2.0","method":"session/update","params":{"update":{"sessionUpdate":"user_message_chunk","content":{"type":"text","text":"hi"}}}}`
	agent := `{"jsonrpc":"2.0","method":"session/update","params":{"update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"para one\n\nlast para"}}}}`
	info := `{"jsonrpc":"2.0","method":"session/update","params":{"update":{"sessionUpdate":"session_info_update","title":"Fix bug"}}}`
	done := `{"jsonrpc":"2.0","method":"session/update","params":{"update":{"sessionUpdate":"turn_complete","stopReason":"end_turn"}}}`
	perm := `{"jsonrpc":"2.0","id":5,"method":"session/request_permission","params":{}}`

	var s sessionInfo
	summarizeReplay(&s, lines(meta, init, info, user, agent, done))
	if s.State != "idle" || s.BufferName != "Hermes Agent @ p" || s.Title != "hermes-agent" || s.SessionTitle != "Fix bug" || s.LastUser != "hi" || s.LastAgent != "last para" {
		t.Errorf("idle: %+v", s)
	}
	s = sessionInfo{}
	summarizeReplay(&s, lines(meta, user, agent))
	if s.State != "working" {
		t.Errorf("working: %+v", s)
	}
	s = sessionInfo{}
	summarizeReplay(&s, lines(meta, user, perm))
	if s.State != "permission" {
		t.Errorf("permission: %+v", s)
	}
	// An answered permission is followed by more updates.
	s = sessionInfo{}
	summarizeReplay(&s, lines(meta, user, perm, agent, done))
	if s.State != "idle" {
		t.Errorf("answered permission: %+v", s)
	}
}

func TestEmacsBufferCwd(t *testing.T) {
	calls := 0
	stubEmacs(t, func(e string) (string, error) { calls++; return `"/home/u/proj/"`, nil })
	if got := emacsBufferCwd(424242, "Hermes Agent @ proj"); got != "/home/u/proj" {
		t.Errorf("cwd = %q", got)
	}
	emacsBufferCwd(424242, "Hermes Agent @ proj")
	if calls != 1 {
		t.Errorf("expected cached lookup, got %d calls", calls)
	}
	stubEmacs(t, func(string) (string, error) { return "nil", nil })
	if got := emacsBufferCwd(424243, "gone"); got != "" {
		t.Errorf("missing buffer cwd = %q", got)
	}
}

func TestReportsAndOrg(t *testing.T) {
	root := t.TempDir()
	scratch := t.TempDir()
	outside := t.TempDir()
	os.MkdirAll(filepath.Join(root, "2026-12-12"), 0700)
	write := func(p, s string, age time.Duration) {
		os.WriteFile(p, []byte(s), 0600)
		mt := time.Now().Add(-age)
		os.Chtimes(p, mt, mt)
	}
	write(filepath.Join(root, "2026-12-12", "retro.org"), "#+TITLE: Retro\n* A\n", time.Hour)
	write(filepath.Join(root, "notes.md"), "# Findings\n", 2*time.Hour)
	write(filepath.Join(scratch, "fresh.org"), "* Fresh heading\n", 0)
	write(filepath.Join(scratch, "old.org"), "* Old\n", 30*24*time.Hour)
	write(filepath.Join(scratch, "skip.md"), "# no\n", 0)
	write(filepath.Join(outside, "secret.org"), "* secret\n", 0)
	os.Symlink(filepath.Join(outside, "secret.org"), filepath.Join(root, "link.org"))

	appConfig.ReportRoots = []reportRoot{{Path: root, Markdown: true}, {Path: scratch, MaxAgeDays: 14}}
	appConfig.MarkupDir = t.TempDir() // keep the real ~/Dropbox/agent-markup out of the test
	defer func() { appConfig.ReportRoots = nil; appConfig.MarkupDir = "" }()

	got := listReports()
	var names []string
	for _, r := range got {
		names = append(names, r.Name+"="+r.Title)
	}
	want := "fresh.org=Fresh heading,retro.org=Retro,notes.md=Findings" // symlink, stale and non-org scratch files skipped
	if strings.Join(names, ",") != want {
		t.Errorf("reports = %v\nwant %s", names, want)
	}

	origRoots := docRoots
	docRoots = func() []string { return []string{root, scratch} }
	defer func() { docRoots = origRoots }()
	var expr string
	stubEmacs(t, func(e string) (string, error) {
		expr = e
		m := elispStr.FindAllStringSubmatch(e, -1)
		out := m[1][1] // (out %s) is the second string literal
		os.WriteFile(out, []byte("<h2>A</h2><p>\\(x^2\\)</p>"), 0600)
		return "t", nil
	})

	get := func(p string) (int, map[string]interface{}) {
		req := httptest.NewRequest("GET", "/api/org?path="+p, nil)
		rec := httptest.NewRecorder()
		handleOrg(rec, req)
		var m map[string]interface{}
		json.Unmarshal(rec.Body.Bytes(), &m)
		return rec.Code, m
	}
	code, m := get(filepath.Join(root, "2026-12-12", "retro.org"))
	if code != 200 || !strings.Contains(m["html"].(string), `\(x^2\)`) || m["title"] != "Retro" {
		t.Errorf("org render: %d %v", code, m)
	}
	for _, want := range []string{"org-export-use-babel nil", "enable-local-variables nil", "org-html-with-latex 'verbatim", "org-export-with-sub-superscripts '{}"} {
		if !strings.Contains(expr, want) {
			t.Errorf("org elisp lacks %q", want)
		}
	}
	if code, m := get(filepath.Join(root, "notes.md")); code != 200 || m["markdown"] != "# Findings\n" {
		t.Errorf("md: %d %v", code, m)
	}
	// Symlink escaping the roots, traversal, outside file, wrong type.
	for p, wantCode := range map[string]int{
		filepath.Join(root, "link.org"):                        403,
		root + "/../" + filepath.Base(outside) + "/secret.org": 403,
		filepath.Join(outside, "secret.org"):                   403,
		filepath.Join(root, "missing.org"):                     404,
		"/etc/passwd":                                          400,
		"relative.org":                                         403,
	} {
		if code, _ := get(p); code != wantCode {
			t.Errorf("%s: status %d, want %d", p, code, wantCode)
		}
	}
}
