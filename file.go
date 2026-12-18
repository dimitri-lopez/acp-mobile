package main

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

// --- Images for the org view: GET /api/file?path=P ---
//
// Serves an image (png, jpg, gif, webp, svg) under docRoots() so figures
// linked from an .org/.md file ([[file:fig.png]], ![](fig.png)) render
// inline. Anything else is refused. Responses carry Last-Modified and a
// private max-age so scrolling a paper doesn't refetch its figures; an SVG
// opened directly gets a sandbox CSP so it can't run script.

const maxImageBytes = 25 << 20

var imageTypes = map[string]string{
	".png":  "image/png",
	".jpg":  "image/jpeg",
	".jpeg": "image/jpeg",
	".gif":  "image/gif",
	".webp": "image/webp",
	".svg":  "image/svg+xml",
}

func imageType(name string) string {
	return imageTypes[strings.ToLower(filepath.Ext(name))]
}

func handleFile(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	p := r.URL.Query().Get("path")
	if imageType(p) == "" {
		writeJSONError(w, http.StatusBadRequest, "not an image")
		return
	}
	real, err := resolveDocPath(p, docRoots())
	if err != nil {
		code := http.StatusForbidden
		if err.Error() == "not found" {
			code = http.StatusNotFound
		}
		writeJSONError(w, code, err.Error())
		return
	}
	ct := imageType(real)
	if ct == "" {
		writeJSONError(w, http.StatusBadRequest, "not an image")
		return
	}
	f, err := os.Open(real)
	if err != nil {
		writeJSONError(w, http.StatusNotFound, "not found")
		return
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() {
		writeJSONError(w, http.StatusNotFound, "not found")
		return
	}
	if fi.Size() > maxImageBytes {
		writeJSONError(w, http.StatusRequestEntityTooLarge, "file too large")
		return
	}
	h := w.Header()
	h.Set("Content-Type", ct)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Cache-Control", "private, max-age=600")
	if ct == "image/svg+xml" {
		h.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; sandbox")
	}
	http.ServeContent(w, r, "", fi.ModTime(), f)
}

// docWritable reports whether the server process may write real; the org
// view opens read-only otherwise.
func docWritable(real string) bool {
	f, err := os.OpenFile(real, os.O_WRONLY, 0)
	if err != nil {
		return false
	}
	f.Close()
	return true
}
