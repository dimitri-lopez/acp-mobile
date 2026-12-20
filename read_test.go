package main

import (
	"bytes"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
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
	if s.Title != "A paper about things" || s.Authors != "Smith … Jones" || s.AuthorsFull != "Smith, …, Jones" || s.Year != "2025" || s.Source != "https://arxiv.org/abs/1" {
		t.Fatalf("meta: %+v", s)
	}
	if s.CardPath != filepath.Join(papers, "smith2025-x", "card.org") || len(s.Gist) != 3 || s.Gist[0].Label != "•" || s.Figures != 2 || s.Words == 0 || s.Minutes != 1 {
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
	papers, notes := readFixture(t)
	paper := filepath.Join(papers, "smith2025-x", "paper.org")

	// Papers keep their position in the phone point: stub the daemon.
	points := map[string]int64{}
	stubEmacs(t, func(e string) (string, error) {
		m := elispStr.FindAllStringSubmatch(e, -1)
		name := m[0][1]
		outfile := m[len(m)-1][1]
		switch name {
		case "dl/phone-visit":
			file := m[1][1]
			data, _ := os.ReadFile(file)
			pt := points[file]
			b, _ := json.Marshal(map[string]interface{}{"ok": true, "path": file, "text": string(data), "tick": 1, "point": pt})
			os.WriteFile(outfile, b, 0600)
		case "dl/phone-set-point":
			file := m[1][1]
			var pt int64
			json.Unmarshal([]byte(tickDigits(e)), &pt)
			points[file] = pt
			b, _ := json.Marshal(map[string]interface{}{"ok": true, "point": pt})
			os.WriteFile(outfile, b, 0600)
		}
		return "t", nil
	})

	// POST with an explicit point: the phone point is set.
	b, _ := json.Marshal(map[string]interface{}{"path": paper, "point": 100, "fraction": 0.42, "at": 1000})
	if code, m := posPost(t, string(b)); code != 200 || m["ok"] != true {
		t.Fatalf("save: %d %v", code, m)
	}
	if points[paper] != 100 {
		t.Fatalf("phone point = %d, want 100", points[paper])
	}
	// GET reads the phone point back.
	rec := httptest.NewRecorder()
	handleReadPosition(rec, httptest.NewRequest("GET", "/api/read/position?path="+paper, nil))
	var pos readPosition
	json.Unmarshal(rec.Body.Bytes(), &pos)
	if pos.Point != 100 || pos.Fraction <= 0 {
		t.Fatalf("load: %s", rec.Body.String())
	}

	// The Read list shows progress from the phone point.
	items := listReadItems()
	var s readItem
	for _, it := range items {
		if it.Key == "smith2025-x" {
			s = it
		}
	}
	if s.Status != "reading" || s.Progress == nil || s.Progress.Fraction <= 0 {
		t.Fatalf("progress in list: %+v", s)
	}

	// Mark done, then unread.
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
		t.Fatal("paper positions must not live in read-state.json")
	}

	// A non-paper (article) position still uses read-state.json.
	article := filepath.Join(notes, "art.org")
	b, _ = json.Marshal(map[string]interface{}{"path": article, "heading": "H", "line": 3, "fraction": 0.5, "at": 1000})
	if code, m := posPost(t, string(b)); code != 200 {
		t.Fatalf("article save: %d %v", code, m)
	}
	if p, ok := loadReadState().Positions[article]; !ok || p.Heading != "H" {
		t.Fatalf("article position not stored: %v", p)
	}
}

// tickDigits extracts the bare numeric argument from a phone-window call
// form (the point after the file string).
func tickDigits(e string) string {
	m := regexp.MustCompile(`\(list "[^"]*" (\d+)`).FindStringSubmatch(e)
	if len(m) == 2 {
		return m[1]
	}
	return "0"
}

func TestShortenAuthors(t *testing.T) {
	cases := map[string]string{
		"":                              "",
		"Parag":                         "Parag",
		"Yang, Karspeck, Shaman":        "Yang, Karspeck, Shaman",
		"Whitehouse, Whiteley, Rimella": "Whitehouse, Whiteley, Rimella",
		"Hines, Mathis, Johansson, Reed, Biggerstaff, Borchering": "Hines … Borchering",
		"Aygün, Belyaeva, …, Brenner":                             "Aygün … Brenner",
		"Novikov, Vũ, Eisenberger, …, Balog":                      "Novikov … Balog",
		"Steyn, Parag, Thompson, Donnelly":                        "Steyn … Donnelly",
	}
	for in, want := range cases {
		if got := shortenAuthors(in); got != want {
			t.Errorf("shortenAuthors(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestGistSymbol(t *testing.T) {
	cases := []struct {
		in, label, text string
	}{
		{"The question: does it work?", "?", "does it work?"},
		{"The problem: \\(R_t\\) was unclear", "?", "\\(R_t\\) was unclear"},
		{"Problem: fitting MJPs is intractable", "?", "fitting MJPs is intractable"},
		{"What they did: pooled forecasts", "→", "pooled forecasts"},
		{"What they built: EpiFilter", "→", "EpiFilter"},
		{"They did: reparameterized the latent process", "→", "reparameterized the latent process"},
		{"They compared Cori et al., Wallinga–Teunis", "→", "Cori et al., Wallinga–Teunis"},
		{"They compiled ten seasons of submissions", "→", "ten seasons of submissions"},
		{"They ran six filters on weekly ILI+", "→", "six filters on weekly ILI+"},
		{"They built a tutorial", "→", "a tutorial"},
		{"They fit the model with PMMH", "→", "the model with PMMH"},
		{"Method: AlphaEvolve runs an evolutionary loop", "→", "AlphaEvolve runs an evolutionary loop"},
		{"Headline: no model type was best", "★", "no model type was best"},
		{"The headline: it works", "★", "it works"},
		{"Headline result: 40 novel scRNA-seq methods", "★", "40 novel scRNA-seq methods"},
		{"Result: Google-SAI ensembles ranked first", "★", "Google-SAI ensembles ranked first"},
		{"Main result: maximum PAL estimators are consistent", "★", "maximum PAL estimators are consistent"},
		{"Plain bullet without prefix", "•", "Plain bullet without prefix"},
	}
	for _, c := range cases {
		l, s := gistSymbol(c.in)
		if l != c.label || s != c.text {
			t.Errorf("gistSymbol(%q) = %q %q, want %q %q", c.in, l, s, c.label, c.text)
		}
	}
}

func TestCardSections(t *testing.T) {
	card := `#+title: Card: X
* Gist
- The question: q?
* Read first
- [[file:paper.org::*Methods][Methods]] — first
- Discussion — second
* Questions to hold while reading
- Is it right?
- Does it fit?
* For EMBERS
- I3.2 evidence
* Not shown
- ignored
`
	secs := cardSections(card)
	if len(secs) != 3 {
		t.Fatalf("sections = %+v", secs)
	}
	want := []struct {
		title string
		n     int
		first string
	}{{"Read first", 2, "Methods — first"}, {"Questions", 2, "Is it right?"}, {"For EMBERS", 1, "I3.2 evidence"}}
	for i, w := range want {
		if secs[i].Title != w.title || len(secs[i].Items) != w.n || secs[i].Items[0] != w.first {
			t.Errorf("section %d = %+v, want %s %d %q", i, secs[i], w.title, w.n, w.first)
		}
	}
}

func TestReadThumb(t *testing.T) {
	papers, _ := readFixture(t)
	dir := filepath.Join(papers, "smith2025-x")
	os.MkdirAll(filepath.Join(dir, "figures"), 0o700)
	// 4x2 red PNG referenced by paper.org; a second image in figures/.
	img := image.NewRGBA(image.Rect(0, 0, 4, 2))
	for x := 0; x < 4; x++ {
		for y := 0; y < 2; y++ {
			img.Set(x, y, color.RGBA{R: 200, G: 30, B: 40, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(dir, "figures", "fig1.png"), buf.Bytes(), 0o600)
	paper := filepath.Join(dir, "paper.org")
	os.WriteFile(paper, []byte(testPaper+"\n* Deep\n[[file:figures/fig1.png]]\n"), 0o600)
	readCache.Lock()
	readCache.m = map[string]readCacheEntry{}
	readCache.Unlock()
	var item readItem
	for _, it := range listReadItems() {
		if it.Kind == "paper" && it.Key == "smith2025-x" {
			item = it
		}
	}
	if item.Thumb == "" {
		t.Fatal("paper with a figure has no thumb URL")
	}
	rec := httptest.NewRecorder()
	handleReadThumb(rec, httptest.NewRequest("GET", "/"+item.Thumb, nil))
	if rec.Code != 200 || rec.Body.Len() < 20 {
		t.Fatalf("thumb: %d %q", rec.Code, rec.Body.String())
	}
	// Cache lives under the state dir, never beside the paper.
	cached, _ := filepath.Glob(filepath.Join(stateDir(), "thumbs", "*.png"))
	if len(cached) == 0 {
		t.Fatal("no thumb cached under the state dir")
	}
	if beside, _ := filepath.Glob(filepath.Join(dir, "*.png")); len(beside) != 0 {
		t.Fatalf("thumb written into the papers folder: %v", beside)
	}
	// A paper without figures gets no URL and a 404.
	for _, it := range listReadItems() {
		if it.Key == "lee2024-y" && it.Thumb != "" {
			t.Fatalf("paper without figures has thumb %q", it.Thumb)
		}
	}
	rec = httptest.NewRecorder()
	handleReadThumb(rec, httptest.NewRequest("GET", "/api/read/thumb?path="+filepath.Join(papers, "lee2024-y", "paper.org"), nil))
	if rec.Code != 404 {
		t.Fatalf("thumb without figure: %d", rec.Code)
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
