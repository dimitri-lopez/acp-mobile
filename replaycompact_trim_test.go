package main

import (
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"
)

func permLine(t *testing.T, newText string) []byte {
	t.Helper()
	msg := map[string]interface{}{
		"jsonrpc": "2.0", "id": 7, "method": "session/request_permission",
		"params": map[string]interface{}{
			"sessionId": "s",
			"toolCall": map[string]interface{}{
				"toolCallId": "t1",
				"content":    []interface{}{map[string]interface{}{"type": "diff", "path": "/x", "oldText": "a", "newText": newText}},
			},
		},
	}
	b, err := json.Marshal(msg)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func permNewText(t *testing.T, line []byte) string {
	t.Helper()
	var m struct {
		Params struct {
			ToolCall struct {
				Content []struct {
					NewText string `json:"newText"`
				} `json:"content"`
			} `json:"toolCall"`
		} `json:"params"`
	}
	if err := json.Unmarshal(line, &m); err != nil {
		t.Fatalf("output is not JSON: %v", err)
	}
	return m.Params.ToolCall.Content[0].NewText
}

// The panic seen on β: the raw JSON of newText is over the limit only
// because of escapes; the decoded text is under it.
func TestTrimPermissionEscapedUnderLimit(t *testing.T) {
	// "\n" decodes to 1 byte but takes 2 in JSON: 30 KB decoded, ~60 KB raw.
	s := strings.Repeat("a\n", 15<<10)
	line := permLine(t, s+strings.Repeat("y", 2*replayPermTextMax)[:0]) // keep it under the decoded limit
	if len(line) <= 2*replayPermTextMax {
		// make the line itself long enough to be considered
		line = permLine(t, strings.Repeat("\n", replayPermTextMax-10))
	}
	var raw struct {
		Params struct {
			ToolCall struct {
				Content []map[string]json.RawMessage `json:"content"`
			} `json:"toolCall"`
		} `json:"params"`
	}
	json.Unmarshal(line, &raw)
	rawLen := len(raw.Params.ToolCall.Content[0]["newText"])
	decoded := permNewText(t, line)
	if !(rawLen > replayPermTextMax && len(decoded) <= replayPermTextMax) {
		t.Fatalf("bad fixture: raw %d decoded %d", rawLen, len(decoded))
	}
	if len(line) <= 2*replayPermTextMax {
		t.Fatalf("bad fixture: line %d too short to be trimmed", len(line))
	}
	out := trimPermission(line) // panicked before the fix
	if got := permNewText(t, out); got != decoded {
		t.Errorf("text under the decoded limit was changed: %d -> %d bytes", len(decoded), len(got))
	}
}

// Multibyte text over the limit is cut on a rune boundary.
func TestTrimPermissionMultibyte(t *testing.T) {
	// 3-byte runes, offset by one ASCII byte so the limit falls mid-rune.
	s := "x" + strings.Repeat("é", replayPermTextMax) // é is 2 bytes; plus mix 3-byte below
	s += strings.Repeat("中", replayPermTextMax/3)
	line := permLine(t, s)
	out := trimPermission(line)
	got := permNewText(t, out)
	if !strings.HasSuffix(got, "\n… (truncated)") {
		t.Fatalf("not truncated (%d bytes)", len(got))
	}
	body := strings.TrimSuffix(got, "\n… (truncated)")
	if len(body) > replayPermTextMax {
		t.Errorf("cut text %d bytes > limit %d", len(body), replayPermTextMax)
	}
	if !utf8.ValidString(body) || strings.ContainsRune(body, utf8.RuneError) {
		t.Errorf("cut split a multibyte character")
	}
	if !strings.HasPrefix(s, body) {
		t.Errorf("cut text is not a prefix of the original")
	}
}

func TestTruncateRawOutputDecodedAndRunes(t *testing.T) {
	// Escaped string: raw over the limit, decoded under it: unchanged.
	s := strings.Repeat("\t", replayRawOutputMax-5)
	b, _ := json.Marshal(s)
	upd := map[string]json.RawMessage{"rawOutput": b}
	if len(b) <= replayRawOutputMax {
		t.Fatalf("bad fixture %d", len(b))
	}
	truncateRawOutput(upd)
	var got string
	json.Unmarshal(upd["rawOutput"], &got)
	if got != s {
		t.Errorf("under-limit decoded output changed: %d -> %d", len(s), len(got))
	}
	// Multibyte over the limit: cut on a rune boundary.
	m := "x" + strings.Repeat("中", replayRawOutputMax)
	b, _ = json.Marshal(m)
	upd = map[string]json.RawMessage{"rawOutput": b}
	truncateRawOutput(upd)
	json.Unmarshal(upd["rawOutput"], &got)
	body := strings.TrimSuffix(got, "\n… (truncated)")
	if body == got || len(body) > replayRawOutputMax || strings.ContainsRune(body, utf8.RuneError) || !strings.HasPrefix(m, body) {
		t.Errorf("multibyte rawOutput cut wrong: len %d, valid %v", len(body), !strings.ContainsRune(body, utf8.RuneError))
	}
	// Structured (non-string) output: cut as text, still valid UTF-8.
	obj := map[string]string{"out": strings.Repeat("中", replayRawOutputMax)}
	b, _ = json.Marshal(obj)
	upd = map[string]json.RawMessage{"rawOutput": b}
	truncateRawOutput(upd)
	json.Unmarshal(upd["rawOutput"], &got)
	if strings.ContainsRune(got, utf8.RuneError) {
		t.Errorf("structured rawOutput cut split a rune")
	}
}

func TestCutUTF8(t *testing.T) {
	for _, c := range []struct {
		s    string
		n    int
		want string
	}{
		{"abc", 5, "abc"},
		{"abc", 2, "ab"},
		{"a中b", 2, "a"},
		{"a中b", 3, "a"},
		{"a中b", 4, "a中"},
		{"中", 0, ""},
	} {
		if got := cutUTF8(c.s, c.n); got != c.want {
			t.Errorf("cutUTF8(%q, %d) = %q, want %q", c.s, c.n, got, c.want)
		}
	}
}
