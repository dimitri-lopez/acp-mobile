package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestReportsExclusionAndFields(t *testing.T) {
	root, markup, papers := t.TempDir(), t.TempDir(), t.TempDir()
	old := appConfig
	appConfig.ReportRoots = []reportRoot{{Path: root}}
	appConfig.MarkupDir = markup
	appConfig.ReadRoots = []string{papers}
	t.Cleanup(func() { appConfig = old })

	write := func(p, s string, mt time.Time) {
		t.Helper()
		os.MkdirAll(filepath.Dir(p), 0o700)
		if err := os.WriteFile(p, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
		os.Chtimes(p, mt, mt)
	}
	now := time.Now()
	write(filepath.Join(root, "proj", "a.org"), "#+title: Zebra study\n#+date: [2026-01-05 Mon]\n", now.Add(-time.Hour))
	write(filepath.Join(root, "proj", "b.org"), "#+title: Apple study\n#+date: [2026-03-01 Sun]\n", now.Add(-2*time.Hour))
	write(filepath.Join(root, "proj", "c.org"), "#+title: Mango study\n", now.Add(-3*time.Hour))
	write(filepath.Join(root, "top.org"), "#+title: Top-level\n", now.Add(-4*time.Hour))
	// Excluded: UI markups and anything under the Read roots.
	write(filepath.Join(markup, "2026-12-18-232758.org"), "#+title: UI markup\n", now)
	write(filepath.Join(papers, "smith2025-x", "paper.org"), "#+title: Paper\n", now)
	write(filepath.Join(papers, "smith2025-x", "card.org"), "#+title: Card\n", now)
	write(filepath.Join(papers, readListName), "#+title: List\n", now)

	got := listReports()
	names := map[string]reportEntry{}
	for _, r := range got {
		names[r.Name] = r
	}
	for _, skip := range []string{"2026-12-18-232758.org", "paper.org", "card.org", readListName} {
		if _, ok := names[skip]; ok {
			t.Errorf("%s should be excluded from Reports", skip)
		}
	}
	if len(got) != 4 {
		t.Fatalf("want 4 reports, got %d: %+v", len(got), got)
	}
	a := names["a.org"]
	if a.Project != "proj" || a.File != "a.org" || a.Date != "2026-01-05" {
		t.Errorf("a.org fields: %+v", a)
	}
	top := names["top.org"]
	if top.Project != filepath.Base(root) || top.File != "top.org" || top.Date != "" {
		t.Errorf("top.org fields: %+v", top)
	}

	if order := reportNames(sortReports(got, "")); order != "a.org,b.org,c.org,top.org" {
		t.Errorf("changed sort = %s", order)
	}
	if order := reportNames(sortReports(got, "written")); order != "c.org,top.org,b.org,a.org" {
		t.Errorf("written sort = %s", order)
	}
	if order := reportNames(sortReports(got, "az")); order != "b.org,c.org,top.org,a.org" {
		t.Errorf("az sort = %s", order)
	}
}

func reportNames(list []reportEntry) string {
	var names []string
	for _, r := range list {
		names = append(names, r.Name)
	}
	return strings.Join(names, ",")
}

func TestDefaultReportRoots(t *testing.T) {
	roots := defaultReportRoots()
	var paths []string
	for _, r := range roots {
		paths = append(paths, r.Path)
	}
	joined := strings.Join(paths, " ")
	if strings.Contains(joined, "scratch") {
		t.Fatalf("default roots still contain scratch: %v", paths)
	}
	if !strings.Contains(joined, "Dropbox/notes/reports") {
		t.Fatalf("default roots do not cover ~/Dropbox/notes/reports: %v", paths)
	}
	if !strings.Contains(joined, "retros") {
		t.Fatalf("default roots dropped retros: %v", paths)
	}
}

func TestReportExcluded(t *testing.T) {
	papers := t.TempDir()
	markup := t.TempDir()
	old := appConfig
	appConfig.ReadRoots = []string{papers}
	appConfig.MarkupDir = markup
	t.Cleanup(func() { appConfig = old })

	reports := "/home/u/Dropbox/notes/reports"
	scratch := "/home/u/.hermes/cache/scratch"
	cases := []struct {
		path, root string
		want       bool
	}{
		{filepath.Join(papers, "y", "card.org"), papers, true}, // read roots
		{filepath.Join(markup, "2026-01-01.org"), markup, true}, // UI markups
		{reports + "/paper.org", reports, false},
		{reports + "/proj/x.org", reports, false},
		{scratch + "/papers-backup-001833/paper.org", scratch, true},
		{reports + "/papers-backup-math/x.org", reports, true},
		{reports + "/.hidden/x.org", reports, true},  // hidden dir inside the root
		{reports + "/.hidden-dir/x.org", reports, true},
		{scratch + "/fresh.org", scratch, false}, // root's own hidden ancestor is honoured
	}
	for _, c := range cases {
		if got := reportExcluded(c.path, c.root); got != c.want {
			t.Errorf("reportExcluded(%q) = %v, want %v", c.path, got, c.want)
		}
	}
}

func TestReportsCache(t *testing.T) {
	root, papers := t.TempDir(), t.TempDir()
	old := appConfig
	appConfig.ReportRoots = []reportRoot{{Path: root}}
	appConfig.MarkupDir = t.TempDir()
	appConfig.ReadRoots = []string{papers}
	t.Cleanup(func() { appConfig = old })
	reportsMu.Lock()
	reportsList = nil
	reportsMu.Unlock()
	t.Cleanup(func() {
		reportsMu.Lock()
		reportsList = nil
		reportsMu.Unlock()
	})

	os.WriteFile(filepath.Join(root, "x.org"), []byte("#+title: X\n"), 0o600)
	if got := cachedReports(); len(got) != 1 {
		t.Fatalf("cold list = %d items", len(got))
	}
	// A new file is not seen until the background refresh runs: requests
	// read memory, they never walk the disk.
	os.WriteFile(filepath.Join(root, "y.org"), []byte("#+title: Y\n"), 0o600)
	if got := cachedReports(); len(got) != 1 {
		t.Fatalf("cached list rescanned the disk: %d items", len(got))
	}
	if got := refreshReports(); len(got) != 2 {
		t.Fatalf("refresh = %d items, want 2", len(got))
	}
	if got := cachedReports(); len(got) != 2 {
		t.Fatalf("cached after refresh = %d items", len(got))
	}
}
