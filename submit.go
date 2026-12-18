package main

// Phone prompts go through agent-shell, not straight onto the agent socket:
// the text is submitted in the session's Emacs buffer exactly as if typed
// there, so Emacs, the app and every other front end see one input stream,
// and agent-shell decides what a mid-turn prompt does. Idle: submit. Busy:
// mode "steer" uses `agent-shell-busy-submit-default-function' (his Doom
// config steers; Hermes via a mid-turn /steer prompt), mode "queue" uses
// `agent-shell-busy-submit-queue' (sent when the turn ends).

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

const maxSubmitBytes = 64 << 10

// submitElisp reads the prompt from a private temp file (user text is never
// spliced into elisp), reports what will happen, and defers the actual
// submission with run-at-time so emacsclient returns at once.
//
// The buffer is found by ACP session id first: agent-shell-hq renames shells
// after their first turn ("*agent: <title>*"), while the multiplex socket and
// the app keep the original name.
func submitElisp(sessionID, bufferName, textFile, mode string) string {
	return fmt.Sprintf(`(let ((buf (or (and (not (string-empty-p %s))
                    (seq-find (lambda (b)
                                (and (eq (buffer-local-value 'major-mode b) 'agent-shell-mode)
                                     (equal (with-current-buffer b (ignore-errors (agent-shell-session-id))) %s)))
                              (buffer-list)))
               (get-buffer %s)))
      (text (with-temp-buffer
              (let ((coding-system-for-read 'utf-8)) (insert-file-contents %s))
              (buffer-string)))
      (queue (equal %s "queue")))
  (if (not (and buf (buffer-live-p buf)
                (eq (buffer-local-value 'major-mode buf) 'agent-shell-mode)))
      'no-buffer
    (let ((busy (with-current-buffer buf (shell-maker-busy))))
      ;; Arguments are passed explicitly: emacsclient forms may be evaluated
      ;; with dynamic binding, so the lambda cannot rely on closing over them.
      (run-at-time 0 nil
        (lambda (buf text queue)
          (condition-case err
              (with-current-buffer buf
                (cond ((not (shell-maker-busy))
                       (agent-shell--insert-to-shell-buffer
                        :shell-buffer buf :text text :submit t :no-focus t))
                      (queue (agent-shell-busy-submit-queue text))
                      (t (funcall agent-shell-busy-submit-default-function text))))
            (error (message "acp-mobile submit failed: %%S" err))))
        buf text queue)
      (cond ((not busy) 'submitted) (queue 'queued) (t 'steered)))))`,
		elispString(sessionID), elispString(sessionID), elispString(bufferName), elispString(textFile), elispString(mode))
}

func handleSubmit(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		SessionID  string `json:"sessionId"`
		BufferName string `json:"bufferName"`
		Text       string `json:"text"`
		Mode       string `json:"mode"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if req.BufferName == "" || !validBufferName.MatchString(req.BufferName) {
		writeJSONError(w, http.StatusBadRequest, "invalid buffer name")
		return
	}
	if req.SessionID != "" && !validAcpSessionID.MatchString(req.SessionID) {
		writeJSONError(w, http.StatusBadRequest, "invalid session id")
		return
	}
	if strings.TrimSpace(req.Text) == "" {
		writeJSONError(w, http.StatusBadRequest, "text is required")
		return
	}
	if len(req.Text) > maxSubmitBytes {
		writeJSONError(w, http.StatusRequestEntityTooLarge, "prompt too large")
		return
	}
	if req.Mode != "queue" {
		req.Mode = "steer"
	}
	dir, err := os.MkdirTemp("", "acp-mobile-submit-")
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer os.RemoveAll(dir)
	f := filepath.Join(dir, "prompt.txt")
	if err := os.WriteFile(f, []byte(req.Text), 0600); err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	out, err := runEmacs(ctx, submitElisp(req.SessionID, req.BufferName, f, req.Mode))
	if err != nil {
		log.Printf("submit: %v: %s", err, out)
		writeJSONError(w, http.StatusBadGateway, fmt.Sprintf("%v: %s", err, strings.TrimSpace(string(out))))
		return
	}
	res := strings.TrimSpace(string(out))
	if res == "no-buffer" {
		writeJSONError(w, http.StatusNotFound, "session buffer not found in Emacs")
		return
	}
	// The form read the file before returning, so it can go now.
	writeJSON(w, map[string]string{"result": res})
}

// ACP session ids: Hermes ids, or other agents' opaque ids (uuid-like).
var validAcpSessionID = regexp.MustCompile(`^[A-Za-z0-9_.:-]{1,128}$`)
