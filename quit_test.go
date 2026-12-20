package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func quitPost(body string) (int, map[string]interface{}) {
	req := httptest.NewRequest(http.MethodPost, "/api/quit", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	handleQuit(rec, req)
	var m map[string]interface{}
	json.Unmarshal(rec.Body.Bytes(), &m)
	return rec.Code, m
}

// stubQuitEnv stubs the quit-specific globals for a test and restores them.
func stubQuitEnv(t *testing.T, procCheck func(int) bool, signal func(int) error) {
	t.Helper()
	origCheck, origSignal, origWait, origUse := emacsProcessIsDaemon, signalEmacsUSR2, quitStep3Wait, quitUseUSR2
	emacsProcessIsDaemon = procCheck
	signalEmacsUSR2 = signal
	quitStep3Wait = 0
	quitUseUSR2 = true
	t.Cleanup(func() {
		emacsProcessIsDaemon, signalEmacsUSR2, quitStep3Wait, quitUseUSR2 = origCheck, origSignal, origWait, origUse
	})
}

// By default SIGUSR2 is never sent (it kills a stuck daemon on this build):
// a step-2 timeout offers the confirmed restart instead.
func TestHandleQuitDefaultNeverSignals(t *testing.T) {
	t.Setenv("ACP_MOBILE_STATE_DIR", t.TempDir())
	signalled := 0
	stubQuitEnv(t, func(int) bool { return true }, func(pid int) error { signalled = pid; return nil })
	quitUseUSR2 = false
	emacsPIDMu.Lock()
	emacsUSR2Safe = false
	emacsPIDMu.Unlock()
	stubEmacs(t, func(expr string) (string, error) { return "", context.DeadlineExceeded })
	emacsPIDMu.Lock()
	emacsPID = 9999
	emacsPIDMu.Unlock()
	defer func() { emacsPIDMu.Lock(); emacsPID = 0; emacsPIDMu.Unlock() }()
	rec := postJSON(handleQuit, `{}`)
	if signalled != 0 {
		t.Fatalf("signalled pid %d", signalled)
	}
	if !strings.Contains(rec.Body.String(), `"needsRestart":true`) {
		t.Errorf("no restart offer: %s", rec.Body)
	}
}

func stepByID(m map[string]interface{}, id string) map[string]interface{} {
	for _, s := range m["steps"].([]interface{}) {
		st := s.(map[string]interface{})
		if st["id"] == id {
			return st
		}
	}
	return nil
}

func TestHandleQuitStep2Answers(t *testing.T) {
	t.Setenv("ACP_MOBILE_STATE_DIR", t.TempDir())
	stubQuitEnv(t, func(int) bool { return true }, func(int) error { return nil })
	stubEmacs(t, func(expr string) (string, error) {
		if expr == keyboardQuitForm {
			return "4242", nil
		}
		return "", fmt.Errorf("unexpected expr %q", expr)
	})

	code, m := quitPost(`{"cancelStatus":"done"}`)
	if code != http.StatusOK {
		t.Fatalf("status = %d", code)
	}
	if stepByID(m, "cancel")["status"] != "done" {
		t.Fatalf("cancel status = %v", stepByID(m, "cancel")["status"])
	}
	if stepByID(m, "quit")["status"] != "done" {
		t.Fatalf("quit status = %v", stepByID(m, "quit")["status"])
	}
	if stepByID(m, "usr2")["status"] != "notneeded" {
		t.Fatalf("usr2 status = %v", stepByID(m, "usr2")["status"])
	}
	if m["needsRestart"] != false {
		t.Fatalf("needsRestart = %v", m["needsRestart"])
	}
	if emacsPID != 4242 {
		t.Fatalf("emacsPID = %d, want 4242", emacsPID)
	}
}

func TestHandleQuitStep2TimeoutStep3Recovers(t *testing.T) {
	t.Setenv("ACP_MOBILE_STATE_DIR", t.TempDir())
	var signalled int
	stubQuitEnv(t, func(pid int) bool { return pid == 9999 }, func(pid int) error { signalled = pid; return nil })
	stubEmacs(t, func(expr string) (string, error) {
		switch expr {
		case keyboardQuitForm:
			return "", context.DeadlineExceeded
		case "(top-level)", "(emacs-pid)":
			return "9999", nil
		}
		return "", fmt.Errorf("unexpected expr %q", expr)
	})
	emacsPIDMu.Lock()
	emacsPID = 9999
	emacsPIDMu.Unlock()
	defer func() { emacsPIDMu.Lock(); emacsPID = 0; emacsPIDMu.Unlock() }()

	code, m := quitPost(`{"cancelStatus":"done"}`)
	if code != http.StatusOK {
		t.Fatalf("status = %d", code)
	}
	if stepByID(m, "quit")["status"] != "failed" {
		t.Fatalf("quit status = %v", stepByID(m, "quit")["status"])
	}
	if stepByID(m, "usr2")["status"] != "done" {
		t.Fatalf("usr2 status = %v, note=%v", stepByID(m, "usr2")["status"], stepByID(m, "usr2")["note"])
	}
	if signalled != 9999 {
		t.Fatalf("SIGUSR2 not sent to 9999 (got %d)", signalled)
	}
	if m["needsRestart"] != false {
		t.Fatalf("needsRestart = %v", m["needsRestart"])
	}
}

func TestHandleQuitStep3StillStuckOffersRestart(t *testing.T) {
	t.Setenv("ACP_MOBILE_STATE_DIR", t.TempDir())
	stubQuitEnv(t, func(pid int) bool { return pid == 9999 }, func(int) error { return nil })
	stubEmacs(t, func(expr string) (string, error) {
		if expr == keyboardQuitForm {
			return "", context.DeadlineExceeded
		}
		// Still stuck after SIGUSR2: (top-level) and (emacs-pid) both time out.
		return "", context.DeadlineExceeded
	})
	emacsPIDMu.Lock()
	emacsPID = 9999
	emacsPIDMu.Unlock()
	defer func() { emacsPIDMu.Lock(); emacsPID = 0; emacsPIDMu.Unlock() }()

	code, m := quitPost(`{"cancelStatus":"failed","cancelNote":"no turn"}`)
	if code != http.StatusOK {
		t.Fatalf("status = %d", code)
	}
	if stepByID(m, "cancel")["status"] != "failed" {
		t.Fatalf("cancel status = %v", stepByID(m, "cancel")["status"])
	}
	if stepByID(m, "usr2")["status"] != "failed" {
		t.Fatalf("usr2 status = %v", stepByID(m, "usr2")["status"])
	}
	if m["needsRestart"] != true {
		t.Fatalf("needsRestart = %v, want true", m["needsRestart"])
	}
}

func TestHandleQuitNoKnownPidNeverSignals(t *testing.T) {
	t.Setenv("ACP_MOBILE_STATE_DIR", t.TempDir())
	signalled := false
	stubQuitEnv(t, func(pid int) bool { return false }, func(pid int) error { signalled = true; return nil })
	stubEmacs(t, func(expr string) (string, error) {
		return "", context.DeadlineExceeded // everything is stuck
	})
	emacsPIDMu.Lock()
	emacsPID = 0
	emacsPIDMu.Unlock()

	code, m := quitPost(`{}`)
	if code != http.StatusOK {
		t.Fatalf("status = %d", code)
	}
	if stepByID(m, "usr2")["status"] != "failed" {
		t.Fatalf("usr2 status = %v", stepByID(m, "usr2")["status"])
	}
	if signalled {
		t.Fatal("must never signal without a verified Emacs pid")
	}
	if m["needsRestart"] != true {
		t.Fatalf("needsRestart = %v", m["needsRestart"])
	}
}

func TestHandleRestartEmacsRunsConfiguredCommand(t *testing.T) {
	t.Setenv("ACP_MOBILE_STATE_DIR", t.TempDir())
	orig := restartEmacsCmd
	restartEmacsCmd = "echo restarted"
	defer func() { restartEmacsCmd = orig }()

	req := httptest.NewRequest(http.MethodPost, "/api/restart-emacs", nil)
	rec := httptest.NewRecorder()
	handleRestartEmacs(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	var m map[string]bool
	json.Unmarshal(rec.Body.Bytes(), &m)
	if !m["ok"] {
		t.Fatalf("ok = false")
	}
}

func TestHandleQuitRejectsNonPost(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/api/quit", nil)
	rec := httptest.NewRecorder()
	handleQuit(rec, req)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d", rec.Code)
	}
}

var _ = time.Second
