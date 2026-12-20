package main

import (
	"bytes"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// uploadBody builds a multipart form with the given file name, content type
// and bytes.
func uploadBody(fileName, ct string, data []byte) (string, string) {
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	h := make(textproto.MIMEHeader)
	h.Set("Content-Disposition", `form-data; name="file"; filename="`+fileName+`"`)
	h.Set("Content-Type", ct)
	fw, err := w.CreatePart(h)
	if err != nil {
		panic(err)
	}
	fw.Write(data)
	w.Close()
	return w.FormDataContentType(), buf.String()
}

func TestUploadRejectsNonImage(t *testing.T) {
	t.Setenv("ACP_MOBILE_STATE_DIR", t.TempDir())
	appConfig.MarkupDir = t.TempDir()
	t.Cleanup(func() { appConfig.MarkupDir = "" })

	ct, body := uploadBody("evil.sh", "application/x-sh", []byte("#!/bin/sh\n"))
	req := httptest.NewRequest(http.MethodPost, "/api/upload", strings.NewReader(body))
	req.Header.Set("Content-Type", ct)
	rec := httptest.NewRecorder()
	handleUpload(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("non-image upload = %d %s", rec.Code, rec.Body)
	}
}

func TestUploadSavesPNGUnderUploads(t *testing.T) {
	t.Setenv("ACP_MOBILE_STATE_DIR", t.TempDir())
	root := t.TempDir()
	appConfig.MarkupDir = root
	t.Cleanup(func() { appConfig.MarkupDir = "" })

	png := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 1, 2, 3}
	ct, body := uploadBody("shot.png", "image/png", png)
	req := httptest.NewRequest(http.MethodPost, "/api/upload", strings.NewReader(body))
	req.Header.Set("Content-Type", ct)
	rec := httptest.NewRecorder()
	handleUpload(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("upload = %d %s", rec.Code, rec.Body)
	}
	var resp struct {
		Paths []string `json:"paths"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if len(resp.Paths) != 1 {
		t.Fatalf("paths = %v", resp.Paths)
	}
	if !strings.HasPrefix(resp.Paths[0], "~/") || !strings.HasSuffix(resp.Paths[0], "shot.png") {
		t.Fatalf("saved path not ~-relative: %q", resp.Paths[0])
	}
	// The file must exist on disk under uploads/YYYY-MM-DD/, not the root.
	rel := strings.TrimPrefix(resp.Paths[0], "~/")
	home, _ := os.UserHomeDir()
	abs := filepath.Join(home, rel)
	data, err := os.ReadFile(abs)
	if err != nil {
		t.Fatalf("read saved file: %v", err)
	}
	if !bytes.Equal(data, png) {
		t.Fatalf("saved bytes differ: %v", data)
	}
	if !strings.Contains(abs, string(filepath.Separator)+"uploads"+string(filepath.Separator)) {
		t.Fatalf("not under uploads: %s", abs)
	}
	os.Remove(abs)
}

func TestUploadRejectsOversize(t *testing.T) {
	t.Setenv("ACP_MOBILE_STATE_DIR", t.TempDir())
	root := t.TempDir()
	appConfig.MarkupDir = root
	t.Cleanup(func() { appConfig.MarkupDir = "" })

	big := bytes.Repeat([]byte("a"), maxUploadBytes+1024)
	ct, body := uploadBody("big.png", "image/png", big)
	req := httptest.NewRequest(http.MethodPost, "/api/upload", strings.NewReader(body))
	req.Header.Set("Content-Type", ct)
	rec := httptest.NewRecorder()
	handleUpload(rec, req)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversize upload = %d %s", rec.Code, rec.Body)
	}
}
