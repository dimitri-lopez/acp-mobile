package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func tu(id, status, raw string, content string) []byte {
	u := map[string]interface{}{"sessionUpdate": "tool_call_update", "toolCallId": id, "rawOutput": raw}
	if status != "" {
		u["status"] = status
	}
	if content != "" {
		u["content"] = []interface{}{map[string]interface{}{"type": "content", "content": map[string]string{"type": "text", "text": content}}}
	}
	b, _ := json.Marshal(map[string]interface{}{"jsonrpc": "2.0", "method": "session/update", "params": map[string]interface{}{"sessionId": "s", "update": u}})
	return b
}

func chunk(text string) []byte {
	return []byte(fmt.Sprintf(`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"s","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":%q}}}}`, text))
}

func updOf(t *testing.T, line []byte) map[string]interface{} {
	var m struct {
		Params struct {
			Update map[string]interface{} `json:"update"`
		} `json:"params"`
	}
	if err := json.Unmarshal(line, &m); err != nil {
		t.Fatal(err)
	}
	return m.Params.Update
}

func TestCompactReplayMergesToolRuns(t *testing.T) {
	var in [][]byte
	in = append(in, chunk("before"))
	for i := 0; i < 500; i++ {
		in = append(in, tu("a", "in_progress", strings.Repeat("x", i), "out so far"))
		if i%100 == 0 {
			in = append(in, tu("b", "in_progress", "b", ""))
		}
	}
	in = append(in, tu("a", "completed", "final", ""))
	in = append(in, chunk("after"))
	out := compactReplay(in)
	if len(out) != 4 {
		t.Fatalf("want 4 lines (chunk, b, a, chunk), got %d", len(out))
	}
	if !strings.Contains(string(out[0]), "before") || !strings.Contains(string(out[3]), "after") {
		t.Fatal("order of other messages changed")
	}
	b, a := updOf(t, out[1]), updOf(t, out[2])
	if b["toolCallId"] != "b" || a["toolCallId"] != "a" {
		t.Fatalf("ids in last-occurrence order: %v %v", b["toolCallId"], a["toolCallId"])
	}
	if a["status"] != "completed" || a["rawOutput"] != "final" {
		t.Fatalf("later fields win: %v", a)
	}
	// Empty content in the last update must not wipe the earlier content.
	if c, ok := a["content"].([]interface{}); !ok || len(c) != 1 {
		t.Fatalf("content kept from earlier update: %v", a["content"])
	}
}

func TestCompactReplayTruncatesRawOutput(t *testing.T) {
	big := strings.Repeat("y", 100<<10)
	out := compactReplay([][]byte{tu("a", "completed", big, "")})
	ro := updOf(t, out[0])["rawOutput"].(string)
	if len(ro) > replayRawOutputMax+32 || !strings.HasSuffix(ro, "(truncated)") {
		t.Fatalf("rawOutput not truncated: %d", len(ro))
	}
}

func TestCompactReplayTrimsOldPermissionsOnly(t *testing.T) {
	big := strings.Repeat("z", 200<<10)
	perm := func(id int) []byte {
		b, _ := json.Marshal(map[string]interface{}{"jsonrpc": "2.0", "id": id, "method": "session/request_permission", "params": map[string]interface{}{
			"sessionId": "s", "options": []interface{}{},
			"toolCall": map[string]interface{}{"toolCallId": "t", "content": []interface{}{map[string]interface{}{"type": "diff", "path": "/x", "oldText": big, "newText": big}}},
		}})
		return b
	}
	out := compactReplay([][]byte{perm(1), chunk("x"), perm(2)})
	if len(out[0]) > 2*replayPermTextMax+4096 {
		t.Fatalf("old permission not trimmed: %d bytes", len(out[0]))
	}
	if len(out[2]) < 400<<10 {
		t.Fatalf("last message (possibly unanswered permission) must stay intact: %d bytes", len(out[2]))
	}
	var m map[string]interface{}
	if json.Unmarshal(out[0], &m) != nil || m["id"].(float64) != 1 {
		t.Fatal("trimmed permission lost its id")
	}
}

func TestCompactReplayLeavesOtherLinesUntouched(t *testing.T) {
	in := [][]byte{[]byte(`{"jsonrpc":"2.0","id":1,"result":{}}`), chunk("hi"), []byte(`not json "tool_call_update"`)}
	out := compactReplay(in)
	for i := range in {
		if string(in[i]) != string(out[i]) {
			t.Fatalf("line %d changed: %s", i, out[i])
		}
	}
}
