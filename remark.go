package main

// Highlights and margin notes in org-remark's own format, so the phone and
// Emacs (org-remark-mode) share them. org-remark keeps one notes file per
// directory, marginalia.org: an H1 per source file (property
// org-remark-file, relative to the notes file) and an H2 per highlight:
//
//	** highlighted text
//	:PROPERTIES:
//	:org-remark-beg: 1234          (Emacs point: 1-based character position)
//	:org-remark-end: 1260
//	:org-remark-id: 1a2b3c4d
//	:org-remark-label: nil
//	:org-remark-link: [[file:paper.org::42]]
//	:org-remark-original-text: highlighted text
//	:END:
//	the note
//
// The phone sends character (code point) offsets, 0-based; Emacs points are
// those + 1. Writes go straight to the file under a lock: org-remark reloads
// it when the source buffer is opened.

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

type remark struct {
	ID       string `json:"id"`
	Beg      int    `json:"beg"` // 0-based code-point offset
	End      int    `json:"end"`
	Text     string `json:"text"`
	Note     string `json:"note"`
	Headline string `json:"-"`
}

var remarkMu sync.Mutex

const remarkFile = "marginalia.org"

func remarkNotesPath(src string) string { return filepath.Join(filepath.Dir(src), remarkFile) }

var (
	reH1       = regexp.MustCompile(`^\* `)
	reH2       = regexp.MustCompile(`^\*\* (.*)$`)
	reProp     = regexp.MustCompile(`^\s*:([^:\s]+):\s*(.*?)\s*$`)
	reRemarkID = regexp.MustCompile(`^[0-9a-zA-Z-]{4,40}$`)
)

// orgSection is a parsed H1 (one source file) with its H2 children kept as
// raw line ranges, so unknown content is written back untouched.
type remarkDoc struct {
	lines []string
}

func loadRemarkDoc(path string) (*remarkDoc, error) {
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return &remarkDoc{}, nil
	}
	if err != nil {
		return nil, err
	}
	s := strings.TrimRight(string(b), "\n")
	if s == "" {
		return &remarkDoc{}, nil
	}
	return &remarkDoc{lines: strings.Split(s, "\n")}, nil
}

func (d *remarkDoc) text() string { return strings.Join(d.lines, "\n") + "\n" }

// fileSection returns [start, end) of the H1 whose org-remark-file is rel.
func (d *remarkDoc) fileSection(rel string) (int, int) {
	start := -1
	for i, l := range d.lines {
		if reH1.MatchString(l) {
			if start >= 0 {
				return start, i
			}
			// look at its drawer
			for j := i + 1; j < len(d.lines) && j < i+12; j++ {
				if m := reProp.FindStringSubmatch(d.lines[j]); m != nil {
					if strings.EqualFold(m[1], "org-remark-file") && filepath.Clean(m[2]) == filepath.Clean(rel) {
						start = i
					}
					if strings.EqualFold(m[1], "END") {
						break
					}
				} else {
					break
				}
			}
		}
	}
	if start >= 0 {
		return start, len(d.lines)
	}
	return -1, -1
}

// highlights parses the H2 entries in [a, b).
func (d *remarkDoc) highlights(a, b int) []remark {
	var out []remark
	for i := a; i < b; i++ {
		m := reH2.FindStringSubmatch(d.lines[i])
		if m == nil {
			continue
		}
		r := remark{Headline: m[1], Beg: -1, End: -1}
		j := i + 1
		props := map[string]string{}
		if j < b && strings.TrimSpace(d.lines[j]) == ":PROPERTIES:" {
			for j++; j < b; j++ {
				pm := reProp.FindStringSubmatch(d.lines[j])
				if pm == nil || strings.EqualFold(pm[1], "END") {
					j++
					break
				}
				props[strings.ToLower(pm[1])] = pm[2]
			}
		}
		var body []string
		for ; j < b && !strings.HasPrefix(d.lines[j], "*"); j++ {
			body = append(body, d.lines[j])
		}
		r.ID = props["org-remark-id"]
		if v, err := strconv.Atoi(props["org-remark-beg"]); err == nil {
			r.Beg = v - 1
		}
		if v, err := strconv.Atoi(props["org-remark-end"]); err == nil {
			r.End = v - 1
		}
		r.Text = props["org-remark-original-text"]
		if r.Text == "" {
			r.Text = r.Headline
		}
		r.Note = strings.TrimSpace(strings.Join(body, "\n"))
		if r.ID != "" && r.Beg >= 0 && r.End > r.Beg {
			out = append(out, r)
		}
	}
	return out
}

// h2Range finds [start, end) of the H2 with org-remark-id id inside [a, b).
func (d *remarkDoc) h2Range(a, b int, id string) (int, int) {
	for i := a; i < b; i++ {
		if !reH2.MatchString(d.lines[i]) {
			continue
		}
		end := i + 1
		for end < b && !strings.HasPrefix(d.lines[end], "*") {
			end++
		}
		for j := i + 1; j < end; j++ {
			if m := reProp.FindStringSubmatch(d.lines[j]); m != nil && strings.EqualFold(m[1], "org-remark-id") && m[2] == id {
				return i, end
			}
		}
	}
	return -1, -1
}

func newRemarkID() string {
	b := make([]byte, 4)
	rand.Read(b)
	return hex.EncodeToString(b)
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

func remarkTitle(src string) string {
	if b, err := os.ReadFile(src); err == nil {
		for _, l := range strings.SplitN(string(b), "\n", 40) {
			if strings.HasPrefix(strings.ToLower(l), "#+title:") {
				return strings.TrimSpace(l[8:])
			}
		}
	}
	return filepath.Base(src)
}

func remarkEntry(r remark, rel string, line int) []string {
	head := oneLine(r.Text)
	if utf8.RuneCountInString(head) > 120 {
		head = string([]rune(head)[:119]) + "…"
	}
	out := []string{
		"** " + head,
		":PROPERTIES:",
		fmt.Sprintf(":org-remark-beg: %d", r.Beg+1),
		fmt.Sprintf(":org-remark-end: %d", r.End+1),
		":org-remark-id: " + r.ID,
		":org-remark-label: nil",
		fmt.Sprintf(":org-remark-link: [[file:%s::%d]]", rel, line),
		":org-remark-original-text: " + oneLine(r.Text),
		":CREATED: " + time.Now().Format("[2006-01-02 Mon 15:04]"),
		":END:",
	}
	if n := strings.TrimSpace(r.Note); n != "" {
		for _, l := range strings.Split(n, "\n") {
			if strings.HasPrefix(l, "*") {
				l = " " + l
			}
			out = append(out, l)
		}
	}
	return out
}

func handleRemark(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query().Get("path")
	if r.Method == http.MethodPost {
		var req struct {
			Path string `json:"path"`
			Op   string `json:"op"` // add (default), note, delete
			remark
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid request body")
			return
		}
		q = req.Path
		src, code, err := resolveReadPath(q)
		if err != nil {
			writeJSONError(w, code, err.Error())
			return
		}
		res, code, err := applyRemark(src, req.Op, req.remark)
		if err != nil {
			writeJSONError(w, code, err.Error())
			return
		}
		writeJSON(w, res)
		return
	}
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	src, code, err := resolveReadPath(q)
	if err != nil {
		writeJSONError(w, code, err.Error())
		return
	}
	remarkMu.Lock()
	defer remarkMu.Unlock()
	d, err := loadRemarkDoc(remarkNotesPath(src))
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	a, b := d.fileSection(filepath.Base(src))
	list := []remark{}
	if a >= 0 {
		list = append(list, d.highlights(a, b)...)
	}
	writeJSON(w, map[string]interface{}{"remarks": list, "notesFile": remarkNotesPath(src)})
}

func applyRemark(src, op string, in remark) (map[string]interface{}, int, error) {
	remarkMu.Lock()
	defer remarkMu.Unlock()
	notes := remarkNotesPath(src)
	// Emacs-forward: read the notes through their Emacs buffer (unsaved
	// edits included) and write back through it with a tick check.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	viaEmacs := false
	var tick int64
	var d *remarkDoc
	if _, statErr := os.Stat(notes); statErr != nil {
		if os.IsNotExist(statErr) {
			os.WriteFile(notes, nil, 0o600)
		}
	}
	if m, err := phoneCall(ctx, "dl/phone-visit", notes); err == nil {
		text, _ := m["text"].(string)
		t, _ := m["tick"].(float64)
		tick, viaEmacs = int64(t), true
		d = &remarkDoc{}
		if text != "" {
			d.lines = strings.Split(strings.TrimSuffix(text, "\n"), "\n")
		}
	} else if !errors.Is(err, errNoPhoneAPI) {
		return nil, http.StatusBadGateway, err
	} else if d, err = loadRemarkDoc(notes); err != nil {
		return nil, http.StatusInternalServerError, err
	}
	rel := filepath.Base(src)
	a, b := d.fileSection(rel)
	switch op {
	case "", "add":
		var srcText []byte
		if m, err := phoneCall(ctx, "dl/phone-visit", src); err == nil {
			s, _ := m["text"].(string)
			srcText = []byte(s)
		} else if srcText, err = os.ReadFile(src); err != nil {
			return nil, http.StatusInternalServerError, err
		}
		runes := []rune(string(srcText))
		if in.Beg < 0 || in.End <= in.Beg || in.End > len(runes) || in.End-in.Beg > 4000 {
			return nil, http.StatusBadRequest, errString("bad range")
		}
		in.Text = string(runes[in.Beg:in.End])
		if len(in.Note) > 8000 {
			return nil, http.StatusBadRequest, errString("note too long")
		}
		in.ID = newRemarkID()
		line := 1 + strings.Count(string(runes[:in.Beg]), "\n")
		entry := remarkEntry(in, rel, line)
		if a < 0 {
			if len(d.lines) > 0 {
				d.lines = append(d.lines, "")
			}
			d.lines = append(d.lines, "* "+remarkTitle(src), ":PROPERTIES:", ":org-remark-file: "+rel, ":END:", "")
			d.lines = append(d.lines, entry...)
		} else {
			tail := append([]string{}, d.lines[b:]...)
			d.lines = append(append(d.lines[:b], entry...), tail...)
		}
	case "note", "delete":
		if !reRemarkID.MatchString(in.ID) || a < 0 {
			return nil, http.StatusNotFound, errString("highlight not found")
		}
		i, j := d.h2Range(a, b, in.ID)
		if i < 0 {
			return nil, http.StatusNotFound, errString("highlight not found")
		}
		if op == "delete" {
			d.lines = append(d.lines[:i], d.lines[j:]...)
		} else {
			// keep the headline and drawer, replace the body
			k := i + 1
			for k < j && strings.TrimSpace(d.lines[k]) != ":END:" {
				k++
			}
			if k < j {
				k++
			}
			var body []string
			for _, l := range strings.Split(strings.TrimSpace(in.Note), "\n") {
				if strings.HasPrefix(l, "*") {
					l = " " + l
				}
				if strings.TrimSpace(in.Note) != "" {
					body = append(body, l)
				}
			}
			tail := append([]string{}, d.lines[j:]...)
			d.lines = append(append(d.lines[:k], body...), tail...)
		}
	default:
		return nil, http.StatusBadRequest, errString("unknown op")
	}
	if viaEmacs {
		tf, err := os.CreateTemp("", "acp-remark-*.org")
		if err != nil {
			return nil, http.StatusInternalServerError, err
		}
		tf.WriteString(d.text())
		tf.Close()
		m, err := phoneCall(ctx, "dl/phone-edit", notes, tick, tf.Name())
		os.Remove(tf.Name())
		if err != nil {
			return nil, http.StatusBadGateway, err
		}
		if c, _ := m["conflict"].(bool); c {
			return nil, http.StatusConflict, errString("notes changed in Emacs; try again")
		}
	} else if err := writeFileAtomic(notes, []byte(d.text())); err != nil {
		return nil, http.StatusInternalServerError, err
	}
	a, b = d.fileSection(rel)
	list := []remark{}
	if a >= 0 {
		list = d.highlights(a, b)
	}
	return map[string]interface{}{"remarks": list, "id": in.ID, "notesFile": notes}, 0, nil
}

func writeFileAtomic(path string, data []byte) error {
	tmp := path + ".acp-tmp"
	if err := os.WriteFile(tmp, data, 0600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
