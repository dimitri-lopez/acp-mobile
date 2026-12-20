package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/net/websocket"
)

// validBufferName accepts any printable Emacs buffer name except quotes and
// backslashes (names also reach elisp through elispString, which escapes them).
// The restore and auto-titling name buffers "*agent: TITLE*" (with "*",
// ":", "$", ...), which the old character allowlist rejected.
var validBufferName = regexp.MustCompile(`^[^\x00-\x1f\x7f"\\]{1,200}$`)

// --- Configuration ---

type config struct {
	ExtraPath []string `json:"extraPath"`
	// CaptureKey selects the org-capture template whose target receives
	// /api/capture entries (default "\t", the Inbox template).
	CaptureKey string `json:"captureKey"`
	// ReportRoots lists directories scanned for .org reports
	// (default: ~/src/agent-memory/vps/retros and ~/Dropbox/notes/reports).
	ReportRoots []reportRoot `json:"reportRoots"`
	// MarkupDir is where Mark up reports are saved (default
	// ~/Dropbox/agent-markup); it is always listed as a report root.
	MarkupDir string `json:"markupDir"`
	// ReadRoots hold paper folders (<key>/paper.org + card.org) for the
	// Read tab (default ~/Dropbox/notes/llm-plans/papers).
	ReadRoots []string `json:"readRoots"`
	// ArticleRoots are scanned for .org notes tagged :article: (default
	// ~/Dropbox/notes; an empty list turns the scan off).
	ArticleRoots []string `json:"articleRoots"`
}

var appConfig config

// stateDir holds the authkey, link and config. ACP_MOBILE_STATE_DIR
// overrides the default ~/.acp-mobile (e.g. for a second test instance).
func stateDir() string {
	if d := os.Getenv("ACP_MOBILE_STATE_DIR"); d != "" {
		return d
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".acp-mobile")
}

func configPath() string {
	return filepath.Join(stateDir(), "config.json")
}

func loadConfig() config {
	var cfg config
	data, err := os.ReadFile(configPath())
	if err != nil {
		return cfg
	}
	json.Unmarshal(data, &cfg)
	return cfg
}

// command creates an exec.Cmd with extra PATH directories from config.
func command(name string, args ...string) *exec.Cmd {
	cmd := exec.Command(name, args...)
	if len(appConfig.ExtraPath) > 0 {
		env := os.Environ()
		extra := strings.Join(appConfig.ExtraPath, ":")
		found := false
		for i, e := range env {
			if strings.HasPrefix(e, "PATH=") {
				env[i] = "PATH=" + extra + ":" + e[5:]
				found = true
				break
			}
		}
		if !found {
			env = append(env, "PATH="+extra)
		}
		cmd.Env = env
	}
	return cmd
}

type tailscaleInfo struct {
	Hostname string
	IP       string
}

func tailscaleSelf() (tailscaleInfo, error) {
	out, err := command("tailscale", "status", "--self", "--json").Output()
	if err != nil {
		return tailscaleInfo{}, err
	}
	var status struct {
		Self struct {
			DNSName      string   `json:"DNSName"`
			TailscaleIPs []string `json:"TailscaleIPs"`
		} `json:"Self"`
	}
	if err := json.Unmarshal(out, &status); err != nil {
		return tailscaleInfo{}, err
	}
	name := strings.TrimSuffix(status.Self.DNSName, ".")
	if name == "" {
		return tailscaleInfo{}, fmt.Errorf("no tailscale hostname")
	}
	var ip string
	for _, addr := range status.Self.TailscaleIPs {
		if strings.Contains(addr, ".") {
			ip = addr
			break
		}
	}
	return tailscaleInfo{Hostname: name, IP: ip}, nil
}

func authKeyPath() string {
	return filepath.Join(stateDir(), "authkey")
}

func loadOrCreateAuthKey() string {
	p := authKeyPath()
	data, err := os.ReadFile(p)
	if err == nil {
		key := strings.TrimSpace(string(data))
		if key != "" {
			return key
		}
	}
	// Generate new key
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		log.Fatalf("failed to generate authkey: %v", err)
	}
	key := hex.EncodeToString(b)
	os.MkdirAll(filepath.Dir(p), 0700)
	if err := os.WriteFile(p, []byte(key+"\n"), 0600); err != nil {
		log.Fatalf("failed to write authkey: %v", err)
	}
	log.Printf("generated new authkey at %s", p)
	return key
}

// Auth rate limiter: tracks failed attempts per IP
type rateLimiter struct {
	mu       sync.Mutex
	attempts map[string][]time.Time
}

func newRateLimiter() *rateLimiter {
	return &rateLimiter{attempts: make(map[string][]time.Time)}
}

// check returns true if the IP is rate-limited (too many recent failures).
func (rl *rateLimiter) check(ip string) bool {
	rl.mu.Lock()
	defer rl.mu.Unlock()
	window := time.Now().Add(-15 * time.Minute)
	attempts := rl.attempts[ip]
	// Prune old entries
	valid := attempts[:0]
	for _, t := range attempts {
		if t.After(window) {
			valid = append(valid, t)
		}
	}
	rl.attempts[ip] = valid
	return len(valid) >= 10 // 10 failures in 15 min = locked out
}

func (rl *rateLimiter) record(ip string) {
	rl.mu.Lock()
	defer rl.mu.Unlock()
	rl.attempts[ip] = append(rl.attempts[ip], time.Now())
}

var testMode bool

func main() {
	appConfig = loadConfig()

	port := "8090"
	for _, arg := range os.Args[1:] {
		if arg == "--test-mode" {
			testMode = true
		} else {
			port = arg
		}
	}

	authKey := loadOrCreateAuthKey()
	authRL := newRateLimiter()

	mux := http.NewServeMux()

	registerWebRoutes(mux)

	mux.Handle("/ws", &websocket.Server{
		Handler: func(ws *websocket.Conn) {
			pid := ws.Request().URL.Query().Get("sock")
			if pid == "" {
				log.Printf("ws: missing sock param")
				ws.Close()
				return
			}
			if _, err := strconv.Atoi(pid); err != nil {
				log.Printf("ws: invalid sock param %q", pid)
				ws.Close()
				return
			}
			sockPath := findSocket(pid)
			if sockPath == "" {
				log.Printf("ws: no socket for pid %s", pid)
				websocket.Message.Send(ws, `{"jsonrpc":"2.0","id":null,"error":{"code":-32000,"message":"Session not found","data":{"details":"No socket for pid `+pid+`"}}}`)
				ws.Close()
				return
			}
			bridgeWebSocket(ws, sockPath)
		},
		Handshake: func(config *websocket.Config, r *http.Request) error {
			origin := r.Header.Get("Origin")
			if origin == "" {
				if testMode {
					return nil
				}
				return fmt.Errorf("missing Origin header")
			}
			u, err := url.Parse(origin)
			if err != nil || u.Host != r.Host {
				return fmt.Errorf("origin %q not allowed", origin)
			}
			config.Origin, _ = websocket.Origin(config, r)
			return nil
		},
	})

	mux.HandleFunc("/api/sessions", handleSessions)
	mux.HandleFunc("/api/spawn", handleSpawn)
	mux.HandleFunc("/api/kill", handleKill)
	mux.HandleFunc("/api/quit", handleQuit)
	mux.HandleFunc("/api/restart-emacs", handleRestartEmacs)
	mux.HandleFunc("/api/submit", handleSubmit)
	mux.HandleFunc("/api/rename", handleRename)
	mux.HandleFunc("/api/remark", handleRemark)
	mux.HandleFunc("/api/debug/db", handleDBStats)
	mux.HandleFunc("/api/capture", handleCapture)
	mux.HandleFunc("/api/commands", handleCommands)
	mux.HandleFunc("/api/command", handleCommand)
	mux.HandleFunc("/api/openwork", handleOpenWork)
	mux.HandleFunc("/api/reports", handleReports)
	mux.HandleFunc("/api/org", handleOrg)
	mux.HandleFunc("/api/doc", handleDoc)
	mux.HandleFunc("/api/read", handleRead)
	mux.HandleFunc("/api/read/position", handleReadPosition)
	mux.HandleFunc("/api/read/mark", handleReadMark)
	mux.HandleFunc("/api/read/thumb", handleReadThumb)
	mux.HandleFunc("/api/history", handleHistory)
	mux.HandleFunc("/api/history/preview", handleHistoryPreview)
	mux.HandleFunc("/api/resume", handleResume)
	mux.HandleFunc("/api/file", handleFile)
	mux.HandleFunc("/api/markup", handleMarkup)
	mux.HandleFunc("/api/upload", handleUpload)
	mux.HandleFunc("/files/list", handleFileList)
	mux.HandleFunc("/files/read", handleFileRead)
	registerUsageRoutes(mux)
	startUsage()
	startEmacsPidLoop()

	// CSRF protection via Sec-Fetch-Site headers
	cop := http.NewCrossOriginProtection()

	// Allowed hosts for DNS rebinding protection
	allowedHosts := map[string]bool{
		"127.0.0.1": true,
		"localhost": true,
	}
	ts, tsErr := tailscaleSelf()
	if os.Getenv("ACP_MOBILE_LOCAL_ONLY") == "1" {
		// Test instances: listen on 127.0.0.1 only, never the tailnet.
		ts, tsErr = tailscaleInfo{}, fmt.Errorf("ACP_MOBILE_LOCAL_ONLY=1")
	}
	if tsErr == nil {
		allowedHosts[ts.Hostname] = true
		if ts.IP != "" {
			allowedHosts[ts.IP] = true
		}
	}

	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// DNS rebinding protection
		host := r.Host
		if h, _, err := net.SplitHostPort(host); err == nil {
			host = h
		}
		if !allowedHosts[host] {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}

		// File-path links: /~/notes/x.org or /home/…/x.org open that file
		// (the app reads ?doc=). The URL reads like the Emacs path.
		if p := r.URL.Path; (strings.HasPrefix(p, "/~/") || strings.HasPrefix(p, "/home/")) && isDocName(p) {
			q := r.URL.Query()
			doc := p // /home/… stays absolute
			if strings.HasPrefix(p, "/~/") {
				doc = p[1:] // ~/…
			}
			q.Set("doc", doc)
			ua := r.UserAgent()
			if q.Get("stay") == "" && strings.Contains(ua, "Android") && !strings.Contains(ua, "AgentAndroid") {
				// A phone browser (Discord hands links to it): offer the Agent app.
				serveAppHandoff(w, r, q)
				return
			}
			q.Del("stay")
			http.Redirect(w, r, "/?"+q.Encode(), http.StatusFound)
			return
		}

		// Extract client IP for rate limiting
		clientIP := r.RemoteAddr
		if h, _, err := net.SplitHostPort(clientIP); err == nil {
			clientIP = h
		}

		// Auth: if authkey query param is present and valid, set cookie and redirect
		if qk := r.URL.Query().Get("authkey"); qk != "" {
			if authRL.check(clientIP) {
				http.Error(w, "too many failed attempts, try again later", http.StatusTooManyRequests)
				return
			}
			if subtle.ConstantTimeCompare([]byte(qk), []byte(authKey)) != 1 {
				authRL.record(clientIP)
				http.Error(w, "invalid authkey", http.StatusForbidden)
				return
			}
			http.SetCookie(w, authCookie(r, authKey))
			// Redirect to strip authkey from URL
			q := r.URL.Query()
			q.Del("authkey")
			r.URL.RawQuery = q.Encode()
			http.Redirect(w, r, r.URL.String(), http.StatusFound)
			return
		}

		// Public, non-sensitive PWA assets (the manifest and icons are
		// fetched by the browser/installer without cookies).
		if isPublicAsset(r.URL.Path) {
			mux.ServeHTTP(w, r)
			return
		}

		// Auth: check cookie
		cookie, err := r.Cookie("authkey")
		if err != nil || subtle.ConstantTimeCompare([]byte(cookie.Value), []byte(authKey)) != 1 {
			if authRL.check(clientIP) {
				http.Error(w, "too many failed attempts, try again later", http.StatusTooManyRequests)
				return
			}
			authRL.record(clientIP)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}

		mux.ServeHTTP(w, r)
	})

	// Write link file
	link := fmt.Sprintf("http://127.0.0.1:%s?authkey=%s", port, authKey)
	if tsErr == nil {
		link = fmt.Sprintf("http://%s:%s?authkey=%s", ts.Hostname, port, authKey)
	}
	log.Printf("acp-mobile: %s", link)
	linkPath := filepath.Join(filepath.Dir(authKeyPath()), "link")
	os.WriteFile(linkPath, []byte(link+"\n"), 0600)

	wrapped := cop.Handler(handler)

	// Limit request body size (1MB; editor saves up to maxDocRequestBytes)
	limited := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		limit := int64(1 << 20)
		if r.URL.Path == "/api/doc" {
			limit = maxDocRequestBytes
		} else if r.URL.Path == "/api/markup" {
			limit = maxMarkupRequestBytes
		} else if r.URL.Path == "/api/upload" {
			limit = maxUploadRequestBytes
		}
		r.Body = http.MaxBytesReader(w, r.Body, limit)
		wrapped.ServeHTTP(w, r)
	})

	// No ReadTimeout/WriteTimeout because they kill long-lived WebSocket
	// connections. ReadHeaderTimeout protects against slowloris without
	// affecting WebSockets (only applies during header read).
	makeServer := func(addr string) *http.Server {
		return &http.Server{
			Addr:              addr,
			Handler:           limited,
			IdleTimeout:       120 * time.Second,
			ReadHeaderTimeout: 10 * time.Second,
		}
	}

	// Keep the Read list warm: the :article: notes scan takes ~2 s cold and
	// expires after a minute, so refresh it in the background instead of on a
	// request.
	go func() {
		for {
			listReadItems()
			time.Sleep(50 * time.Second)
		}
	}()

	// Keep the Reports list warm too: the walk over the report roots takes
	// ~1 s cold, so /api/reports serves the last scan from memory.
	startReportsCache()

	// Keep the session probe warm: dialing every multiplex socket and reading
	// its replay costs ~0.6 s, so /api/sessions serves the last scan from
	// memory and the refresher re-probes on socket mtime changes.
	startSessionsCache()

	// Keep the Emacs command allowlist warm: a command added in Doom shows
	// up on the phone after the next 60 s refresh, with no app change.
	startCommandsCache()

	// Move any paper reading positions from the old read-state.json store
	// into the phone point (once); a down daemon leaves them for next start.
	go migrateReadPositions()

	// Listen on localhost
	go func() {
		log.Fatal(makeServer(fmt.Sprintf("127.0.0.1:%s", port)).ListenAndServe())
	}()
	// Listen on Tailscale IP if available
	if tsErr == nil && ts.IP != "" {
		log.Printf("acp-mobile: also listening on %s:%s", ts.IP, port)
		log.Fatal(makeServer(fmt.Sprintf("%s:%s", ts.IP, port)).ListenAndServe())
	} else {
		select {}
	}
}

// --- Socket discovery ---

func socketDir() string {
	dir := os.Getenv("XDG_RUNTIME_DIR")
	if dir == "" {
		dir = os.TempDir()
	}
	return filepath.Join(dir, "acp-multiplex")
}

type socketEntry struct {
	pid   int
	path  string
	mtime int64
}

func discoverSockets() []socketEntry {
	var socks []socketEntry
	seen := map[int]bool{}

	// New location: $TMPDIR/acp-multiplex/<pid>.sock
	dir := socketDir()
	if entries, err := os.ReadDir(dir); err == nil {
		for _, e := range entries {
			name := e.Name()
			if !strings.HasSuffix(name, ".sock") {
				continue
			}
			pid, err := strconv.Atoi(strings.TrimSuffix(name, ".sock"))
			if err != nil {
				continue
			}
			if syscall.Kill(pid, 0) != nil {
				os.Remove(filepath.Join(dir, name))
				continue
			}
			seen[pid] = true
			var mt int64
			if info, err := e.Info(); err == nil {
				mt = info.ModTime().Unix()
			}
			socks = append(socks, socketEntry{pid, filepath.Join(dir, name), mt})
		}
	}

	// Legacy: $TMPDIR/acp-multiplex-<pid>.sock
	tmpdir := os.TempDir()
	if entries, err := os.ReadDir(tmpdir); err == nil {
		for _, e := range entries {
			name := e.Name()
			if !strings.HasPrefix(name, "acp-multiplex-") || !strings.HasSuffix(name, ".sock") {
				continue
			}
			pidStr := strings.TrimSuffix(strings.TrimPrefix(name, "acp-multiplex-"), ".sock")
			pid, err := strconv.Atoi(pidStr)
			if err != nil || seen[pid] {
				continue
			}
			if syscall.Kill(pid, 0) != nil {
				os.Remove(filepath.Join(tmpdir, name))
				continue
			}
			var mt int64
			if info, err := e.Info(); err == nil {
				mt = info.ModTime().Unix()
			}
			socks = append(socks, socketEntry{pid, filepath.Join(tmpdir, name), mt})
		}
	}

	return socks
}

func findSocket(pidStr string) string {
	p := filepath.Join(socketDir(), pidStr+".sock")
	if _, err := os.Stat(p); err == nil {
		return p
	}
	p = filepath.Join(os.TempDir(), "acp-multiplex-"+pidStr+".sock")
	if _, err := os.Stat(p); err == nil {
		return p
	}
	return ""
}

// --- Session probing ---

type sessionInfo struct {
	Pid          int    `json:"pid"`
	SessionID    string `json:"sessionId,omitempty"`
	Title        string `json:"title,omitempty"`
	Cwd          string `json:"cwd,omitempty"`
	Project      string `json:"project,omitempty"`
	BufferName   string `json:"bufferName,omitempty"`
	LastActivity int64  `json:"lastActivity"` // unix timestamp
	// Derived from the replay (see summarizeReplay).
	SessionTitle string `json:"sessionTitle,omitempty"`
	State        string `json:"state,omitempty"` // "permission", "working", "idle"
	LastUser     string `json:"lastUser,omitempty"`
	LastAgent    string `json:"lastAgent,omitempty"`
	Summary      string `json:"summary,omitempty"` // cached two-sentence status (status.go)
	// Resuming: matched to a pending api/resume before its replay names the
	// session (see matchPendingResumes); the history is still loading.
	Resuming bool `json:"resuming,omitempty"`
	// From the daemon's agent-shell buffer (dl/phone-sessions), when Emacs answers.
	Harness string `json:"harness,omitempty"`
}

func handleSessions(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	// The expensive part (dialing every socket and reading its replay) runs
	// in the background refresher (sessions.go); the request only enriches
	// the cached probe with pending-resume matches, titles and summaries.
	sessions := cachedProbe()
	if bufs, ok := cachedEmacsSessions(); ok {
		sessions = joinEmacsSessions(sessions, bufs)
	}
	matchPendingResumes(r.Context(), sessions)
	fillHermesTitles(r.Context(), sessions)
	attachSessionSummaries(r.Context(), sessions)
	noteSessionTurns(sessions)
	rememberLive(sessions)

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{"sessions": sessions})
}

// probeAll probes every acp-multiplex socket in parallel; sockets that do
// not answer before ctx ends are reported with pid and mtime only.
func probeAll(ctx context.Context) []sessionInfo {
	return probeSockets(ctx, discoverSockets())
}

// probeSockets probes the given sockets in parallel; sockets that do not
// answer before ctx ends are reported with pid and mtime only.
var (
	probeMu       sync.Mutex
	probeInflight = map[int]bool{}        // pid -> a probe is running
	probeLate     = map[int]sessionInfo{} // pid -> result of a probe that outran its ctx
	probeLast     = map[int]time.Time{}   // pid -> when its last probe finished
	probeSlow     = map[int]bool{}        // pid -> its last probe took over a second
)

const probeSlowEvery = time.Minute

func probeSockets(ctx context.Context, socks []socketEntry) []sessionInfo {
	type result struct {
		info sessionInfo
		ok   bool
	}

	var wg sync.WaitGroup
	results := make([]result, len(socks))

	finish := func(info sessionInfo, sock socketEntry) sessionInfo {
		info.LastActivity = sock.mtime
		// A turn driven from another client (Emacs) leaves no turn
		// end in the replay; silent this long, it is not working.
		if info.State == "working" && info.LastActivity > 0 && time.Now().Unix()-info.LastActivity > staleWorkingSecs {
			info.State = "idle"
		}
		return info
	}
	for i, s := range socks {
		idx := i
		sock := s
		// One probe per socket at a time: a huge replay can take longer than
		// ctx, and starting another on every refresh piled up decoders.
		probeMu.Lock()
		if late, ok := probeLate[sock.pid]; ok {
			delete(probeLate, sock.pid)
			probeMu.Unlock()
			results[idx] = result{info: late, ok: true}
			continue
		}
		// A slow replay (seconds to decode) is re-read at most once a
		// minute; Emacs supplies its live state in between (emacssessions.go).
		if probeInflight[sock.pid] || time.Since(probeLast[sock.pid]) < probeSlowEvery && probeSlow[sock.pid] {
			probeMu.Unlock()
			continue
		}
		probeInflight[sock.pid] = true
		probeMu.Unlock()
		wg.Add(1)
		go func() {
			defer wg.Done()
			done := make(chan sessionInfo, 1)
			go func() {
				t0 := time.Now()
				info := finish(probeSocket(sock.path, sock.pid), sock)
				probeMu.Lock()
				delete(probeInflight, sock.pid)
				probeLast[sock.pid] = time.Now()
				probeSlow[sock.pid] = time.Since(t0) > time.Second
				probeMu.Unlock()
				done <- info
			}()
			select {
			case info := <-done:
				results[idx] = result{info: info, ok: true}
			case <-ctx.Done():
				// Timed out: keep the cached row (ok=false) and let the probe
				// finish in the background; its result lands next refresh.
				go func() {
					info := <-done
					probeMu.Lock()
					probeLate[sock.pid] = info
					probeMu.Unlock()
				}()
			}
		}()
	}
	wg.Wait()

	var sessions []sessionInfo
	for _, res := range results {
		if res.ok {
			sessions = append(sessions, res.info)
		}
	}

	return sessions
}

func probeSocket(sockPath string, pid int) sessionInfo {
	info := sessionInfo{Pid: pid}

	info.Cwd = processCwd(pid)
	if info.Cwd != "" {
		info.Project = projectFromCwd(info.Cwd)
	}

	conn, err := net.DialTimeout("unix", sockPath, 500*time.Millisecond)
	if err != nil {
		return info
	}
	defer conn.Close()

	// Read the whole replay burst: it ends when the socket goes idle.
	// The overall deadline bounds very long histories.
	overall := time.Now().Add(1500 * time.Millisecond)
	var lines [][]byte
	var data []byte
	buf := make([]byte, 256*1024)
	for {
		idle := time.Now().Add(200 * time.Millisecond)
		if idle.After(overall) {
			idle = overall
		}
		conn.SetReadDeadline(idle)
		n, err := conn.Read(buf)
		if n > 0 {
			data = append(data, buf[:n]...)
			for {
				nl := bytes.IndexByte(data, '\n')
				if nl < 0 {
					break
				}
				if nl > 0 {
					lines = append(lines, append([]byte(nil), data[:nl]...))
				}
				data = data[nl+1:]
			}
		}
		if err != nil || time.Now().After(overall) {
			break
		}
	}
	summarizeReplay(&info, lines)
	if info.Cwd == "" && info.BufferName != "" {
		if cwd := emacsBufferCwd(pid, info.BufferName); cwd != "" {
			info.Cwd = cwd
			info.Project = projectFromCwd(cwd)
		}
	}
	return info
}

// cwdCache remembers session working directories by pid. On hosts where
// /proc/<pid>/cwd is unreadable, the cwd comes from the agent-shell
// buffer's default-directory in Emacs.
var (
	cwdCacheMu sync.Mutex
	cwdCache   = map[int]string{}
)

func cachedCwd(pid int) string {
	cwdCacheMu.Lock()
	defer cwdCacheMu.Unlock()
	return cwdCache[pid]
}

func emacsBufferCwd(pid int, bufferName string) string {
	if c := cachedCwd(pid); c != "" {
		return c
	}
	if !validBufferName.MatchString(bufferName) {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	expr := fmt.Sprintf(`(let ((b (get-buffer %s))) (and b (expand-file-name (buffer-local-value 'default-directory b))))`, elispString(bufferName))
	out, err := runEmacs(ctx, expr)
	if err != nil {
		return ""
	}
	v := strings.TrimSpace(string(out))
	if v == "nil" || !strings.HasPrefix(v, `"`) {
		return ""
	}
	v = strings.TrimSuffix(strings.Trim(v, `"`), "/")
	if !filepath.IsAbs(v) {
		return ""
	}
	cwdCacheMu.Lock()
	cwdCache[pid] = v
	cwdCacheMu.Unlock()
	return v
}

// summarizeReplay derives dashboard facts from a session's replay: names,
// whether the agent is mid-turn, whether a permission request is waiting
// on the user, and short previews of the last exchange.
// staleWorkingSecs: a "working" session silent this long is shown idle.
const staleWorkingSecs = 10 * 60

func summarizeReplay(info *sessionInfo, lines [][]byte) {
	busy := false
	pendingPerm := false
	var agentText strings.Builder
	for _, line := range lines {
		var msg struct {
			ID     json.RawMessage `json:"id"`
			Result json.RawMessage `json:"result"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if json.Unmarshal(line, &msg) != nil {
			continue
		}
		if msg.Method != "session/request_permission" {
			pendingPerm = false
		}
		switch {
		case msg.Method == "acp-multiplex/meta":
			var meta struct {
				Name string `json:"name"`
			}
			if json.Unmarshal(msg.Params, &meta) == nil && meta.Name != "" {
				info.BufferName = meta.Name
			}
		case msg.Method == "session/request_permission":
			// acp-multiplex replays an unanswered permission last; answered
			// ones are followed by more updates, which clear this flag.
			pendingPerm = true
		case msg.Method == "session/update":
			var p struct {
				SessionID string `json:"sessionId"`
				Update    struct {
					Kind    string          `json:"sessionUpdate"`
					Title   string          `json:"title"`
					Content json.RawMessage `json:"content"`
				} `json:"update"`
			}
			if json.Unmarshal(msg.Params, &p) != nil {
				continue
			}
			if info.SessionID == "" && p.SessionID != "" {
				// session/resume and session/load answers carry no sessionId;
				// the replayed updates do.
				info.SessionID = p.SessionID
			}
			u := p.Update
			switch u.Kind {
			case "session_info_update":
				if u.Title != "" {
					info.SessionTitle = u.Title
				}
			case "user_message_chunk":
				if t := contentText(u.Content); t != "" {
					info.LastUser = truncateRunes(t, 160)
				}
				busy = true
				agentText.Reset()
			case "agent_message_chunk":
				agentText.WriteString(contentText(u.Content))
				busy = true
			case "tool_call", "tool_call_update":
				busy = true
			case "turn_complete":
				busy = false
			case "available_commands_update":
				// Hermes sends this right after session/new, load and resume;
				// a resumed session's replayed history ends here, with no
				// turn_complete, and must not read as a running turn.
				busy = false
			}
		case msg.Result != nil:
			var res struct {
				AgentInfo *struct {
					Title string `json:"title"`
					Name  string `json:"name"`
				} `json:"agentInfo"`
				SessionID  string `json:"sessionId"`
				Cwd        string `json:"cwd"`
				StopReason string `json:"stopReason"`
			}
			if json.Unmarshal(msg.Result, &res) != nil {
				continue
			}
			if res.AgentInfo != nil {
				info.Title = res.AgentInfo.Title
				if info.Title == "" {
					info.Title = res.AgentInfo.Name
				}
			}
			if res.SessionID != "" {
				info.SessionID = res.SessionID
			}
			if res.Cwd != "" {
				info.Cwd = res.Cwd
				info.Project = projectFromCwd(info.Cwd)
			}
			if res.StopReason != "" {
				busy = false
			}
		}
	}
	if t := strings.TrimSpace(agentText.String()); t != "" {
		info.LastAgent = truncateRunes(lastParagraph(t), 200)
	}
	switch {
	case pendingPerm:
		info.State = "permission"
	case busy:
		info.State = "working"
	case len(lines) > 0:
		info.State = "idle"
	}
}

func contentText(raw json.RawMessage) string {
	var c struct {
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &c) == nil {
		return c.Text
	}
	return ""
}

func lastParagraph(s string) string {
	parts := strings.Split(strings.TrimSpace(s), "\n\n")
	return strings.TrimSpace(parts[len(parts)-1])
}

func truncateRunes(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}

func processCwd(pid int) string {
	// Try /proc/<pid>/cwd first (Linux)
	if target, err := os.Readlink(fmt.Sprintf("/proc/%d/cwd", pid)); err == nil {
		return target
	}
	// Fall back to lsof (macOS)
	out, err := command("lsof", "-a", "-d", "cwd", "-p", strconv.Itoa(pid), "-Fn").Output()
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(out), "\n") {
		if strings.HasPrefix(line, "n/") {
			return line[1:]
		}
	}
	return ""
}

// --- Reverse call handlers ---

// handleReverseCall checks if a JSON line from the socket is a reverse call
// (fs/read_text_file, fs/write_text_file) that we can handle locally.
// Returns the JSON-RPC response to send back, or nil if not a handled method.
func handleReverseCall(line []byte) []byte {
	var env struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
		Params json.RawMessage `json:"params"`
	}
	if json.Unmarshal(line, &env) != nil || env.Method == "" || env.ID == nil {
		return nil
	}

	switch env.Method {
	case "fs/read_text_file":
		return handleFsRead(env.ID, env.Params)
	case "fs/write_text_file":
		return handleFsWrite(env.ID, env.Params)
	default:
		return nil
	}
}

func handleFsRead(id json.RawMessage, params json.RawMessage) []byte {
	var p struct {
		Path  string `json:"path"`
		Line  *int   `json:"line"`
		Limit *int   `json:"limit"`
	}
	if json.Unmarshal(params, &p) != nil || p.Path == "" {
		return jsonRPCError(id, -32602, "invalid params")
	}

	data, err := os.ReadFile(p.Path)
	if err != nil {
		return jsonRPCError(id, -32000, err.Error())
	}

	content := string(data)

	// Handle line/limit offset (1-based line numbers)
	if p.Line != nil || p.Limit != nil {
		lines := strings.Split(content, "\n")
		start := 0
		if p.Line != nil && *p.Line > 1 {
			start = *p.Line - 1
		}
		if start > len(lines) {
			start = len(lines)
		}
		lines = lines[start:]
		if p.Limit != nil && *p.Limit < len(lines) {
			lines = lines[:*p.Limit]
		}
		content = strings.Join(lines, "\n")
	}

	resp, _ := json.Marshal(map[string]interface{}{
		"jsonrpc": "2.0",
		"id":      id,
		"result":  map[string]string{"content": content},
	})
	return resp
}

func handleFsWrite(id json.RawMessage, params json.RawMessage) []byte {
	var p struct {
		Path    string `json:"path"`
		Content string `json:"content"`
	}
	if json.Unmarshal(params, &p) != nil || p.Path == "" {
		return jsonRPCError(id, -32602, "invalid params")
	}

	if err := os.WriteFile(p.Path, []byte(p.Content), 0644); err != nil {
		return jsonRPCError(id, -32000, err.Error())
	}

	resp, _ := json.Marshal(map[string]interface{}{
		"jsonrpc": "2.0",
		"id":      id,
		"result":  map[string]interface{}{},
	})
	return resp
}

func jsonRPCError(id json.RawMessage, code int, message string) []byte {
	resp, _ := json.Marshal(map[string]interface{}{
		"jsonrpc": "2.0",
		"id":      id,
		"error":   map[string]interface{}{"code": code, "message": message},
	})
	return resp
}

// --- WebSocket bridge ---

// bridgeWebSocket connects to the proxy socket and bridges to the browser.
// Reads the replay, keeping only responses and the last N notifications,
// then forwards live traffic.
func bridgeWebSocket(ws *websocket.Conn, sockPath string) {
	// Tell the app the replay starts now and will end with replay_end, so it
	// does not have to guess the end from a pause (compacting a big replay
	// or a slow link both pause longer than its quiet timer).
	websocket.Message.Send(ws, replayBeginMsg)
	conn, err := net.Dial("unix", sockPath)
	if err != nil {
		log.Printf("ws: connect to %s: %v", sockPath, err)
		errMsg := fmt.Sprintf(`{"jsonrpc":"2.0","id":null,"error":{"code":-32000,"message":"Connection failed","data":{"details":"%s"}}}`, strings.ReplaceAll(err.Error(), `"`, `\"`))
		websocket.Message.Send(ws, errMsg)
		ws.Close()
		return
	}
	defer conn.Close()

	// Read the replay into memory using a short idle timeout to detect
	// when the replay burst is done (no explicit end marker from the proxy).
	var responses [][]byte
	var notifications [][]byte

	buf := make([]byte, 0, 64*1024)
	tmp := make([]byte, 256*1024)

	for {
		// Short deadline: if no data arrives within 150ms, replay is done.
		conn.SetDeadline(time.Now().Add(150 * time.Millisecond))
		n, err := conn.Read(tmp)
		if n > 0 {
			buf = append(buf, tmp[:n]...)
			for {
				nl := bytes.IndexByte(buf, '\n')
				if nl < 0 {
					break
				}
				line := make([]byte, nl)
				copy(line, buf[:nl])
				buf = buf[nl+1:]
				if len(line) == 0 {
					continue
				}
				if bytes.Contains(line, []byte(`"result"`)) || bytes.Contains(line, []byte(`"error"`)) {
					responses = append(responses, line)
				} else {
					notifications = append(notifications, line)
				}
			}
		}
		if err != nil {
			break // timeout or EOF — replay is done
		}
	}

	conn.SetDeadline(time.Time{})

	// Send the replay: all responses, then the notifications compacted
	// (merged tool update runs, trimmed payloads; see replaycompact.go).
	rawCount := len(notifications)
	notifications = compactReplay(notifications)
	if rawCount != len(notifications) {
		log.Printf("ws: replay compacted %d -> %d notifications", rawCount, len(notifications))
	}
	for _, line := range responses {
		websocket.Message.Send(ws, string(line))
	}
	for _, line := range notifications {
		websocket.Message.Send(ws, string(line))
	}

	websocket.Message.Send(ws, replayEndMsg)
	log.Printf("ws: replay %d responses + %d notifications",
		len(responses), len(notifications))

	// Bridge live traffic
	var once sync.Once
	closeAll := func() {
		ws.Close()
		conn.Close()
	}

	go func() {
		defer once.Do(closeAll)
		for {
			var msg string
			if err := websocket.Message.Receive(ws, &msg); err != nil {
				if err != io.EOF {
					log.Printf("ws recv: %v", err)
				}
				return
			}
			conn.Write([]byte(msg))
			conn.Write([]byte("\n"))
		}
	}()

	func() {
		defer once.Do(closeAll)
		// forwardOrHandle checks if a line is a reverse call we handle locally.
		// If so, sends the response back to the socket. Otherwise forwards to browser.
		forwardOrHandle := func(line []byte) {
			if resp := handleReverseCall(line); resp != nil {
				conn.Write(resp)
				conn.Write([]byte("\n"))
				return
			}
			websocket.Message.Send(ws, string(line))
		}
		// Flush leftover bytes from replay read
		for {
			nl := bytes.IndexByte(buf, '\n')
			if nl < 0 {
				break
			}
			if nl > 0 {
				forwardOrHandle(buf[:nl])
			}
			buf = buf[nl+1:]
		}
		for {
			n, err := conn.Read(tmp)
			if err != nil {
				if err != io.EOF {
					log.Printf("ws sock read: %v", err)
				}
				return
			}
			buf = append(buf, tmp[:n]...)
			for {
				nl := bytes.IndexByte(buf, '\n')
				if nl < 0 {
					break
				}
				if nl > 0 {
					forwardOrHandle(buf[:nl])
				}
				buf = buf[nl+1:]
			}
		}
	}()
}

// --- File browser ---

// allowedRoots returns the cwd of each active session.
func allowedRoots() []string {
	socks := discoverSockets()
	seen := map[string]bool{}
	var roots []string
	for _, s := range socks {
		cwd := processCwd(s.pid)
		if cwd == "" {
			cwd = cachedCwd(s.pid)
		}
		if cwd != "" && !seen[cwd] {
			seen[cwd] = true
			roots = append(roots, cwd)
		}
	}
	return roots
}

// isUnderRoots checks if absPath is under one of the allowed roots.
// Resolves symlinks to prevent traversal via symlinked directories.
func isUnderRoots(absPath string, roots []string) bool {
	resolved, err := filepath.EvalSymlinks(absPath)
	if err != nil {
		return false
	}
	for _, root := range roots {
		rootResolved, err := filepath.EvalSymlinks(root)
		if err != nil {
			continue
		}
		rootResolved = filepath.Clean(rootResolved) + string(filepath.Separator)
		if strings.HasPrefix(resolved+string(filepath.Separator), rootResolved) {
			return true
		}
	}
	return false
}

type fileEntry struct {
	Name  string `json:"name"`
	IsDir bool   `json:"isDir"`
	Size  int64  `json:"size,omitempty"`
}

func handleFileList(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req struct {
		Path       string `json:"path"`
		ShowHidden bool   `json:"showHidden"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "invalid request body", http.StatusBadRequest)
		return
	}
	dirPath := req.Path
	if dirPath == "" {
		dirPath = "."
	}

	absPath, err := filepath.Abs(dirPath)
	if err != nil {
		http.Error(w, "invalid path", http.StatusBadRequest)
		return
	}

	if !isUnderRoots(absPath, allowedRoots()) {
		http.Error(w, "path not allowed", http.StatusForbidden)
		return
	}

	entries, err := os.ReadDir(absPath)
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}

	showHidden := req.ShowHidden
	var files []fileEntry
	for _, e := range entries {
		name := e.Name()
		if !showHidden && strings.HasPrefix(name, ".") {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		fe := fileEntry{Name: name, IsDir: e.IsDir()}
		if !e.IsDir() {
			fe.Size = info.Size()
		}
		files = append(files, fe)
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{
		"path":  absPath,
		"files": files,
	})
}

func handleFileRead(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req struct {
		Path string `json:"path"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "invalid request body", http.StatusBadRequest)
		return
	}
	filePath := req.Path
	if filePath == "" {
		http.Error(w, "path required", http.StatusBadRequest)
		return
	}

	absPath, err := filepath.Abs(filePath)
	if err != nil {
		http.Error(w, "invalid path", http.StatusBadRequest)
		return
	}

	if !isUnderRoots(absPath, allowedRoots()) {
		http.Error(w, "path not allowed", http.StatusForbidden)
		return
	}

	info, err := os.Stat(absPath)
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	if info.IsDir() {
		http.Error(w, "path is a directory", http.StatusBadRequest)
		return
	}
	if info.Size() > 1024*1024 {
		http.Error(w, "file too large", http.StatusRequestEntityTooLarge)
		return
	}

	data, err := os.ReadFile(absPath)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{
		"path":    absPath,
		"content": string(data),
	})
}
