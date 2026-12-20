package main

// Open work (T16, limited): recent file buffers (unsaved marked) and the
// daemon's agent-shell sessions, read-only, from Doom's dl/open-work-json
// through the phone command layer. Cached briefly: Home asks on its usual
// refresh and the call goes through an emacsclient round-trip.

import (
	"context"
	"encoding/json"
	"net/http"
	"sync"
	"time"
)

type openWorkCache struct {
	mu   sync.Mutex
	body []byte
	ok   bool
	at   time.Time
}

var owCache openWorkCache

const (
	openWorkTTL     = 5 * time.Second
	openWorkTimeout = 2 * time.Second
)

func fetchOpenWork() ([]byte, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), openWorkTimeout)
	defer cancel()
	m, err := phoneCall(ctx, "dl/open-work-json")
	if err != nil {
		return nil, false
	}
	b, err := json.Marshal(m)
	if err != nil {
		return nil, false
	}
	return b, true
}

func writeJSONRaw(w http.ResponseWriter, b []byte) {
	w.Header().Set("Content-Type", "application/json")
	w.Write(b)
}

// handleOpenWork serves GET/POST /api/openwork: {ok:true, files:[...],
// sessions:[...]} from Emacs, or {ok:false, available:false} when the daemon
// has no such command (or is not answering and nothing stale is cached).
func handleOpenWork(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	owCache.mu.Lock()
	if owCache.ok && time.Since(owCache.at) < openWorkTTL {
		b := owCache.body
		owCache.mu.Unlock()
		writeJSONRaw(w, b)
		return
	}
	owCache.mu.Unlock()
	if b, ok := fetchOpenWork(); ok {
		owCache.mu.Lock()
		owCache.body, owCache.ok, owCache.at = b, true, time.Now()
		owCache.mu.Unlock()
		writeJSONRaw(w, b)
		return
	}
	owCache.mu.Lock()
	b, had := owCache.body, owCache.ok
	owCache.mu.Unlock()
	if had {
		writeJSONRaw(w, b) // stale but better than empty
		return
	}
	w.Write([]byte(`{"ok":false,"available":false}`))
}
