package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	_ "modernc.org/sqlite"
)

// --- History: past Hermes sessions from ~/.hermes/state.db (read-only) ---
//
// state.db belongs to Hermes. It is opened with mode=ro and query_only, so
// nothing here can write to it. Search uses the FTS5 table Hermes keeps
// (messages_fts), with the user's words quoted so no FTS syntax gets through.

// validHermesID accepts the two Hermes session id shapes: gateway ids
// (20261212_114318_8cfbed0b) and local ACP/TUI ids (local-<hex>).
var validHermesID = regexp.MustCompile(`^(?:\d{8}_\d{6}_[0-9a-f]{4,16}|local-[0-9a-f]{16,64})$`)

// hiddenSources are left out of history unless all=1 is given.
var hiddenSources = []string{"cron", "subagent", "tool"}

// warnWindow: a Discord thread active this recently gets a warn flag, since
// resuming it from Emacs too can split its history.
const warnWindow = 30 * time.Minute

func stateDBPath() string {
	if p := os.Getenv("ACP_MOBILE_HERMES_DB"); p != "" {
		return p
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".hermes", "state.db")
}

// openStateDB opens a Hermes state.db strictly read-only.
func openStateDB(path string) (*sql.DB, error) {
	if _, err := os.Stat(path); err != nil {
		return nil, err
	}
	u := url.URL{Scheme: "file", Path: path}
	q := url.Values{}
	q.Set("mode", "ro")
	q.Add("_pragma", "query_only(1)")
	q.Add("_pragma", "busy_timeout(3000)")
	u.RawQuery = q.Encode()
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(8)
	// Recycle connections: a connection stuck on a lock or an old snapshot
	// must not keep the pool exhausted for the life of the process.
	db.SetConnMaxLifetime(time.Minute)
	db.SetConnMaxIdleTime(30 * time.Second)
	return db, nil
}

var (
	historyDBMu sync.Mutex
	historyDB   *sql.DB
	historyPath string
)

// resetHistoryDB drops the shared handle after a timeout so the next request
// opens a fresh pool instead of queueing behind stuck connections.
func resetHistoryDB() {
	historyDBMu.Lock()
	old := historyDB
	historyDB, historyPath = nil, ""
	historyDBMu.Unlock()
	if old != nil {
		go old.Close()
	}
}

func handleDBStats(w http.ResponseWriter, r *http.Request) {
	historyDBMu.Lock()
	db := historyDB
	historyDBMu.Unlock()
	if db == nil {
		writeJSON(w, map[string]string{"db": "closed"})
		return
	}
	s := db.Stats()
	writeJSON(w, map[string]interface{}{"open": s.OpenConnections, "inUse": s.InUse, "idle": s.Idle,
		"waitCount": s.WaitCount, "waitMs": s.WaitDuration.Milliseconds(), "maxLifetimeClosed": s.MaxLifetimeClosed})
}

func getHistoryDB() (*sql.DB, error) {
	historyDBMu.Lock()
	defer historyDBMu.Unlock()
	p := stateDBPath()
	if historyDB != nil && historyPath == p {
		return historyDB, nil
	}
	db, err := openStateDB(p)
	if err != nil {
		return nil, err
	}
	if historyDB != nil {
		historyDB.Close()
	}
	historyDB, historyPath = db, p
	return db, nil
}

type historyItem struct {
	ID          string  `json:"id"`
	Agent       string  `json:"agent"` // "hermes" or "omp"
	Group       string  `json:"group"` // display group: "Hermes", "omp · p14s"
	Title       string  `json:"title"`
	Source      string  `json:"source"`      // raw source (discord, local, acp, ...)
	SourceLabel string  `json:"sourceLabel"` // chip text: Discord, Emacs, CLI ...
	Cwd         string  `json:"cwd,omitempty"`
	Project     string  `json:"project,omitempty"` // project name for the by-project view
	Started     float64 `json:"started"`
	LastActive  float64 `json:"lastActive"`
	Messages    int     `json:"messages"`
	LastUser    string  `json:"lastUser,omitempty"`
	LastAgent   string  `json:"lastAgent,omitempty"`
	Summary     string  `json:"summary,omitempty"`   // cached two-sentence status (status.go)
	Match       string  `json:"match,omitempty"`     // FTS snippet of the matching message
	MatchRole   string  `json:"matchRole,omitempty"` // role of that message
	Live        bool    `json:"live,omitempty"`
	LivePid     int     `json:"livePid,omitempty"`
	Warn        bool    `json:"warn,omitempty"` // Discord thread active within warnWindow
	WarnMinutes int     `json:"warnMinutes"`
	Resumable   bool    `json:"resumable"`
	Note        string  `json:"note,omitempty"`
}

type historyQuery struct {
	Q       string
	Limit   int
	Offset  int
	All     bool
	Oneshot bool   // include one-shot/test sessions (hidden by default)
	Agent   string // "", "hermes", "omp"
}

// parseHistoryQuery reads q/limit/offset/all/agent with sane bounds.
func parseHistoryQuery(v url.Values) historyQuery {
	hq := historyQuery{Q: strings.TrimSpace(v.Get("q")), Limit: 30}
	if len(hq.Q) > 200 {
		hq.Q = hq.Q[:200]
	}
	if n, err := strconv.Atoi(v.Get("limit")); err == nil && n > 0 {
		hq.Limit = n
	}
	if hq.Limit > 100 {
		hq.Limit = 100
	}
	if n, err := strconv.Atoi(v.Get("offset")); err == nil && n > 0 {
		hq.Offset = n
	}
	hq.All = v.Get("all") == "1" || v.Get("all") == "true"
	hq.Oneshot = v.Get("oneshot") == "1" || v.Get("oneshot") == "true"
	switch a := v.Get("agent"); a {
	case "hermes", "omp":
		hq.Agent = a
	}
	return hq
}

// ftsQuery turns free text into a safe FTS5 query: each word becomes a
// quoted phrase (AND-ed), the last one a prefix match. Returns "" when the
// text has no searchable characters.
func ftsQuery(q string) string {
	words := strings.FieldsFunc(q, func(r rune) bool {
		return !(r == '_' || r == '-' || r == '.' || r == '\'' || isWordRune(r))
	})
	var parts []string
	for _, w := range words {
		w = strings.Trim(w, "-.'")
		if w == "" {
			continue
		}
		parts = append(parts, `"`+strings.ReplaceAll(w, `"`, `""`)+`"`)
	}
	if len(parts) == 0 {
		return ""
	}
	if len(parts) > 8 {
		parts = parts[:8]
	}
	parts[len(parts)-1] += "*"
	// Only the message text: tool_calls JSON would match without a snippet.
	return "content : (" + strings.Join(parts, " ") + ")"
}

func isWordRune(r rune) bool {
	return r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r > 127
}

// likePattern escapes q for LIKE ... ESCAPE '\'.
func likePattern(q string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return "%" + r.Replace(q) + "%"
}

func sourceLabel(source, created string) string {
	switch {
	case source == "discord":
		return "Discord"
	case source == "acp" || created == "acp":
		return "Emacs"
	case source == "oneshot" || source == "cli" || created == "cli":
		return "CLI"
	case source == "tui" || created == "tui":
		return "TUI"
	case created == "desktop":
		return "Desktop"
	case source == "cron":
		return "Cron"
	case source == "subagent":
		return "Subagent"
	case source == "":
		return "Hermes"
	}
	return strings.ToUpper(source[:1]) + source[1:]
}

var speakerPrefix = regexp.MustCompile(`^\[[^\]\n]{1,40}\]\s+`)

// mdMarks drops the markdown emphasis and code marks that read as noise in
// a one-line snippet.
var mdMarks = strings.NewReplacer("**", "", "__", "", "`", "")

// privateUse matches Nerd Font icons (Unicode private use areas) that omp
// puts in titles; the web fonts have no glyphs for them.
var privateUse = regexp.MustCompile(`[\x{E000}-\x{F8FF}\x{F0000}-\x{FFFFD}\x{100000}-\x{10FFFD}]`)

func cleanTitle(s string) string {
	return stripTitleVerb(strings.TrimSpace(strings.Join(strings.Fields(privateUse.ReplaceAllString(s, "")), " ")))
}

// Title verbs the auto-titler prefixes to a session ("Resume embers preprint
// work from P14s"); they say nothing about the session, so displayed titles
// drop them (display only, the stored titles are untouched).
var titleVerb = regexp.MustCompile(`(?i)^(resume|continue|read|open)\s+(\S.*)$`)

// stripTitleVerb drops one leading Resume/Continue/Read/Open from a title
// and capitalises what follows.
func stripTitleVerb(s string) string {
	m := titleVerb.FindStringSubmatch(s)
	if m == nil {
		return s
	}
	rest := strings.TrimSpace(m[2])
	if rest == "" {
		return s
	}
	r, size := utf8.DecodeRuneInString(rest)
	if unicode.IsLower(r) {
		rest = string(unicode.ToUpper(r)) + rest[size:]
	}
	return rest
}

// snippetText squeezes whitespace, drops a "[name] " gateway prefix and
// truncates to n runes.
func snippetText(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	s = speakerPrefix.ReplaceAllString(s, "")
	s = mdMarks.Replace(s)
	return truncateRunes(s, n)
}

// truncateRunesNL truncates to n runes but keeps newlines and inner
// whitespace, so preview message text renders markdown lists and code fences
// as written. Only leading/trailing whitespace is trimmed (titles and
// one-line snippets stay collapsed via snippetText).
func truncateRunesNL(s string, n int) string {
	s = strings.TrimSpace(s)
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}

const historySelect = `
SELECT s.id, COALESCE(s.title, ''), COALESCE(s.source, ''), COALESCE(s.created_source, ''),
       COALESCE(s.cwd, ''), s.started_at, COALESCE(s.last_activity_at, s.started_at),
       COALESCE(s.message_count, 0),
       COALESCE((SELECT substr(m.content, 1, 400) FROM messages m
                 WHERE m.session_id = s.id AND m.role = 'user' AND COALESCE(m.content, '') <> ''
                 ORDER BY m.timestamp ASC, m.id ASC LIMIT 1), ''),
       COALESCE((SELECT substr(m.content, 1, 400) FROM messages m
                 WHERE m.session_id = s.id AND m.role = 'user' AND COALESCE(m.content, '') <> ''
                 ORDER BY m.timestamp DESC, m.id DESC LIMIT 1), ''),
       COALESCE((SELECT substr(m.content, 1, 400) FROM messages m
                 WHERE m.session_id = s.id AND m.role = 'assistant' AND COALESCE(m.content, '') <> ''
                 ORDER BY m.timestamp DESC, m.id DESC LIMIT 1), '')`

// queryHermesHistory lists sessions newest first; with hq.Q it keeps only
// sessions whose title or any user/assistant message matches, and reports
// the best-matching message.
func queryHermesHistory(ctx context.Context, db *sql.DB, hq historyQuery, now time.Time) ([]historyItem, error) {
	var where []string
	var args []interface{}
	if !hq.All {
		ph := make([]string, len(hiddenSources))
		for i, s := range hiddenSources {
			ph[i] = "?"
			args = append(args, s)
		}
		where = append(where, "s.source NOT IN ("+strings.Join(ph, ",")+")",
			"COALESCE(s.hidden, 0) = 0", "COALESCE(s.message_count, 0) > 0")
	}
	if !hq.Oneshot {
		// One-shot (`hermes chat --oneshot`) and test runs stay out of the
		// list unless the user asks for them.
		where = append(where, "COALESCE(s.source, '') <> 'oneshot'", "COALESCE(s.created_source, '') <> 'oneshot'")
	}
	query := historySelect
	var with string
	if hq.Q != "" {
		fq := ftsQuery(hq.Q)
		// raw is materialized (ORDER BY + LIMIT) so snippet()/bm25() run in
		// a plain FTS query; hits keeps the best-ranked message per session.
		with = `WITH raw AS (
  SELECT rowid AS mid, snippet(messages_fts, 0, '«', '»', '…', 14) AS snip, bm25(messages_fts) AS rank
  FROM messages_fts WHERE messages_fts MATCH ? ORDER BY rank LIMIT 3000
), hits AS (
  SELECT m.session_id AS sid, m.role AS role, r.snip AS snip, MIN(r.rank) AS rank
  FROM raw r JOIN messages m ON m.id = r.mid
  WHERE m.role IN ('user', 'assistant')
  GROUP BY m.session_id
)
`
		if fq == "" {
			// Nothing tokenizable (e.g. punctuation only): match no message.
			with = strings.Replace(with, "WHERE messages_fts MATCH ?", "WHERE 0 AND ? IS NOT NULL", 1)
		}
		args = append([]interface{}{fq}, args...)
		query += `, COALESCE(h.snip, ''), COALESCE(h.role, '')
FROM sessions s LEFT JOIN hits h ON h.sid = s.id`
		where = append(where, `(h.sid IS NOT NULL OR s.title LIKE ? ESCAPE '\')`)
		args = append(args, likePattern(hq.Q))
	} else {
		query += `, '', ''
FROM sessions s`
	}
	if len(where) > 0 {
		query += "\nWHERE " + strings.Join(where, " AND ")
	}
	query = with + query + "\nORDER BY COALESCE(s.last_activity_at, s.started_at) DESC, s.started_at DESC\nLIMIT ? OFFSET ?"
	args = append(args, hq.Limit, hq.Offset)

	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []historyItem
	for rows.Next() {
		var it historyItem
		var created, firstUser, lastUser, lastAgent, snip, role string
		if err := rows.Scan(&it.ID, &it.Title, &it.Source, &created, &it.Cwd, &it.Started, &it.LastActive,
			&it.Messages, &firstUser, &lastUser, &lastAgent, &snip, &role); err != nil {
			return nil, err
		}
		it.Agent, it.Group = "hermes", "Hermes"
		it.SourceLabel = sourceLabel(it.Source, created)
		it.Project = projectFromCwd(it.Cwd)
		it.Title = cleanTitle(it.Title)
		if it.Title == "" {
			it.Title = snippetText(firstUser, 80)
		}
		if it.Title == "" {
			it.Title = "(untitled)"
		}
		it.LastUser = snippetText(lastUser, 160)
		it.LastAgent = snippetText(lastAgent, 200)
		if snip != "" {
			it.Match = snippetText(snip, 220)
			it.MatchRole = role
		}
		it.Resumable = validHermesID.MatchString(it.ID)
		if it.Source == "discord" {
			age := now.Sub(time.Unix(int64(it.LastActive), 0))
			if age >= 0 && age < warnWindow {
				it.Warn = true
				it.WarnMinutes = int(age.Minutes())
			}
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

type previewMessage struct {
	Role string  `json:"role"`
	Text string  `json:"text"`
	Time float64 `json:"time"`
}

const previewMessages = 12
const previewMaxRunes = 4000

// queryHermesPreview returns the last few user/assistant messages, oldest first.
func queryHermesPreview(ctx context.Context, db *sql.DB, id string) (historyItem, []previewMessage, error) {
	var it historyItem
	var created string
	err := db.QueryRowContext(ctx, `SELECT s.id, COALESCE(s.title, ''), COALESCE(s.source, ''), COALESCE(s.created_source, ''),
       COALESCE(s.cwd, ''), s.started_at, COALESCE(s.last_activity_at, s.started_at), COALESCE(s.message_count, 0)
FROM sessions s WHERE s.id = ?`, id).Scan(&it.ID, &it.Title, &it.Source, &created, &it.Cwd, &it.Started, &it.LastActive, &it.Messages)
	if err != nil {
		return it, nil, err
	}
	it.Agent, it.Group = "hermes", "Hermes"
	it.SourceLabel = sourceLabel(it.Source, created)
	it.Resumable = true
	rows, err := db.QueryContext(ctx, `SELECT role, content, timestamp FROM messages
WHERE session_id = ? AND role IN ('user', 'assistant') AND COALESCE(content, '') <> ''
ORDER BY timestamp DESC, id DESC LIMIT ?`, id, previewMessages)
	if err != nil {
		return it, nil, err
	}
	defer rows.Close()
	var msgs []previewMessage
	for rows.Next() {
		var m previewMessage
		if err := rows.Scan(&m.Role, &m.Text, &m.Time); err != nil {
			return it, nil, err
		}
		m.Text = truncateRunesNL(m.Text, previewMaxRunes)
		msgs = append(msgs, m)
	}
	for i, j := 0, len(msgs)-1; i < j; i, j = i+1, j-1 {
		msgs[i], msgs[j] = msgs[j], msgs[i]
	}
	it.Title = cleanTitle(it.Title)
	if it.Title == "" {
		for _, m := range msgs {
			if m.Role == "user" {
				it.Title = snippetText(m.Text, 80)
				break
			}
		}
	}
	return it, msgs, rows.Err()
}

// --- Live markers ---

// liveCache remembers the last /api/sessions probe so history can mark live
// sessions without re-probing every socket on each page.
var (
	liveMu    sync.Mutex
	liveAt    time.Time
	liveInfos []sessionInfo
)

func rememberLive(infos []sessionInfo) {
	liveMu.Lock()
	liveInfos, liveAt = infos, time.Now()
	liveMu.Unlock()
}

// liveSessionPids maps live session ids to their socket pids, re-probing
// when the cache is older than maxAge.
func liveSessionPids(ctx context.Context, maxAge time.Duration) map[string]int {
	liveMu.Lock()
	fresh := time.Since(liveAt) < maxAge
	infos := liveInfos
	liveMu.Unlock()
	if !fresh {
		pctx, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		infos = probeAll(pctx)
		rememberLive(infos)
	}
	m := map[string]int{}
	for _, s := range infos {
		if s.SessionID != "" {
			m[s.SessionID] = s.Pid
		}
	}
	return m
}

// --- pending resumes ---
//
// A resumed session's socket appears (with its buffer name) within a few
// hundred ms, but its session id only shows up once Hermes has started and
// begun streaming the loaded history, seconds later. To let the phone open
// the chat at once, api/sessions matches socket and id through Emacs while a
// resume is pending: the buffer that is resuming id (agent-shell's session
// id, or the strict-resume mark set by dl/agent-session-ensure) names the
// socket.

const pendingResumeTTL = 3 * time.Minute

var (
	pendingMu      sync.Mutex
	pendingResumes = map[string]time.Time{}
)

func notePendingResume(id string) {
	pendingMu.Lock()
	pendingResumes[id] = time.Now()
	pendingMu.Unlock()
}

// resumeBufferElisp returns the name of the agent-shell buffer resuming id, or nil.
func resumeBufferElisp(id string) string {
	return fmt.Sprintf(`(let ((id %s))
  (and (fboundp 'agent-shell-buffers)
       (seq-some (lambda (b)
                   (with-current-buffer b
                     (and (or (equal (map-nested-elt agent-shell--state '(:session :id)) id)
                              (and (boundp 'agent-shell-links--strict-resume-session-id)
                                   (equal agent-shell-links--strict-resume-session-id id)))
                          (buffer-name b))))
                 (agent-shell-buffers))))`, elispString(id))
}

// matchPendingResumes fills in SessionID (and Resuming) for the socket of a
// session still loading after api/resume. Sessions whose id is already known
// clear their pending entry; Emacs is asked only while an unnamed socket and
// a pending resume both exist.
func matchPendingResumes(ctx context.Context, infos []sessionInfo) {
	pendingMu.Lock()
	var ids []string
	for id, at := range pendingResumes {
		if time.Since(at) > pendingResumeTTL {
			delete(pendingResumes, id)
			continue
		}
		found := false
		for _, s := range infos {
			if s.SessionID == id {
				found = true
				break
			}
		}
		if found {
			delete(pendingResumes, id)
		} else {
			ids = append(ids, id)
		}
	}
	pendingMu.Unlock()
	if len(ids) == 0 {
		return
	}
	unnamed := map[string]int{}
	for i, s := range infos {
		if s.SessionID == "" && s.BufferName != "" {
			unnamed[s.BufferName] = i
		}
	}
	if len(unnamed) == 0 {
		return
	}
	sort.Strings(ids)
	for _, id := range ids {
		ectx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
		out, err := runEmacs(ectx, resumeBufferElisp(id))
		cancel()
		if err != nil {
			return
		}
		name, err := strconv.Unquote(strings.TrimSpace(string(out)))
		if err != nil {
			continue
		}
		if i, ok := unnamed[name]; ok {
			infos[i].SessionID = id
			infos[i].Resuming = true
			delete(unnamed, name)
		}
	}
}

// --- omp history (p14s backup, read-only) ---

type ompRoot struct{ Dir, Profile string }

func ompRoots() []ompRoot {
	if v := os.Getenv("ACP_MOBILE_OMP_DIRS"); v != "" {
		var rs []ompRoot
		for _, d := range filepath.SplitList(v) {
			rs = append(rs, ompRoot{d, filepath.Base(d)})
		}
		return rs
	}
	home, _ := os.UserHomeDir()
	base := filepath.Join(home, "Dropbox", "agent-sessions", "p14s")
	return []ompRoot{{filepath.Join(base, "omp-neu"), "omp-neu"}, {filepath.Join(base, "omp-personal"), "omp-personal"}}
}

// ompID is the id exposed for an omp session: "omp:<profile>/<dir>/<file>".
var validOmpID = regexp.MustCompile(`^omp:(omp-[a-z0-9-]+)/(-[\w.@+-]*)/([\w.:-]+\.jsonl)$`)

type ompEntry struct {
	item  historyItem
	mtime time.Time
	size  int64
}

var (
	ompMu    sync.Mutex
	ompCache = map[string]ompEntry{}
)

// ompCwdFromDir reverses omp's directory naming: "-src-marginal-filter" is
// ~/src/marginal-filter. Dashes inside names are ambiguous, so this is a
// best effort label; the session header's cwd wins when present.
func ompCwdFromDir(dir string) string {
	if dir == "-" {
		return "~"
	}
	return "~/" + strings.ReplaceAll(strings.TrimPrefix(dir, "-"), "-", "/")
}

// scanOmpHeader reads the title, cwd and first user text from the top of an
// omp session file without loading the whole file.
func scanOmpHeader(path string) (title, cwd, firstUser string, msgs int, err error) {
	f, err := os.Open(path)
	if err != nil {
		return
	}
	defer f.Close()
	dec := json.NewDecoder(f)
	for i := 0; i < 400; i++ {
		var line struct {
			Type    string `json:"type"`
			Title   string `json:"title"`
			Cwd     string `json:"cwd"`
			Message *struct {
				Role    string          `json:"role"`
				Content json.RawMessage `json:"content"`
			} `json:"message"`
		}
		if e := dec.Decode(&line); e != nil {
			break
		}
		switch line.Type {
		case "title":
			if title == "" {
				title = line.Title
			}
		case "title_change":
			if line.Title != "" {
				title = line.Title
			}
		case "session":
			cwd = line.Cwd
		case "message":
			if line.Message != nil && (line.Message.Role == "user" || line.Message.Role == "assistant") {
				msgs++
				if firstUser == "" && line.Message.Role == "user" {
					firstUser = ompText(line.Message.Content)
				}
			}
		}
		if title != "" && cwd != "" && firstUser != "" {
			break
		}
	}
	return
}

// ompText joins the text parts of an omp message content array.
func ompText(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &parts) != nil {
		return ""
	}
	var b strings.Builder
	for _, p := range parts {
		if p.Type == "text" && p.Text != "" {
			if b.Len() > 0 {
				b.WriteString("\n\n")
			}
			b.WriteString(p.Text)
		}
	}
	return b.String()
}

// listOmpSessions lists top-level omp session files (dir/<session>.jsonl);
// subagent files live one level deeper, in a directory named after their
// parent session, and are skipped.
func listOmpSessions() []historyItem {
	var out []historyItem
	seen := map[string]bool{}
	for _, root := range ompRoots() {
		dirs, err := os.ReadDir(root.Dir)
		if err != nil {
			continue
		}
		for _, d := range dirs {
			if !d.IsDir() {
				continue
			}
			files, err := os.ReadDir(filepath.Join(root.Dir, d.Name()))
			if err != nil {
				continue
			}
			for _, f := range files {
				if f.IsDir() || !strings.HasSuffix(f.Name(), ".jsonl") {
					continue
				}
				fi, err := f.Info()
				if err != nil {
					continue
				}
				id := "omp:" + root.Profile + "/" + d.Name() + "/" + f.Name()
				if !validOmpID.MatchString(id) {
					continue
				}
				seen[id] = true
				ompMu.Lock()
				e, ok := ompCache[id]
				ompMu.Unlock()
				if !ok || !e.mtime.Equal(fi.ModTime()) || e.size != fi.Size() {
					path := filepath.Join(root.Dir, d.Name(), f.Name())
					title, cwd, first, _, _ := scanOmpHeader(path)
					if cwd == "" {
						cwd = ompCwdFromDir(d.Name())
					}
					started := fi.ModTime()
					if ts, err := time.Parse("2006-01-02T15-04-05.000Z", strings.SplitN(f.Name(), "_", 2)[0]); err == nil {
						started = ts
					}
					t := cleanTitle(title)
					if t == "" {
						t = snippetText(first, 80)
					}
					if t == "" {
						t = "(untitled)"
					}
					e = ompEntry{mtime: fi.ModTime(), size: fi.Size(), item: historyItem{
						ID: id, Agent: "omp", Group: "omp · p14s", Title: t, Source: root.Profile,
						SourceLabel: strings.TrimPrefix(root.Profile, "omp-"), Cwd: cwd, Project: projectFromCwd(cwd),
						Started: float64(started.Unix()), LastActive: float64(fi.ModTime().Unix()),
						LastUser:  snippetText(first, 160),
						Resumable: false, Note: "resume via p14s: coming next",
					}}
					ompMu.Lock()
					ompCache[id] = e
					ompMu.Unlock()
				}
				out = append(out, e.item)
			}
		}
	}
	ompMu.Lock()
	for id := range ompCache {
		if !seen[id] {
			delete(ompCache, id)
		}
	}
	ompMu.Unlock()
	sort.Slice(out, func(i, j int) bool { return out[i].LastActive > out[j].LastActive })
	return out
}

func filterOmp(items []historyItem, q string) []historyItem {
	if q == "" {
		return items
	}
	ql := strings.ToLower(q)
	var out []historyItem
	for _, it := range items {
		if strings.Contains(strings.ToLower(it.Title+" "+it.Cwd+" "+it.LastUser), ql) {
			out = append(out, it)
		}
	}
	return out
}

func ompPathFromID(id string) (string, bool) {
	m := validOmpID.FindStringSubmatch(id)
	if m == nil {
		return "", false
	}
	for _, r := range ompRoots() {
		if r.Profile == m[1] {
			p := filepath.Join(r.Dir, m[2], m[3])
			if filepath.Dir(filepath.Dir(p)) != filepath.Clean(r.Dir) {
				return "", false
			}
			return p, true
		}
	}
	return "", false
}

// ompPreview reads the last user/assistant text messages of an omp session.
func ompPreview(path string) ([]previewMessage, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	dec := json.NewDecoder(f)
	var ring []previewMessage
	for {
		var line struct {
			Type      string `json:"type"`
			Timestamp string `json:"timestamp"`
			Message   *struct {
				Role    string          `json:"role"`
				Content json.RawMessage `json:"content"`
			} `json:"message"`
		}
		if err := dec.Decode(&line); err != nil {
			break
		}
		if line.Type != "message" || line.Message == nil || (line.Message.Role != "user" && line.Message.Role != "assistant") {
			continue
		}
		t := strings.TrimSpace(ompText(line.Message.Content))
		if t == "" {
			continue
		}
		var ts float64
		if tm, err := time.Parse(time.RFC3339Nano, line.Timestamp); err == nil {
			ts = float64(tm.UnixMilli()) / 1000
		}
		ring = append(ring, previewMessage{Role: line.Message.Role, Text: truncateRunesNL(t, previewMaxRunes), Time: ts})
		if len(ring) > previewMessages {
			ring = ring[1:]
		}
	}
	return ring, nil
}

// --- Handlers ---

func handleHistory(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	hq := parseHistoryQuery(r.URL.Query())
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()

	resp := map[string]interface{}{"q": hq.Q, "offset": hq.Offset, "limit": hq.Limit}
	var hermes []historyItem
	if hq.Agent != "omp" {
		db, err := getHistoryDB()
		if err != nil {
			resp["hermesError"] = "state.db: " + err.Error()
		} else {
			hermes, err = queryHermesHistory(ctx, db, hq, time.Now())
			if err != nil {
				log.Printf("history: %v (db %+v)", err, db.Stats())
				if errors.Is(err, context.DeadlineExceeded) {
					resetHistoryDB()
				}
				writeJSONError(w, http.StatusInternalServerError, "history query: "+err.Error())
				return
			}
			live := liveSessionPids(ctx, 15*time.Second)
			for i := range hermes {
				if pid, ok := live[hermes[i].ID]; ok {
					hermes[i].Live, hermes[i].LivePid = true, pid
				}
			}
		}
	}
	if hermes == nil {
		hermes = []historyItem{}
	}
	attachHistorySummaries(hermes)
	resp["hermes"] = hermes
	resp["hermesMore"] = len(hermes) == hq.Limit
	if hq.Agent != "hermes" {
		omp := filterOmp(listOmpSessions(), hq.Q)
		total := len(omp)
		lo, hi := hq.Offset, hq.Offset+hq.Limit
		if lo > total {
			lo = total
		}
		if hi > total {
			hi = total
		}
		page := omp[lo:hi]
		if page == nil {
			page = []historyItem{}
		}
		resp["omp"] = page
		resp["ompMore"] = hi < total
		resp["ompTotal"] = total
	}
	writeJSON(w, resp)
}

func handleHistoryPreview(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	id := r.URL.Query().Get("id")
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	switch {
	case validHermesID.MatchString(id):
		db, err := getHistoryDB()
		if err != nil {
			writeJSONError(w, http.StatusServiceUnavailable, "state.db: "+err.Error())
			return
		}
		it, msgs, err := queryHermesPreview(ctx, db, id)
		if err == sql.ErrNoRows {
			writeJSONError(w, http.StatusNotFound, "no such session")
			return
		}
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, err.Error())
			return
		}
		if it.Source == "discord" {
			if age := time.Since(time.Unix(int64(it.LastActive), 0)); age >= 0 && age < warnWindow {
				it.Warn, it.WarnMinutes = true, int(age.Minutes())
			}
		}
		if pid, ok := liveSessionPids(ctx, 15*time.Second)[id]; ok {
			it.Live, it.LivePid = true, pid
		}
		if msgs == nil {
			msgs = []previewMessage{}
		}
		it.Summary = summaryFor(it.ID, it.Messages)
		writeJSON(w, map[string]interface{}{"session": it, "messages": msgs})
	case validOmpID.MatchString(id):
		p, ok := ompPathFromID(id)
		if !ok {
			writeJSONError(w, http.StatusBadRequest, "invalid id")
			return
		}
		var it historyItem
		for _, x := range listOmpSessions() {
			if x.ID == id {
				it = x
			}
		}
		if it.ID == "" {
			writeJSONError(w, http.StatusNotFound, "no such session")
			return
		}
		msgs, err := ompPreview(p)
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, err.Error())
			return
		}
		if msgs == nil {
			msgs = []previewMessage{}
		}
		writeJSON(w, map[string]interface{}{"session": it, "messages": msgs})
	default:
		writeJSONError(w, http.StatusBadRequest, "invalid id")
	}
}

// resumeElisp opens an agent-shell buffer resuming Hermes session id in dir.
// Like spawn, the work is deferred with run-at-time so emacsclient returns at
// once. agent-shell is required first: Doom loads it lazily, so in a fresh
// daemon agent-shell-start is not defined yet. The user's
// dl/agent-session-ensure is preferred: it reuses a live buffer for the
// session, starts in the background (:no-focus) and resumes strictly (a failed
// resume kills the buffer instead of starting a new session). The fallback
// binds agent-shell-session-strategy to 'new so a failed resume can never open
// a session picker in the frameless daemon. Both paths go through the user's
// acp-multiplex advice, so the buffer shows up in /api/sessions.
//
// Phone resumes restore like agent-shell's 'last verbosity: session/load,
// then only the last turn is rendered under a "truncated history" note, so
// a long session lands at once in Emacs too. The let-binding covers the
// synchronous start; the buffer-local value covers the asynchronous
// initialize/load callbacks, which read it in the shell buffer.
func resumeElisp(dir, id string) string {
	return fmt.Sprintf(`(progn
  (run-at-time 0 nil
    (lambda (dir id)
      (condition-case err
          (progn
            (require 'agent-shell)
            (require 'agent-shell-hermes nil t)
            (let* ((default-directory (file-name-as-directory dir))
                   (agent-shell-session-strategy 'new)
                   (agent-shell-session-restore-verbosity 'last)
                   (buf (save-window-excursion
                          (if (fboundp 'dl/agent-session-ensure)
                              (dl/agent-session-ensure id 'hermes dir)
                            (agent-shell-start :config (agent-shell-hermes-make-agent-config)
                                               :session-id id)))))
              ;; The restore runs in process callbacks after this let ends:
              ;; pin the verbosity buffer-locally too.
              (when (buffer-live-p buf)
                (with-current-buffer buf
                  (setq-local agent-shell-session-restore-verbosity 'last)))))
        (error (message "acp-mobile resume failed: %%S" err))))
    %s %s)
  t)`, elispString(dir), elispString(id))
}

func handleResume(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if validOmpID.MatchString(req.ID) {
		writeJSONError(w, http.StatusNotImplemented, "resume via p14s: coming next")
		return
	}
	if !validHermesID.MatchString(req.ID) {
		writeJSONError(w, http.StatusBadRequest, "invalid session id")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()

	// Already open somewhere: hand back the live pid instead of a second shell.
	if pid, ok := liveSessionPids(ctx, 3*time.Second)[req.ID]; ok {
		writeJSON(w, map[string]interface{}{"ok": true, "id": req.ID, "live": true, "pid": pid})
		return
	}

	home, _ := os.UserHomeDir()
	dir := home
	if db, err := getHistoryDB(); err == nil {
		var cwd string
		if db.QueryRowContext(ctx, `SELECT COALESCE(cwd, '') FROM sessions WHERE id = ?`, req.ID).Scan(&cwd) == sql.ErrNoRows {
			writeJSONError(w, http.StatusNotFound, "no such session")
			return
		}
		if cwd != "" && filepath.IsAbs(cwd) && !strings.ContainsAny(cwd, "\x00\n\r") {
			if fi, err := os.Stat(cwd); err == nil && fi.IsDir() {
				dir = filepath.Clean(cwd)
			}
		}
	}
	if _, err := phoneCall(ctx, "dl/phone-session-resume", req.ID, dir); err == nil {
		notePendingResume(req.ID)
		writeJSON(w, map[string]interface{}{"ok": true, "id": req.ID, "cwd": dir, "via": "emacs-command"})
		return
	} else if !errors.Is(err, errNoPhoneAPI) {
		log.Printf("resume: %v", err)
		writeJSONError(w, http.StatusBadGateway, err.Error())
		return
	}
	out, err := runEmacs(ctx, resumeElisp(dir, req.ID))
	if err != nil {
		log.Printf("resume: %v: %s", err, out)
		writeJSONError(w, http.StatusBadGateway, fmt.Sprintf("%v: %s", err, strings.TrimSpace(string(out))))
		return
	}
	notePendingResume(req.ID)
	writeJSON(w, map[string]interface{}{"ok": true, "id": req.ID, "cwd": dir})
}
