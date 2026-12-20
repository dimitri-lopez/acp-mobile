package main

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func resetStatusState() {
	statusMu.Lock()
	defer statusMu.Unlock()
	statusLoaded = false
	statusCache = map[string]statusEntry{}
	statusInFlight = map[string]bool{}
	statusFailAt = map[string]time.Time{}
	statusPrev = map[string]string{}
}

func TestCleanSummary(t *testing.T) {
	in := "  \"**Cataloguing** UI markups into\nui-pass.org; _waiting_ for `go`.\"  "
	if got := cleanSummary(in); got != "Cataloguing UI markups into ui-pass.org; waiting for go." {
		t.Errorf("cleanSummary = %q", got)
	}
	long := strings.Repeat("a", 400)
	if n := statusSummaryLen(cleanSummary(long)); n != statusMaxRunes {
		t.Errorf("long summary = %d runes", n)
	}
	if cleanSummary("  \n ") != "" {
		t.Error("blank summary should be empty")
	}
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("condition not reached")
}

func TestSessionStatusStubRunner(t *testing.T) {
	now := time.Now()
	makeStateDB(t, now)
	t.Setenv("ACP_MOBILE_STATE_DIR", t.TempDir())
	resetStatusState()
	t.Cleanup(resetStatusState)
	oldRunner := statusRunner
	t.Cleanup(func() { statusRunner = oldRunner })

	id := "local-4a9281bb63bb746b4a216b3cb51ac5e962464b171112e1678a3e7d209115122f"
	calls := 0
	statusRunner = func(ctx context.Context, sid string) (string, error) {
		calls++
		if sid != id {
			return "", errors.New("unexpected id")
		}
		return "Comparing Hermes workflows with omp; two messages so far.\n", nil
	}

	// Not working before: no summary.
	if trackSessionTurn(id, "idle") {
		t.Fatal("idle without working reported a turn end")
	}
	if calls != 0 {
		t.Fatalf("summary requested with no turn end: %d calls", calls)
	}
	if trackSessionTurn(id, "working") {
		t.Fatal("working reported a turn end")
	}
	if !trackSessionTurn(id, "idle") {
		t.Fatal("working -> idle did not report a turn end")
	}
	maybeSummarize(id)
	maybeSummarize(id) // deduped while in flight
	waitFor(t, func() bool { return summaryFor(id, 2) != "" })
	want := "Comparing Hermes workflows with omp; two messages so far."
	if got := summaryFor(id, 2); got != want {
		t.Fatalf("summary = %q", got)
	}
	if calls != 1 {
		t.Errorf("runner calls = %d, want 1", calls)
	}
	// Stale count (a newer turn) is not served until rewritten.
	if got := summaryFor(id, 3); got != "" {
		t.Errorf("stale summary served: %q", got)
	}

	// History rows carry the summary and keep falling back cleanly.
	items, err := queryHermesHistory(context.Background(), dbForTest(t), historyQuery{Limit: 30}, now)
	if err != nil {
		t.Fatal(err)
	}
	attachHistorySummaries(items)
	got := map[string]string{}
	for _, it := range items {
		got[it.ID] = it.Summary
	}
	if got[id] != want {
		t.Errorf("history summary = %q", got[id])
	}
	if got["20261212_114318_8cfbed0b"] != "" {
		t.Errorf("unexpected summary on another session: %q", got["20261212_114318_8cfbed0b"])
	}

	// A failure falls back silently: no summary, no error.
	failID := "20261212_114318_8cfbed0b"
	statusRunner = func(ctx context.Context, sid string) (string, error) {
		return "", errors.New("omp exploded")
	}
	trackSessionTurn(failID, "working")
	if !trackSessionTurn(failID, "idle") {
		t.Fatal("turn end missed")
	}
	maybeSummarize(failID)
	time.Sleep(80 * time.Millisecond)
	if s := summaryFor(failID, 4); s != "" {
		t.Errorf("failed summary cached: %q", s)
	}
}

func TestAttachSummariesBackfillsMissing(t *testing.T) {
	now := time.Now()
	makeStateDB(t, now)
	t.Setenv("ACP_MOBILE_STATE_DIR", t.TempDir())
	resetStatusState()
	t.Cleanup(resetStatusState)
	oldRunner := statusRunner
	t.Cleanup(func() { statusRunner = oldRunner })

	id := "local-4a9281bb63bb746b4a216b3cb51ac5e962464b171112e1678a3e7d209115122f"
	calls := 0
	statusRunner = func(ctx context.Context, sid string) (string, error) {
		calls++
		if sid != id {
			return "", errors.New("unexpected id " + sid)
		}
		return "Backfilled summary for the session.\n", nil
	}

	// An idle live session with no cached summary queues one.
	sessions := []sessionInfo{{Pid: 4242, SessionID: id, State: "idle"}}
	attachSessionSummaries(context.Background(), sessions)
	waitFor(t, func() bool { return summaryFor(id, 2) != "" })
	if got := summaryFor(id, 2); got != "Backfilled summary for the session." {
		t.Fatalf("summary = %q", got)
	}
	if calls == 0 {
		t.Fatal("no backfill queued")
	}

	// A working session is left alone (its summary comes at turn end).
	calls = 0
	resetStatusState()
	working := []sessionInfo{{Pid: 4242, SessionID: id, State: "working"}}
	attachSessionSummaries(context.Background(), working)
	time.Sleep(60 * time.Millisecond)
	if calls != 0 {
		t.Errorf("working session queued a backfill: %d calls", calls)
	}
}

func dbForTest(t *testing.T) *sql.DB {
	t.Helper()
	db, err := openStateDB(stateDBPath())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func TestHandleHistoryServesSummary(t *testing.T) {
	now := time.Now()
	path := makeStateDB(t, now)
	t.Setenv("ACP_MOBILE_STATE_DIR", t.TempDir())
	resetStatusState()
	t.Cleanup(resetStatusState)
	_ = path
	id := "local-4a9281bb63bb746b4a216b3cb51ac5e962464b171112e1678a3e7d209115122f"
	statusMu.Lock()
	statusLoaded = true
	statusCache[id] = statusEntry{Summary: "Comparing Hermes workflows with omp.", Count: 2, At: now.Unix()}
	statusMu.Unlock()
	req := httptest.NewRequest("GET", "/api/history?limit=30", nil)
	rec := httptest.NewRecorder()
	handleHistory(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, `"summary":"Comparing Hermes workflows with omp."`) {
		t.Errorf("history body lacks summary: %s", body[:min(len(body), 400)])
	}
}
