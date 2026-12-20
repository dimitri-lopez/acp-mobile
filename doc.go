package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// --- Editor: the phone reads and writes through the Emacs buffer ---
//
// GET  /api/doc?path=P             → {path, text, tick, point, writable}
// POST /api/doc {path,tick,edits,pos} → {path, text, tick, point, saved}
//
// The document is the Emacs buffer, unsaved edits included, at the phone's
// own point. GET visits with dl/phone-visit; POST applies a list of
// [from,to,text] change ranges (code points) with dl/phone-edits against the
// buffer's change tick. A stale tick returns 409 with the current buffer
// state so the phone can reload and re-apply. When the daemon lacks the API
// or does not answer, GET falls back to a read-only disk read.

const maxDocBytes = 4 << 20

// maxDocRequestBytes bounds the POST body (JSON-escaped edits plus framing).
const maxDocRequestBytes = 10 << 20

// docVisitTimeout bounds the phone-visit call; a daemon that does not answer
// this fast is treated as down and the doc opens read-only from disk. Cold
// org-mode loading on a bare daemon can take a couple of seconds, so this is
// a little longer than the ~1 s guidance.
const docVisitTimeout = 5 * time.Second

// docSaveTimeout bounds the phone-edits call (typing is ~170 ms end to end;
// a full-file save can be slower).
const docSaveTimeout = 20 * time.Second

func docVersion(data []byte) string {
	sum := sha256.Sum256(data)
	return fmt.Sprintf("%x", sum[:])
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

// phoneDocState is the JSON state returned by the phone-window commands.
type phoneDocState struct {
	OK          bool   `json:"ok"`
	Path        string `json:"path"`
	Text        string `json:"text"`
	Tick        int64  `json:"tick"`
	Point       int64  `json:"point"`
	Modified    bool   `json:"modified"`
	DiskChanged bool   `json:"diskChanged"`
	Saved       bool   `json:"saved"`
	Conflict    bool   `json:"conflict"`
}

// phoneCallElisp runs an allowlisted phone-window command with the given
// elisp argument expressions and returns the JSON result from outfile.
func phoneCallElisp(name, outfile string, argExprs []string) string {
	return fmt.Sprintf(`(dl/phone-call-to-file %s (list %s) %s)`,
		elispString(name), strings.Join(argExprs, " "), elispString(outfile))
}

// runPhoneCall runs NAME with ARGEXPRS and reads the JSON result. It returns
// the state and, on a daemon/elisp error, the error.
func runPhoneCall(ctx context.Context, name string, argExprs []string) (phoneDocState, error) {
	var st phoneDocState
	base, err := emacsTempDir()
	if err != nil {
		return st, err
	}
	dir, err := os.MkdirTemp(base, "doc-")
	if err != nil {
		return st, err
	}
	defer os.RemoveAll(dir)
	outfile := filepath.Join(dir, "result.json")
	if _, err := runEmacs(ctx, phoneCallElisp(name, outfile, argExprs)); err != nil {
		return st, err
	}
	data, err := os.ReadFile(outfile)
	if err != nil {
		return st, err
	}
	if err := json.Unmarshal(data, &st); err != nil {
		return st, fmt.Errorf("bad result from Emacs: %s", data)
	}
	return st, nil
}

// phoneVisit reads a doc through the Emacs buffer, with unsaved edits and
// the phone's point. On any failure the caller falls back to a disk read.
func phoneVisit(ctx context.Context, real string) (phoneDocState, error) {
	return runPhoneCall(ctx, "dl/phone-visit", []string{elispString(real)})
}

func handleDoc(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		handleDocGet(w, r)
	case http.MethodPost:
		saveDoc(w, r)
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func handleDocGet(w http.ResponseWriter, r *http.Request) {
	real, code, err := resolveEditablePath(r.URL.Query().Get("path"))
	if err != nil {
		writeJSONError(w, code, err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), docVisitTimeout)
	defer cancel()
	st, err := phoneVisit(ctx, real)
	if err != nil {
		log.Printf("doc visit %s: %v (falling back to disk)", real, err)
		// Daemon down or lacking the API: read the disk, read-only.
		disk, derr := readDocState(real)
		if derr != nil {
			writeJSONError(w, http.StatusInternalServerError, derr.Error())
			return
		}
		writeJSON(w, map[string]interface{}{
			"path": disk.Path, "text": disk.Text, "version": disk.Version,
			"writable": false, "readOnly": true, "fallback": true,
		})
		return
	}
	if !st.OK {
		writeJSONError(w, http.StatusBadGateway, "unexpected reply from Emacs")
		return
	}
	writeJSON(w, map[string]interface{}{
		"path": st.Path, "text": st.Text, "tick": st.Tick, "point": st.Point,
		"writable": docWritable(real), "modified": st.Modified, "diskChanged": st.DiskChanged,
	})
}

func saveDoc(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxDocRequestBytes)
	var req struct {
		Path  string          `json:"path"`
		Tick  int64           `json:"tick"`
		Pos   *int64          `json:"pos"`
		Edits [][]interface{} `json:"edits"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	real, code, err := resolveEditablePath(req.Path)
	if err != nil {
		writeJSONError(w, code, err.Error())
		return
	}
	if len(req.Edits) == 0 {
		writeJSONError(w, http.StatusBadRequest, "edits are required")
		return
	}
	for _, e := range req.Edits {
		if len(e) != 3 {
			writeJSONError(w, http.StatusBadRequest, "each edit must be [from, to, text]")
			return
		}
		from, ok1 := e[0].(float64)
		to, ok2 := e[1].(float64)
		_, ok3 := e[2].(string)
		if !ok1 || !ok2 || !ok3 || from < 0 || to < from || to > maxDocBytes {
			writeJSONError(w, http.StatusBadRequest, "invalid edit range")
			return
		}
	}

	base, err := emacsTempDir()
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	dir, err := os.MkdirTemp(base, "doc-")
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer os.RemoveAll(dir)
	editsfile := filepath.Join(dir, "edits.json")
	editsJSON, err := json.Marshal(req.Edits)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if err := os.WriteFile(editsfile, editsJSON, 0600); err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}

	argExprs := []string{elispString(real), fmt.Sprintf("%d", req.Tick), elispString(editsfile)}
	if req.Pos != nil {
		argExprs = append(argExprs, fmt.Sprintf("%d", *req.Pos))
	}
	ctx, cancel := context.WithTimeout(r.Context(), docSaveTimeout)
	defer cancel()
	st, err := runPhoneCall(ctx, "dl/phone-edits", argExprs)
	if err != nil {
		log.Printf("doc save: %s: %v", real, err)
		writeJSONError(w, http.StatusBadGateway, "Emacs did not answer: "+err.Error())
		return
	}
	if st.Conflict {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusConflict)
		json.NewEncoder(w).Encode(map[string]interface{}{
			"conflict": true, "path": st.Path, "text": st.Text, "tick": st.Tick, "point": st.Point,
		})
		return
	}
	if !st.OK {
		writeJSONError(w, http.StatusBadGateway, "unexpected reply from Emacs")
		return
	}
	writeJSON(w, map[string]interface{}{
		"ok": true, "saved": true, "path": st.Path, "text": st.Text, "tick": st.Tick, "point": st.Point,
	})
}
