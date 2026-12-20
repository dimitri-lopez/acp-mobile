package main

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestPhoneCallThrowawayDaemon runs phoneCall against a private emacs -Q
// daemon loading phone-window.el (never the user's daemon). Skipped when
// emacs or the file is missing.
func TestPhoneCallThrowawayDaemon(t *testing.T) {
	pw := os.ExpandEnv("$HOME/.config/doom/lisp/phone-window.el")
	if _, err := exec.LookPath("emacs"); err != nil {
		t.Skip("no emacs")
	}
	if _, err := os.Stat(pw); err != nil {
		t.Skip("no phone-window.el")
	}
	sd := t.TempDir()
	os.Chmod(sd, 0o700)
	sock := filepath.Join(sd, "pc.sock")
	if out, err := exec.Command("emacs", "-Q", "--daemon="+sock, "--eval",
		`(progn (setq user-emacs-directory "`+sd+`/") (require 'org) (load "`+pw+`" nil t))`).CombinedOutput(); err != nil {
		t.Fatalf("daemon: %v %s", err, out)
	}
	defer exec.Command("emacsclient", "-s", sock, "-e", "(kill-emacs)").Run()
	t.Setenv("EMACS_SOCKET_NAME", sock)
	orig := runEmacs
	runEmacs = realRunEmacs
	defer func() { runEmacs = orig }()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	doc := filepath.Join(t.TempDir(), "d.org")
	os.WriteFile(doc, []byte("* A\n* B\n"), 0o600)
	m, err := phoneCall(ctx, "dl/phone-visit", doc)
	if err != nil || m["text"] != "* A\n* B\n" {
		t.Fatalf("visit: %v %v", m, err)
	}
	if _, err := phoneCall(ctx, "delete-file", doc); !errors.Is(err, errNoPhoneAPI) {
		t.Errorf("non-allowlisted: %v", err)
	}
	if _, err := os.Stat(doc); err != nil {
		t.Errorf("file deleted!")
	}
	var pe *phoneError
	if _, err := phoneCall(ctx, "dl/phone-session-close", "nope", ""); !errors.As(err, &pe) {
		t.Errorf("close unknown: %v", err)
	}
	m, err = phoneCall(ctx, "dl/phone-org", doc, 4, "up")
	if err != nil || m["text"] != "* B\n* A\n" {
		t.Errorf("org up: %v %v", m, err)
	}

	// Row 8: a highlight goes through the marginalia.org buffer, keeping an
	// unsaved Emacs edit in it.
	src := filepath.Join(sd, "paper.org")
	os.WriteFile(src, []byte("Hello brave new world\n"), 0o600)
	notes := remarkNotesPath(src)
	os.WriteFile(notes, []byte("#+title: notes\n"), 0o600)
	if _, err := phoneCall(ctx, "dl/phone-visit", notes); err != nil {
		t.Fatal(err)
	}
	exec.Command("emacsclient", "-s", sock, "-e",
		`(with-current-buffer (get-file-buffer "`+notes+`") (goto-char (point-max)) (insert "unsaved line\n"))`).Run()
	res, code, err := applyRemark(src, "add", remark{Beg: 6, End: 11})
	if err != nil {
		t.Fatalf("remark: %d %v", code, err)
	}
	disk, _ := os.ReadFile(notes)
	if !strings.Contains(string(disk), "unsaved line") || !strings.Contains(string(disk), "brave") {
		t.Errorf("notes on disk lack the Emacs edit or the highlight:\n%s", disk)
	}
	if l, _ := res["remarks"].([]remark); len(l) != 1 || l[0].Text != "brave" {
		t.Errorf("remarks %v", res["remarks"])
	}
}
