package main

import (
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"testing"
	"time"
)

// jsonLine marshals a value into a single replay line.
func jsonLine(v interface{}) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}

// startFakeMultiplex listens on a unix socket named <pid>.sock, replays the
// given lines to each dialer, then holds the connection until the client
// hangs up. dials counts every accepted connection (one per probeSocket).
func startFakeMultiplex(t *testing.T, sockDir, pid string, replay [][]byte) *atomic.Int64 {
	t.Helper()
	path := filepath.Join(sockDir, pid+".sock")
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { ln.Close() })
	var dials atomic.Int64
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			dials.Add(1)
			go func(c net.Conn) {
				defer c.Close()
				for _, m := range replay {
					c.Write(append(m, '\n'))
				}
				buf := make([]byte, 4096)
				for {
					c.SetReadDeadline(time.Now().Add(5 * time.Second))
					if _, err := c.Read(buf); err != nil {
						return
					}
				}
			}(conn)
		}
	}()
	return &dials
}

// resetSessionsCache clears the package cache so a test starts from scratch.
func resetSessionsCache() {
	sessionsMu.Lock()
	sessionsCache = nil
	lastFullProbe = time.Time{}
	sockMtimes = map[int]int64{}
	sessionsMu.Unlock()
}

// TestSessionsCache verifies the background refresher probes a socket once,
// does not re-probe it while its mtime is unchanged, re-probes it when the
// mtime moves, and drops a vanished socket.
func TestSessionsCache(t *testing.T) {
	tmpDir := t.TempDir()
	sockDir := filepath.Join(tmpDir, "acp-multiplex")
	if err := os.MkdirAll(sockDir, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("XDG_RUNTIME_DIR", tmpDir)
	resetSessionsCache()
	t.Cleanup(resetSessionsCache)

	// The socket's pid must be a live process for discoverSockets to keep it;
	// the test process itself qualifies.
	pid := strconv.Itoa(os.Getpid())
	replay := [][]byte{
		jsonLine(map[string]interface{}{
			"jsonrpc": "2.0", "method": "acp-multiplex/meta",
			"params": map[string]interface{}{"name": "Hermes Agent @ test"},
		}),
		jsonLine(map[string]interface{}{
			"jsonrpc": "2.0", "method": "session/update",
			"params": map[string]interface{}{
				"sessionId": "20261219_000000_0000000",
				"update":    map[string]interface{}{"sessionUpdate": "turn_complete"},
			},
		}),
	}
	dials := startFakeMultiplex(t, sockDir, pid, replay)

	refreshSessions()
	sessions := cachedProbe()
	if len(sessions) != 1 {
		t.Fatalf("want 1 session, got %d: %+v", len(sessions), sessions)
	}
	if sessions[0].SessionID != "20261219_000000_0000000" {
		t.Fatalf("wrong session id: %q", sessions[0].SessionID)
	}
	if sessions[0].BufferName != "Hermes Agent @ test" {
		t.Fatalf("wrong buffer name: %q", sessions[0].BufferName)
	}
	if got := dials.Load(); got != 1 {
		t.Fatalf("want 1 probe, got %d", got)
	}

	// Unchanged mtime → no re-probe.
	refreshSessions()
	if got := dials.Load(); got != 1 {
		t.Fatalf("unchanged socket re-probed: %d dials", got)
	}

	// Touched mtime → re-probe.
	sockPath := filepath.Join(sockDir, pid+".sock")
	future := time.Now().Add(10 * time.Second)
	if err := os.Chtimes(sockPath, future, future); err != nil {
		t.Fatalf("chtimes: %v", err)
	}
	refreshSessions()
	if got := dials.Load(); got != 2 {
		t.Fatalf("touched socket not re-probed: %d dials", got)
	}

	// Vanished socket → dropped from the cache.
	if err := os.Remove(sockPath); err != nil {
		t.Fatal(err)
	}
	refreshSessions()
	if got := len(cachedProbe()); got != 0 {
		t.Fatalf("vanished socket still cached: %d sessions", got)
	}
}
