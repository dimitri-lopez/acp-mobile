package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// --- Emacs daemon integration (capture, spawn, kill) ---
//
// Every call goes through runEmacs, which execs emacsclient directly (no
// shell). User-supplied strings are never spliced into elisp unescaped:
// short values go through elispString, and free-form text (captures) is
// handed over via a private temp file that the elisp form reads.

// runEmacs evaluates an elisp form in the running Emacs daemon. Tests stub it.
var runEmacs = func(ctx context.Context, expr string) ([]byte, error) {
	cmd := command("emacsclient", "--eval", expr)
	out := make(chan struct{})
	var data []byte
	var err error
	go func() {
		data, err = cmd.CombinedOutput()
		close(out)
	}()
	select {
	case <-out:
		return data, err
	case <-ctx.Done():
		if cmd.Process != nil {
			cmd.Process.Kill()
		}
		<-out
		return data, fmt.Errorf("emacsclient timed out")
	}
}

// runEmacsBatch evaluates an elisp form in a fresh `emacs -Q --batch`
// process instead of the user's daemon. Used for org->HTML export: a long or
// prompting export must never freeze the live Emacs (batch mode answers or
// errors on prompts, and the context timeout kills the process). Tests stub it.
var runEmacsBatch = func(ctx context.Context, expr string) ([]byte, error) {
	cmd := command("emacs", "-Q", "--batch", "--eval", expr)
	out := make(chan struct{})
	var data []byte
	var err error
	go func() {
		data, err = cmd.CombinedOutput()
		close(out)
	}()
	select {
	case <-out:
		return data, err
	case <-ctx.Done():
		if cmd.Process != nil {
			cmd.Process.Kill()
		}
		<-out
		return data, fmt.Errorf("org export timed out")
	}
}

// elispString renders s as an elisp string literal.
func elispString(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String()
}

func writeJSONError(w http.ResponseWriter, code int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(map[string]string{"error": msg})
}

func writeJSON(w http.ResponseWriter, v interface{}) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
}

// --- Capture ---

const maxCaptureBytes = 64 * 1024

// captureTemplateKey is the org-capture template whose target is reused for
// mobile captures ("\t" is the Inbox template in the Doom config).
func captureTemplateKey() string {
	if appConfig.CaptureKey != "" {
		return appConfig.CaptureKey
	}
	return "\t"
}

// splitCapture turns free text into an org heading and a body. Body lines
// that would start a new heading are indented so they stay inside the entry.
func splitCapture(text string) (heading, body string) {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.Trim(text, "\n ")
	lines := strings.Split(text, "\n")
	heading = strings.TrimSpace(strings.TrimLeft(lines[0], "* "))
	if heading == "" {
		heading = "(mobile capture)"
	}
	rest := lines[1:]
	for i, l := range rest {
		if strings.HasPrefix(l, "*") {
			rest[i] = " " + l
		}
	}
	body = strings.Trim(strings.Join(rest, "\n"), "\n")
	return heading, body
}

// captureElisp builds the form evaluated by the daemon. The heading goes in
// through %i (inserted literally by org-capture) and the body through a
// %(...) form that only returns a dynamically bound variable, so no %-escape
// or embedded sexp inside the user's text is ever expanded.
func captureElisp(headingFile, bodyFile, key string) string {
	return fmt.Sprintf(`(progn
  (require 'org-capture)
  (defvar acp-mobile--capture-body nil)
  (let* ((read (lambda (f) (with-temp-buffer
                             (let ((coding-system-for-read 'utf-8)) (insert-file-contents f))
                             (buffer-string))))
         (heading (funcall read %s))
         (acp-mobile--capture-body (funcall read %s))
         (tpl (assoc %s org-capture-templates))
         (target (or (nth 3 tpl)
                     (list 'file+headline (or (bound-and-true-p +org-capture-inbox-file)
                                              org-default-notes-file)
                           "Inbox")))
         (org-capture-templates
          (list (list "acp-mobile" "acp-mobile capture" 'entry target
                      (concat "* %%i\n%%u\n"
                              (if (string-empty-p acp-mobile--capture-body) ""
                                "%%(identity acp-mobile--capture-body)\n"))
                      :prepend t :immediate-finish t)))
         (org-capture-mode-hook nil)
         (org-capture-prepare-finalize-hook nil)
         (org-capture-after-finalize-hook nil))
    (save-window-excursion
      (org-capture-string heading "acp-mobile"))
    (let ((m org-capture-last-stored-marker))
      (if (and (markerp m) (marker-buffer m))
          (with-current-buffer (marker-buffer m)
            (when buffer-file-name (save-buffer))
            (or buffer-file-name (buffer-name)))
        t))))`, elispString(headingFile), elispString(bodyFile), elispString(key))
}

func handleCapture(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		Text string `json:"text"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if strings.TrimSpace(req.Text) == "" {
		writeJSONError(w, http.StatusBadRequest, "text is required")
		return
	}
	if len(req.Text) > maxCaptureBytes {
		writeJSONError(w, http.StatusRequestEntityTooLarge, "capture too large")
		return
	}

	heading, body := splitCapture(req.Text)

	dir, err := os.MkdirTemp("", "acp-mobile-capture-")
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "tempdir: "+err.Error())
		return
	}
	defer os.RemoveAll(dir)
	hf := filepath.Join(dir, "heading.txt")
	bf := filepath.Join(dir, "body.txt")
	if err := os.WriteFile(hf, []byte(heading), 0600); err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if err := os.WriteFile(bf, []byte(body), 0600); err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	if m, err := phoneCall(ctx, "dl/phone-capture", hf, bf, captureTemplateKey()); err == nil {
		file, _ := m["value"].(string)
		writeJSON(w, map[string]interface{}{"ok": true, "heading": heading, "file": file, "via": "emacs-command"})
		return
	} else if !errors.Is(err, errNoPhoneAPI) {
		log.Printf("capture: %v", err)
		writeJSONError(w, http.StatusBadGateway, err.Error())
		return
	}
	out, err := runEmacs(ctx, captureElisp(hf, bf, captureTemplateKey()))
	if err != nil {
		log.Printf("capture: %v: %s", err, out)
		writeJSONError(w, http.StatusBadGateway, fmt.Sprintf("%v: %s", err, strings.TrimSpace(string(out))))
		return
	}
	file := strings.Trim(strings.TrimSpace(string(out)), `"`)
	writeJSON(w, map[string]interface{}{"ok": true, "heading": heading, "file": file})
}

// --- Spawn ---

// spawnElisp starts a Hermes agent-shell in dir. The work is deferred with
// run-at-time so emacsclient returns immediately and the daemon never blocks
// on the agent handshake; save-window-excursion keeps the user's frames as
// they were.
// spawnHarnesses maps the app's harness choice to agent-shell config
// identifiers (agent-shell--resolved-agent-configs). Only harnesses that
// acp-multiplex wraps (dl/agent-mobile-multiplex-commands) show on the phone.
var spawnHarnesses = map[string]string{"hermes": "hermes", "omp": "omp", "omp-neu": "omp-neu"}

func spawnElisp(dir, harness string) string {
	ident, ok := spawnHarnesses[harness]
	if !ok {
		ident = "hermes"
	}
	return fmt.Sprintf(`(progn
  (run-at-time 0 nil
    (lambda (dir ident)
      (condition-case err
          (let ((default-directory (file-name-as-directory dir))
                ;; Never the default 'prompt strategy: it asks in his frame.
                (agent-shell-session-strategy 'new))
            ;; Doom loads agent-shell lazily: a fresh daemon lacks agent-shell-start.
            (require 'agent-shell)
            (require 'agent-shell-hermes nil t)
            (let ((config (or (seq-find (lambda (c) (eq (map-elt c :identifier) ident))
                                        (agent-shell--resolved-agent-configs))
                              (agent-shell-hermes-make-agent-config))))
              (save-window-excursion
                (agent-shell-start :config config))))
        (error (message "acp-mobile spawn failed: %%S" err))))
    %s '%s)
  t)`, elispString(dir), ident)
}

func expandHome(p string) string {
	if p == "~" || strings.HasPrefix(p, "~/") {
		home, _ := os.UserHomeDir()
		return filepath.Join(home, strings.TrimPrefix(p, "~"))
	}
	return p
}

func handleSpawn(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		Cwd     string `json:"cwd"`
		Harness string `json:"harness"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	cwd := strings.TrimSpace(req.Cwd)
	if cwd == "" {
		cwd = "~"
	}
	cwd = expandHome(cwd)
	if !filepath.IsAbs(cwd) || strings.ContainsAny(cwd, "\x00\n\r") {
		writeJSONError(w, http.StatusBadRequest, "cwd must be an absolute path")
		return
	}
	cwd = filepath.Clean(cwd)
	if fi, err := os.Stat(cwd); err != nil || !fi.IsDir() {
		writeJSONError(w, http.StatusBadRequest, "not a directory: "+cwd)
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	harness := req.Harness
	if _, ok := spawnHarnesses[harness]; !ok {
		harness = "hermes"
	}
	if _, err := phoneCall(ctx, "dl/phone-session-new", cwd, harness); err == nil {
		writeJSON(w, map[string]interface{}{"ok": true, "cwd": cwd, "via": "emacs-command"})
		return
	} else if !errors.Is(err, errNoPhoneAPI) {
		log.Printf("spawn: %v", err)
		writeJSONError(w, http.StatusBadGateway, err.Error())
		return
	}
	out, err := runEmacs(ctx, spawnElisp(cwd, harness))
	if err != nil {
		log.Printf("spawn: %v: %s", err, out)
		writeJSONError(w, http.StatusBadGateway, fmt.Sprintf("%v: %s", err, strings.TrimSpace(string(out))))
		return
	}
	writeJSON(w, map[string]interface{}{"ok": true, "cwd": cwd})
}

// --- Kill ---

// killElisp closes an agent-shell buffer. It prefers the user's
// meta-agent-shell-close-session when defined and otherwise kills the buffer
// (agent-shell's kill-buffer-hook tears down the agent process) without
// confirmation prompts, which would block the daemon.
// killElisp finds the shell by ACP session id first: agent-shell-hq renames
// shells after their first turn ("*agent: <title>*") while the socket meta
// keeps the original name, which several sessions may share ("Hermes Agent
// @ dimitril"). The name is used only when no session id is known, so a
// stale shared name can never close the wrong session.
func killElisp(sessionID, bufferName string) string {
	id, name := elispString(sessionID), elispString(bufferName)
	return fmt.Sprintf(`(let ((buf (if (not (string-empty-p %s))
                (seq-find (lambda (b)
                            (and (eq (buffer-local-value 'major-mode b) 'agent-shell-mode)
                                 (equal (with-current-buffer b (ignore-errors (agent-shell-session-id))) %s)))
                          (buffer-list))
              (get-buffer %s))))
  (when (and buf (buffer-live-p buf))
    (let ((kill-buffer-query-functions nil))
      (kill-buffer buf))
    t))`, id, id, name)
}

func handleKill(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		SessionID  string `json:"sessionId"`
		BufferName string `json:"bufferName"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "invalid request body", http.StatusBadRequest)
		return
	}
	if req.BufferName == "" && req.SessionID == "" {
		http.Error(w, "sessionId or bufferName is required", http.StatusBadRequest)
		return
	}
	if req.SessionID != "" && !validAcpSessionID.MatchString(req.SessionID) {
		http.Error(w, "invalid session id", http.StatusBadRequest)
		return
	}
	// Only allow characters that appear in agent-shell names
	// (e.g. "Claude Code Agent @ myproject<2>").
	if req.BufferName != "" && !validBufferName.MatchString(req.BufferName) {
		http.Error(w, "invalid buffer name", http.StatusBadRequest)
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	if _, err := phoneCall(ctx, "dl/phone-session-close", req.SessionID, req.BufferName); err == nil {
		writeJSON(w, map[string]bool{"ok": true})
		return
	} else if !errors.Is(err, errNoPhoneAPI) {
		var pe *phoneError
		if errors.As(err, &pe) && strings.Contains(pe.msg, "not found") {
			writeJSONError(w, http.StatusNotFound, "session not found or already closed")
			return
		}
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	out, err := runEmacs(ctx, killElisp(req.SessionID, req.BufferName))
	if err != nil {
		log.Printf("kill: %v: %s", err, out)
		writeJSONError(w, http.StatusInternalServerError, fmt.Sprintf("%v: %s", err, strings.TrimSpace(string(out))))
		return
	}
	if strings.TrimSpace(string(out)) == "nil" {
		writeJSONError(w, http.StatusNotFound, "session not found or already closed")
		return
	}
	writeJSON(w, map[string]bool{"ok": true})
}
