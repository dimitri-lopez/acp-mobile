package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func docGet(p string) (int, map[string]interface{}) {
	req := httptest.NewRequest("GET", "/api/doc?path="+p, nil)
	rec := httptest.NewRecorder()
	handleDoc(rec, req)
	var m map[string]interface{}
	json.Unmarshal(rec.Body.Bytes(), &m)
	return rec.Code, m
}

func docPost(t *testing.T, body map[string]string) (int, map[string]interface{}) {
	t.Helper()
	b, _ := json.Marshal(body)
	rec := postJSON(handleDoc, string(b))
	var m map[string]interface{}
	json.Unmarshal(rec.Body.Bytes(), &m)
	return rec.Code, m
}

func TestDocEditor(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	state := t.TempDir()
	t.Setenv("ACP_MOBILE_STATE_DIR", state)
	note := filepath.Join(root, "note.org")
	os.WriteFile(note, []byte("* One\n"), 0600)
	os.WriteFile(filepath.Join(root, "plain.txt"), []byte("x"), 0600)
	os.WriteFile(filepath.Join(outside, "secret.org"), []byte("* s\n"), 0600)
	os.Symlink(filepath.Join(outside, "secret.org"), filepath.Join(root, "link.org"))
	big := filepath.Join(root, "big.md")
	os.WriteFile(big, make([]byte, maxDocBytes+1), 0600)

	origRoots := docRoots
	docRoots = func() []string { return []string{root} }
	defer func() { docRoots = origRoots }()

	// Fake daemon: honour the version check like the elisp form does.
	var expr string
	calls := 0
	emacsReply := ""
	stubEmacs(t, func(e string) (string, error) {
		calls++
		expr = e
		if emacsReply != "" {
			return emacsReply, nil
		}
		m := elispStr.FindAllStringSubmatch(e, -1)
		file, src, want := m[0][1], m[1][1], m[2][1]
		cur, _ := os.ReadFile(file)
		if docVersion(cur) != want {
			return `"conflict"`, nil
		}
		data, err := os.ReadFile(src)
		if err != nil {
			return "", err
		}
		os.WriteFile(file, data, 0600)
		return `"ok"`, nil
	})

	code, m := docGet(note)
	if code != 200 || m["text"] != "* One\n" || m["version"] != docVersion([]byte("* One\n")) || m["path"] != note {
		t.Fatalf("get: %d %v", code, m)
	}
	v1 := m["version"].(string)

	for p, want := range map[string]int{
		filepath.Join(root, "link.org"):                        403,
		filepath.Join(outside, "secret.org"):                   403,
		root + "/../" + filepath.Base(outside) + "/secret.org": 403,
		filepath.Join(root, "plain.txt"):                       400,
		filepath.Join(root, "missing.org"):                     404,
		"relative.org":                                         403,
		big:                                                    413,
	} {
		if code, _ := docGet(p); code != want {
			t.Errorf("GET %s: %d, want %d", p, code, want)
		}
		if code, _ := docPost(t, map[string]string{"path": p, "text": "x", "version": v1}); code != want {
			t.Errorf("POST %s: %d, want %d", p, code, want)
		}
	}
	if calls != 0 {
		t.Fatalf("emacs called for rejected paths")
	}

	// Successful save: the text reaches Emacs only through a temp file.
	evil := "* Two\n\") (shell-command \"touch /tmp/pwned\") (\"\n"
	code, m = docPost(t, map[string]string{"path": note, "text": evil, "version": v1})
	if code != 200 || m["version"] != docVersion([]byte(evil)) {
		t.Fatalf("save: %d %v", code, m)
	}
	if got, _ := os.ReadFile(note); string(got) != evil {
		t.Errorf("file = %q", got)
	}
	if strings.Contains(expr, "shell-command") || !strings.Contains(expr, "replace-buffer-contents") ||
		!strings.Contains(expr, "save-buffer") || !strings.Contains(expr, "buffer-modified-p") || !strings.Contains(expr, "find-buffer-visiting") {
		t.Errorf("unexpected elisp: %s", expr)
	}
	if ents, _ := os.ReadDir(filepath.Join(state, "tmp")); len(ents) != 0 {
		t.Errorf("temp files left: %v", ents)
	}

	// Stale version: 409 with the current text, Emacs not consulted.
	calls = 0
	code, m = docPost(t, map[string]string{"path": note, "text": "mine", "version": v1})
	if code != http.StatusConflict || m["text"] != evil || m["version"] != docVersion([]byte(evil)) || calls != 0 {
		t.Errorf("stale: %d %v calls=%d", code, m, calls)
	}
	// Unsaved edits in the Emacs buffer: 409 as well.
	emacsReply = `"modified"`
	code, m = docPost(t, map[string]string{"path": note, "text": "mine", "version": docVersion([]byte(evil))})
	if code != http.StatusConflict || m["reason"] != "emacs-modified" {
		t.Errorf("modified: %d %v", code, m)
	}
	emacsReply = ""

	// Oversized text and missing version.
	if code, _ := docPost(t, map[string]string{"path": note, "text": strings.Repeat("a", maxDocBytes+1), "version": v1}); code != 413 {
		t.Errorf("big text: %d", code)
	}
	if code, _ := docPost(t, map[string]string{"path": note, "text": "x"}); code != 400 {
		t.Errorf("no version: %d", code)
	}
}
