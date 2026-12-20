package main

import (
	"bufio"
	"encoding/json"
	"net"
	"os"
	"testing"
	"time"
)

// Manual check against a live socket (read-only):
//   ACP_REPLAY_SOCK=/run/user/1000/acp-multiplex/<pid>.sock go test -run LiveReplay -v
func TestLiveReplaySummary(t *testing.T) {
	path := os.Getenv("ACP_REPLAY_SOCK")
	if path == "" {
		t.Skip("set ACP_REPLAY_SOCK")
	}
	c, err := net.Dial("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	r := bufio.NewReaderSize(c, 1<<20)
	var lines [][]byte
	for {
		c.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
		l, err := r.ReadBytes('\n')
		if len(l) > 1 {
			lines = append(lines, l[:len(l)-1])
		}
		if err != nil {
			break
		}
	}
	t0 := time.Now()
	out := compactReplay(lines)
	t.Logf("in %d out %d in %v", len(lines), len(out), time.Since(t0))
	sum := func(l []byte) string {
		var m struct {
			Method string `json:"method"`
			Params struct {
				Update struct {
					S  string `json:"sessionUpdate"`
					ID string `json:"toolCallId"`
					St string `json:"status"`
				} `json:"update"`
			} `json:"params"`
		}
		if json.Unmarshal(l, &m) != nil {
			return "UNPARSEABLE " + string(l[:min(80, len(l))])
		}
		return m.Method + " " + m.Params.Update.S + " " + m.Params.Update.ID + " " + m.Params.Update.St
	}
	for i := 0; i < min(40, len(out)); i++ {
		t.Logf("%3d %d %s", i, len(out[i]), sum(out[i]))
	}
}
