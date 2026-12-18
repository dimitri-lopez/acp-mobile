package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"math"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestParseOmpUsagePersonal(t *testing.T) {
	data, err := os.ReadFile("testdata/omp-usage-personal.json")
	if err != nil {
		t.Fatal(err)
	}
	limits, at, err := parseOmpUsage(data)
	if err != nil {
		t.Fatal(err)
	}
	if at != 1797615744146 {
		t.Errorf("fetchedAt = %d", at)
	}
	// Only the Anthropic report counts; opencode-go limits are dropped.
	if len(limits) != 2 {
		t.Fatalf("limits = %+v", limits)
	}
	h5, d7 := limits[0], limits[1]
	if h5.Window != "5h" || h5.Label != "5-hour" || h5.Pct != 11 || h5.ResetsAt != 1797633000000 || h5.DurationMs != 18000000 || h5.Level != 0 {
		t.Errorf("5h = %+v", h5)
	}
	if d7.Window != "7d" || d7.Label != "7-day" || d7.Pct != 28 || d7.ResetsAt != 1797883200000 {
		t.Errorf("7d = %+v", d7)
	}
}

func TestParseOmpUsageNEUWindowNotStarted(t *testing.T) {
	data, err := os.ReadFile("testdata/omp-usage-neu.json")
	if err != nil {
		t.Fatal(err)
	}
	limits, _, err := parseOmpUsage(data)
	if err != nil {
		t.Fatal(err)
	}
	// NEU reports a 5h limit at 0% with no reset time and no 7d limit.
	if len(limits) != 1 || limits[0].Window != "5h" || limits[0].Pct != 0 || limits[0].ResetsAt != 0 {
		t.Fatalf("limits = %+v", limits)
	}
}

func TestParseOmpUsageErrors(t *testing.T) {
	if _, _, err := parseOmpUsage([]byte("not json")); err == nil {
		t.Error("want error for bad JSON")
	}
	if _, _, err := parseOmpUsage([]byte(`{"reports":[{"provider":"opencode-go","limits":[]}]}`)); err == nil {
		t.Error("want error without an anthropic report")
	}
	// used/limit without usedFraction.
	l, _, err := parseOmpUsage([]byte(`{"reports":[{"provider":"anthropic","limits":[{"id":"x","window":{"id":"5h"},"amount":{"used":30,"limit":200}}]}]}`))
	if err != nil || len(l) != 1 || l[0].Pct != 15 {
		t.Errorf("got %+v %v", l, err)
	}
}

func TestUsageLevel(t *testing.T) {
	for pct, want := range map[float64]int{0: 0, 39.9: 0, 40: 1, 59: 1, 60: 2, 79.9: 2, 80: 3, 100: 3} {
		if got := usageLevel(pct); got != want {
			t.Errorf("usageLevel(%v) = %d, want %d", pct, got, want)
		}
	}
}

func approx(a, b float64) bool { return math.Abs(a-b) < 0.05 }

func TestBurnRate(t *testing.T) {
	now := time.UnixMilli(1797620000000)
	ms := func(ago time.Duration) int64 { return now.Add(-ago).UnixMilli() }
	samples := []usageSample{
		{ms(3 * time.Hour), 2}, // outside the lookback
		{ms(60 * time.Minute), 10},
		{ms(30 * time.Minute), 13},
		{ms(0), 16},
	}
	r, ok := burnRate(samples, now, 0)
	if !ok || !approx(r, 6) {
		t.Errorf("rate = %v %v, want 6", r, ok)
	}
	// A window that started 30 minutes ago ignores the older samples.
	r, ok = burnRate(samples, now, ms(30*time.Minute))
	if !ok || !approx(r, 6) {
		t.Errorf("rate since reset = %v %v", r, ok)
	}
	// Too short a span: no rate.
	if _, ok := burnRate(samples[2:], now, ms(5*time.Minute)); ok {
		t.Error("want no rate from one sample")
	}
	// Usage never goes down within a window; a drop (rounding) clamps to 0.
	r, _ = burnRate([]usageSample{{ms(40 * time.Minute), 20}, {ms(0), 19}}, now, 0)
	if r != 0 {
		t.Errorf("negative rate = %v", r)
	}
}

func TestProject(t *testing.T) {
	now := time.UnixMilli(1797620000000)
	ms := func(d time.Duration) int64 { return now.Add(d).UnixMilli() }
	five := int64(5 * time.Hour / time.Millisecond)

	// 20% now, +10%/h, 3h left: hits 100% after 8h — not before reset.
	l := usageLimit{Pct: 20, ResetsAt: ms(3 * time.Hour), DurationMs: five}
	project(&l, []usageSample{{ms(-time.Hour), 10}, {ms(0), 20}}, now)
	if l.RatePerHour == nil || !approx(*l.RatePerHour, 10) || l.RateSource != "1h" {
		t.Fatalf("rate = %+v", l)
	}
	if !approx(*l.ProjectedAtReset, 50) || l.HitsFullAt != 0 {
		t.Errorf("projection = %v hits=%d", *l.ProjectedAtReset, l.HitsFullAt)
	}

	// 70% now, +20%/h, 4h left: hits 100% in 1.5h.
	l = usageLimit{Pct: 70, ResetsAt: ms(4 * time.Hour), DurationMs: five}
	project(&l, []usageSample{{ms(-30 * time.Minute), 60}, {ms(0), 70}}, now)
	if l.HitsFullAt != ms(90*time.Minute) {
		t.Errorf("hitsFullAt = %d, want %d", l.HitsFullAt, ms(90*time.Minute))
	}

	// No series yet: the window average (30% over the 2h since start).
	l = usageLimit{Pct: 30, ResetsAt: ms(3 * time.Hour), DurationMs: five}
	project(&l, nil, now)
	if l.RatePerHour == nil || !approx(*l.RatePerHour, 15) || l.RateSource != "window" {
		t.Errorf("window rate = %+v", l)
	}

	// Window not started (no reset time): nothing.
	l = usageLimit{Pct: 0, DurationMs: five}
	project(&l, nil, now)
	if l.RatePerHour != nil {
		t.Errorf("unstarted window got a rate")
	}
}

func TestAppendSamplePrunes(t *testing.T) {
	now := time.UnixMilli(1797620000000)
	s := []usageSample{{now.Add(-50 * time.Hour).UnixMilli(), 1}, {now.Add(-time.Hour).UnixMilli(), 2}}
	s = appendSample(s, usageSample{now.UnixMilli(), 3}, now)
	if len(s) != 2 || s[0].Pct != 2 || s[1].Pct != 3 {
		t.Errorf("samples = %+v", s)
	}
}

func TestCheckThresholdsOncePerWindow(t *testing.T) {
	th := []int{40, 60}
	reset := int64(1797633000000)
	st := &alertState{}
	steps := []struct {
		pct   float64
		reset int64
		want  int
	}{
		{10, reset, 0},
		{41, reset, 40},
		{45, reset, 0},          // already fired this window
		{41, reset + 60_000, 0}, // reset jitter: same window
		{61, reset, 60},
		{95, reset, 0},
		{5, reset + 5*3600_000, 0}, // new window clears
		{42, reset + 5*3600_000, 40},
		{70, reset + 10*3600_000, 60}, // jump past both: one alert, the highest
		{70, reset + 10*3600_000, 0},
	}
	for i, s := range steps {
		if got := checkThresholds(st, s.pct, s.reset, th); got != s.want {
			t.Errorf("step %d (%v%%): got %d, want %d (state %+v)", i, s.pct, got, s.want, st)
		}
	}
	if len(st.Fired) != 2 {
		t.Errorf("fired = %v", st.Fired)
	}
}

func TestRefreshRecordsAndAlerts(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("ACP_MOBILE_STATE_DIR", dir)
	os.WriteFile(filepath.Join(dir, "config.json"), []byte(`{"usageAlerts":[40,60]}`), 0600)
	now := time.UnixMilli(1797620000000)
	pct := 0.30
	resetAt := now.Add(2 * time.Hour).UnixMilli()
	u := newUsageTracker()
	u.now = func() time.Time { return now }
	u.run = func(ctx context.Context, args []string) ([]byte, error) {
		if strings.Contains(strings.Join(args, " "), "neu") {
			return nil, fmt.Errorf("boom")
		}
		return []byte(fmt.Sprintf(`{"reports":[{"provider":"anthropic","fetchedAt":%d,"limits":[
 {"id":"anthropic:5h","window":{"id":"5h","durationMs":18000000,"resetsAt":%d},"amount":{"usedFraction":%v}}]}]}`,
			now.UnixMilli(), resetAt, pct)), nil
	}
	var sent []string
	u.notify = func(title, body string, prio int) error { sent = append(sent, title+" | "+body); return nil }

	u.refresh(context.Background())
	if len(sent) != 0 {
		t.Fatalf("alert at 30%%: %v", sent)
	}
	now, pct = now.Add(30*time.Minute), 0.42
	u.refresh(context.Background())
	if len(sent) != 1 || !strings.HasPrefix(sent[0], "Claude Personal 5-hour at 42%") || !strings.Contains(sent[0], "24.0%/h") {
		t.Fatalf("sent = %v", sent)
	}
	now = now.Add(5 * time.Minute)
	u.refresh(context.Background())
	if len(sent) != 1 {
		t.Fatalf("repeat alert: %v", sent)
	}
	snap := u.snapshot()
	if len(snap.Pools) != 2 || snap.Pools[0].ID != "personal" || snap.Pools[1].Error == "" || !snap.Stale {
		t.Errorf("snapshot = %+v", snap)
	}
	// State survives a restart: a fresh tracker does not re-alert.
	u2 := newUsageTracker()
	u2.now, u2.run = u.now, u.run
	u2.notify = func(title, body string, prio int) error { sent = append(sent, title); return nil }
	now = now.Add(5 * time.Minute)
	u2.refresh(context.Background())
	if len(sent) != 1 {
		t.Errorf("re-alert after restart: %v", sent)
	}
	if len(u2.history["personal:5h"]) != 4 {
		t.Errorf("history = %+v", u2.history["personal:5h"])
	}
}

func makeUsageDB(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "state.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	stmts := []string{
		`CREATE TABLE sessions (id TEXT PRIMARY KEY, source TEXT NOT NULL, title TEXT, model TEXT,
		  parent_session_id TEXT, system_prompt TEXT, started_at REAL NOT NULL DEFAULT 0)`,
		`CREATE TABLE messages (id INTEGER PRIMARY KEY, session_id TEXT NOT NULL, role TEXT NOT NULL,
		  content TEXT, tool_calls TEXT, timestamp REAL NOT NULL DEFAULT 0, active INTEGER NOT NULL DEFAULT 1)`,
		`CREATE TABLE session_model_usage (session_id TEXT NOT NULL, model TEXT NOT NULL,
		  billing_provider TEXT NOT NULL DEFAULT '', billing_base_url TEXT NOT NULL DEFAULT '',
		  billing_mode TEXT NOT NULL DEFAULT '', task TEXT NOT NULL DEFAULT '',
		  api_call_count INTEGER NOT NULL DEFAULT 0, input_tokens INTEGER NOT NULL DEFAULT 0,
		  output_tokens INTEGER NOT NULL DEFAULT 0, cache_read_tokens INTEGER NOT NULL DEFAULT 0,
		  cache_write_tokens INTEGER NOT NULL DEFAULT 0, reasoning_tokens INTEGER NOT NULL DEFAULT 0,
		  estimated_cost_usd REAL NOT NULL DEFAULT 0, actual_cost_usd REAL NOT NULL DEFAULT 0,
		  cost_status TEXT, cost_source TEXT, first_seen REAL, last_seen REAL)`,
		`INSERT INTO sessions (id, source, title, model, system_prompt) VALUES
		  ('20261217_192738_4c8dd696', 'discord', 'Main thread', 'opus', 'SYSTEMPROMPT'),
		  ('20261218_124320_7e84ec', 'subagent', NULL, 'opus', ''),
		  ('20261218_124320_afce1c', 'subagent', NULL, 'opus', ''),
		  ('20261218_000000_00000001', 'cron', 'Nightly', 'deepseek', '')`,
		`UPDATE sessions SET parent_session_id = '20261217_192738_4c8dd696' WHERE source = 'subagent'`,
		`INSERT INTO messages (session_id, role, content, tool_calls, active) VALUES
		  ('20261217_192738_4c8dd696', 'user', 'aaaaaaaa', NULL, 1),
		  ('20261217_192738_4c8dd696', 'assistant', 'bbbb', 'cccc', 1),
		  ('20261217_192738_4c8dd696', 'assistant', 'compacted away', NULL, 0)`,
		`INSERT INTO session_model_usage VALUES
		  ('20261217_192738_4c8dd696','opus','claude-subscription-directsdk-experimental','','','',255,10395,232297,65885816,1190680,46082,27.39,0,'estimated','provider_cost_api',1797553664.8,1797615811.9),
		  ('20261217_192738_4c8dd696','opus','claude-subscription-directsdk-experimental','','','background_review',74,180,59524,18256638,318393,20799,7.39,0,NULL,NULL,1797553984.8,1797615492.4),
		  ('20261218_124320_7e84ec','opus','claude-subscription-directsdk-experimental','','','',14,376,3214,704299,55452,726,0.48,0,'estimated','',1797615807.1,1797615882.1),
		  ('20261218_124320_afce1c','opus','claude-subscription-directsdk-experimental','','','',14,376,4192,574341,67293,2373,0.54,0.60,'actual','',1797615806.6,1797615875.0),
		  ('20261218_000000_00000001','deepseek-v4.1-flash','opencode-go','','','',3,10,10,0,0,0,0.01,0,'estimated','',1797615000,1797615100)`,
	}
	for _, s := range stmts {
		if _, err := db.Exec(s); err != nil {
			t.Fatalf("%s: %v", s, err)
		}
	}
	t.Setenv("ACP_MOBILE_HERMES_DB", path)
	return path
}

func TestQuerySessionUsage(t *testing.T) {
	path := makeUsageDB(t)
	db, err := openStateDB(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()
	su, err := querySessionUsage(ctx, db, "20261217_192738_4c8dd696")
	if err != nil {
		t.Fatal(err)
	}
	if su.Pool != "personal" || su.Title != "Main thread" || len(su.Rows) != 2 || su.Model != "opus" || su.CostStatus != "estimated" {
		t.Errorf("su = %+v", su)
	}
	if su.Total.Calls != 329 || su.Total.Input != 10575 || su.Total.CacheRead != 84142454 || !approx(su.Total.CostUSD, 34.78) {
		t.Errorf("total = %+v", su.Total)
	}
	// Subagents: actual cost wins over the estimate when present.
	if su.Subagents.Count != 2 || su.Subagents.Calls != 28 || !approx(su.Subagents.CostUSD, 1.08) {
		t.Errorf("subagents = %+v", su.Subagents)
	}
	// (8 + 4 + 4 + 12 system prompt chars) / 4; the inactive message is out.
	if su.ContextEstimate != 7 {
		t.Errorf("context estimate = %d", su.ContextEstimate)
	}
	sub, err := querySessionUsage(ctx, db, "20261218_124320_7e84ec")
	if err != nil || sub.Pool != "neu" {
		t.Errorf("subagent pool = %+v %v", sub, err)
	}
	if _, err := querySessionUsage(ctx, db, "20991231_000000_deadbeef"); err != sql.ErrNoRows {
		t.Errorf("unknown session err = %v", err)
	}

	costs, err := querySessionCosts(ctx, db, []string{"20261217_192738_4c8dd696", "20261218_124320_afce1c", "nope"})
	if err != nil || len(costs) != 2 || costs["20261217_192738_4c8dd696"] != 34.78 || costs["20261218_124320_afce1c"] != 0.6 {
		t.Errorf("costs = %v %v", costs, err)
	}

	spend, err := querySpendToday(ctx, db, time.Unix(1797615900, 0).In(time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]float64{}
	for _, s := range spend {
		got[s.Pool] = s.CostUSD
	}
	if !approx(got["personal"], 34.78) || !approx(got["neu"], 1.08) || !approx(got["other"], 0.01) {
		t.Errorf("spend = %+v", spend)
	}
}

func TestHandleUsageSession(t *testing.T) {
	makeUsageDB(t)
	historyDBMu.Lock()
	if historyDB != nil {
		historyDB.Close()
		historyDB = nil
	}
	historyDBMu.Unlock()
	rec := httptest.NewRecorder()
	handleUsageSession(rec, httptest.NewRequest("GET", "/api/usage/session?id=20261217_192738_4c8dd696", nil))
	if rec.Code != 200 {
		t.Fatalf("code %d %s", rec.Code, rec.Body)
	}
	var su sessionUsage
	json.Unmarshal(rec.Body.Bytes(), &su)
	if su.Total.Calls != 329 {
		t.Errorf("body = %s", rec.Body)
	}
	rec = httptest.NewRecorder()
	handleUsageSession(rec, httptest.NewRequest("GET", "/api/usage/session?id=../etc", nil))
	if rec.Code != 400 {
		t.Errorf("bad id code %d", rec.Code)
	}
	rec = httptest.NewRecorder()
	handleUsageSession(rec, httptest.NewRequest("GET", "/api/usage/session?ids=20261217_192738_4c8dd696,bad", nil))
	if !strings.Contains(rec.Body.String(), `"20261217_192738_4c8dd696":34.78`) {
		t.Errorf("costs body = %s", rec.Body)
	}
}

func TestAlertText(t *testing.T) {
	now := time.Date(2026, 12, 18, 13, 0, 0, 0, time.Local)
	r := 8.0
	p := 75.0
	l := usageLimit{Label: "5-hour", Pct: 41.4, ResetsAt: now.Add(2*time.Hour + 10*time.Minute).UnixMilli(), RatePerHour: &r, ProjectedAtReset: &p}
	a := alertFor("NEU", l, now, 40, []int{40, 60})
	if a.title != "Claude NEU 5-hour at 41%" || a.priority != 3 {
		t.Errorf("alert = %+v", a)
	}
	if !strings.Contains(a.body, "Resets 15:10 (in 2h 10m)") || !strings.Contains(a.body, "8.0%/h") || !strings.Contains(a.body, "~75% at reset") {
		t.Errorf("body = %q", a.body)
	}
}

// TestNtfyLive sends one real push; run only with ACP_MOBILE_NTFY_LIVE=1.
func TestNtfyLive(t *testing.T) {
	if os.Getenv("ACP_MOBILE_NTFY_LIVE") != "1" {
		t.Skip("set ACP_MOBILE_NTFY_LIVE=1 to send a real test push")
	}
	if err := ntfySend("acp-mobile usage test", "Test push from the acp-mobile usage branch. Real alerts read like: Claude NEU 5-hour at 41%.", 2); err != nil {
		t.Fatal(err)
	}
}
