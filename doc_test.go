package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"testing"
)

var phoneTickRe = regexp.MustCompile(`\(list "[^"]*" (\d+)`)

func docGet(p string) (int, map[string]interface{}) {
	req := httptest.NewRequest("GET", "/api/doc?path="+p, nil)
	rec := httptest.NewRecorder()
	handleDoc(rec, req)
	var m map[string]interface{}
	json.Unmarshal(rec.Body.Bytes(), &m)
	return rec.Code, m
}

func docPost(t *testing.T, body string) (int, map[string]interface{}) {
	t.Helper()
	rec := postJSON(handleDoc, body)
	var m map[string]interface{}
	json.Unmarshal(rec.Body.Bytes(), &m)
	return rec.Code, m
}

// phoneCallStub drives a fake buffer: it parses the dl/phone-call-to-file
// form, honours the tick for edits, and writes the JSON result to outfile.
type phoneCallStub struct {
	files map[string][]byte
	ticks map[string]int64
	calls int
	visitErr string // when set, visit returns an error (daemon down)
}

func newPhoneStub(root, text string) *phoneCallStub {
	return &phoneCallStub{
		files: map[string][]byte{root: []byte(text)},
		ticks: map[string]int64{root: 1},
	}
}

func (s *phoneCallStub) run(expr string) (string, error) {
	m := elispStr.FindAllStringSubmatch(expr, -1)
	name := m[0][1]
	outfile := m[len(m)-1][1]
	args := m[1 : len(m)-1]
	s.calls++
	if s.visitErr != "" && name == "dl/phone-visit" {
		return "", errString(s.visitErr)
	}
	switch name {
	case "dl/phone-visit":
		file := args[0][1]
		tick := s.ticks[file]
		if tick == 0 {
			tick = 1
		}
		s.write(outfile, map[string]interface{}{
			"ok": true, "path": file, "text": string(s.files[file]), "tick": tick, "point": 0,
		})
	case "dl/phone-edits":
		file := args[0][1]
		tick := s.ticks[file]
		editsfile := args[1][1]
		// The tick is a bare number literal between the file and editsfile
		// strings; read it from the raw form.
		var want int64
		tickMatch := phoneTickRe.FindStringSubmatch(expr)
		if len(tickMatch) == 2 {
			json.Unmarshal([]byte(tickMatch[1]), &want)
		}
		raw, _ := os.ReadFile(editsfile)
		var edits [][]interface{}
		json.Unmarshal(raw, &edits)
		if tick != want {
			s.write(outfile, map[string]interface{}{
				"ok": true, "conflict": true, "path": file, "text": string(s.files[file]), "tick": tick, "point": 0,
			})
			return "t", nil
		}
		cur := s.files[file]
		// ASCII test text: code points == bytes.
		for _, e := range edits {
			from, to := int(e[0].(float64)), int(e[1].(float64))
			text := e[2].(string)
			cur = append(cur[:from], append([]byte(text), cur[to:]...)...)
		}
		s.files[file] = cur
		s.ticks[file] = tick + 1
		os.WriteFile(file, cur, 0600) // save-buffer
		s.write(outfile, map[string]interface{}{
			"ok": true, "saved": true, "path": file, "text": string(cur), "tick": tick + 1, "point": 0,
		})
	default:
		return "", errString("unknown command " + name)
	}
	return "t", nil
}

func (s *phoneCallStub) write(outfile string, v interface{}) {
	b, _ := json.Marshal(v)
	os.WriteFile(outfile, b, 0600)
}

func TestDocThroughEmacs(t *testing.T) {
	root := t.TempDir()
	state := t.TempDir()
	t.Setenv("ACP_MOBILE_STATE_DIR", state)
	note := filepath.Join(root, "note.org")
	os.WriteFile(note, []byte("* One\n"), 0600)

	origRoots := docRoots
	docRoots = func() []string { return []string{root} }
	defer func() { docRoots = origRoots }()

	s := newPhoneStub(note, "* One\n")
	stubEmacs(t, s.run)

	// GET returns the buffer text with a tick and the phone's point.
	code, m := docGet(note)
	if code != 200 || m["text"] != "* One\n" || m["tick"] != float64(1) || m["path"] != note {
		t.Fatalf("get: %d %v", code, m)
	}
	if m["writable"] != true {
		t.Fatalf("writable = %v", m["writable"])
	}
	if _, hasFallback := m["fallback"]; hasFallback {
		t.Fatalf("unexpected fallback flag: %v", m)
	}

	// POST applies edits against the tick and saves through the buffer.
	code, m = docPost(t, `{"path":"`+note+`","tick":1,"edits":[[0,1,"X"]]}`)
	if code != 200 || m["saved"] != true || m["text"] != "X One\n" || m["tick"] != float64(2) {
		t.Fatalf("save: %d %v", code, m)
	}
	if got, _ := os.ReadFile(note); string(got) != "X One\n" {
		t.Fatalf("file = %q", got)
	}

	// A stale tick conflicts: 409 with the current buffer state.
	code, m = docPost(t, `{"path":"`+note+`","tick":1,"edits":[[0,1,"Y"]]}`)
	if code != http.StatusConflict || m["conflict"] != true || m["text"] != "X One\n" {
		t.Fatalf("conflict: %d %v", code, m)
	}

	// Path validation still refuses traversal/outside files without calling Emacs.
	before := s.calls
	outside := t.TempDir()
	os.WriteFile(filepath.Join(outside, "secret.org"), []byte("* s\n"), 0600)
	os.Symlink(filepath.Join(outside, "secret.org"), filepath.Join(root, "link.org"))
	os.WriteFile(filepath.Join(root, "plain.txt"), []byte("x"), 0600)
	big := filepath.Join(root, "big.md")
	os.WriteFile(big, make([]byte, maxDocBytes+1), 0600)
	for p, want := range map[string]int{
		filepath.Join(root, "link.org"):                        403,
		filepath.Join(outside, "secret.org"):                   403,
		filepath.Join(root, "plain.txt"):                       400,
		filepath.Join(root, "missing.org"):                     404,
		"relative.org":                                         403,
		big:                                                    413,
	} {
		if code, _ := docGet(p); code != want {
			t.Errorf("GET %s: %d, want %d", p, code, want)
		}
	}
	if s.calls != before {
		t.Fatalf("emacs called for rejected paths")
	}

	// Missing edits / bad edit shape.
	if code, _ := docPost(t, `{"path":"`+note+`","tick":2,"edits":[]}`); code != 400 {
		t.Errorf("empty edits: %d", code)
	}
	if code, _ := docPost(t, `{"path":"`+note+`","tick":2,"edits":[[0,"x"]]}`); code != 400 {
		t.Errorf("bad edit: %d", code)
	}
}

func TestDocFallbackReadOnly(t *testing.T) {
	root := t.TempDir()
	t.Setenv("ACP_MOBILE_STATE_DIR", t.TempDir())
	note := filepath.Join(root, "note.org")
	os.WriteFile(note, []byte("* Disk\n"), 0600)

	origRoots := docRoots
	docRoots = func() []string { return []string{root} }
	defer func() { docRoots = origRoots }()

	// Daemon down: the visit errors, GET falls back to a read-only disk read.
	s := newPhoneStub(note, "* Disk\n")
	s.visitErr = "emacsclient: can't find socket"
	stubEmacs(t, s.run)

	code, m := docGet(note)
	if code != 200 || m["text"] != "* Disk\n" {
		t.Fatalf("fallback get: %d %v", code, m)
	}
	if m["fallback"] != true || m["writable"] != false || m["readOnly"] != true {
		t.Fatalf("fallback flags: %v", m)
	}
}
