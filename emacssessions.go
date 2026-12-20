package main

// Live sessions come from the daemon's agent-shell buffers (feature parity
// row 1): the socket probe supplies the chat transport and replay summary,
// Emacs says which sessions exist, their current buffer names and harness.
// When Emacs does not answer (or lacks dl/phone-sessions), the socket list
// stands on its own, as before.

import (
	"context"
	"strings"
	"time"
)

type emacsSession struct {
	Buffer    string
	SessionID string
	Dir       string
	Harness   string
	Busy      bool
	Pid       int // the ACP client process (acp-multiplex): names the socket
}

// emacsSessionsFn lists agent-shell buffers; ok=false when Emacs could not say.
var emacsSessionsFn = func() ([]emacsSession, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	defer cancel()
	m, err := phoneCall(ctx, "dl/phone-sessions")
	if err != nil {
		return nil, false
	}
	raw, ok := m["sessions"].([]interface{})
	if !ok {
		return nil, false
	}
	var out []emacsSession
	for _, r := range raw {
		o, _ := r.(map[string]interface{})
		s := emacsSession{}
		s.Buffer, _ = o["buffer"].(string)
		s.SessionID, _ = o["sessionId"].(string)
		s.Dir, _ = o["dir"].(string)
		s.Harness, _ = o["harness"].(string)
		s.Busy, _ = o["busy"].(bool)
		if p, ok := o["pid"].(float64); ok {
			s.Pid = int(p)
		}
		out = append(out, s)
	}
	return out, true
}

// bufferTitle turns an agent-shell-hq buffer name ("*agent: Title*") into
// the title alone.
func bufferTitle(name string) string {
	t := strings.TrimSuffix(strings.TrimPrefix(name, "*"), "*")
	return strings.TrimSpace(strings.TrimPrefix(t, "agent:"))
}

// joinEmacsSessions names socket rows after their agent-shell buffer, tags
// the harness and marks Emacs-driven turns working. Rows without a buffer
// (started outside Emacs, or still starting) stay as the socket reports them.
func joinEmacsSessions(rows []sessionInfo, bufs []emacsSession) []sessionInfo {
	byID := map[string]emacsSession{}
	byPid := map[int]emacsSession{}
	for _, b := range bufs {
		if b.SessionID != "" {
			byID[b.SessionID] = b
		}
		if b.Pid > 0 {
			byPid[b.Pid] = b
		}
	}
	out := rows[:0:0]
	for _, r := range rows {
		b, ok := byPid[r.Pid]
		if !ok && r.SessionID != "" {
			b, ok = byID[r.SessionID]
		}
		if !ok {
			// No agent-shell buffer: started outside Emacs, or still
			// starting. Listed as the socket says; never hidden.
			out = append(out, r)
			continue
		}
		if r.SessionID == "" {
			r.SessionID = b.SessionID
		}
		r.BufferName = b.Buffer
		r.Harness = b.Harness
		// agent-shell-hq names a shell "*agent: <title>*" after its first
		// turn: that is the session's title when the replay gave none.
		if r.SessionTitle == "" && strings.HasPrefix(b.Buffer, "*agent:") {
			r.SessionTitle = bufferTitle(b.Buffer)
		}
		// A turn sent through the Emacs buffer shows as busy there at once.
		// Turns sent by another multiplex client do not, so not-busy in
		// Emacs does not mean idle: the replay's state stands. A pending
		// permission (from the replay) wins.
		if b.Busy && r.State != "permission" {
			r.State = "working"
		}
		out = append(out, r)
	}
	return out
}
