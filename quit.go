package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// --- Escape hatch (T45) ---
//
// POST /api/quit runs the escape steps against the Emacs daemon and returns
// per-step results. Step 1 (cancel the current turn) is done by the app
// itself via cancelTurn() and reported in the request; steps 2-3 here unstuck
// the daemon. When step 3 also fails the app offers "Restart Emacs", which
// runs via POST /api/restart-emacs.

// restartEmacsCmd is the fallback the app offers when nothing else unstuck
// Emacs. Overridden in tests and via ACP_MOBILE_RESTART_EMACS_CMD (e2e sets
// it to a harmless command so a test can never restart the user's daemon).
var restartEmacsCmd = "systemctl --user restart emacs"

func init() {
	if c := os.Getenv("ACP_MOBILE_RESTART_EMACS_CMD"); c != "" {
		restartEmacsCmd = c
	}
}

// emacsPID remembers the daemon's pid from the last successful (emacs-pid)
// call, so step 3 can signal it when the daemon no longer answers.
var (
	emacsPIDMu sync.Mutex
	emacsPID   int
)

// quitStep is one per-step result shown by the app (dot: done / notneeded / failed).
type quitStep struct {
	ID     string `json:"id"`
	Label  string `json:"label"`
	Status string `json:"status"` // "done" | "notneeded" | "failed"
	Note   string `json:"note,omitempty"`
}

// askEmacsPid asks the daemon for (emacs-pid) and remembers it on success.
// It never signals; it only records the pid for a later step 3.
func askEmacsPid(ctx context.Context) int {
	out, err := runEmacs(ctx, "(emacs-pid)")
	if err != nil {
		return 0
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(out)))
	if err != nil || pid <= 0 {
		return 0
	}
	emacsPIDMu.Lock()
	emacsPID = pid
	emacsPIDMu.Unlock()
	return pid
}

// emacsProcessIsDaemon reports whether pid names an Emacs process, so a stale
// pid can never cause a signal to some unrelated process. A var so tests can
// stub the /proc check. Nix wraps Emacs as `.emacs-30.2-wrapped`, so the check
// looks for "emacs" anywhere in the comm and the executable basename.
var emacsProcessIsDaemon = func(pid int) bool {
	if pid <= 0 {
		return false
	}
	isEmacs := func(s string) bool { return strings.Contains(strings.ToLower(s), "emacs") }
	comm, err := os.ReadFile(fmt.Sprintf("/proc/%d/comm", pid))
	if err == nil && isEmacs(strings.TrimSpace(string(comm))) {
		return true
	}
	if exe, err := os.Readlink(fmt.Sprintf("/proc/%d/exe", pid)); err == nil {
		if i := strings.LastIndexByte(exe, '/'); i >= 0 {
			exe = exe[i+1:]
		}
		return isEmacs(exe)
	}
	return false
}

// signalEmacsUSR2 sends SIGUSR2 to the daemon pid. A var so tests stub it
// (a real signal to a test process would be wrong).
var signalEmacsUSR2 = func(pid int) error {
	proc, err := os.FindProcess(pid)
	if err != nil {
		return err
	}
	return proc.Signal(syscall.SIGUSR2)
}

// quitUseUSR2 forces step 3 on (ACP_MOBILE_QUIT_USR2=1). Otherwise step 3
// runs only when the daemon said, at the last pid check, that SIGUSR2 is
// safe there (Doom phone-window.el's dl/phone-debugger is installed): a bare
// daemon dies on SIGUSR2 because its debugger opens on the initial terminal.
var quitUseUSR2 = os.Getenv("ACP_MOBILE_QUIT_USR2") == "1"

var emacsUSR2Safe bool // guarded by emacsPIDMu

const usr2SafeForm = `(and (fboundp 'dl/phone-usr2-safe) (dl/phone-usr2-safe) t)`

func usr2Allowed() bool {
	emacsPIDMu.Lock()
	defer emacsPIDMu.Unlock()
	return quitUseUSR2 || emacsUSR2Safe
}

// quitStep3Wait is the pause after SIGUSR2 before asking the daemon again.
var quitStep3Wait = time.Second

// keyboardQuitForm quits whatever the daemon is stuck on and answers with the
// daemon pid. Inside a recursive edit, top-level is scheduled at once and
// keyboard-quit aborts the edit. `quit` is a top-level condition in this
// Emacs (not a child of `error`), so it is caught explicitly — ignore-errors
// would let it escape and the form would never reach (emacs-pid). Success is
// that emacsclient answered with the pid.
const keyboardQuitForm = `(progn (when (> (recursion-depth) 0) (run-at-time 0 nil #'top-level)) (condition-case nil (keyboard-quit) (quit nil)) (emacs-pid))`

// startEmacsPidLoop records the daemon pid once at startup and every minute,
// so a stuck daemon can still be signalled later.
func startEmacsPidLoop() {
	go func() {
		ask := func() {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			if askEmacsPid(ctx) > 0 {
				out, err := runEmacs(ctx, usr2SafeForm)
				emacsPIDMu.Lock()
				emacsUSR2Safe = err == nil && strings.TrimSpace(string(out)) == "t"
				emacsPIDMu.Unlock()
			}
		}
		ask()
		for {
			time.Sleep(60 * time.Second)
			ask()
		}
	}()
}

func handleQuit(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		CancelStatus string `json:"cancelStatus"`
		CancelNote   string `json:"cancelNote"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid request body")
		return
	}

	steps := []quitStep{}

	// Step 1: the app cancelled the turn itself and reports the result here.
	cs := req.CancelStatus
	if cs != "done" && cs != "failed" && cs != "notneeded" {
		cs = "notneeded"
	}
	steps = append(steps, quitStep{ID: "cancel", Label: "Turn stopped", Status: cs, Note: req.CancelNote})

	// Step 2: keyboard-quit + leave any recursive edit, 2 s context timeout.
	ctx2, cancel2 := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel2()
	answered := false
	if out, err := runEmacs(ctx2, keyboardQuitForm); err == nil {
		answered = true
		if pid, perr := strconv.Atoi(strings.TrimSpace(string(out))); perr == nil && pid > 0 {
			emacsPIDMu.Lock()
			emacsPID = pid
			emacsPIDMu.Unlock()
		}
		steps = append(steps, quitStep{ID: "quit", Label: "Emacs answered", Status: "done"})
	} else {
		steps = append(steps, quitStep{ID: "quit", Label: "Emacs not answering", Status: "failed", Note: "keyboard-quit timed out after 2 s"})
	}

	// Step 3: only if step 2 timed out, SIGUSR2 + top-level, and only when
	// the daemon is known to survive it (usr2Allowed). Otherwise a timeout
	// goes straight to the confirmed Restart Emacs offer.
	restart := false
	if answered {
		steps = append(steps, quitStep{ID: "usr2", Label: "Emacs unstuck (SIGUSR2)", Status: "notneeded"})
	} else if !usr2Allowed() {
		steps = append(steps, quitStep{ID: "usr2", Label: "Emacs still stuck", Status: "failed", Note: "restart Emacs to recover"})
		restart = true
	} else {
		emacsPIDMu.Lock()
		pid := emacsPID
		emacsPIDMu.Unlock()
		if pid == 0 {
			// Bootstrap: no recorded pid yet (fresh start, stuck daemon).
			ctxP, cancelP := context.WithTimeout(r.Context(), 1500*time.Millisecond)
			pid = askEmacsPid(ctxP)
			cancelP()
		}
		if pid > 0 && emacsProcessIsDaemon(pid) {
			_ = signalEmacsUSR2(pid)
			time.Sleep(quitStep3Wait)
			ctx3, cancel3 := context.WithTimeout(r.Context(), 2*time.Second)
			_, _ = runEmacs(ctx3, "(top-level)")
			cancel3()
			ctx4, cancel4 := context.WithTimeout(r.Context(), 2*time.Second)
			_, err := runEmacs(ctx4, "(emacs-pid)")
			cancel4()
			if err == nil {
				steps = append(steps, quitStep{ID: "usr2", Label: "Emacs unstuck (SIGUSR2)", Status: "done"})
			} else {
				steps = append(steps, quitStep{ID: "usr2", Label: "Emacs unstuck (SIGUSR2)", Status: "failed", Note: "still not answering after SIGUSR2"})
				restart = true
			}
		} else {
			steps = append(steps, quitStep{ID: "usr2", Label: "Emacs unstuck (SIGUSR2)", Status: "failed", Note: "no known Emacs process to signal"})
			restart = true
		}
	}

	writeJSON(w, map[string]interface{}{
		"ok":           true,
		"steps":        steps,
		"needsRestart": restart,
	})
}

// handleRestartEmacs runs the configured restart command (offered by the app
// only after every escape step failed). The command is configurable so tests
// and e2e point it at a harmless no-op.
func handleRestartEmacs(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	cmd := command("sh", "-c", restartEmacsCmd)
	out := make(chan struct{})
	var data []byte
	var err error
	go func() {
		data, err = cmd.CombinedOutput()
		close(out)
	}()
	select {
	case <-out:
	case <-time.After(15 * time.Second):
		if cmd.Process != nil {
			cmd.Process.Kill()
		}
		<-out
		err = fmt.Errorf("restart timed out")
	}
	if err != nil {
		writeJSONError(w, http.StatusBadGateway, fmt.Sprintf("%v: %s", err, strings.TrimSpace(string(data))))
		return
	}
	writeJSON(w, map[string]bool{"ok": true})
}
