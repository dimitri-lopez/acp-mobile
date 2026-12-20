package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// --- Allowlisted Emacs commands: GET /api/commands, POST /api/command ---
//
// The daemon's `dl/phone-allow` list is fetched in the background (and on
// demand when the cache is empty) so a command added in Doom shows up on the
// phone with no app change. POST /api/command validates the name in Go
// against the cached list before anything reaches Emacs, then runs it with
// `dl/phone-call-to-file` (the result is written to a private temp file so
// large values never round-trip through emacsclient output).

type phoneCommand struct {
	Name    string     `json:"name"`
	Label   string     `json:"label"`
	Group   string     `json:"group"`
	Hidden  bool       `json:"hidden"`
	Async   bool       `json:"async"`
	Choices []string   `json:"choices"`
	Args    []phoneArg `json:"args"`
}

type phoneArg struct {
	Name string `json:"name"`
	Type string `json:"type"`
}

var (
	commandsMu     sync.Mutex
	commandsList   []phoneCommand
	commandsByName map[string]phoneCommand
	commandsWarms  bool
	// commandsReady is set once the first refresh has been attempted, so a
	// daemon that is down does not make every request block on a 3 s probe.
	commandsReady bool
)

// commandTimeout bounds a synchronous phone command. Async commands return
// at once; this timeout only applies to the emacsclient round-trip.
const commandTimeout = 2 * time.Second

// maxInlineArgBytes: longer string arguments are handed to the daemon via a
// temp file instead of being spliced into the --eval form.
const maxInlineArgBytes = 8192

var numberLiteralRe = regexp.MustCompile(`^[+-]?[0-9]+(\.[0-9]+)?$`)

// commandsJSONElisp writes the daemon's command list as raw JSON to outfile.
// The list is small, but the to-file form avoids unquoting an elisp-escaped
// string printed by emacsclient.
func commandsJSONElisp(outfile string) string {
	return fmt.Sprintf(`(with-temp-file %s (insert (dl/phone-commands-json)))`, elispString(outfile))
}

// emacsTempDir returns a directory the server and the Emacs daemon both
// reach. /tmp is not shared between this process and the daemon in some
// setups (the harness runs the daemon in a private mount), so temp files
// that cross the boundary live under the state dir, like the doc saver.
func emacsTempDir() (string, error) {
	d := filepath.Join(stateDir(), "tmp")
	if err := os.MkdirAll(d, 0700); err != nil {
		return "", err
	}
	return d, nil
}

func refreshCommands() {
	commandsMu.Lock()
	commandsReady = true
	commandsMu.Unlock()
	base, err := emacsTempDir()
	if err != nil {
		return
	}
	dir, err := os.MkdirTemp(base, "commands-")
	if err != nil {
		return
	}
	defer os.RemoveAll(dir)
	out := filepath.Join(dir, "commands.json")

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if _, err := runEmacs(ctx, commandsJSONElisp(out)); err != nil {
		log.Printf("commands: refresh failed: %v", err)
		return // keep the last good list; Emacs may be down
	}
	data, err := os.ReadFile(out)
	if err != nil {
		log.Printf("commands: read failed: %v", err)
		return
	}
	var cmds []phoneCommand
	if err := json.Unmarshal(data, &cmds); err != nil {
		log.Printf("commands: bad list: %v", err)
		return
	}
	log.Printf("commands: refreshed %d commands", len(cmds))
	commandsMu.Lock()
	commandsList = cmds
	commandsByName = make(map[string]phoneCommand, len(cmds))
	for _, c := range cmds {
		commandsByName[c.Name] = c
	}
	commandsMu.Unlock()
}

// cachedCommands returns a copy of the last list, refreshing synchronously
// only on the very first call (before the background refresher has run).
func cachedCommands() []phoneCommand {
	commandsMu.Lock()
	l, ready := commandsList, commandsReady
	commandsMu.Unlock()
	if !ready {
		refreshCommands()
		commandsMu.Lock()
		l = commandsList
		commandsMu.Unlock()
	}
	return append([]phoneCommand(nil), l...)
}

func commandByName(name string) (phoneCommand, bool) {
	commandsMu.Lock()
	c, ok := commandsByName[name]
	commandsMu.Unlock()
	return c, ok
}

// startCommandsCache keeps the allowlist warm, like the sessions cache.
func startCommandsCache() {
	if commandsWarms {
		return
	}
	commandsWarms = true
	refreshCommands()
	go func() {
		for {
			time.Sleep(60 * time.Second)
			refreshCommands()
		}
	}()
}

func handleCommands(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	writeJSON(w, map[string]interface{}{"commands": cachedCommands()})
}

// commandArgElisp renders one argument as an elisp value. Strings go through
// elispString (large ones via a temp file the form reads), numbers are
// validated decimal literals, and choices are checked against the spec.
func commandArgElisp(v interface{}, arg phoneArg, spec phoneCommand, tmpDir string) (string, error) {
	switch arg.Type {
	case "number":
		switch n := v.(type) {
		case float64:
			if math.IsNaN(n) || math.IsInf(n, 0) {
				return "", fmt.Errorf("%s: not a finite number", arg.Name)
			}
			if n == math.Trunc(n) && math.Abs(n) < 1<<53 {
				return strconv.FormatInt(int64(n), 10), nil
			}
			return strconv.FormatFloat(n, 'f', -1, 64), nil
		case string:
			if !numberLiteralRe.MatchString(n) {
				return "", fmt.Errorf("%s: expected a number", arg.Name)
			}
			return n, nil
		default:
			return "", fmt.Errorf("%s: expected a number", arg.Name)
		}
	case "choice":
		s, ok := v.(string)
		if !ok {
			return "", fmt.Errorf("%s: expected a choice", arg.Name)
		}
		for _, c := range spec.Choices {
			if c == s {
				return elispString(s), nil
			}
		}
		return "", fmt.Errorf("%s: unknown choice %q", arg.Name, s)
	case "file":
		s, ok := v.(string)
		if !ok || strings.TrimSpace(s) == "" {
			return "", fmt.Errorf("%s: expected a file path", arg.Name)
		}
		return elispString(s), nil
	case "string", "id":
		s, ok := v.(string)
		if !ok {
			return "", fmt.Errorf("%s: expected text", arg.Name)
		}
		if len(s) <= maxInlineArgBytes {
			return elispString(s), nil
		}
		f, err := os.CreateTemp(tmpDir, "arg-*.txt")
		if err != nil {
			return "", err
		}
		if _, err := f.WriteString(s); err != nil {
			f.Close()
			os.Remove(f.Name())
			return "", err
		}
		if err := f.Close(); err != nil {
			os.Remove(f.Name())
			return "", err
		}
		// Read the file back into the list form; the temp file is removed
		// with the rest of tmpDir after the call.
		return fmt.Sprintf(`(with-temp-buffer (let ((coding-system-for-read 'utf-8)) (insert-file-contents %s)) (buffer-string))`, elispString(f.Name())), nil
	default:
		return "", fmt.Errorf("%s: unknown argument type %q", arg.Name, arg.Type)
	}
}

// commandCallElisp runs NAME with ARGS and writes the JSON result to OUTFILE.
func commandCallElisp(name, outfile string, argExprs []string) string {
	return fmt.Sprintf(`(dl/phone-call-to-file %s (list %s) %s)`,
		elispString(name), strings.Join(argExprs, " "), elispString(outfile))
}

func handleCommand(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxInlineArgBytes*2)
	var req struct {
		Name string        `json:"name"`
		Args []interface{} `json:"args"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	req.Name = strings.TrimSpace(req.Name)
	if req.Name == "" {
		writeJSONError(w, http.StatusBadRequest, "name is required")
		return
	}
	spec, ok := commandByName(req.Name)
	if !ok {
		writeJSONError(w, http.StatusBadRequest, "not an allowlisted command: "+req.Name)
		return
	}
	if len(req.Args) > len(spec.Args) {
		writeJSONError(w, http.StatusBadRequest, fmt.Sprintf("%s: too many arguments", req.Name))
		return
	}

	base, err := emacsTempDir()
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	dir, err := os.MkdirTemp(base, "command-")
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer os.RemoveAll(dir)

	argExprs := make([]string, 0, len(req.Args))
	for i, v := range req.Args {
		expr, err := commandArgElisp(v, spec.Args[i], spec, dir)
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		argExprs = append(argExprs, expr)
	}

	outfile := filepath.Join(dir, "result.json")
	ctx, cancel := context.WithTimeout(r.Context(), commandTimeout)
	defer cancel()
	if _, err := runEmacs(ctx, commandCallElisp(req.Name, outfile, argExprs)); err != nil {
		log.Printf("command %s: %v", req.Name, err)
		writeJSONError(w, http.StatusBadGateway, "Emacs did not answer: "+err.Error())
		return
	}
	data, err := os.ReadFile(outfile)
	if err != nil {
		writeJSONError(w, http.StatusBadGateway, "no result from Emacs")
		return
	}
	var res map[string]interface{}
	if err := json.Unmarshal(data, &res); err != nil {
		writeJSONError(w, http.StatusBadGateway, "bad result from Emacs: "+string(data))
		return
	}
	writeJSON(w, res)
}
