package main

import (
	"context"
	"strings"
	"testing"
)

// Row 10: the markup prompt goes through the agent-shell buffer (queued),
// with the screenshot as an @-mention; no buffer falls back to the socket.
func TestSendMarkupViaEmacs(t *testing.T) {
	sessionsMu.Lock()
	oldCache, oldBufs, oldOK := sessionsCache, emacsBufs, emacsBufsOK
	sessionsCache = []sessionInfo{{Pid: 77, SessionID: "s-77", BufferName: "Hermes Agent @ x"}}
	emacsBufs, emacsBufsOK = []emacsSession{{Pid: 77, SessionID: "s-77", Buffer: "*agent: Markup test*"}}, true
	sessionsMu.Unlock()
	defer func() {
		sessionsMu.Lock()
		sessionsCache, emacsBufs, emacsBufsOK = oldCache, oldBufs, oldOK
		sessionsMu.Unlock()
	}()
	var expr string
	orig := runEmacs
	runEmacs = func(_ context.Context, e string) ([]byte, error) { expr = e; return []byte("queued"), nil }
	defer func() { runEmacs = orig }()

	name, err := sendMarkupViaEmacs(77, "## Pin 1: fix this", "/tmp/a b/shot.jpg")
	if err != nil || name == "" {
		t.Fatalf("send: %q %v", name, err)
	}
	for _, want := range []string{`"*agent: Markup test*"`, `"s-77"`, `"queue"`, "agent-shell--insert-to-shell-buffer"} {
		if !strings.Contains(expr, want) {
			t.Errorf("elisp lacks %s", want)
		}
	}
	if got := agentShellMention("/tmp/a b/shot.jpg"); got != `@"/tmp/a b/shot.jpg"` {
		t.Errorf("mention %s", got)
	}
	if _, err := sendMarkupViaEmacs(78, "x", ""); err != errNoPhoneAPI {
		t.Errorf("unknown pid: %v", err)
	}
	runEmacs = func(context.Context, string) ([]byte, error) { return []byte("no-buffer"), nil }
	if _, err := sendMarkupViaEmacs(77, "x", ""); err != errNoPhoneAPI {
		t.Errorf("no buffer: %v", err)
	}
}
