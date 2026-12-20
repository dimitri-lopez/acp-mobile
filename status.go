package main

// Session status: a cached two-sentence "where it is" note per Hermes
// session, written by a cheap model on the OpenCode Go plan
// (~/.hermes/scripts/session-status/session-status.sh) after a live turn
// ends. Cache lives in the state dir keyed by session id + message count;
// /api/sessions and /api/history rows carry it, and rows fall back to the
// last-reply snippet when there is none.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

type statusEntry struct {
	Summary string `json:"summary"`
	Count   int    `json:"count"` // session message_count when written
	At      int64  `json:"at"`    // unix seconds
}

const (
	statusMaxRunes  = 220
	statusWorkers   = 2
	statusTimeout   = 150 * time.Second
	statusRetryFail = 30 * time.Second
)

var (
	statusMu       sync.Mutex
	statusLoaded   bool
	statusCache    = map[string]statusEntry{}
	statusInFlight = map[string]bool{}
	statusFailAt   = map[string]time.Time{} // last failure, per session id
	statusPrev     = map[string]string{}    // last seen state per session id
	statusSem      = make(chan struct{}, statusWorkers)
)

// statusRunner runs the model for one session id and returns its plain-text
// note. Tests replace it.
var statusRunner = runStatusScript

func statusCachePath() string { return filepath.Join(stateDir(), "session-status.json") }

func statusScriptPath() string {
	if p := os.Getenv("ACP_MOBILE_STATUS_SCRIPT"); p != "" {
		return p
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".hermes", "scripts", "session-status", "session-status.sh")
}

func runStatusScript(ctx context.Context, id string) (string, error) {
	cmd := exec.CommandContext(ctx, statusScriptPath(), id)
	var out, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if len(msg) > 200 {
			msg = msg[:200]
		}
		return "", errors.New(err.Error() + " " + msg)
	}
	return out.String(), nil
}

var (
	statusMdMarks = regexp.MustCompile("[`*_]")
	statusSpace   = regexp.MustCompile(`\s+`)
)

// cleanSummary makes the model's reply safe for one-line display: one line,
// no markdown marks or wrapping quotes, at most statusMaxRunes runes.
func cleanSummary(s string) string {
	s = strings.TrimSpace(s)
	if len(s) >= 2 {
		if (s[0] == '"' && s[len(s)-1] == '"') || (s[0] == '\'' && s[len(s)-1] == '\'') {
			s = strings.TrimSpace(s[1 : len(s)-1])
		}
	}
	lines := strings.Split(s, "\n")
	var keep []string
	for _, l := range lines {
		l = strings.TrimSpace(strings.TrimLeft(l, "#- "))
		if l != "" {
			keep = append(keep, l)
		}
	}
	s = statusSpace.ReplaceAllString(strings.Join(keep, " "), " ")
	s = statusMdMarks.ReplaceAllString(s, "")
	return truncateRunes(strings.TrimSpace(s), statusMaxRunes)
}

func loadStatusCache() {
	if statusLoaded {
		return
	}
	statusLoaded = true
	if data, err := os.ReadFile(statusCachePath()); err == nil {
		var m map[string]statusEntry
		if json.Unmarshal(data, &m) == nil && m != nil {
			statusCache = m
		}
	}
}

// summaryFor returns the cached note for id if it was written for the
// session's current message count.
func summaryFor(id string, count int) string {
	statusMu.Lock()
	defer statusMu.Unlock()
	loadStatusCache()
	e, ok := statusCache[id]
	if !ok || e.Summary == "" {
		return ""
	}
	if count > 0 && e.Count > 0 && e.Count != count {
		return ""
	}
	return e.Summary
}

// sessionCount reads a session's message_count from state.db (read-only).
func sessionCount(ctx context.Context, id string) int {
	db, err := getHistoryDB()
	if err != nil {
		return 0
	}
	var n int
	if db.QueryRowContext(ctx, `SELECT COALESCE(message_count, 0) FROM sessions WHERE id = ?`, id).Scan(&n) != nil {
		return 0
	}
	return n
}

// trackSessionTurn reports whether id just went from working to idle, and
// remembers the new state. Sessions that disappear are forgotten by
// forgetSessionStates.
func trackSessionTurn(id, state string) bool {
	if id == "" || state == "" {
		return false
	}
	statusMu.Lock()
	prev := statusPrev[id]
	statusPrev[id] = state
	statusMu.Unlock()
	return prev == "working" && state == "idle"
}

// clearSessionTurn ends the working state for id (e.g. a session went live
// outside a probe poll) without starting a summary.
func clearSessionTurn(id string) {
	statusMu.Lock()
	delete(statusPrev, id)
	statusMu.Unlock()
}

// maybeSummarize starts a background summary for id unless one is already
// cached for its message count, one is in flight, or it failed moments ago.
func maybeSummarize(id string) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	count := sessionCount(ctx, id)
	cancel()
	if count <= 0 {
		return
	}
	statusMu.Lock()
	loadStatusCache()
	if e, ok := statusCache[id]; ok && e.Count == count && e.Summary != "" {
		statusMu.Unlock()
		return
	}
	if statusInFlight[id] {
		statusMu.Unlock()
		return
	}
	if at, ok := statusFailAt[id]; ok && time.Since(at) < statusRetryFail {
		statusMu.Unlock()
		return
	}
	statusInFlight[id] = true
	statusMu.Unlock()

	go func() {
		defer func() {
			statusMu.Lock()
			delete(statusInFlight, id)
			statusMu.Unlock()
		}()
		statusSem <- struct{}{}
		defer func() { <-statusSem }()
		// Re-check under the semaphore: another run may have finished.
		if summaryFor(id, count) != "" {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), statusTimeout)
		defer cancel()
		out, err := statusRunner(ctx, id)
		if err == nil {
			text := cleanSummary(out)
			if text == "" {
				err = errors.New("empty summary")
			} else {
				statusMu.Lock()
				loadStatusCache()
				statusCache[id] = statusEntry{Summary: text, Count: count, At: time.Now().Unix()}
				if werr := writeJSONAtomic(statusCachePath(), statusCache); werr != nil {
					log.Printf("status: save: %v", werr)
				}
				delete(statusFailAt, id)
				statusMu.Unlock()
				return
			}
		}
		log.Printf("status: %s: %v (falling back to snippet)", id, err)
		statusMu.Lock()
		statusFailAt[id] = time.Now()
		statusMu.Unlock()
	}()
}

// attachSummaries hangs cached notes on live sessions (counts come from
// state.db in one query) and on history rows.
func attachSessionSummaries(ctx context.Context, sessions []sessionInfo) {
	var ids []string
	for _, s := range sessions {
		if validHermesID.MatchString(s.SessionID) {
			ids = append(ids, s.SessionID)
		}
	}
	if len(ids) == 0 {
		return
	}
	counts := map[string]int{}
	if db, err := getHistoryDB(); err == nil {
		ph := strings.Repeat(",?", len(ids))[1:]
		args := make([]interface{}, len(ids))
		for i, id := range ids {
			args[i] = id
		}
		if rows, err := db.QueryContext(ctx, `SELECT id, COALESCE(message_count,0) FROM sessions WHERE id IN (`+ph+`)`, args...); err == nil {
			for rows.Next() {
				var id string
				var n int
				if rows.Scan(&id, &n) == nil {
					counts[id] = n
				}
			}
			rows.Close()
		}
	}
	for i := range sessions {
		if sums := summaryFor(sessions[i].SessionID, counts[sessions[i].SessionID]); sums != "" {
			sessions[i].Summary = sums
		}
	}
	// Backfill: a live session that predates the summary cache (or whose
	// summary was never written) gets one queued now. Working sessions are
	// skipped — a mid-turn note would describe an unfinished state; the
	// working→idle transition queues one when the turn ends.
	for i := range sessions {
		s := &sessions[i]
		if !validHermesID.MatchString(s.SessionID) || s.State == "working" {
			continue
		}
		if summaryFor(s.SessionID, counts[s.SessionID]) == "" {
			maybeSummarize(s.SessionID)
		}
	}
}

func attachHistorySummaries(items []historyItem) {
	for i := range items {
		if items[i].Agent == "hermes" {
			items[i].Summary = summaryFor(items[i].ID, items[i].Messages)
		}
	}
}

// noteSessionTurns watches a fresh /api/sessions probe: a Hermes session
// that was working and is now idle gets a summary in the background.
func noteSessionTurns(sessions []sessionInfo) {
	seen := map[string]bool{}
	for _, s := range sessions {
		if !validHermesID.MatchString(s.SessionID) {
			continue
		}
		seen[s.SessionID] = true
		if trackSessionTurn(s.SessionID, s.State) {
			maybeSummarize(s.SessionID)
		}
	}
	statusMu.Lock()
	for id := range statusPrev {
		if !seen[id] {
			delete(statusPrev, id)
		}
	}
	statusMu.Unlock()
}

// statusSummaryLen is the rune cap a test or a reader can rely on.
func statusSummaryLen(s string) int { return utf8.RuneCountInString(s) }
