package main

// Image upload: POST /api/upload accepts a multipart form with image files
// and saves each under ~/Dropbox/agent-markup/uploads/YYYY-MM-DD/
// <HHMMSS>-<safe-name><ext>. It returns the saved paths in home-relative ~
// form so the composer can append them to the message text. Same auth and
// CSRF handling as every other /api/ route (registered in main.go).

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	maxUploadBytes        = 20 << 20 // per file
	maxUploadFiles        = 20
	maxUploadRequestBytes = maxUploadFiles*maxUploadBytes + 1<<20
)

// imageExt maps an image/* content type to a safe extension.
var imageExt = map[string]string{
	"image/jpeg": ".jpg",
	"image/png":  ".png",
	"image/gif":  ".gif",
	"image/webp": ".webp",
	"image/heic": ".heic",
	"image/heif": ".heif",
}

// uploadDir is where uploads land (under the markup dir, which is already a
// report root and therefore a doc root, so the phone can read the files back
// as thumbnails through GET /api/file).
func uploadDir() string {
	return filepath.Join(markupDir(), "uploads")
}

// homePath renders an absolute path under $HOME as ~/... (the form the
// phone shows in messages and chips).
func homePath(abs string) string {
	home, _ := os.UserHomeDir()
	if home != "" && strings.HasPrefix(abs, home+string(filepath.Separator)) {
		return "~" + strings.TrimPrefix(abs, home)
	}
	return abs
}

// safeFileName keeps the base name's letters, digits and . - _ only, so an
// upload cannot create a name with separators or control bytes.
func safeFileName(name string) string {
	name = filepath.Base(name)
	var b strings.Builder
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
			b.WriteRune(r)
		case r == '.' || r == '-' || r == '_':
			b.WriteRune(r)
		}
	}
	s := strings.Trim(b.String(), ".")
	if s == "" {
		s = "image"
	}
	if len(s) > 80 {
		s = s[:80]
	}
	return s
}

// uniquePath returns dir/<base><ext> that does not exist yet, appending
// -2, -3, … after base when it collides.
func uniquePath(dir, base, ext string) (string, error) {
	for i := 1; i <= maxUploadFiles; i++ {
		name := base + ext
		if i > 1 {
			name = fmt.Sprintf("%s-%d%s", base, i, ext)
		}
		p := filepath.Join(dir, name)
		if _, err := os.Lstat(p); os.IsNotExist(err) {
			return p, nil
		}
	}
	return "", fmt.Errorf("too many same-named files")
}

func handleUpload(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxUploadRequestBytes)
	mr, err := r.MultipartReader()
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "multipart form required")
		return
	}
	now := time.Now()
	dayDir := filepath.Join(uploadDir(), now.Format("2006-01-02"))
	var saved []string
	seen := 0
	for {
		part, err := mr.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid multipart body")
			return
		}
		if part.FormName() != "file" || part.FileName() == "" {
			part.Close()
			continue
		}
		seen++
		if seen > maxUploadFiles {
			part.Close()
			writeJSONError(w, http.StatusBadRequest, "too many files")
			return
		}
		ct := strings.ToLower(strings.TrimSpace(part.Header.Get("Content-Type")))
		ext, ok := imageExt[ct]
		if !ok {
			part.Close()
			writeJSONError(w, http.StatusBadRequest, "only image files (jpeg/png/gif/webp/heic/heif) are accepted")
			return
		}
		if err := os.MkdirAll(dayDir, 0755); err != nil {
			part.Close()
			writeJSONError(w, http.StatusInternalServerError, err.Error())
			return
		}
		name := safeFileName(part.FileName())
		name = strings.TrimSuffix(name, filepath.Ext(name))
		dst, err := uniquePath(dayDir, now.Format("150405")+"-"+name, ext)
		if err != nil {
			part.Close()
			writeJSONError(w, http.StatusInternalServerError, err.Error())
			return
		}
		f, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0644)
		if err != nil {
			part.Close()
			writeJSONError(w, http.StatusInternalServerError, err.Error())
			return
		}
		n, err := io.Copy(f, io.LimitReader(part, maxUploadBytes+1))
		if err != nil {
			f.Close()
			part.Close()
			os.Remove(dst)
			writeJSONError(w, http.StatusInternalServerError, err.Error())
			return
		}
		if n > maxUploadBytes {
			f.Close()
			part.Close()
			os.Remove(dst)
			writeJSONError(w, http.StatusRequestEntityTooLarge, "file exceeds 20 MB")
			return
		}
		f.Close()
		part.Close()
		saved = append(saved, homePath(dst))
	}
	if len(saved) == 0 {
		writeJSONError(w, http.StatusBadRequest, "no files received")
		return
	}
	writeJSON(w, map[string]interface{}{"ok": true, "paths": saved})
}
