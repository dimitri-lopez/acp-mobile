package main

// Exported org HTML survives restarts in <state>/org-cache, keyed by path and
// validated by mtime+size, and the newest reports are exported in the
// background so opening one is instant (a long paper takes ~10 s in Emacs).

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

func diskCachePath(real string) string {
	h := sha256.Sum256([]byte(real))
	return filepath.Join(stateDir(), "org-cache", hex.EncodeToString(h[:12])+".html")
}

func cacheStamp(fi os.FileInfo) string {
	return strconv.FormatInt(fi.ModTime().UnixNano(), 10) + " " + strconv.FormatInt(fi.Size(), 10) + "\n"
}

func readDiskCache(real string, fi os.FileInfo) (string, bool) {
	b, err := os.ReadFile(diskCachePath(real))
	if err != nil {
		return "", false
	}
	s := string(b)
	stamp := cacheStamp(fi)
	if !strings.HasPrefix(s, stamp) {
		return "", false
	}
	return s[len(stamp):], true
}

func writeDiskCache(real string, fi os.FileInfo, html string) {
	p := diskCachePath(real)
	if os.MkdirAll(filepath.Dir(p), 0o700) != nil {
		return
	}
	tmp := p + ".tmp"
	if os.WriteFile(tmp, []byte(cacheStamp(fi)+html), 0o600) == nil {
		os.Rename(tmp, p)
	}
}

var prewarmMu sync.Mutex

// prewarmReports exports the newest org reports that have no fresh cache,
// one at a time, in the background. Concurrent calls are dropped.
func prewarmReports(entries []reportEntry, n int) {
	if !prewarmMu.TryLock() {
		return
	}
	go func() {
		defer prewarmMu.Unlock()
		done := 0
		for _, e := range entries {
			if done >= n {
				return
			}
			if !strings.HasSuffix(strings.ToLower(e.Path), ".org") {
				continue
			}
			real, err := filepath.EvalSymlinks(expandHome(e.Path))
			if err != nil {
				continue
			}
			fi, err := os.Stat(real)
			if err != nil || fi.Size() > 4<<20 {
				continue
			}
			orgCacheMu.Lock()
			c, ok := orgCache[real]
			orgCacheMu.Unlock()
			if ok && c.mtime.Equal(fi.ModTime()) {
				continue
			}
			if _, ok := readDiskCache(real, fi); ok {
				continue
			}
			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			renderOrg(ctx, real)
			cancel()
			done++
		}
	}()
}
