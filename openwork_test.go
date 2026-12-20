package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"sync/atomic"
	"testing"
	"time"
)

// TestOpenWorkEndpoint stubs runEmacs to write a fixed dl/open-work-json
// result to the outfile phoneCall names, and checks the endpoint, the cache
// and the unavailable fallback. Never reaches the live daemon.
func TestOpenWorkEndpoint(t *testing.T) {
	owCache = openWorkCache{}
	t.Cleanup(func() { owCache = openWorkCache{} })
	outRe := regexp.MustCompile(`"(/[^"]*acp-phone-[^"]*\.json)"`)
	fake := map[string]interface{}{
		"ok": true,
		"files": []interface{}{
			map[string]interface{}{"name": "notes.org", "path": "/tmp/notes.org", "dir": "/tmp/", "modified": true},
		},
		"sessions": []interface{}{
			map[string]interface{}{"buffer": "*agent: Test*", "sessionId": "s-1", "dir": "/tmp/", "harness": "hermes", "pid": 7, "busy": false},
		},
	}
	var calls int32
	orig := runEmacs
	runEmacs = func(_ context.Context, expr string) ([]byte, error) {
		atomic.AddInt32(&calls, 1)
		m := outRe.FindStringSubmatch(expr)
		if m == nil {
			t.Errorf("no outfile in expr: %s", expr)
			return nil, os.ErrInvalid
		}
		b, _ := json.Marshal(fake)
		if err := os.WriteFile(m[1], b, 0o600); err != nil {
			return nil, err
		}
		return []byte("t"), nil
	}
	defer func() { runEmacs = orig }()

	for i := 0; i < 2; i++ {
		rec := httptest.NewRecorder()
		handleOpenWork(rec, httptest.NewRequest(http.MethodGet, "/api/openwork", nil))
		if rec.Code != 200 {
			t.Fatalf("status %d", rec.Code)
		}
		var d map[string]interface{}
		if err := json.Unmarshal(rec.Body.Bytes(), &d); err != nil {
			t.Fatalf("json: %v %s", err, rec.Body)
		}
		if d["ok"] != true {
			t.Fatalf("ok: %s", rec.Body)
		}
		files := d["files"].([]interface{})
		if len(files) != 1 || files[0].(map[string]interface{})["name"] != "notes.org" {
			t.Errorf("files %v", files)
		}
		if len(d["sessions"].([]interface{})) != 1 {
			t.Errorf("sessions %v", d["sessions"])
		}
	}
	if atomic.LoadInt32(&calls) != 1 {
		t.Errorf("second request within TTL should hit the cache: %d Emacs calls", calls)
	}
	// method check
	rec := httptest.NewRecorder()
	handleOpenWork(rec, httptest.NewRequest(http.MethodDelete, "/api/openwork", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("DELETE: %d", rec.Code)
	}
	// unavailable: stale cache is kept when Emacs stops answering
	owCache.at = time.Now().Add(-time.Minute)
	runEmacs = func(context.Context, string) ([]byte, error) { return []byte("no-phone-api"), nil }
	rec = httptest.NewRecorder()
	handleOpenWork(rec, httptest.NewRequest(http.MethodGet, "/api/openwork", nil))
	if rec.Code != 200 || !regexp.MustCompile(`"ok":true`).Match(rec.Body.Bytes()) {
		t.Errorf("stale fallback: %d %s", rec.Code, rec.Body)
	}
	// nothing cached at all: available:false
	owCache = openWorkCache{}
	rec = httptest.NewRecorder()
	handleOpenWork(rec, httptest.NewRequest(http.MethodGet, "/api/openwork", nil))
	if rec.Code != 200 || !regexp.MustCompile(`"available":false`).Match(rec.Body.Bytes()) {
		t.Errorf("unavailable: %d %s", rec.Code, rec.Body)
	}
}
