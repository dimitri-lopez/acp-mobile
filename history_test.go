package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// makeStateDB writes a tiny Hermes-shaped state.db (the columns history
// reads, plus the external-content FTS5 table Hermes keeps) and points the
// history code at it.
func makeStateDB(t *testing.T, now time.Time) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "state.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ts := func(ago time.Duration) float64 { return float64(now.Add(-ago).Unix()) }
	stmts := []string{
		`CREATE TABLE sessions (id TEXT PRIMARY KEY, source TEXT NOT NULL, created_source TEXT, title TEXT,
		  cwd TEXT, started_at REAL NOT NULL, last_activity_at REAL, message_count INTEGER DEFAULT 0,
		  hidden INTEGER NOT NULL DEFAULT 0)`,
		`CREATE TABLE messages (id INTEGER PRIMARY KEY, session_id TEXT NOT NULL, role TEXT NOT NULL,
		  content TEXT, tool_name TEXT, tool_calls TEXT, timestamp REAL NOT NULL)`,
		`CREATE VIEW messages_fts_src AS SELECT id, content, tool_name, tool_calls FROM messages`,
		`CREATE VIRTUAL TABLE messages_fts USING fts5(content, tool_name, tool_calls,
		  content='messages_fts_src', content_rowid='id')`,
	}
	for _, s := range stmts {
		if _, err := db.Exec(s); err != nil {
			t.Fatalf("%s: %v", s, err)
		}
	}
	sessions := []struct {
		id, source, created, title, cwd string
		ago                             time.Duration
		count, hidden                   int
	}{
		{"20261212_114318_8cfbed0b", "discord", "discord", "Yoga", "", 10 * time.Minute, 4, 0},
		{"local-4a9281bb63bb746b4a216b3cb51ac5e962464b171112e1678a3e7d209115122f", "local", "acp", "", "/tmp", 2 * time.Hour, 2, 0},
		{"20261201_000000_cafe0001", "cron", "cron", "Nightly job", "", time.Minute, 2, 0},
		{"20261130_185825_25251523", "discord", "discord", "Embers-preprint figures", "", 48 * time.Hour, 2, 0},
		{"20261129_000000_aaaa0000", "discord", "discord", "Hidden one", "", 72 * time.Hour, 2, 1},
	}
	for _, s := range sessions {
		var title interface{}
		if s.title != "" {
			title = s.title
		}
		if _, err := db.Exec(`INSERT INTO sessions VALUES (?,?,?,?,?,?,?,?,?)`, s.id, s.source, s.created, title, s.cwd,
			ts(s.ago+time.Hour), ts(s.ago), s.count, s.hidden); err != nil {
			t.Fatal(err)
		}
	}
	msgs := []struct {
		sid, role, content string
		ago                time.Duration
	}{
		{"20261212_114318_8cfbed0b", "user", "[dimitril] yoga plan for the week", 20 * time.Minute},
		{"20261212_114318_8cfbed0b", "assistant", "Here is a pomegranate-themed yoga plan.", 19 * time.Minute},
		{"20261212_114318_8cfbed0b", "tool", "tool output mentioning Recensa", 18 * time.Minute},
		{"20261212_114318_8cfbed0b", "assistant", "", 11 * time.Minute},
		{"20261130_185825_25251523", "assistant", "", 47 * time.Hour},
		{"local-4a9281bb63bb746b4a216b3cb51ac5e962464b171112e1678a3e7d209115122f", "user", "Compare Hermes workflows with omp", 3 * time.Hour},
		{"local-4a9281bb63bb746b4a216b3cb51ac5e962464b171112e1678a3e7d209115122f", "assistant", "Recensa is the reader **app**.", 2 * time.Hour},
		{"20261201_000000_cafe0001", "user", "pomegranate cron", 2 * time.Minute},
		{"20261130_185825_25251523", "user", "figure for the paper", 49 * time.Hour},
		{"20261130_185825_25251523", "assistant", "done", 48 * time.Hour},
	}
	for _, m := range msgs {
		if _, err := db.Exec(`INSERT INTO messages (session_id, role, content, timestamp) VALUES (?,?,?,?)`,
			m.sid, m.role, m.content, ts(m.ago)); err != nil {
			t.Fatal(err)
		}
	}
	// An assistant message whose only match is in tool_calls must not count.
	if _, err := db.Exec(`UPDATE messages SET tool_calls = '[{"args":"pomegranate"}]' WHERE content = '' AND session_id = '20261130_185825_25251523'`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO messages_fts(messages_fts) VALUES('rebuild')`); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ACP_MOBILE_HERMES_DB", path)
	t.Setenv("ACP_MOBILE_OMP_DIRS", filepath.Join(t.TempDir(), "omp-none"))
	// Never probe real acp-multiplex sockets from tests.
	rememberLive([]sessionInfo{{Pid: 4242, SessionID: "local-4a9281bb63bb746b4a216b3cb51ac5e962464b171112e1678a3e7d209115122f"}})
	liveAt = time.Now().Add(time.Hour)
	t.Cleanup(func() { liveAt = time.Time{}; liveInfos = nil })
	return path
}

func TestPreviewKeepsNewlines(t *testing.T) {
	path := makeStateDB(t, time.Now())
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	const id = "20261218_123456_9abc0000"
	now := float64(time.Now().Unix())
	if _, err := db.Exec(`INSERT INTO sessions VALUES (?, 'local', 'acp', 'Multi-line prompt', '/tmp', ?, ?, 3, 0)`,
		id, now-120, now); err != nil {
		t.Fatal(err)
	}
	body := "Thread: mobile UI pass 2\n\n- first item\n- second item\n\nUse `code` here and a **bold** word."
	if _, err := db.Exec(`INSERT INTO messages (session_id, role, content, timestamp) VALUES (?, 'user', ?, ?)`,
		id, body, now-60); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO messages (session_id, role, content, timestamp) VALUES (?, 'assistant', ?, ?)`,
		id, "Working on it.", now); err != nil {
		t.Fatal(err)
	}
	_, msgs, err := queryHermesPreview(context.Background(), db, id)
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) == 0 || msgs[0].Role != "user" {
		t.Fatalf("preview messages = %+v", msgs)
	}
	got := msgs[0].Text
	if !strings.Contains(got, "\n") {
		t.Fatalf("newlines collapsed in preview message: %q", got)
	}
	if !strings.Contains(got, "- first item\n- second item") {
		t.Errorf("markdown list items merged: %q", got)
	}
}

func TestValidHermesID(t *testing.T) {
	good := []string{"20261212_114318_8cfbed0b", "20261212_155257_a76206",
		"local-4a9281bb63bb746b4a216b3cb51ac5e962464b171112e1678a3e7d209115122f"}
	bad := []string{"", "20261212_114318", "local-", "local-XYZ", "20261212_114318_8cfbed0b\n", "../etc/passwd",
		`20261212_114318_8cfbed0b") (shell-command "x`, "local-4a92 81bb63bb746b", "omp:omp-neu/-/x.jsonl"}
	for _, s := range good {
		if !validHermesID.MatchString(s) {
			t.Errorf("rejected %q", s)
		}
	}
	for _, s := range bad {
		if validHermesID.MatchString(s) {
			t.Errorf("accepted %q", s)
		}
	}
}

func TestFtsQuery(t *testing.T) {
	cases := map[string]string{
		"pomegranate":           `content : ("pomegranate"*)`,
		"yoga plan":             `content : ("yoga" "plan"*)`,
		`a" OR content:x NEAR(`: `content : ("a" "OR" "content" "x" "NEAR"*)`,
		"*** ()":                "",
		"émile":                 `content : ("émile"*)`,
	}
	for in, want := range cases {
		if got := ftsQuery(in); got != want {
			t.Errorf("ftsQuery(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestParseHistoryQuery(t *testing.T) {
	hq := parseHistoryQuery(url.Values{"q": {"  hi "}, "limit": {"500"}, "offset": {"-3"}, "all": {"1"}, "agent": {"x"}})
	if hq.Q != "hi" || hq.Limit != 100 || hq.Offset != 0 || !hq.All || hq.Agent != "" {
		t.Fatalf("got %+v", hq)
	}
	if d := parseHistoryQuery(url.Values{}); d.Limit != 30 {
		t.Fatalf("default limit %d", d.Limit)
	}
}

func TestQueryHermesHistory(t *testing.T) {
	now := time.Now()
	path := makeStateDB(t, now)
	db, err := openStateDB(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()

	items, err := queryHermesHistory(ctx, db, historyQuery{Limit: 30}, now)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, it := range items {
		ids = append(ids, it.ID[:14])
	}
	// Newest first; cron and hidden left out.
	if got := strings.Join(ids, ","); got != "20261212_11431,local-4a9281bb,20261130_18582" {
		t.Fatalf("order = %s", got)
	}
	y := items[0]
	if !y.Warn || y.WarnMinutes != 10 || y.SourceLabel != "Discord" || y.LastUser != "yoga plan for the week" ||
		y.LastAgent != "Here is a pomegranate-themed yoga plan." || !y.Resumable {
		t.Errorf("yoga item = %+v", y)
	}
	l := items[1]
	if l.Title != "Compare Hermes workflows with omp" || l.SourceLabel != "Emacs" || l.Cwd != "/tmp" || l.Warn {
		t.Errorf("local item = %+v", l)
	}

	all, _ := queryHermesHistory(ctx, db, historyQuery{Limit: 30, All: true}, now)
	if len(all) != 5 {
		t.Errorf("all=1 gave %d items", len(all))
	}
	page, _ := queryHermesHistory(ctx, db, historyQuery{Limit: 1, Offset: 1}, now)
	if len(page) != 1 || page[0].ID != l.ID {
		t.Errorf("page = %+v", page)
	}

	// Full text: assistant text matches, tool output and cron do not.
	hits, err := queryHermesHistory(ctx, db, historyQuery{Q: "pomegranate", Limit: 30}, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 1 || hits[0].ID != "20261212_114318_8cfbed0b" || hits[0].MatchRole != "assistant" ||
		!strings.Contains(hits[0].Match, "«pomegranate»") {
		t.Errorf("pomegranate hits = %+v", hits)
	}
	hits, _ = queryHermesHistory(ctx, db, historyQuery{Q: "recens", Limit: 30}, now)
	if len(hits) != 1 || !strings.HasPrefix(hits[0].ID, "local-") {
		t.Errorf("prefix search hits = %+v", hits)
	}
	// Title match without any message hit.
	hits, _ = queryHermesHistory(ctx, db, historyQuery{Q: "preprint", Limit: 30}, now)
	if len(hits) != 1 || hits[0].ID != "20261130_185825_25251523" || hits[0].Match != "" {
		t.Errorf("title hits = %+v", hits)
	}
	// FTS syntax in the query is quoted, not executed.
	if _, err := queryHermesHistory(ctx, db, historyQuery{Q: `NEAR( "x OR`, Limit: 30}, now); err != nil {
		t.Errorf("hostile query errored: %v", err)
	}
	if hits, err := queryHermesHistory(ctx, db, historyQuery{Q: "%%%", Limit: 30}, now); err != nil || len(hits) != 0 {
		t.Errorf("punctuation query = %v %v", hits, err)
	}
}

func TestOpenStateDBIsReadOnly(t *testing.T) {
	path := makeStateDB(t, time.Now())
	db, err := openStateDB(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`DELETE FROM sessions`); err == nil {
		t.Fatal("write through read-only handle succeeded")
	}
}

func TestHistoryHandlers(t *testing.T) {
	makeStateDB(t, time.Now())
	historyDBMu.Lock()
	historyDB = nil
	historyDBMu.Unlock()

	rec := httptest.NewRecorder()
	handleHistory(rec, httptest.NewRequest(http.MethodGet, "/api/history?q=yoga", nil))
	if rec.Code != 200 {
		t.Fatalf("history %d %s", rec.Code, rec.Body)
	}
	var resp struct {
		Hermes []historyItem `json:"hermes"`
		Omp    []historyItem `json:"omp"`
	}
	json.Unmarshal(rec.Body.Bytes(), &resp)
	if len(resp.Hermes) != 1 || resp.Hermes[0].Title != "Yoga" || resp.Omp == nil {
		t.Fatalf("history resp = %s", rec.Body)
	}

	rec = httptest.NewRecorder()
	handleHistory(rec, httptest.NewRequest(http.MethodGet, "/api/history", nil))
	json.Unmarshal(rec.Body.Bytes(), &resp)
	var live *historyItem
	for i := range resp.Hermes {
		if resp.Hermes[i].Live {
			live = &resp.Hermes[i]
		}
	}
	if live == nil || live.LivePid != 4242 || !strings.HasPrefix(live.ID, "local-") {
		t.Errorf("live marker missing: %s", rec.Body)
	}

	rec = httptest.NewRecorder()
	handleHistoryPreview(rec, httptest.NewRequest(http.MethodGet, "/api/history/preview?id=20261212_114318_8cfbed0b", nil))
	var pv struct {
		Session  historyItem      `json:"session"`
		Messages []previewMessage `json:"messages"`
	}
	json.Unmarshal(rec.Body.Bytes(), &pv)
	if rec.Code != 200 || len(pv.Messages) != 2 || pv.Messages[0].Role != "user" || pv.Messages[1].Role != "assistant" || !pv.Session.Warn {
		t.Errorf("preview %d %s", rec.Code, rec.Body)
	}
	for _, id := range []string{"nope", "20261212_114318_8cfbed0b'--", ""} {
		rec = httptest.NewRecorder()
		handleHistoryPreview(rec, httptest.NewRequest(http.MethodGet, "/api/history/preview?id="+url.QueryEscape(id), nil))
		if rec.Code != 400 {
			t.Errorf("preview %q = %d", id, rec.Code)
		}
	}
	rec = httptest.NewRecorder()
	handleHistoryPreview(rec, httptest.NewRequest(http.MethodGet, "/api/history/preview?id=20991212_114318_deadbeef", nil))
	if rec.Code != 404 {
		t.Errorf("unknown id = %d", rec.Code)
	}
}

func TestHandleResume(t *testing.T) {
	makeStateDB(t, time.Now())
	historyDBMu.Lock()
	historyDB = nil
	historyDBMu.Unlock()
	var exprs []string
	stubEmacs(t, func(e string) (string, error) { exprs = append(exprs, e); return "t", nil })

	for body, code := range map[string]int{
		`{"id":"x"}`: 400,
		`{"id":"20261212_114318_8cfbed0b\") (kill-emacs) (\""}`: 400,
		`{"id":"omp:omp-neu/-src-x/a.jsonl"}`:                   501,
		`not json`:                                              400,
		`{"id":"20991212_114318_deadbeef"}`:                     404,
	} {
		if rec := postJSON(handleResume, body); rec.Code != code {
			t.Errorf("resume %s = %d %s", body, rec.Code, rec.Body)
		}
	}
	if len(exprs) != 0 {
		t.Fatalf("emacs called for invalid ids: %v", exprs)
	}

	// Already live: no second shell.
	rec := postJSON(handleResume, `{"id":"local-4a9281bb63bb746b4a216b3cb51ac5e962464b171112e1678a3e7d209115122f"}`)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"pid":4242`) || len(exprs) != 0 {
		t.Errorf("live resume = %d %s (%d emacs calls)", rec.Code, rec.Body, len(exprs))
	}

	rec = postJSON(handleResume, `{"id":"20261212_114318_8cfbed0b"}`)
	// First the phone command layer (absent in this stub), then the fallback elisp.
	if rec.Code != 200 || len(exprs) != 2 || !strings.Contains(exprs[0], `"dl/phone-session-resume"`) {
		t.Fatalf("resume = %d %s %v", rec.Code, rec.Body, exprs)
	}
	e := exprs[1]
	home, _ := os.UserHomeDir()
	for _, want := range []string{"run-at-time 0 nil", ":session-id id", "(agent-shell-session-strategy 'new)",
		`"20261212_114318_8cfbed0b"`, elispString(home), "save-window-excursion", "condition-case",
		"(require 'agent-shell)", "(dl/agent-session-ensure id 'hermes dir)",
		"(agent-shell-session-restore-verbosity 'last)", "(setq-local agent-shell-session-restore-verbosity 'last)"} {
		if !strings.Contains(e, want) {
			t.Errorf("resume elisp lacks %q:\n%s", want, e)
		}
	}
}

func TestOmpListing(t *testing.T) {
	root := filepath.Join(t.TempDir(), "omp-neu")
	dir := filepath.Join(root, "-src-marginal-filter")
	sub := filepath.Join(dir, "2026-12-03T14-36-59-381Z_01a2")
	os.MkdirAll(sub, 0755)
	main := filepath.Join(dir, "2026-12-03T14-36-59-381Z_01a2.jsonl")
	lines := []string{
		`{"type":"title","v":1,"title":"\udb80\ude15 REPORT: reporting model","source":"user"}`,
		`{"type":"session","version":3,"id":"01a2","timestamp":"2026-12-03T14:36:59.381Z","cwd":"/home/u/src/marginal-filter"}`,
		`{"type":"message","timestamp":"2026-12-03T14:37:33.337Z","message":{"role":"user","content":[{"type":"text","text":"How does the reporting model work?"}]}}`,
		`{"type":"message","timestamp":"2026-12-03T14:37:40.000Z","message":{"role":"assistant","content":[{"type":"thinking","thinking":"hmm"},{"type":"text","text":"It **delays** reports."},{"type":"toolCall","name":"read"}]}}`,
		`{"type":"message","timestamp":"2026-12-03T14:37:41.000Z","message":{"role":"toolResult","content":[{"type":"text","text":"file"}]}}`,
	}
	os.WriteFile(main, []byte(strings.Join(lines, "\n")+"\n"), 0644)
	os.WriteFile(filepath.Join(sub, "Subagent.jsonl"), []byte(lines[0]+"\n"), 0644)
	t.Setenv("ACP_MOBILE_OMP_DIRS", root)

	items := listOmpSessions()
	if len(items) != 1 {
		t.Fatalf("omp items = %+v", items)
	}
	it := items[0]
	if it.Title != "REPORT: reporting model" || it.Cwd != "/home/u/src/marginal-filter" || it.Resumable ||
		it.Group != "omp · p14s" || it.ID != "omp:omp-neu/-src-marginal-filter/2026-12-03T14-36-59-381Z_01a2.jsonl" {
		t.Errorf("omp item = %+v", it)
	}
	if got := filterOmp(items, "reporting"); len(got) != 1 {
		t.Errorf("filter: %v", got)
	}
	if got := filterOmp(items, "zzz"); len(got) != 0 {
		t.Errorf("filter zzz: %v", got)
	}

	rec := httptest.NewRecorder()
	handleHistoryPreview(rec, httptest.NewRequest(http.MethodGet, "/api/history/preview?id="+url.QueryEscape(it.ID), nil))
	var pv struct {
		Messages []previewMessage `json:"messages"`
	}
	json.Unmarshal(rec.Body.Bytes(), &pv)
	if rec.Code != 200 || len(pv.Messages) != 2 || pv.Messages[1].Text != "It **delays** reports." {
		t.Errorf("omp preview %d %s", rec.Code, rec.Body)
	}
	for _, bad := range []string{"omp:omp-neu/../x.jsonl", "omp:omp-neu/-src/../../etc.jsonl", "omp:other/-x/a.jsonl"} {
		if _, ok := ompPathFromID(bad); ok {
			t.Errorf("accepted %q", bad)
		}
	}
	if ompCwdFromDir("-src-acp-mobile") != "~/src/acp/mobile" || ompCwdFromDir("-") != "~" {
		t.Error("ompCwdFromDir")
	}
}

func TestSummarizeReplaySessionIDFromUpdates(t *testing.T) {
	var info sessionInfo
	summarizeReplay(&info, [][]byte{
		[]byte(`{"jsonrpc":"2.0","id":1,"result":{"modes":{}}}`),
		[]byte(`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"20261212_114318_8cfbed0b","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"hi"}}}}`),
	})
	if info.SessionID != "20261212_114318_8cfbed0b" {
		t.Fatalf("sessionId = %q", info.SessionID)
	}
}

func TestSummarizeReplayResumedSessionIsIdle(t *testing.T) {
	var info sessionInfo
	summarizeReplay(&info, [][]byte{
		[]byte(`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"local-aa","update":{"sessionUpdate":"user_message_chunk","content":{"type":"text","text":"ping"}}}}`),
		[]byte(`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"local-aa","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"pong"}}}}`),
		[]byte(`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"local-aa","update":{"sessionUpdate":"available_commands_update","availableCommands":[]}}}`),
	})
	if info.State != "idle" || info.LastAgent != "pong" {
		t.Fatalf("state = %q, lastAgent = %q", info.State, info.LastAgent)
	}
}

func TestMatchPendingResumes(t *testing.T) {
	pendingMu.Lock()
	pendingResumes = map[string]time.Time{}
	pendingMu.Unlock()
	calls := 0
	stubEmacs(t, func(e string) (string, error) {
		calls++
		if strings.Contains(e, `"local-abc"`) {
			return `"Hermes Agent @ x"`, nil
		}
		return "nil", nil
	})
	infos := []sessionInfo{{Pid: 1, BufferName: "Hermes Agent @ x"}, {Pid: 2, SessionID: "other", BufferName: "B"}}

	// No pending resume: Emacs is not asked.
	matchPendingResumes(context.Background(), infos)
	if calls != 0 || infos[0].SessionID != "" {
		t.Fatalf("matched without a pending resume: %+v (%d calls)", infos[0], calls)
	}

	notePendingResume("local-abc")
	notePendingResume("local-zzz")
	matchPendingResumes(context.Background(), infos)
	if infos[0].SessionID != "local-abc" || !infos[0].Resuming || infos[1].SessionID != "other" {
		t.Fatalf("not matched: %+v %+v", infos[0], infos[1])
	}

	// Once the replay names the session, the pending entry goes away.
	calls = 0
	matchPendingResumes(context.Background(), []sessionInfo{{Pid: 1, SessionID: "local-abc"}, {Pid: 3, BufferName: "C"}})
	pendingMu.Lock()
	_, abc := pendingResumes["local-abc"]
	_, zzz := pendingResumes["local-zzz"]
	pendingMu.Unlock()
	if abc || !zzz || calls != 1 {
		t.Errorf("pending after match: abc=%v zzz=%v calls=%d", abc, zzz, calls)
	}

	// Expired entries are dropped without asking Emacs.
	pendingMu.Lock()
	pendingResumes["local-zzz"] = time.Now().Add(-pendingResumeTTL - time.Second)
	pendingMu.Unlock()
	calls = 0
	matchPendingResumes(context.Background(), []sessionInfo{{Pid: 3, BufferName: "C"}})
	if calls != 0 {
		t.Errorf("asked Emacs for an expired resume")
	}
	if e := resumeBufferElisp(`a"b`); !strings.Contains(e, `"a\"b"`) || !strings.Contains(e, "agent-shell-links--strict-resume-session-id") {
		t.Errorf("resumeBufferElisp = %s", e)
	}
}
