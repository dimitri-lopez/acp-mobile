package main

import (
	"context"
	"os"
	"testing"
)

// realRunEmacs is the emacsclient runner; tests that need a real daemon use
// it against a throwaway one (EMACS_SOCKET_NAME set to a private socket).
var realRunEmacs = runEmacs

// TestMain keeps every test away from the user's live Emacs daemon: unless a
// test stubs runEmacs itself, Emacs answers "no phone API" and nothing else.
func TestMain(m *testing.M) {
	runEmacs = func(context.Context, string) ([]byte, error) { return []byte("no-phone-api"), nil }
	runEmacsBatch = runEmacs
	os.Exit(m.Run())
}
