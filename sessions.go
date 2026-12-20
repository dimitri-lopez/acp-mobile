package main

import (
	"context"
	"sync"
	"time"
)

// --- warm session cache: /api/sessions never probes on a request ---
//
// probing every socket costs ~0.6 s (dial + read the whole replay) and Home
// polls /api/sessions every 6 s. The refresher below keeps the last probe
// result in memory and re-probes a socket only when its mtime moved (the
// multiplex server touches the socket file on activity, once per second) or
// the whole set is at most sessionFullProbeInterval old, so new and vanished
// sockets show up within one scan.

var (
	sessionsMu    sync.Mutex
	sessionsCache []sessionInfo // last probe result, not yet enriched
	lastFullProbe time.Time     // when the whole set was last probed
	sessionsWarms bool
	sockMtimes    = map[int]int64{} // pid -> mtime at the last probe
)

const (
	// sessionScanInterval is how often the refresher re-reads the socket dir.
	sessionScanInterval = 500 * time.Millisecond
	// sessionFullProbeInterval bounds how long a socket can go unprobed even
	// when its mtime never moved (state can still change: a "working" session
	// going idle after staleWorkingSecs).
	sessionFullProbeInterval = 5 * time.Second
)

// startSessionsCache keeps the probe result warm in the background.
func startSessionsCache() {
	if sessionsWarms {
		return
	}
	sessionsWarms = true
	go func() {
		for {
			refreshSessions()
			time.Sleep(sessionScanInterval)
		}
	}()
}

// cachedProbe returns a copy of the last probe result, probing synchronously
// only on the very first call (before the refresher has populated it).
var (
	emacsBufs   []emacsSession
	emacsBufsOK bool
)

// cachedEmacsSessions is the agent-shell buffer list from the last refresh.
func cachedEmacsSessions() ([]emacsSession, bool) {
	sessionsMu.Lock()
	defer sessionsMu.Unlock()
	return emacsBufs, emacsBufsOK
}

func cachedProbe() []sessionInfo {
	sessionsMu.Lock()
	l := sessionsCache
	sessionsMu.Unlock()
	if l == nil {
		refreshSessions()
		sessionsMu.Lock()
		l = sessionsCache
		sessionsMu.Unlock()
	}
	return append([]sessionInfo(nil), l...)
}

// refreshSessions re-probes sockets whose mtime changed (or that appeared)
// and drops vanished ones. The whole set is re-probed at most every
// sessionFullProbeInterval.
func refreshSessions() {
	socks := discoverSockets()

	sessionsMu.Lock()
	full := sessionsCache == nil || time.Since(lastFullProbe) >= sessionFullProbeInterval
	var toProbe []socketEntry
	for _, s := range socks {
		if mt, ok := sockMtimes[s.pid]; !ok || mt != s.mtime || full {
			toProbe = append(toProbe, s)
		}
	}
	prev := append([]sessionInfo(nil), sessionsCache...)
	sessionsMu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	probed := probeSockets(ctx, toProbe)
	cancel()

	// Merge: freshly probed infos win, unchanged sockets keep their cached
	// info, and sockets that vanished drop out (discoverSockets no longer
	// lists them). Order follows discoverSockets.
	byPid := map[int]sessionInfo{}
	for _, s := range probed {
		byPid[s.Pid] = s
	}
	for _, s := range prev {
		if _, ok := byPid[s.Pid]; !ok {
			byPid[s.Pid] = s
		}
	}
	var out []sessionInfo
	for _, s := range socks {
		if info, ok := byPid[s.pid]; ok {
			out = append(out, info)
		}
	}

	// Ask Emacs for its agent-shell buffers only when something changed or
	// at the full-probe interval: each call costs the daemon an emacsclient.
	sessionsMu.Lock()
	askEmacs := full || len(toProbe) > 0 || len(out) != len(sessionsCache)
	sessionsMu.Unlock()
	var bufs []emacsSession
	var bufsOK bool
	if askEmacs {
		bufs, bufsOK = emacsSessionsFn()
	}

	sessionsMu.Lock()
	if askEmacs {
		emacsBufs, emacsBufsOK = bufs, bufsOK
	}
	sessionsCache = out
	if full {
		lastFullProbe = time.Now()
	}
	for _, s := range toProbe {
		sockMtimes[s.pid] = s.mtime
	}
	sessionsMu.Unlock()
}
