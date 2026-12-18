package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// --- Editor: read a doc with a version, save it through the Emacs daemon ---
//
// GET  /api/doc?path=P            → {path, text, version, mtime}
// POST /api/doc {path,text,version} → {path, version, mtime[, text]}
//
// version is the sha256 of the file bytes. A save is refused with 409 when
// the file on disk no longer matches the version the editor started from,
// or when the file's Emacs buffer has unsaved edits; the 409 body carries
// the current text and version so the UI can offer reload/overwrite.
// Saving goes through Emacs (visit, replace buffer contents, save-buffer) so
// the user's open buffer, undo history and save hooks stay coherent.

const maxDocBytes = 4 << 20

// maxDocRequestBytes bounds the POST body (JSON-escaped text plus framing).
const maxDocRequestBytes = 10 << 20

func docVersion(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// resolveEditablePath applies the /api/org rules: .org/.md only, under
// docRoots() after resolving symlinks, at most maxDocBytes.
func resolveEditablePath(p string) (string, int, error) {
	if !isDocName(p) {
		return "", http.StatusBadRequest, fmt.Errorf("not an .org or .md file")
	}
	real, err := resolveDocPath(p, docRoots())
	if err != nil {
		code := http.StatusForbidden
		if err.Error() == "not found" {
			code = http.StatusNotFound
		}
		return "", code, err
	}
	if !isDocName(real) {
		return "", http.StatusBadRequest, fmt.Errorf("not an .org or .md file")
	}
	if fi, err := os.Stat(real); err != nil || fi.Size() > maxDocBytes {
		return "", http.StatusRequestEntityTooLarge, fmt.Errorf("file too large")
	}
	return real, 0, nil
}

type docState struct {
	Path    string `json:"path"`
	Text    string `json:"text"`
	Version string `json:"version"`
	Mtime   int64  `json:"mtime"`
	// Writable is false when the server cannot write the file; the org
	// view then opens read-only.
	Writable bool `json:"writable"`
}

func readDocState(real string) (docState, error) {
	data, err := os.ReadFile(real)
	if err != nil {
		return docState{}, err
	}
	var mtime int64
	if fi, err := os.Stat(real); err == nil {
		mtime = fi.ModTime().UnixMilli()
	}
	return docState{Path: real, Text: string(data), Version: docVersion(data), Mtime: mtime, Writable: docWritable(real)}, nil
}

// docSaveElisp visits file, refuses when its buffer has unsaved edits or
// the bytes on disk don't hash to want, and otherwise replaces the buffer
// text with the UTF-8 contents of src and saves. The user's text never
// appears in the form; only the three paths/hash (via elispString) do.
// Prompts are turned into errors for the duration of the call: a question
// in the daemon's minibuffer would hang it for the user. The buffer is
// found with find-buffer-visiting (truename match) so a buffer visiting the
// file through a symlink still counts for the unsaved-edits check.
func docSaveElisp(file, src, want string) string {
	return fmt.Sprintf(`(progn (require (quote cl-lib)) (let* ((file %s) (src %s) (want %s)
       (enable-local-variables :safe)
       (enable-local-eval nil)
       (disk-sha (lambda ()
                   (with-temp-buffer
                     (set-buffer-multibyte nil)
                     (insert-file-contents-literally file)
                     (secure-hash 'sha256 (current-buffer))))))
  (cl-letf (((symbol-function 'yes-or-no-p) (lambda (&rest _) (error "acp-mobile: prompt refused")))
            ((symbol-function 'y-or-n-p) (lambda (&rest _) (error "acp-mobile: prompt refused")))
            ((symbol-function 'ask-user-about-lock) (lambda (&rest _) (error "acp-mobile: file locked")))
            ((symbol-function 'ask-user-about-supersession-threat)
             (lambda (&rest _) (error "acp-mobile: changed on disk"))))
    (let ((buf (find-buffer-visiting file)))
      (cond
       ((and buf (buffer-modified-p buf)) "modified")
       ((not (equal (funcall disk-sha) want)) "conflict")
       (t
        (if buf
            (with-current-buffer buf
              (unless (verify-visited-file-modtime buf)
                (revert-buffer t t t)))
          (setq buf (find-file-noselect file t)))
        (with-current-buffer buf
          (when buffer-read-only (error "acp-mobile: buffer is read-only"))
          (let ((new (generate-new-buffer " *acp-mobile-doc*")))
            (unwind-protect
                (progn
                  (with-current-buffer new
                    (let ((coding-system-for-read 'utf-8))
                      (insert-file-contents src)))
                  (unless (equal (buffer-string) (with-current-buffer new (buffer-string)))
                    (replace-buffer-contents new 0.5)))
              (kill-buffer new)))
          (set-buffer-modified-p t)
          (save-buffer)
          "ok")))))))`, elispString(file), elispString(src), elispString(want))
}

func handleDoc(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		real, code, err := resolveEditablePath(r.URL.Query().Get("path"))
		if err != nil {
			writeJSONError(w, code, err.Error())
			return
		}
		st, err := readDocState(real)
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, st)
	case http.MethodPost:
		saveDoc(w, r)
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func writeConflict(w http.ResponseWriter, real, reason, msg string) {
	st, err := readDocState(real)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusConflict)
	json.NewEncoder(w).Encode(map[string]interface{}{
		"error": msg, "reason": reason, "path": st.Path,
		"text": st.Text, "version": st.Version, "mtime": st.Mtime,
	})
}

func saveDoc(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxDocRequestBytes)
	var req struct {
		Path    string `json:"path"`
		Text    string `json:"text"`
		Version string `json:"version"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if len(req.Text) > maxDocBytes {
		writeJSONError(w, http.StatusRequestEntityTooLarge, "text too large")
		return
	}
	if req.Version == "" {
		writeJSONError(w, http.StatusBadRequest, "version is required")
		return
	}
	real, code, err := resolveEditablePath(req.Path)
	if err != nil {
		writeJSONError(w, code, err.Error())
		return
	}
	// Cheap pre-check; the elisp form checks again inside the daemon.
	if cur, err := os.ReadFile(real); err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	} else if docVersion(cur) != req.Version {
		writeConflict(w, real, "changed", "changed elsewhere")
		return
	}

	tmpDir := filepath.Join(stateDir(), "tmp")
	if err := os.MkdirAll(tmpDir, 0700); err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	tmp, err := os.CreateTemp(tmpDir, "doc-*.txt")
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer os.Remove(tmp.Name())
	_, werr := tmp.WriteString(req.Text)
	if cerr := tmp.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil {
		writeJSONError(w, http.StatusInternalServerError, werr.Error())
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	out, err := runEmacs(ctx, docSaveElisp(real, tmp.Name(), req.Version))
	res := strings.Trim(strings.TrimSpace(string(out)), `"`)
	if err != nil {
		log.Printf("doc save: %s: %v: %s", real, err, out)
		writeJSONError(w, http.StatusBadGateway, fmt.Sprintf("%v: %s", err, strings.TrimSpace(string(out))))
		return
	}
	switch res {
	case "ok":
	case "conflict":
		writeConflict(w, real, "changed", "changed elsewhere")
		return
	case "modified":
		writeConflict(w, real, "emacs-modified", "unsaved edits in Emacs: save or revert the buffer there first")
		return
	default:
		writeJSONError(w, http.StatusBadGateway, "unexpected reply from Emacs: "+res)
		return
	}
	st, err := readDocState(real)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	resp := map[string]interface{}{"ok": true, "path": st.Path, "version": st.Version, "mtime": st.Mtime}
	// Save hooks (whitespace cleanup, etc.) may have changed the text.
	if !bytes.Equal([]byte(st.Text), []byte(req.Text)) {
		resp["text"] = st.Text
	}
	writeJSON(w, resp)
}
