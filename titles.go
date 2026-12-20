package main

// Session titles: live sessions show the title Hermes keeps in state.db
// (auto-titled after the first exchange, or renamed), not the Emacs buffer
// name. Rename goes through `hermes sessions rename`, so Hermes stays the
// one owner of the title and every front end sees it.

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os/exec"
	"strings"
	"time"
	"unicode/utf8"
)

// fillHermesTitles sets SessionTitle from state.db for sessions whose ACP
// session id is a Hermes id. Errors leave the titles as they were.
func fillHermesTitles(ctx context.Context, sessions []sessionInfo) {
	var ids []interface{}
	for _, s := range sessions {
		if validHermesID.MatchString(s.SessionID) {
			ids = append(ids, s.SessionID)
		}
	}
	if len(ids) == 0 {
		return
	}
	db, err := getHistoryDB()
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	q := "SELECT id, COALESCE(title,'') FROM sessions WHERE id IN (?" + strings.Repeat(",?", len(ids)-1) + ")"
	rows, err := db.QueryContext(ctx, q, ids...)
	if err != nil {
		return
	}
	defer rows.Close()
	titles := map[string]string{}
	for rows.Next() {
		var id, t string
		if rows.Scan(&id, &t) == nil && strings.TrimSpace(t) != "" {
			titles[id] = stripTitleVerb(strings.TrimSpace(t))
		}
	}
	for i := range sessions {
		if t, ok := titles[sessions[i].SessionID]; ok {
			sessions[i].SessionTitle = t
		}
	}
}

var renameHermesSession = func(ctx context.Context, id, title string) ([]byte, error) {
	return exec.CommandContext(ctx, "hermes", "sessions", "rename", id, title).CombinedOutput()
}

func handleRename(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		SessionID string `json:"sessionId"`
		Title     string `json:"title"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	req.Title = strings.Join(strings.Fields(req.Title), " ")
	if !validHermesID.MatchString(req.SessionID) {
		writeJSONError(w, http.StatusBadRequest, "only Hermes sessions can be renamed")
		return
	}
	if req.Title == "" || utf8.RuneCountInString(req.Title) > 120 || strings.HasPrefix(req.Title, "-") {
		writeJSONError(w, http.StatusBadRequest, "title must be 1-120 characters")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	if _, err := phoneCall(ctx, "dl/phone-session-rename", req.SessionID, req.Title); err == nil {
		writeJSON(w, map[string]string{"title": req.Title})
		return
	} else if !errors.Is(err, errNoPhoneAPI) {
		writeJSONError(w, http.StatusBadGateway, err.Error())
		return
	}
	if out, err := renameHermesSession(ctx, req.SessionID, req.Title); err != nil {
		writeJSONError(w, http.StatusBadGateway, strings.TrimSpace(string(out))+": "+err.Error())
		return
	}
	writeJSON(w, map[string]string{"title": req.Title})
}
