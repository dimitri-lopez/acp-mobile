// Command fakemux is a scripted fake acp-multiplex server for the
// integration test harness. It listens on $XDG_RUNTIME_DIR/acp-multiplex/<pid>.sock
// (so acp-mobile discovers it by pid, see discoverSockets in main.go) and
// replays a JSON-lines scenario to every connecting client. It can stream
// further messages on a timer after the replay, and can drop live client
// connections on command (to simulate a sleeping phone / socket loss).
//
// It never touches a real multiplex socket, an agent session, or Emacs.
package main

import (
	"bufio"
	"flag"
	"log"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

var (
	scenario = flag.String("scenario", "", "JSON-lines file to replay on connect (required)")
	stream   = flag.String("stream", "", "JSON-lines file to stream after the replay (optional)")
	dir      = flag.String("dir", "", "socket dir (default $XDG_RUNTIME_DIR/acp-multiplex)")
	replayMs = flag.Int("replay-ms", 0, "delay between replayed lines (0 = burst)")
	streamMs = flag.Int("stream-ms", 400, "delay between streamed lines (must exceed the 150 ms replay idle gap)")
	stale    = flag.Bool("stale", false, "set the socket mtime 1h in the past so the server reports idle for a busy replay")
)

func main() {
	flag.Parse()
	if *scenario == "" {
		log.Fatal("-scenario is required")
	}

	sockDir := *dir
	if sockDir == "" {
		base := os.Getenv("XDG_RUNTIME_DIR")
		if base == "" {
			base = os.TempDir()
		}
		sockDir = filepath.Join(base, "acp-multiplex")
	}
	if err := os.MkdirAll(sockDir, 0700); err != nil {
		log.Fatal(err)
	}

	replay := readLines(*scenario)
	streamLines := readLines(*stream)

	pid := os.Getpid()
	sockPath := filepath.Join(sockDir, strconv.Itoa(pid)+".sock")
	ctlPath := filepath.Join(sockDir, strconv.Itoa(pid)+".ctl")
	os.Remove(sockPath)
	os.Remove(ctlPath)

	l, err := net.Listen("unix", sockPath)
	if err != nil {
		log.Fatal(err)
	}
	if *stale {
		old := time.Now().Add(-time.Hour)
		if err := os.Chtimes(sockPath, old, old); err != nil {
			log.Fatal(err)
		}
	}

	cl, err := net.Listen("unix", ctlPath)
	if err != nil {
		log.Fatal(err)
	}

	var mu sync.Mutex
	conns := map[net.Conn]struct{}{}

	// Control socket: one command per line.
	//   drop  — close every open client connection (socket loss).
	//   quit  — remove sockets and exit.
	go func() {
		for {
			c, err := cl.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				sc := bufio.NewScanner(c)
				for sc.Scan() {
					switch strings.TrimSpace(sc.Text()) {
					case "drop":
						mu.Lock()
						for cc := range conns {
							cc.Close()
							delete(conns, cc)
						}
						mu.Unlock()
					case "quit":
						os.Remove(sockPath)
						os.Remove(ctlPath)
						os.Exit(0)
					}
				}
			}(c)
		}
	}()

	log.Printf("fakemux pid=%d socket=%s scenario=%s", pid, sockPath, filepath.Base(*scenario))

	for {
		c, err := l.Accept()
		if err != nil {
			return
		}
		mu.Lock()
		conns[c] = struct{}{}
		mu.Unlock()
		go serve(c, replay, streamLines, &mu, conns)
	}
}

func serve(c net.Conn, replay, stream [][]byte, mu *sync.Mutex, conns map[net.Conn]struct{}) {
	defer func() {
		mu.Lock()
		delete(conns, c)
		mu.Unlock()
		c.Close()
	}()

	for _, ln := range replay {
		if _, err := c.Write(append(append([]byte(nil), ln...), '\n')); err != nil {
			return
		}
		if *replayMs > 0 {
			time.Sleep(time.Duration(*replayMs) * time.Millisecond)
		}
	}
	for _, ln := range stream {
		if _, err := c.Write(append(append([]byte(nil), ln...), '\n')); err != nil {
			return
		}
		time.Sleep(time.Duration(*streamMs) * time.Millisecond)
	}

	// Keep the connection open for live client traffic; ignore what arrives.
	buf := make([]byte, 4096)
	for {
		if _, err := c.Read(buf); err != nil {
			return
		}
	}
}

func readLines(path string) [][]byte {
	if path == "" {
		return nil
	}
	f, err := os.Open(path)
	if err != nil {
		log.Fatal(err)
	}
	defer f.Close()
	var out [][]byte
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 1024*1024), 8*1024*1024)
	for sc.Scan() {
		line := strings.TrimRight(sc.Text(), "\r")
		if strings.TrimSpace(line) == "" {
			continue
		}
		out = append(out, []byte(line))
	}
	if err := sc.Err(); err != nil {
		log.Fatalf("reading %s: %v", path, err)
	}
	return out
}
