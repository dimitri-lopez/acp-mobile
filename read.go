package main

// --- Read: papers to read, their LLM cards, and a shared reading position ---
//
// GET  /api/read                    → {items:[readItem], roots}
// GET  /api/read/position?path=P    → readPosition (or {} when none)
// POST /api/read/position {path, heading, line, fraction, scroll, at}
// POST /api/read/mark {path, status: "done"|"unread"|""}
//
// Papers live in <readRoot>/<key>/paper.org with an optional card.org (an
// LLM reading card whose "* Gist" bullets summarise the paper) and figures.
// Org notes tagged :article: under articleRoots are a second, cheap source.
// Files are only read; positions and marks live in <state>/read-state.json
// so the phone and the tablet share them.

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

const readListName = "embers-reading-list.org"

func readRoots() []string {
	roots := appConfig.ReadRoots
	if len(roots) == 0 {
		roots = []string{"~/Dropbox/notes/llm-plans/papers"}
	}
	return cleanRoots(roots)
}

func articleRoots() []string {
	if appConfig.ArticleRoots == nil {
		return cleanRoots([]string{"~/Dropbox/notes"})
	}
	return cleanRoots(appConfig.ArticleRoots)
}

func cleanRoots(in []string) []string {
	var out []string
	seen := map[string]bool{}
	for _, r := range in {
		p := filepath.Clean(expandHome(r))
		if !filepath.IsAbs(p) || seen[p] {
			continue
		}
		seen[p] = true
		out = append(out, p)
	}
	return out
}

// readAllowedRoots bounds every Read path: the read roots, the article
// roots, and whatever the org view may already open (docRoots).
func readAllowedRoots() []string {
	return append(append(readRoots(), articleRoots()...), docRoots()...)
}

type readProgress struct {
	Fraction float64 `json:"fraction"`
	Heading  string  `json:"heading,omitempty"`
	Updated  int64   `json:"updated,omitempty"`
}

// gistPoint is one Gist bullet with its symbol label ('?', '→', '★')
// pulled from the card's "The question:", "What they did:",
// "Headline:" prefixes.
type gistPoint struct {
	Label string `json:"label"`
	Text  string `json:"text"`
}

// readSection is one list section of card.org shown when a card expands.
type readSection struct {
	Title string   `json:"title"`
	Items []string `json:"items"`
}

type readItem struct {
	Key         string        `json:"key"`
	Kind        string        `json:"kind"` // "paper" | "article"
	Title       string        `json:"title"`
	Authors     string        `json:"authors,omitempty"` // shortened: First … Last
	AuthorsFull string        `json:"authorsFull,omitempty"`
	Year        string        `json:"year,omitempty"`
	Source      string        `json:"source,omitempty"`
	PaperPath   string        `json:"paperPath"`
	CardPath    string        `json:"cardPath,omitempty"`
	Thumb       string        `json:"thumb,omitempty"` // thumbnail URL (paper figures)
	Gist        []gistPoint   `json:"gist,omitempty"`
	Sections    []readSection `json:"sections,omitempty"`
	Figures     int           `json:"figures"`
	Words       int           `json:"words"`
	Minutes     int           `json:"minutes"`
	Progress    *readProgress `json:"progress,omitempty"`
	Status      string        `json:"status"`          // unread | reading | done
	Order       int           `json:"order,omitempty"` // 1-based position in the reading list, 0 = not listed
	Mtime       int64         `json:"mtime"`
}

// --- parsing ---

var (
	reYear     = regexp.MustCompile(`\b(19|20)\d{2}\b`)
	reImgLink  = regexp.MustCompile(`(?i)\[\[(?:file:)?[^\]]+\.(?:png|jpe?g|gif|webp|svg|pdf)\]`)
	reOrgLink  = regexp.MustCompile(`\[\[(?:[^\]]*)\]\[([^\]]*)\]\]`)
	reBareLink = regexp.MustCompile(`\[\[([^\]]*)\]\]`)
)

// orgKeywords returns the #+KEY: values (lower-case keys) from the head.
func orgKeywords(text string) map[string]string {
	kw := map[string]string{}
	for i, line := range strings.SplitN(text, "\n", 60) {
		if i >= 59 {
			break
		}
		t := strings.TrimSpace(line)
		if !strings.HasPrefix(t, "#+") {
			if strings.HasPrefix(t, "* ") {
				break
			}
			continue
		}
		k, v, ok := strings.Cut(t[2:], ":")
		if !ok {
			continue
		}
		k = strings.ToLower(strings.TrimSpace(k))
		if _, dup := kw[k]; !dup {
			kw[k] = strings.TrimSpace(v)
		}
	}
	return kw
}

func plainOrg(s string) string {
	s = reOrgLink.ReplaceAllString(s, "$1")
	return strings.TrimSpace(reBareLink.ReplaceAllString(s, "$1"))
}

// shortenAuthors trims a long author list for a card: up to three names are
// kept, more become "First … Last" (first and senior author). A list that
// already carries an ellipsis ("Aygün, Belyaeva, …, Brenner") is always
// first … last. Empty input gives "". The full list is kept separately.
func shortenAuthors(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	var names []string
	ellipsis := false
	for _, part := range strings.Split(raw, ",") {
		p := strings.TrimSpace(part)
		if p == "" {
			continue
		}
		lp := strings.ToLower(p)
		if strings.Contains(p, "…") || strings.Contains(p, "...") ||
			lp == "et al." || lp == "et al" || lp == "etc." {
			ellipsis = true
			continue
		}
		names = append(names, strings.TrimSpace(strings.Trim(p, "…")))
	}
	names = filterEmpty(names)
	switch {
	case len(names) == 0:
		return raw
	case len(names) == 1:
		return names[0]
	case ellipsis || len(names) > 3:
		return names[0] + " … " + names[len(names)-1]
	default:
		return strings.Join(names, ", ")
	}
}

func filterEmpty(in []string) []string {
	out := in[:0]
	for _, s := range in {
		if s != "" {
			out = append(out, s)
		}
	}
	return out
}

var (
	reGistQuestion = regexp.MustCompile(`(?i)^(?:the\s+)?(?:question|problem|ask)\s*:\s*`)
	// gistMethodVerbs open a "what they did" bullet without the "What" lead:
	// "They compared…", "They ran…", "They fit…" (no colon needed).
	gistMethodVerbs = `(?:did|compared|compiled|ran|built|fit|fitted|used|tested|evaluated|applied|derived|developed|proposed|modeled|modelled|measured|estimated|analysed|analyzed|simulated|trained|combined|assembled|designed|implemented)`
	reGistDid       = regexp.MustCompile(`(?i)^(?:what\s+(?:they|the\s+authors|it)\s+(?:did|do|built|made|found|showed|did\s+about\s+it)|how\s+they\s+did\s+it|what\s+it\s+is|approach\b|method\b|they\s+` + gistMethodVerbs + `\b)\s*:?\s*`)
	reGistHeadline  = regexp.MustCompile(`(?i)^(?:the\s+)?(?:headline(?:\s+result)?|main\s+result|result|bottom\s+line|takeaway|answer|verdict)\s*:\s*`)
)

// gistSymbol maps a Gist bullet's prefix to its symbol label: "?" the
// question/problem, "→" what they did/built, "★" the headline. Unprefixed
// bullets keep a plain dot. The prefix is stripped here, not in the files.
func gistSymbol(text string) (label, rest string) {
	t := strings.TrimSpace(text)
	for _, m := range []struct {
		re *regexp.Regexp
		s  string
	}{{reGistQuestion, "?"}, {reGistDid, "→"}, {reGistHeadline, "★"}} {
		if loc := m.re.FindStringIndex(t); loc != nil {
			return m.s, strings.TrimSpace(t[loc[1]:])
		}
	}
	return "•", t
}

func toGistPoints(raw []string) []gistPoint {
	out := make([]gistPoint, 0, len(raw))
	for _, g := range raw {
		l, t := gistSymbol(g)
		out = append(out, gistPoint{Label: l, Text: t})
	}
	return out
}

// cardSections pulls the card's "Read first", "Questions…" and
// "For EMBERS" top-level list sections for the expanded card.
func cardSections(text string) []readSection {
	want := func(h string) (string, bool) {
		l := strings.ToLower(strings.TrimSpace(h))
		switch {
		case strings.HasPrefix(l, "read first"):
			return "Read first", true
		case strings.HasPrefix(l, "question"):
			return "Questions", true
		case strings.HasPrefix(l, "for embers"):
			return "For EMBERS", true
		}
		return "", false
	}
	var out []readSection
	var cur *readSection
	var item string
	flushItem := func() {
		if cur != nil && item != "" {
			cur.Items = append(cur.Items, plainOrg(item))
			item = ""
		}
	}
	flushSection := func() {
		flushItem()
		if cur != nil && len(cur.Items) > 0 {
			out = append(out, *cur)
		}
		cur = nil
	}
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(line, "*") && strings.HasPrefix(strings.TrimLeft(line, "*"), " ") {
			flushSection()
			title, ok := want(strings.TrimSpace(strings.TrimLeft(line, "*")))
			if ok {
				cur = &readSection{Title: title}
			}
			continue
		}
		if cur == nil {
			continue
		}
		switch {
		case strings.HasPrefix(line, "- ") || strings.HasPrefix(line, "+ "):
			flushItem()
			item = strings.TrimSpace(line[2:])
		case item != "" && (strings.HasPrefix(line, "  ") || strings.HasPrefix(line, "\t")) && strings.TrimSpace(line) != "":
			item += " " + strings.TrimSpace(line)
		case strings.TrimSpace(line) == "":
			flushItem()
		}
	}
	flushSection()
	return out
}

// cardGist returns the first n top-level bullets under "* Gist".
func cardGist(text string, n int) []string {
	var out []string
	in := false
	cur := ""
	flush := func() {
		if cur != "" {
			out = append(out, plainOrg(cur))
			cur = ""
		}
	}
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(line, "*") && strings.HasPrefix(strings.TrimLeft(line, "*"), " ") {
			if in {
				break
			}
			in = strings.EqualFold(strings.TrimSpace(strings.TrimLeft(line, "*")), "gist")
			continue
		}
		if !in {
			continue
		}
		switch {
		case strings.HasPrefix(line, "- ") || strings.HasPrefix(line, "+ "):
			flush()
			if len(out) >= n {
				return out
			}
			cur = strings.TrimSpace(line[2:])
		case cur != "" && strings.HasPrefix(line, "  ") && strings.TrimSpace(line) != "":
			cur += " " + strings.TrimSpace(line)
		case strings.TrimSpace(line) == "":
			flush()
		}
	}
	flush()
	if len(out) > n {
		out = out[:n]
	}
	return out
}

func countWords(text string) int {
	n := 0
	for _, line := range strings.Split(text, "\n") {
		t := strings.TrimSpace(line)
		if strings.HasPrefix(t, "#+") || strings.HasPrefix(t, ":") {
			continue // keywords, drawers and properties
		}
		n += len(strings.Fields(t))
	}
	return n
}

func hasTag(filetags, tag string) bool {
	for _, t := range strings.FieldsFunc(filetags, func(r rune) bool { return r == ':' || r == ' ' }) {
		if strings.EqualFold(t, tag) {
			return true
		}
	}
	return false
}

// --- mtime cache of parsed items ---

type readCacheEntry struct {
	stamp string
	item  readItem
}

var readCache = struct {
	sync.Mutex
	m        map[string]readCacheEntry
	articles []string
	artAt    time.Time
	list     string
	listStmp string
}{m: map[string]readCacheEntry{}}

func fileStamp(paths ...string) string {
	var b strings.Builder
	for _, p := range paths {
		if fi, err := os.Stat(p); err == nil {
			b.WriteString(fi.ModTime().Format(time.RFC3339Nano))
			b.WriteByte(' ')
		} else {
			b.WriteString("- ")
		}
	}
	return b.String()
}

func parsePaper(dir string) (readItem, bool) {
	paper := filepath.Join(dir, "paper.org")
	card := filepath.Join(dir, "card.org")
	stamp := fileStamp(paper, card)
	readCache.Lock()
	if e, ok := readCache.m[paper]; ok && e.stamp == stamp {
		readCache.Unlock()
		return e.item, true
	}
	readCache.Unlock()
	data, err := os.ReadFile(paper)
	if err != nil || len(data) > maxDocBytes {
		return readItem{}, false
	}
	text := string(data)
	kw := orgKeywords(text)
	rawAuthors := strings.TrimSpace(kw["author"])
	year := reYear.FindString(rawAuthors)
	if year == "" {
		year = reYear.FindString(filepath.Base(dir))
	}
	// "Aygün, …, Brenner (2025; v3 May 2026)": the year lives in the chip.
	if i := strings.Index(rawAuthors, " ("); i > 0 {
		rawAuthors = rawAuthors[:i]
	}
	it := readItem{Key: filepath.Base(dir), Kind: "paper", PaperPath: paper,
		Title: plainOrg(kw["title"]), AuthorsFull: strings.TrimSpace(rawAuthors), Year: year, Source: kw["source"]}
	it.Authors = shortenAuthors(it.AuthorsFull)
	if it.Title == "" {
		it.Title = it.Key
	}
	if it.Year == "" {
		if fi, err := os.Stat(paper); err == nil {
			it.Year = fi.ModTime().Format("2006")
		}
	}
	it.Figures = len(reImgLink.FindAllString(text, -1))
	it.Words = countWords(text)
	it.Minutes = (it.Words + 229) / 230
	it.Thumb = thumbURL(paper, text)
	if cd, err := os.ReadFile(card); err == nil {
		it.CardPath = card
		it.Gist = toGistPoints(cardGist(string(cd), 3))
		it.Sections = cardSections(string(cd))
	}
	if fi, err := os.Stat(paper); err == nil {
		it.Mtime = fi.ModTime().Unix()
	}
	readCache.Lock()
	readCache.m[paper] = readCacheEntry{stamp, it}
	readCache.Unlock()
	return it, true
}

func parseArticle(p string) (readItem, bool) {
	stamp := fileStamp(p)
	readCache.Lock()
	if e, ok := readCache.m[p]; ok && e.stamp == stamp {
		readCache.Unlock()
		return e.item, true
	}
	readCache.Unlock()
	data, err := os.ReadFile(p)
	if err != nil || len(data) > maxDocBytes {
		return readItem{}, false
	}
	text := string(data)
	kw := orgKeywords(text)
	rawAuthors := strings.TrimSpace(kw["author"])
	if i := strings.Index(rawAuthors, " ("); i > 0 {
		rawAuthors = rawAuthors[:i]
	}
	it := readItem{Key: strings.TrimSuffix(filepath.Base(p), ".org"), Kind: "article", PaperPath: p,
		Title: plainOrg(kw["title"]), AuthorsFull: rawAuthors, Source: kw["source"]}
	it.Authors = shortenAuthors(rawAuthors)
	if it.Title == "" {
		it.Title = it.Key
	}
	if y := reYear.FindString(kw["date"]); y != "" {
		it.Year = y
	} else if y := reYear.FindString(kw["author"]); y != "" {
		it.Year = y
	} else if y := reYear.FindString(it.Key); y != "" {
		it.Year = y
	}
	it.Figures = len(reImgLink.FindAllString(text, -1))
	it.Words = countWords(text)
	it.Minutes = (it.Words + 229) / 230
	if fi, err := os.Stat(p); err == nil {
		it.Mtime = fi.ModTime().Unix()
		if it.Year == "" {
			it.Year = fi.ModTime().Format("2006")
		}
	}
	readCache.Lock()
	readCache.m[p] = readCacheEntry{stamp, it}
	readCache.Unlock()
	return it, true
}

// articlePaths walks articleRoots for .org files whose #+filetags carry
// :article:. The walk reads only each file's head and is cached for a
// minute (the notes tree has thousands of files).
func articlePaths() []string {
	readCache.Lock()
	if time.Since(readCache.artAt) < time.Minute && readCache.articles != nil {
		out := readCache.articles
		readCache.Unlock()
		return out
	}
	readCache.Unlock()
	out := []string{}
	skip := map[string]bool{}
	for _, r := range readRoots() {
		skip[r] = true
	}
	for _, root := range articleRoots() {
		filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if d.IsDir() {
				if p != root && (strings.HasPrefix(d.Name(), ".") || skip[p]) {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(d.Name(), ".org") || strings.HasPrefix(d.Name(), ".") {
				return nil
			}
			if headHasArticleTag(p) {
				out = append(out, p)
			}
			return nil
		})
	}
	readCache.Lock()
	readCache.articles, readCache.artAt = out, time.Now()
	readCache.Unlock()
	return out
}

func headHasArticleTag(p string) bool {
	f, err := os.Open(p)
	if err != nil {
		return false
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 16*1024), 64*1024)
	for i := 0; i < 15 && sc.Scan(); i++ {
		t := strings.TrimSpace(sc.Text())
		if len(t) > 11 && strings.EqualFold(t[:11], "#+filetags:") {
			return hasTag(t[11:], "article")
		}
		if strings.HasPrefix(t, "* ") {
			break
		}
	}
	return false
}

// readingListOrder maps each key to its 1-based rank: the order in which
// keys first appear in <root>/embers-reading-list.org.
func readingListOrder(keys []string) map[string]int {
	text := ""
	for _, r := range readRoots() {
		if b, err := os.ReadFile(filepath.Join(r, readListName)); err == nil {
			text += string(b) + "\n"
		}
	}
	type kp struct {
		k string
		i int
	}
	var found []kp
	for _, k := range keys {
		if i := strings.Index(text, k); i >= 0 && k != "" {
			found = append(found, kp{k, i})
		}
	}
	sort.Slice(found, func(a, b int) bool { return found[a].i < found[b].i })
	out := map[string]int{}
	for n, f := range found {
		out[f.k] = n + 1
	}
	return out
}

func listReadItems() []readItem {
	var items []readItem
	seen := map[string]bool{}
	for _, root := range readRoots() {
		ents, err := os.ReadDir(root)
		if err != nil {
			continue
		}
		for _, e := range ents {
			dir := filepath.Join(root, e.Name())
			if !e.IsDir() && e.Type()&fs.ModeSymlink == 0 {
				continue
			}
			if it, ok := parsePaper(dir); ok && !seen[it.PaperPath] {
				seen[it.PaperPath] = true
				items = append(items, it)
			}
		}
	}
	for _, p := range articlePaths() {
		if it, ok := parseArticle(p); ok && !seen[p] {
			seen[p] = true
			items = append(items, it)
		}
	}
	keys := make([]string, len(items))
	for i, it := range items {
		keys[i] = it.Key
	}
	order := readingListOrder(keys)
	st := loadReadState()
	for i := range items {
		it := &items[i]
		it.Order = order[it.Key]
		// Papers: the phone point is the position. A cached fraction (set by
		// migration or a live read) shows progress; otherwise the paper reads
		// as unread until the phone opens it.
		if isPaperPath(it.PaperPath) {
			if frac, ok := getPhoneFrac(it.PaperPath); ok {
				it.Progress = &readProgress{Fraction: frac, Updated: time.Now().UnixMilli()}
			}
		} else if pos, ok := st.Positions[readKey(it.PaperPath)]; ok {
			it.Progress = &readProgress{Fraction: pos.Fraction, Heading: pos.Heading, Updated: pos.At}
		}
		it.Status = itemStatus(st, it)
	}
	sort.SliceStable(items, func(a, b int) bool {
		oa, ob := items[a].Order, items[b].Order
		if (oa == 0) != (ob == 0) {
			return oa != 0
		}
		if oa != ob {
			return oa < ob
		}
		return items[a].Mtime > items[b].Mtime
	})
	return items
}

func itemStatus(st readState, it *readItem) string {
	switch st.Marks[readKey(it.PaperPath)] {
	case "done":
		return "done"
	case "unread":
		return "unread"
	}
	if it.Progress == nil || it.Progress.Fraction < 0.02 {
		return "unread"
	}
	if it.Progress.Fraction >= 0.98 {
		return "done"
	}
	return "reading"
}

// --- state: positions and marks ---

type readPosition struct {
	Path     string  `json:"path"`
	Heading  string  `json:"heading,omitempty"`
	Line     int     `json:"line"`
	Fraction float64 `json:"fraction"` // reading progress (0..1) through the doc
	Scroll   float64 `json:"scroll"`   // scrollTop / scrollHeight
	Offset   float64 `json:"offset"`   // px of the top line above the viewport top
	Point    int64   `json:"point"`    // 0-based code point offset (the phone point)
	At       int64   `json:"at"`       // ms since epoch, client clock
}

type readState struct {
	Positions map[string]readPosition `json:"positions"`
	Marks     map[string]string       `json:"marks"`
	// Migrated is set once every paper position has moved into the phone
	// point (see migrateReadPositions), so the migration runs only once.
	Migrated bool `json:"migrated"`
}

// phonePointFrac caches a paper's reading fraction (0..1) from the phone
// point, so the Read list shows progress without a visit per paper.
var (
	phonePointMu   sync.Mutex
	phonePointFrac = map[string]float64{}
)

func setPhoneFrac(real string, frac float64) {
	phonePointMu.Lock()
	phonePointFrac[readKey(real)] = frac
	phonePointMu.Unlock()
}

func getPhoneFrac(real string) (float64, bool) {
	phonePointMu.Lock()
	f, ok := phonePointFrac[readKey(real)]
	phonePointMu.Unlock()
	return f, ok
}

// isPaperPath reports whether real is a paper.org (the Read tab's papers),
// whose position lives in the phone point rather than read-state.json.
func isPaperPath(real string) bool {
	return filepath.Base(real) == "paper.org"
}

var readStateMu sync.Mutex

func readStatePath() string { return filepath.Join(stateDir(), "read-state.json") }

// readKey is the canonical key for a doc: its real path.
func readKey(p string) string {
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	return filepath.Clean(p)
}

func loadReadState() readState {
	readStateMu.Lock()
	defer readStateMu.Unlock()
	return loadReadStateLocked()
}

func loadReadStateLocked() readState {
	var st readState
	if b, err := os.ReadFile(readStatePath()); err == nil {
		json.Unmarshal(b, &st)
	}
	if st.Positions == nil {
		st.Positions = map[string]readPosition{}
	}
	if st.Marks == nil {
		st.Marks = map[string]string{}
	}
	return st
}

func updateReadState(f func(*readState)) error {
	readStateMu.Lock()
	defer readStateMu.Unlock()
	st := loadReadStateLocked()
	f(&st)
	return writeJSONAtomic(readStatePath(), st)
}

// resolveReadPath: an existing .org/.md file inside the Read roots (or the
// org view's roots), symlinks resolved, no traversal outside.
func resolveReadPath(p string) (string, int, error) {
	if !isDocName(p) {
		return "", http.StatusBadRequest, errString("not an .org or .md file")
	}
	real, err := resolveDocPath(p, readAllowedRoots())
	if err != nil {
		if err.Error() == "not found" {
			return "", http.StatusNotFound, err
		}
		return "", http.StatusForbidden, err
	}
	return real, 0, nil
}

type errString string

func (e errString) Error() string { return string(e) }

func clamp01(f float64) float64 {
	if f < 0 || f != f {
		return 0
	}
	if f > 1 {
		return 1
	}
	return f
}

func handleRead(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	writeJSON(w, map[string]interface{}{"items": listReadItems(), "roots": readRoots()})
}

func handleReadPosition(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		real, code, err := resolveReadPath(r.URL.Query().Get("path"))
		if err != nil {
			writeJSONError(w, code, err.Error())
			return
		}
		if isPaperPath(real) {
			pos, ok := paperPhonePosition(real)
			if ok {
				writeJSON(w, pos)
				return
			}
			// Daemon down: no position is better than a stale disk one.
			writeJSON(w, map[string]interface{}{"path": real})
			return
		}
		st := loadReadState()
		if pos, ok := st.Positions[real]; ok {
			writeJSON(w, pos)
			return
		}
		writeJSON(w, map[string]interface{}{"path": real})
	case http.MethodPost:
		r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
		var pos readPosition
		if err := json.NewDecoder(r.Body).Decode(&pos); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid request body")
			return
		}
		real, code, err := resolveReadPath(pos.Path)
		if err != nil {
			writeJSONError(w, code, err.Error())
			return
		}
		pos.Path = real
		pos.Fraction, pos.Scroll = clamp01(pos.Fraction), clamp01(pos.Scroll)
		if len(pos.Heading) > 300 {
			pos.Heading = pos.Heading[:300]
		}
		if pos.Line < 1 {
			pos.Line = 1
		}
		if pos.At <= 0 {
			pos.At = time.Now().UnixMilli()
		}
		if isPaperPath(real) {
			// Papers: the phone point is the position. The point arrives
			// directly (the org view sends code points) or is derived from
			// the legacy fraction when an old client posts.
			point := pos.Point
			if point <= 0 && pos.Fraction > 0 {
				point = fractionToPoint(real, pos.Fraction)
			}
			ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
			defer cancel()
			if err := phoneSetPoint(ctx, real, point); err != nil {
				writeJSONError(w, http.StatusBadGateway, "Emacs did not answer: "+err.Error())
				return
			}
			setPhoneFrac(real, pos.Fraction)
			if st, ok := paperPhonePosition(real); ok {
				st.At = pos.At
				writeJSON(w, map[string]interface{}{"ok": true, "path": real, "point": st.Point, "fraction": st.Fraction})
				return
			}
			writeJSON(w, map[string]interface{}{"ok": true, "path": real})
			return
		}
		stale := false
		err = updateReadState(func(st *readState) {
			// Last writer wins by client time: an old tab flushing on
			// pagehide must not drag the other device back.
			if old, ok := st.Positions[real]; ok && old.At > pos.At {
				stale = true
				return
			}
			st.Positions[real] = pos
			if st.Marks[real] == "unread" {
				delete(st.Marks, real)
			}
		})
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, map[string]interface{}{"ok": true, "stale": stale, "path": real})
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

// paperPhonePosition reads a paper's phone point from Emacs and returns it
// as a readPosition with a fraction (point ÷ text length in code points).
func paperPhonePosition(real string) (readPosition, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	st, err := phoneVisit(ctx, real)
	if err != nil || !st.OK {
		return readPosition{}, false
	}
	n := int64(len([]rune(st.Text)))
	frac := 0.0
	if n > 0 {
		frac = float64(st.Point) / float64(n)
	}
	frac = clamp01(frac)
	setPhoneFrac(real, frac)
	return readPosition{Path: st.Path, Fraction: frac, Point: st.Point, At: time.Now().UnixMilli()}, true
}

// fractionToPoint converts a 0..1 reading fraction into a code point offset
// for real (used to migrate the old line/fraction store into the phone point).
func fractionToPoint(real string, frac float64) int64 {
	data, err := os.ReadFile(real)
	if err != nil {
		return 0
	}
	return int64(float64(len([]rune(string(data)))) * clamp01(frac))
}

// phoneSetPoint records the phone's point (0-based code points) for real.
func phoneSetPoint(ctx context.Context, real string, point int64) error {
	_, err := runPhoneCall(ctx, "dl/phone-set-point", []string{elispString(real), fmt.Sprintf("%d", point)})
	return err
}

// migrateReadPositions moves every paper position from read-state.json into
// the phone point, once. Positions stay in place until the daemon answers so
// a down daemon does not lose them; the flag marks the one-time move.
func migrateReadPositions() {
	st := loadReadState()
	if st.Migrated {
		return
	}
	var papers []string
	for key := range st.Positions {
		if isPaperPath(key) {
			papers = append(papers, key)
		}
	}
	if len(papers) == 0 {
		updateReadState(func(s *readState) { s.Migrated = true })
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	// A single probe first: if the daemon is down, keep the positions and
	// retry on the next start.
	if _, err := phoneVisit(ctx, papers[0]); err != nil {
		return
	}
	done := 0
	for _, key := range papers {
		pos := st.Positions[key]
		point := pos.Point
		if point <= 0 && pos.Fraction > 0 {
			point = fractionToPoint(key, pos.Fraction)
		}
		if err := phoneSetPoint(ctx, key, point); err == nil {
			setPhoneFrac(key, pos.Fraction)
			done++
		}
	}
	updateReadState(func(s *readState) {
		for _, key := range papers {
			delete(s.Positions, key)
		}
		s.Migrated = true
	})
	log.Printf("read: migrated %d/%d paper positions to the phone point", done, len(papers))
}

func handleReadMark(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		Path   string `json:"path"`
		Status string `json:"status"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if req.Status != "done" && req.Status != "unread" && req.Status != "" {
		writeJSONError(w, http.StatusBadRequest, "status must be done, unread or empty")
		return
	}
	real, code, err := resolveReadPath(req.Path)
	if err != nil {
		writeJSONError(w, code, err.Error())
		return
	}
	err = updateReadState(func(st *readState) {
		if req.Status == "" {
			delete(st.Marks, real)
		} else {
			st.Marks[real] = req.Status
		}
		if req.Status == "unread" {
			delete(st.Positions, real) // start over
		}
	})
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, map[string]interface{}{"ok": true, "path": real, "status": req.Status})
}
