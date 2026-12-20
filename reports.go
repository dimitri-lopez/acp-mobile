package main

import (
	"bufio"
	"context"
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

// --- Reports: recent .org files and their HTML rendering via Emacs ---

type reportRoot struct {
	Path string `json:"path"`
	// MaxAgeDays limits listing to files modified within this many days
	// (0 = no limit).
	MaxAgeDays int `json:"maxAgeDays"`
	// Markdown also lists *.md files (default: only *.org).
	Markdown bool `json:"markdown"`
}

func defaultReportRoots() []reportRoot {
	// Retros plus the one scratch-free reports folder agents save into.
	// Scratch (~/.hermes/cache/scratch) is deliberately not a root: it held
	// paper backups, test fixtures and short-lived research scratch that
	// buried the real reports.
	return []reportRoot{
		{Path: "~/src/agent-memory/vps/retros", Markdown: true},
		{Path: "~/Dropbox/notes/reports"},
	}
}

func reportRoots() []reportRoot {
	roots := appConfig.ReportRoots
	if len(roots) == 0 {
		roots = defaultReportRoots()
	}
	// Mark up reports always show (see markup.go), whatever the config lists.
	roots = append(append([]reportRoot(nil), roots...), reportRoot{Path: markupDir()})
	out := make([]reportRoot, 0, len(roots))
	seen := map[string]bool{}
	for _, r := range roots {
		p := expandHome(r.Path)
		if !filepath.IsAbs(p) || seen[filepath.Clean(p)] {
			continue
		}
		seen[filepath.Clean(p)] = true
		out = append(out, reportRoot{Path: filepath.Clean(p), MaxAgeDays: r.MaxAgeDays, Markdown: r.Markdown})
	}
	return out
}

type reportEntry struct {
	Path    string `json:"path"`
	Name    string `json:"name"`
	Title   string `json:"title,omitempty"`
	Root    string `json:"root"`
	Mtime   int64  `json:"mtime"`
	Size    int64  `json:"size"`
	Date    string `json:"date,omitempty"`    // #+date:, YYYY-MM-DD
	Project string `json:"project,omitempty"` // nearest project/folder (one level under the root)
	File    string `json:"file,omitempty"`    // file name
}

const maxReports = 300

// underDir reports whether p is dir itself or inside it.
func underDir(p, dir string) bool {
	if dir == "" {
		return false
	}
	p, dir = filepath.Clean(p), filepath.Clean(dir)
	rel, err := filepath.Rel(dir, p)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// reportExcluded keeps UI markups and the Read library (papers, cards,
// reading list) out of Reports; docs opened from a chat still work because
// docRoots() keeps those roots allowed. It also drops paper backups (any
// path segment) and hidden dirs inside the scanned root as a belt-and-braces
// filter, whatever roots are configured. A hidden ancestor of the root
// itself (e.g. ~/.hermes when scratch is a root) is not a hidden dir inside
// it: the explicitly configured root is still honoured.
func reportExcluded(p, root string) bool {
	rp := readKey(p)
	if d := markupDir(); d != "" && (underDir(p, d) || underDir(rp, readKey(d))) {
		return true
	}
	for _, r := range readRoots() {
		if underDir(p, r) || underDir(rp, readKey(r)) {
			return true
		}
	}
	for _, seg := range strings.Split(filepath.ToSlash(p), "/") {
		if strings.HasPrefix(seg, "papers-backup") {
			return true
		}
	}
	if rel, err := filepath.Rel(root, p); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		for _, seg := range strings.Split(filepath.ToSlash(rel), "/") {
			if strings.HasPrefix(seg, ".") {
				return true
			}
		}
	}
	return false
}

func listReports() []reportEntry {
	var out []reportEntry
	seen := map[string]bool{}
	now := time.Now()
	for _, root := range reportRoots() {
		var cutoff time.Time
		if root.MaxAgeDays > 0 {
			cutoff = now.Add(-time.Duration(root.MaxAgeDays) * 24 * time.Hour)
		}
		rootDepth := strings.Count(root.Path, string(filepath.Separator))
		filepath.WalkDir(root.Path, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			name := d.Name()
			if d.IsDir() {
				if p != root.Path && (strings.HasPrefix(name, ".") || name == "node_modules" || name == "vendor-dl") {
					return filepath.SkipDir
				}
				if strings.Count(p, string(filepath.Separator))-rootDepth > 6 {
					return filepath.SkipDir
				}
				return nil
			}
			isOrg := strings.HasSuffix(strings.ToLower(name), ".org")
			if !(isOrg || (root.Markdown && isDocName(name))) || strings.HasPrefix(name, ".#") {
				return nil
			}
			info, err := d.Info()
			if err != nil || !info.Mode().IsRegular() {
				return nil
			}
			if !cutoff.IsZero() && info.ModTime().Before(cutoff) {
				return nil
			}
			if seen[p] {
				return nil
			}
			seen[p] = true
			if reportExcluded(p, root.Path) {
				return nil
			}
			rel, _ := filepath.Rel(root.Path, p)
			proj := filepath.Base(root.Path)
			file := name
			if i := strings.LastIndex(rel, string(filepath.Separator)); i > 0 {
				proj = strings.SplitN(rel, string(filepath.Separator), 2)[0]
			}
			out = append(out, reportEntry{
				Path: p, Name: name, Root: root.Path, Project: proj, File: file,
				Mtime: info.ModTime().Unix(), Size: info.Size(),
			})
			return nil
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Mtime > out[j].Mtime })
	if len(out) > maxReports {
		out = out[:maxReports]
	}
	for i := range out {
		out[i].Title, out[i].Date = orgHead(out[i].Path)
	}
	return out
}

// isDocName reports whether a file is a report the viewer can show.
func isDocName(name string) bool {
	n := strings.ToLower(name)
	return strings.HasSuffix(n, ".org") || strings.HasSuffix(n, ".md")
}

var reHeadDate = regexp.MustCompile(`\d{4}-\d{2}-\d{2}`)

// orgHead returns #+TITLE (else the first heading) and #+DATE (YYYY-MM-DD)
// from the file's head.
func orgHead(p string) (title, date string) {
	f, err := os.Open(p)
	if err != nil {
		return "", ""
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 64*1024)
	heading := ""
	for i := 0; i < 80 && sc.Scan(); i++ {
		line := strings.TrimSpace(sc.Text())
		if len(line) > 8 && strings.EqualFold(line[:8], "#+title:") && title == "" {
			title = strings.TrimSpace(line[8:])
		}
		if len(line) > 7 && strings.EqualFold(line[:7], "#+date:") && date == "" {
			date = reHeadDate.FindString(line[7:])
		}
		if heading == "" && (strings.HasPrefix(line, "* ") || strings.HasPrefix(line, "# ")) {
			heading = strings.TrimSpace(strings.TrimLeft(line, "*# "))
		}
		if title != "" && date != "" && heading != "" {
			break
		}
	}
	if title == "" {
		title = heading
	}
	return title, date
}

// orgTitle returns #+TITLE, else the first heading, from the file's head.
func orgTitle(p string) string {
	t, _ := orgHead(p)
	return t
}

// --- warm cache: /api/reports never walks the disk on a request ---

var (
	reportsMu    sync.Mutex
	reportsList  []reportEntry
	reportsAt    time.Time
	reportsWarms = false
)

func refreshReports() []reportEntry {
	l := listReports()
	reportsMu.Lock()
	reportsList, reportsAt = l, time.Now()
	reportsMu.Unlock()
	return l
}

// cachedReports returns the last scanned list at once; only the very first
// call (nothing warm yet) scans synchronously.
func cachedReports() []reportEntry {
	reportsMu.Lock()
	l := reportsList
	reportsMu.Unlock()
	if l == nil {
		return refreshReports()
	}
	return l
}

// startReportsCache keeps the Reports list warm in the background, like
// the Read list (see main.go): the walk takes ~1 s cold.
func startReportsCache() {
	if reportsWarms {
		return
	}
	reportsWarms = true
	go func() {
		for {
			refreshReports()
			time.Sleep(15 * time.Second)
		}
	}()
}

// sortReports orders a copy of the list: "written" by #+date then mtime
// (missing dates fall back to the file's mtime), "az" by title/name, and
// anything else "changed" (recent mtime first).
func sortReports(list []reportEntry, mode string) []reportEntry {
	out := append([]reportEntry(nil), list...)
	switch mode {
	case "written":
		day := func(e reportEntry) string {
			if e.Date != "" {
				return e.Date
			}
			return time.Unix(e.Mtime, 0).Format("2006-01-02")
		}
		sort.SliceStable(out, func(i, j int) bool {
			di, dj := day(out[i]), day(out[j])
			if di != dj {
				return di > dj
			}
			return out[i].Mtime > out[j].Mtime
		})
	case "az":
		sort.SliceStable(out, func(i, j int) bool {
			ti, tj := strings.ToLower(out[i].Title), strings.ToLower(out[j].Title)
			if ti == "" {
				ti = strings.ToLower(out[i].Name)
			}
			if tj == "" {
				tj = strings.ToLower(out[j].Name)
			}
			if ti != tj {
				return ti < tj
			}
			return out[i].Path < out[j].Path
		})
	default:
		sort.SliceStable(out, func(i, j int) bool {
			if out[i].Mtime != out[j].Mtime {
				return out[i].Mtime > out[j].Mtime
			}
			return out[i].Path < out[j].Path
		})
	}
	return out
}

func handleReports(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	roots := []string{}
	for _, rt := range reportRoots() {
		roots = append(roots, rt.Path)
	}
	reports := sortReports(cachedReports(), r.URL.Query().Get("sort"))
	prewarmReports(reports, 12)
	writeJSON(w, map[string]interface{}{"reports": reports, "roots": roots})
}

// resolveDocPath validates that p (absolute or ~/...) names a regular file
// under one of roots after resolving symlinks, and returns the real path.
func resolveDocPath(p string, roots []string) (string, error) {
	p = expandHome(strings.TrimSpace(p))
	if !filepath.IsAbs(p) {
		return "", fmt.Errorf("path must be absolute")
	}
	real, err := filepath.EvalSymlinks(filepath.Clean(p))
	if err != nil {
		return "", fmt.Errorf("not found")
	}
	fi, err := os.Stat(real)
	if err != nil || !fi.Mode().IsRegular() {
		return "", fmt.Errorf("not a regular file")
	}
	if !isUnderRoots(real, roots) {
		return "", fmt.Errorf("path not allowed")
	}
	return real, nil
}

// orgExportElisp renders src as body-only HTML into out. Babel evaluation,
// file-local variables and #+BIND are disabled: reports are written by
// agents and must not run code in the daemon. LaTeX is left verbatim
// (\( \), \[ \]) for KaTeX in the browser.
func orgExportElisp(src, out string) string {
	// Libraries load before the let*: in `emacs --batch --eval` the form is
	// lexical, so binding org variables before their defvar would make them
	// lexical and the bindings would not reach org.
	return fmt.Sprintf(`(progn (require 'ox-html) (require 'ob-core) (require 'oc)
(let* ((src %s) (out %s)
       (org-export-with-sub-superscripts '{})
       (org-html-with-latex 'verbatim)
       (org-export-with-toc nil)
       (org-export-with-section-numbers nil)
       (org-export-with-broken-links 'mark)
       (org-export-use-babel nil)
       (org-export-allow-bind-keywords nil)
       (org-confirm-babel-evaluate t)
       (enable-local-variables nil)
       (enable-local-eval nil)
       (org-html-link-org-files-as-html nil)
       (org-html-htmlize-output-type nil)
       (org-html-head-include-default-style nil)
       (org-html-head-include-scripts nil)
       html)
  (require 'ox-html)
  (with-temp-buffer
    (insert-file-contents src)
    (setq default-directory (file-name-directory src))
    (delay-mode-hooks (org-mode))
    ;; A citation processor configured for Emacs (a CSL style file that is not
    ;; installed here) must not make the whole document unreadable: retry with
    ;; org-cite's built-in basic processor.
    (setq html (condition-case nil
                   (org-export-as 'html nil nil t)
                 (error (let ((org-cite-export-processors '((t basic))))
                          (org-export-as 'html nil nil t))))))
  (let ((coding-system-for-write 'utf-8))
    (with-temp-file out (insert html)))
  t))`, elispString(src), elispString(out))
}

type orgCacheEntry struct {
	mtime time.Time
	size  int64
	html  string
}

var (
	orgCacheMu sync.Mutex
	orgCache   = map[string]orgCacheEntry{}
)

func renderOrg(ctx context.Context, real string) (string, error) {
	fi, err := os.Stat(real)
	if err != nil {
		return "", err
	}
	orgCacheMu.Lock()
	if c, ok := orgCache[real]; ok && c.mtime.Equal(fi.ModTime()) && c.size == fi.Size() {
		orgCacheMu.Unlock()
		return c.html, nil
	}
	orgCacheMu.Unlock()
	if html, ok := readDiskCache(real, fi); ok {
		orgCacheMu.Lock()
		orgCache[real] = orgCacheEntry{mtime: fi.ModTime(), size: fi.Size(), html: html}
		orgCacheMu.Unlock()
		return html, nil
	}

	tmp, err := os.CreateTemp("", "acp-mobile-org-*.html")
	if err != nil {
		return "", err
	}
	tmp.Close()
	defer os.Remove(tmp.Name())

	out, err := runEmacsBatch(ctx, orgExportElisp(real, tmp.Name()))
	if err != nil {
		return "", fmt.Errorf("%v: %s", err, strings.TrimSpace(string(out)))
	}
	data, err := os.ReadFile(tmp.Name())
	if err != nil {
		return "", err
	}
	html := string(data)
	orgCacheMu.Lock()
	if len(orgCache) > 64 {
		orgCache = map[string]orgCacheEntry{}
	}
	orgCache[real] = orgCacheEntry{mtime: fi.ModTime(), size: fi.Size(), html: html}
	orgCacheMu.Unlock()
	writeDiskCache(real, fi, html)
	return html, nil
}

// docRoots are the directories /api/org may read: the report roots plus
// the working directories of live sessions (what the file browser shows).
var docRoots = func() []string {
	var roots []string
	for _, r := range reportRoots() {
		roots = append(roots, r.Path)
	}
	roots = append(roots, readRoots()...)
	roots = append(roots, articleRoots()...)
	return append(roots, allowedRoots()...)
}

func handleOrg(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	p := r.URL.Query().Get("path")
	if !isDocName(p) {
		writeJSONError(w, http.StatusBadRequest, "not an .org or .md file")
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
	if fi, _ := os.Stat(real); fi != nil && fi.Size() > 4<<20 {
		writeJSONError(w, http.StatusRequestEntityTooLarge, "file too large")
		return
	}
	if strings.HasSuffix(strings.ToLower(real), ".md") {
		data, err := os.ReadFile(real)
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, map[string]interface{}{"path": real, "title": orgTitle(real), "markdown": string(data)})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	html, err := renderOrg(ctx, real)
	if err != nil {
		log.Printf("org: %s: %v", real, err)
		writeJSONError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, map[string]interface{}{"path": real, "title": orgTitle(real), "html": html})
}
