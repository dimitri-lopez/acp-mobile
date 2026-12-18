package main

import (
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"testing"
)

func TestFileImages(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	png := []byte("\x89PNG\r\n\x1a\nfake")
	os.MkdirAll(filepath.Join(root, "fig"), 0700)
	os.WriteFile(filepath.Join(root, "fig", "a.png"), png, 0600)
	os.WriteFile(filepath.Join(root, "b.svg"), []byte("<svg/>"), 0600)
	os.WriteFile(filepath.Join(root, "note.org"), []byte("* x\n"), 0600)
	os.WriteFile(filepath.Join(outside, "s.png"), png, 0600)
	os.Symlink(filepath.Join(outside, "s.png"), filepath.Join(root, "link.png"))

	origRoots := docRoots
	docRoots = func() []string { return []string{root} }
	defer func() { docRoots = origRoots }()

	get := func(p string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("GET", "/api/file?path="+url.QueryEscape(p), nil)
		rec := httptest.NewRecorder()
		handleFile(rec, req)
		return rec
	}
	rec := get(filepath.Join(root, "fig", "a.png"))
	if rec.Code != 200 || rec.Body.String() != string(png) {
		t.Fatalf("png: %d %q", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); ct != "image/png" {
		t.Errorf("content-type %q", ct)
	}
	if rec.Header().Get("Last-Modified") == "" || rec.Header().Get("Cache-Control") == "" {
		t.Errorf("missing caching headers: %v", rec.Header())
	}
	// .. inside the path is cleaned before the roots check.
	if rec := get(filepath.Join(root, "fig", "..", "fig", "a.png")); rec.Code != 200 {
		t.Errorf("dotdot inside root: %d", rec.Code)
	}
	if rec := get(filepath.Join(root, "b.svg")); rec.Code != 200 || rec.Header().Get("Content-Security-Policy") == "" {
		t.Errorf("svg: %d csp=%q", rec.Code, rec.Header().Get("Content-Security-Policy"))
	}
	for p, want := range map[string]int{
		filepath.Join(root, "note.org"):         400, // not an image
		filepath.Join(outside, "s.png"):         403, // outside roots
		filepath.Join(root, "link.png"):         403, // symlink escaping the root
		filepath.Join(root, "missing.png"):      404,
		filepath.Join(root, "..", "x", "y.png"): 404,
		"fig/a.png":                             403, // relative
	} {
		if rec := get(p); rec.Code != want {
			t.Errorf("%s: got %d want %d", p, rec.Code, want)
		}
	}
	// Conditional GET answers 304.
	req := httptest.NewRequest("GET", "/api/file?path="+url.QueryEscape(filepath.Join(root, "fig", "a.png")), nil)
	req.Header.Set("If-Modified-Since", rec.Header().Get("Last-Modified"))
	rec2 := httptest.NewRecorder()
	handleFile(rec2, req)
	if rec2.Code != 304 {
		t.Errorf("conditional GET: %d", rec2.Code)
	}
}
