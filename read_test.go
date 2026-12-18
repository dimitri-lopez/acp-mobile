package main

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const testCard = `#+title: Card: A paper
#+filetags: :llm:card:

Source: [[file:paper.org][A paper]]

* Gist
- First point, with a [[file:paper.org::*Methods][link]].
- Second point
  continues here.
- Third point.
- Fourth point is dropped.

* Read first
- [[file:paper.org::*Methods][Methods]]
`

const testPaper = `#+title: A paper about things
#+author: Smith, …, Jones (2025; v2 2026)
#+filetags: :literature:
#+source: https://arxiv.org/abs/1

Intro words here.

* Methods
:PROPERTIES:
:CUSTOM_ID: m
:END:
Some text [[file:Figures/a.png]] and [[file:b.jpg]].
`

// readFixture makes a papers root with two papers (one with a card), a
// reading list ranking the card-less one first, and an :article: note.
func readFixture(t *testing.T) (papers, notes string) {
	t.Helper()
	papers, notes = t.TempDir(), t.TempDir()
	t.Setenv("ACP_MOBILE_STATE_DIR", t.TempDir())
	os.MkdirAll(filepath.Join(papers, "smith2025-x"), 0700)
	os.MkdirAll(filepath.Join(papers, "lee2024-y"), 0700)
	os.MkdirAll(filepath.Join(papers, "empty"), 0700)
	os.WriteFile(filepath.Join(papers, "smith2025-x", "paper.org"), []byte(testPaper), 0600)
	os.WriteFile(filepath.Join(papers, "smith2025-x", "card.org"), []byte(testCard), 0600)
	os.WriteFile(filepath.Join(papers, "lee2024-y", "paper.org"), []byte("#+title: Lee\n\n* A\nwords words\n"), 0600)
	os.WriteFile(filepath.Join(papers, readListName), []byte("* Order\n1. [[file:lee2024-y/paper.org][Lee]]\n2. smith2025-x\n"), 0600)
	os.WriteFile(filepath.Join(notes, "art.org"), []byte("#+title: An article\n#+filetags: :reading:article:\n\nBody.\n"), 0600)
	os.WriteFile(filepath.Join(notes, "other.org"), []byte("#+title: Not one\n#+filetags: :articles:\n"), 0600)
	old := appConfig
	appConfig.ReadRoots = []string{papers}
	appConfig.ArticleRoots = []string{notes}
	origRoots := docRoots
	docRoots = func() []string { return nil }
	readCache.Lock()
	readCache.m = map[string]readCacheEntry{}
	readCache.articles = nil
	readCache.Unlock()
	t.Cleanup(func() { appConfig = old; docRoots = origRoots })
	return
}

func TestCardGist(t *testing.T) {
	g := cardGist(testCard, 3)
	want := []string{"First point, with a link.", "Second point continues here.", "Third point."}
	if strings.Join(g, "|") != strings.Join(want, "|") {
		t.Fatalf("gist = %q", g)
	}
	if g := cardGist("* Other\n- x\n", 3); len(g) != 0 {
		t.Fatalf("no gist section: %q", g)
	}
}

func TestReadList(t *testing.T) {
	papers, notes := readFixture(t)
	items := listReadItems()
	if len(items) != 3 {
		t.Fatalf("want 3 items, got %d: %+v", len(items), items)
	}
	if items[0].Key != "lee2024-y" || items[0].Order != 1 || items[1].Key != "smith2025-x" || items[1].Order != 2 {
		t.Fatalf("reading-list order wrong: %s %d, %s %d", items[0].Key, items[0].Order, items[1].Key, items[1].Order)
	}
	s := items[1]
	if s.Title != "A paper about things" || s.Authors != "Smith, …, Jones" || s.Year != "2025" || s.Source != "https://arxiv.org/abs/1" {
		t.Fatalf("meta: %+v", s)
	}
	if s.CardPath != filepath.Join(papers, "smith2025-x", "card.org") || len(s.Gist) != 3 || s.Figures != 2 || s.Words == 0 || s.Minutes != 1 {
		t.Fatalf("card/figures/words: %+v", s)
	}
	if s.Status != "unread" || s.Progress != nil {
		t.Fatalf("fresh item status: %+v", s)
	}
	a := items[2]
	if a.Kind != "article" || a.PaperPath != filepath.Join(notes, "art.org") || a.CardPath != "" {
		t.Fatalf("article: %+v", a)
	}
}

func posPost(t *testing.T, body string) (int, map[string]interface{}) {
	t.Helper()
	rec := postJSON(handleReadPosition, body)
	var m map[string]interface{}
	json.Unmarshal(rec.Body.Bytes(), &m)
	return rec.Code, m
}

func TestReadPosition(t *testing.T) {
	papers, _ := readFixture(t)
	paper := filepath.Join(papers, "smith2025-x", "paper.org")
	b, _ := json.Marshal(map[string]interface{}{"path": paper, "heading": "Methods", "line": 9, "fraction": 0.42, "scroll": 0.4, "at": 1000})
	if code, m := posPost(t, string(b)); code != 200 || m["ok"] != true {
		t.Fatalf("save: %d %v", code, m)
	}
	rec := httptest.NewRecorder()
	handleReadPosition(rec, httptest.NewRequest("GET", "/api/read/position?path="+paper, nil))
	var pos readPosition
	json.Unmarshal(rec.Body.Bytes(), &pos)
	if pos.Line != 9 || pos.Heading != "Methods" || pos.Fraction != 0.42 {
		t.Fatalf("load: %s", rec.Body.String())
	}
	// An older write (a stale tab flushing on pagehide) does not win.
	b, _ = json.Marshal(map[string]interface{}{"path": paper, "line": 2, "fraction": 0.01, "at": 500})
	if _, m := posPost(t, string(b)); m["stale"] != true {
		t.Fatalf("stale write accepted: %v", m)
	}
	items := listReadItems()
	var s readItem
	for _, it := range items {
		if it.Key == "smith2025-x" {
			s = it
		}
	}
	if s.Status != "reading" || s.Progress == nil || s.Progress.Heading != "Methods" {
		t.Fatalf("progress in list: %+v", s)
	}
	// Mark done, then unread (which also forgets the position).
	for _, st := range []string{"done", "unread"} {
		rec := postJSON(handleReadMark, `{"path":"`+paper+`","status":"`+st+`"}`)
		if rec.Code != 200 {
			t.Fatalf("mark %s: %d %s", st, rec.Code, rec.Body.String())
		}
		for _, it := range listReadItems() {
			if it.Key == "smith2025-x" && it.Status != st {
				t.Fatalf("after mark %s: %s", st, it.Status)
			}
		}
	}
	if _, ok := loadReadState().Positions[paper]; ok {
		t.Fatal("unread should clear the position")
	}
}

func TestReadPathSafety(t *testing.T) {
	papers, _ := readFixture(t)
	outside := t.TempDir()
	secret := filepath.Join(outside, "secret.org")
	os.WriteFile(secret, []byte("* s\n"), 0600)
	os.Symlink(secret, filepath.Join(papers, "link.org"))
	os.WriteFile(filepath.Join(papers, "x.txt"), []byte("x"), 0600)
	for _, p := range []string{
		secret,
		filepath.Join(papers, "..", filepath.Base(outside), "secret.org"),
		filepath.Join(papers, "smith2025-x", "..", "..", filepath.Base(outside), "secret.org"),
		filepath.Join(papers, "link.org"),
		filepath.Join(papers, "x.txt"),
		"smith2025-x/paper.org",
		"/etc/passwd",
	} {
		b, _ := json.Marshal(map[string]interface{}{"path": p, "line": 1})
		if code, _ := posPost(t, string(b)); code < 400 {
			t.Errorf("POST position %s: got %d, want rejection", p, code)
		}
		rec := httptest.NewRecorder()
		handleReadPosition(rec, httptest.NewRequest("GET", "/api/read/position?path="+p, nil))
		if rec.Code < 400 {
			t.Errorf("GET position %s: got %d", p, rec.Code)
		}
		if rec := postJSON(handleReadMark, `{"path":"`+p+`","status":"done"}`); rec.Code < 400 {
			t.Errorf("mark %s: got %d", p, rec.Code)
		}
	}
	if _, err := os.Stat(filepath.Join(stateDir(), "read-state.json")); err == nil {
		st := loadReadState()
		if len(st.Positions)+len(st.Marks) != 0 {
			t.Fatalf("rejected writes leaked into state: %+v", st)
		}
	}
}
