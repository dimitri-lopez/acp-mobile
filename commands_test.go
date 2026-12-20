package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

func resetCommands() {
	commandsMu.Lock()
	commandsList = nil
	commandsByName = nil
	commandsReady = false
	commandsMu.Unlock()
}

func TestCommandsListAndCall(t *testing.T) {
	resetCommands()
	const list = `[{"name":"foo","label":"Foo","group":"Test","hidden":false,"async":false,"choices":[],"args":[{"name":"n","type":"number"}]},
{"name":"hidden-cmd","label":"Hidden","group":"Test","hidden":true,"async":false,"choices":[],"args":[]},
{"name":"pick","label":"Pick","group":"Test","hidden":false,"async":false,"choices":["up","down"],"args":[{"name":"dir","type":"choice"}]},
{"name":"boom","label":"Boom","group":"Test","hidden":false,"async":false,"choices":[],"args":[]}]`

	var calls []string
	stubEmacs(t, func(e string) (string, error) {
		matches := elispStr.FindAllStringSubmatch(e, -1)
		outfile := matches[len(matches)-1][1]
		if strings.Contains(e, "dl/phone-commands-json") {
			if err := os.WriteFile(outfile, []byte(list), 0600); err != nil {
				return "", err
			}
			calls = append(calls, "list")
			return "t", nil
		}
		if strings.Contains(e, "dl/phone-call-to-file") {
			name := matches[0][1]
			calls = append(calls, "call:"+name)
			if name == "boom" {
				os.WriteFile(outfile, []byte(`{"ok":false,"error":"kaboom"}`), 0600)
			} else if name == "pick" {
				os.WriteFile(outfile, []byte(`{"ok":true,"value":"moved"}`), 0600)
			} else {
				os.WriteFile(outfile, []byte(`{"ok":true,"value":"42"}`), 0600)
			}
			return "t", nil
		}
		return "", fmt.Errorf("unexpected elisp: %s", e)
	})

	// GET /api/commands returns the full list (hidden included; the sheet
	// filters it client-side).
	req := httptest.NewRequest("GET", "/api/commands", nil)
	rec := httptest.NewRecorder()
	handleCommands(rec, req)
	if rec.Code != 200 {
		t.Fatalf("GET commands: %d %s", rec.Code, rec.Body.String())
	}
	var got struct {
		Commands []phoneCommand `json:"commands"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(got.Commands) != 4 || got.Commands[0].Name != "foo" {
		t.Fatalf("commands = %+v", got.Commands)
	}

	// Known name with a number argument runs in Emacs.
	rec = postJSON(handleCommand, `{"name":"foo","args":[42]}`)
	if rec.Code != 200 {
		t.Fatalf("command foo: %d %s", rec.Code, rec.Body.String())
	}
	var res map[string]interface{}
	json.Unmarshal(rec.Body.Bytes(), &res)
	if res["value"] != "42" {
		t.Fatalf("foo value = %v", res)
	}

	// Choice argument validates and runs.
	rec = postJSON(handleCommand, `{"name":"pick","args":["up"]}`)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "moved") {
		t.Fatalf("pick: %d %s", rec.Code, rec.Body.String())
	}

	// Emacs-level error passes through as a JSON error (not an HTTP error).
	rec = postJSON(handleCommand, `{"name":"boom","args":[]}`)
	var boom map[string]interface{}
	json.Unmarshal(rec.Body.Bytes(), &boom)
	if rec.Code != 200 || boom["error"] != "kaboom" {
		t.Fatalf("boom: %d %v", rec.Code, boom)
	}

	// Unknown name is rejected in Go before any emacsclient call.
	before := len(calls)
	rec = postJSON(handleCommand, `{"name":"nope","args":[]}`)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "not an allowlisted command") {
		t.Fatalf("unknown: %d %s", rec.Code, rec.Body.String())
	}
	if len(calls) != before {
		t.Fatalf("emacs called for unknown name: %v", calls)
	}

	// Bad argument types are rejected in Go.
	rec = postJSON(handleCommand, `{"name":"foo","args":["not-a-number"]}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("bad arg: %d %s", rec.Code, rec.Body.String())
	}
	rec = postJSON(handleCommand, `{"name":"pick","args":["sideways"]}`)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "unknown choice") {
		t.Fatalf("bad choice: %d %s", rec.Code, rec.Body.String())
	}
	// Too many arguments.
	rec = postJSON(handleCommand, `{"name":"foo","args":[1,2]}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("too many args: %d %s", rec.Code, rec.Body.String())
	}
}

// A string argument longer than the inline threshold must reach Emacs via a
// temp file, never spliced into the --eval form.
func TestCommandLongStringViaFile(t *testing.T) {
	resetCommands()
	const list = `[{"name":"append","label":"Append","group":"Test","hidden":false,"async":false,"choices":[],"args":[{"name":"text","type":"string"}]}]`
	var expr string
	stubEmacs(t, func(e string) (string, error) {
		matches := elispStr.FindAllStringSubmatch(e, -1)
		outfile := matches[len(matches)-1][1]
		if strings.Contains(e, "dl/phone-commands-json") {
			os.WriteFile(outfile, []byte(list), 0600)
			return "t", nil
		}
		expr = e
		os.WriteFile(outfile, []byte(`{"ok":true}`), 0600)
		return "t", nil
	})
	_ = cachedCommands()
	long := strings.Repeat("x", maxInlineArgBytes+100)
	rec := postJSON(handleCommand, `{"name":"append","args":["`+long+`"]}`)
	if rec.Code != 200 {
		t.Fatalf("long string: %d %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(expr, long) {
		t.Fatalf("long text spliced into elisp form")
	}
	if !strings.Contains(expr, "insert-file-contents") {
		t.Fatalf("expected temp-file read form, got %s", expr)
	}
}

// Emacs down: GET /api/commands returns an empty list instead of hanging,
// and POST /api/command rejects every name in Go.
func TestCommandsEmacsDown(t *testing.T) {
	resetCommands()
	stubEmacs(t, func(e string) (string, error) {
		return "", fmt.Errorf("emacsclient: can't find socket")
	})
	req := httptest.NewRequest("GET", "/api/commands", nil)
	rec := httptest.NewRecorder()
	handleCommands(rec, req)
	if rec.Code != 200 {
		t.Fatalf("GET commands down: %d", rec.Code)
	}
	var got struct {
		Commands []phoneCommand `json:"commands"`
	}
	json.Unmarshal(rec.Body.Bytes(), &got)
	if got.Commands != nil && len(got.Commands) != 0 {
		t.Fatalf("expected empty list, got %+v", got.Commands)
	}
	rec = postJSON(handleCommand, `{"name":"foo","args":[]}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("command while down: %d", rec.Code)
	}
}
