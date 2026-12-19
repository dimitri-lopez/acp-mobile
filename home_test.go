package main

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestStripTitleVerb(t *testing.T) {
	cases := map[string]string{
		"Resume embers preprint work from P14s": "Embers preprint work from P14s",
		"Continue the UI pass":                  "The UI pass",
		"Read HANDOFF.md in this folder":        "HANDOFF.md in this folder",
		"Open questions on density":             "Questions on density",
		"resume lower case":                     "Lower case",
		"Resume":                                "Resume", // nothing after the verb
		"Embers preprint work":                  "Embers preprint work",
		"Reader of books":                       "Reader of books",
	}
	for in, want := range cases {
		if got := stripTitleVerb(in); got != want {
			t.Errorf("stripTitleVerb(%q) = %q, want %q", in, got, want)
		}
		// cleanTitle (used for every displayed title) applies it too.
		if got := cleanTitle(in); got != want {
			t.Errorf("cleanTitle(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestProjectFromCwd(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	md := filepath.Join(t.TempDir(), "SKILL.md")
	table := "| Project | Path | Tier | What it is |\n|-|-|-|-|\n" +
		"| dotfiles | `~/.dotfiles` | tinker | config |\n" +
		"| marginal-filter | `~/src/marginal-filter` | research | forecaster |\n" +
		"| embers-preprint | `~/src/embers-preprint` | research | paper |\n" +
		"| notes | `~/Dropbox/notes` | tinker | org notes |\n"
	if err := os.WriteFile(md, []byte(table), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ACP_MOBILE_PROJECTS_MD", md)
	cases := map[string]string{
		filepath.Join(home, ".dotfiles"):                            "dotfiles",
		filepath.Join(home, ".dotfiles", "modules"):                 "dotfiles",
		filepath.Join(home, "src", "marginal-filter"):               "marginal-filter",
		filepath.Join(home, "src", "marginal-filter", "worktree-a"): "marginal-filter",
		filepath.Join(home, "src", "embers-preprint", "outline"):    "embers-preprint",
		filepath.Join(home, "src", "scratch-repo"):                  "scratch-repo",
		home:   "Other",
		"":     "Other",
		"/":    "Other",
		"/tmp": "Other",
		filepath.Join(home, "src", "marginal-filtering"): "marginal-filtering",
	}
	for cwd, want := range cases {
		if got := projectFromCwd(cwd); got != want {
			t.Errorf("projectFromCwd(%q) = %q, want %q", cwd, got, want)
		}
	}
}

func TestOneshotHiddenByDefault(t *testing.T) {
	now := time.Now()
	path := makeStateDB(t, now)
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	// A one-shot session (hermes chat --oneshot): source oneshot.
	ts := float64(now.Add(-5 * time.Minute).Unix())
	if _, err := db.Exec(`INSERT INTO sessions VALUES ('20261218_000000_0f05e701','oneshot','oneshot','Test run','/tmp',?,?,2,0)`,
		ts+60, ts); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO messages (session_id, role, content, timestamp) VALUES ('20261218_000000_0f05e701','user','test prompt',?)`, ts); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	def, err := queryHermesHistory(ctx, db, historyQuery{Limit: 30}, now)
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range def {
		if strings.HasPrefix(it.ID, "20261218_000000_0f05") {
			t.Fatalf("oneshot session in default history: %+v", it)
		}
	}
	with, err := queryHermesHistory(ctx, db, historyQuery{Limit: 30, Oneshot: true}, now)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, it := range with {
		if it.ID == "20261218_000000_0f05e701" {
			found = true
		}
		if it.ID == "20261201_000000_cafe0001" {
			t.Fatalf("cron leaked when only oneshot=1: %+v", it)
		}
	}
	if !found {
		t.Fatalf("oneshot=1 did not return the oneshot session")
	}
	if hq := parseHistoryQuery(map[string][]string{"oneshot": {"1"}}); !hq.Oneshot {
		t.Errorf("parseHistoryQuery oneshot = %+v", hq)
	}
}
