package main

// Replay compaction: acp-multiplex replays every message a session ever sent.
// Agents that stream tool output (omp) send the whole output so far with
// every tool_call_update, so a long command leaves thousands of updates and
// tens of MB (one 72 MB replay took 36 s to open). The app applies tool
// updates by overwriting fields, so the replay is compacted before it is
// sent: each run of consecutive tool_call_update messages collapses to one
// merged update per toolCallId (later fields win, as in the app), large
// rawOutput strings are cut to what the app displays, and large diff texts
// inside permission requests other than the last message are trimmed.
// Live traffic after the replay is forwarded unchanged.

import (
	"bytes"
	"encoding/json"
	"unicode/utf8"
)

const (
	replayBeginMsg = `{"jsonrpc":"2.0","method":"acp-mobile/replay_begin"}`
	replayEndMsg   = `{"jsonrpc":"2.0","method":"acp-mobile/replay_end"}`
)

const (
	replayRawOutputMax = 32 << 10 // the app shows the first 30000 chars
	replayPermTextMax  = 48 << 10 // per diff oldText/newText in answered permissions
)

type replayUpdateMsg struct {
	JSONRPC string                     `json:"jsonrpc,omitempty"`
	Method  string                     `json:"method"`
	Params  map[string]json.RawMessage `json:"params"`
}

// toolUpdate returns the parsed message and its update map when line is a
// session/update tool_call_update; ok is false otherwise.
func toolUpdate(line []byte) (msg replayUpdateMsg, upd map[string]json.RawMessage, id string, ok bool) {
	if !bytes.Contains(line, []byte(`"tool_call_update"`)) {
		return
	}
	if json.Unmarshal(line, &msg) != nil || msg.Method != "session/update" || msg.Params == nil {
		return
	}
	if json.Unmarshal(msg.Params["update"], &upd) != nil || upd == nil {
		return
	}
	var su string
	json.Unmarshal(upd["sessionUpdate"], &su)
	if su != "tool_call_update" {
		return
	}
	json.Unmarshal(upd["toolCallId"], &id)
	return msg, upd, id, id != ""
}

func isEmptyJSON(v json.RawMessage) bool {
	t := bytes.TrimSpace(v)
	return len(t) == 0 || bytes.Equal(t, []byte("null")) || bytes.Equal(t, []byte("[]")) || bytes.Equal(t, []byte("{}"))
}

// mergeToolUpdate applies src onto dst with the app's rules: content,
// locations and rawInput only when non-empty; everything else when present.
func mergeToolUpdate(dst, src map[string]json.RawMessage) {
	for k, v := range src {
		switch k {
		case "content", "locations", "rawInput":
			if isEmptyJSON(v) {
				continue
			}
		}
		dst[k] = v
	}
}

// cutUTF8 returns s cut to at most n bytes, never splitting a multibyte
// character (n is a byte limit on the decoded text, not the raw JSON).
func cutUTF8(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

func truncateRawOutput(upd map[string]json.RawMessage) {
	v, ok := upd["rawOutput"]
	if !ok || len(v) <= replayRawOutputMax {
		return
	}
	var s string
	if json.Unmarshal(v, &s) == nil {
		// v is the raw JSON (escapes included); the decoded s may be shorter.
		if len(s) <= replayRawOutputMax {
			return
		}
		b, _ := json.Marshal(cutUTF8(s, replayRawOutputMax) + "\n… (truncated)")
		upd["rawOutput"] = b
		return
	}
	// Structured output: keep it as text, cut.
	b, _ := json.Marshal(cutUTF8(string(v), replayRawOutputMax) + "\n… (truncated)")
	upd["rawOutput"] = b
}

func encodeToolUpdate(msg replayUpdateMsg, upd map[string]json.RawMessage) []byte {
	truncateRawOutput(upd)
	u, err := json.Marshal(upd)
	if err != nil {
		return nil
	}
	params := map[string]json.RawMessage{}
	for k, v := range msg.Params {
		params[k] = v
	}
	params["update"] = u
	msg.Params = params
	out, err := json.Marshal(msg)
	if err != nil {
		return nil
	}
	return out
}

// trimPermission cuts long diff texts in a permission request's toolCall.
func trimPermission(line []byte) []byte {
	if len(line) <= 2*replayPermTextMax || !bytes.Contains(line, []byte(`"session/request_permission"`)) {
		return line
	}
	var msg map[string]json.RawMessage
	if json.Unmarshal(line, &msg) != nil {
		return line
	}
	var params map[string]json.RawMessage
	if json.Unmarshal(msg["params"], &params) != nil {
		return line
	}
	var tc map[string]json.RawMessage
	if json.Unmarshal(params["toolCall"], &tc) != nil {
		return line
	}
	var content []map[string]json.RawMessage
	if json.Unmarshal(tc["content"], &content) != nil {
		return line
	}
	changed := false
	for _, c := range content {
		for _, k := range []string{"oldText", "newText"} {
			var s string
			// Guard on the decoded length: the raw JSON v counts escapes
			// (\n, \", \uXXXX), so len(v) > max does not mean len(s) > max.
			if v, ok := c[k]; ok && len(v) > replayPermTextMax && json.Unmarshal(v, &s) == nil && len(s) > replayPermTextMax {
				b, _ := json.Marshal(cutUTF8(s, replayPermTextMax) + "\n… (truncated)")
				c[k] = b
				changed = true
			}
		}
	}
	if !changed {
		return line
	}
	tc["content"], _ = json.Marshal(content)
	params["toolCall"], _ = json.Marshal(tc)
	msg["params"], _ = json.Marshal(params)
	out, err := json.Marshal(msg)
	if err != nil {
		return line
	}
	return out
}

// toolUpdateID cheaply recognises a tool_call_update line and returns its
// toolCallId without parsing the JSON (most of a long replay is these).
func toolUpdateID(line []byte) (string, bool) {
	if !bytes.Contains(line, []byte(`"sessionUpdate":"tool_call_update"`)) {
		return "", false
	}
	key := []byte(`"toolCallId":"`)
	j := bytes.Index(line, key)
	if j < 0 {
		return "", false
	}
	rest := line[j+len(key):]
	k := bytes.IndexByte(rest, '"')
	if k <= 0 || bytes.IndexByte(rest[:k], '\\') >= 0 {
		return "", false
	}
	return string(rest[:k]), true
}

// mergeRun collapses one run of tool updates (line indices per id, in order)
// into one update per id. It parses the last update of each id and walks
// back only while a field the app keeps sticky (content, locations,
// rawInput, title, kind) is still missing.
func mergeRun(lines [][]byte, idx []int) ([]byte, bool) {
	msg, upd, _, ok := toolUpdate(lines[idx[len(idx)-1]])
	if !ok {
		return nil, false
	}
	missing := func() [][]byte {
		var ks [][]byte
		for _, k := range []string{"content", "locations", "rawInput", "title", "kind"} {
			if v, ok := upd[k]; !ok || isEmptyJSON(v) {
				ks = append(ks, []byte(`"`+k+`":`))
			}
		}
		return ks
	}
	for j := len(idx) - 2; j >= 0; j-- {
		ks := missing()
		if len(ks) == 0 {
			break
		}
		// Parse an older update only if it can fill a missing field.
		hit := false
		for _, k := range ks {
			if bytes.Contains(lines[idx[j]], k) {
				hit = true
				break
			}
		}
		if !hit {
			continue
		}
		_, older, _, ok := toolUpdate(lines[idx[j]])
		if !ok {
			continue
		}
		for k, v := range older {
			if cur, has := upd[k]; has && !isEmptyJSON(cur) {
				continue
			}
			switch k {
			case "content", "locations", "rawInput":
				if isEmptyJSON(v) {
					continue
				}
			}
			if _, has := upd[k]; has && k != "content" && k != "locations" && k != "rawInput" {
				continue // a later update set it (even to empty): later wins
			}
			upd[k] = v
		}
	}
	b := encodeToolUpdate(msg, upd)
	return b, b != nil
}

// compactReplay returns the replay notifications with tool update runs
// merged and oversized payloads trimmed. Order of everything else is kept.
func compactReplay(lines [][]byte) [][]byte {
	out := make([][]byte, 0, len(lines))
	per := map[string][]int{}
	var order []string // ids by last occurrence in the run
	var runIdx []int
	flush := func() {
		if len(order) == 0 {
			return
		}
		var merged [][]byte
		ok := true
		for _, id := range order {
			b, good := mergeRun(lines, per[id])
			if !good {
				ok = false
				break
			}
			merged = append(merged, b)
		}
		if ok {
			out = append(out, merged...)
		} else {
			for _, i := range runIdx {
				out = append(out, lines[i]) // could not re-encode: send as is
			}
		}
		per = map[string][]int{}
		order = order[:0]
		runIdx = runIdx[:0]
	}
	for i, line := range lines {
		id, ok := toolUpdateID(line)
		if !ok {
			flush()
			if i < len(lines)-1 {
				line = trimPermission(line)
			}
			out = append(out, line)
			continue
		}
		runIdx = append(runIdx, i)
		if _, seen := per[id]; seen {
			for j, o := range order {
				if o == id {
					order = append(order[:j], order[j+1:]...)
					break
				}
			}
		}
		per[id] = append(per[id], i)
		order = append(order, id)
	}
	flush()
	return out
}
