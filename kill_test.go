package main

import (
	"strings"
	"testing"
)

func TestKillElispPrefersSessionID(t *testing.T) {
	e := killElisp("sess-123", "")
	if !strings.Contains(e, `"sess-123"`) || !strings.Contains(e, "agent-shell-session-id") {
		t.Fatalf("lookup by session id missing:\n%s", e)
	}
	// With an id, a stale shared buffer name must never be the lookup.
	e = killElisp("sess-123", "Hermes Agent @ dimitril")
	if strings.Contains(e, "meta-agent-shell-close-session") {
		t.Fatalf("unexpected name-based close path:\n%s", e)
	}
	if !strings.Contains(e, "(if (not (string-empty-p \"sess-123\"))") {
		t.Fatalf("id branch should come first:\n%s", e)
	}
	// Without an id, fall back to the buffer name.
	e = killElisp("", "Hermes Agent @ x")
	if !strings.Contains(e, `(get-buffer "Hermes Agent @ x")`) {
		t.Fatalf("name fallback missing:\n%s", e)
	}
}
