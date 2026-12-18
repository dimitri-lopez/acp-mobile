package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"flag"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var updateGolden = flag.Bool("update", false, "rewrite testdata golden files")

var tinyJPEG = append([]byte{0xFF, 0xD8, 0xFF, 0xE0}, bytes.Repeat([]byte{0}, 60)...)

func sampleMarkup() markupRequest {
	return markupRequest{
		View: "dash", ViewName: "Home", Theme: "hermes", ViewW: 412, ViewH: 915, DPR: 2.625,
		URL: "/", App: "Agent β (AgentAndroid/1)", Capture: "native",
		Note: "Header feels heavy.\n* not a heading",
		Pins: []markupPin{
			{
				Note: "Gear icon is too big", Selector: "#dash-settings", Tag: "button", Role: "button",
				Text: "", Rect: markupRect{X: 8, Y: 10, W: 40, H: 40},
				Styles: map[string]string{"width": "40px", "height": "40px", "color": "rgb(255, 255, 255)", "border-radius": "var | 10px"},
				Vars:   []string{"--ts", "--radius-btn"},
			},
			{
				Note: "Title weight\nmake it 600, not 700", Selector: "#dash > header.bar > div.bar-title > h1", Tag: "h1",
				Text: "Home", Rect: markupRect{X: 60, Y: 12, W: 80.4, H: 22},
				Styles: map[string]string{"font-weight": "700", "font-size": "19px", "font-family": "Figtree, sans-serif", "zz-custom": "1"},
			},
		},
		Ink: []markupStroke{{BBox: markupRect{X: 10, Y: 300, W: 200, H: 30}, Covers: []string{"#uc", "#hh-q"}}},
	}
}

func TestFormatMarkupOrgGolden(t *testing.T) {
	m := sampleMarkup()
	if _, _, err := m.validate(); err != nil {
		t.Fatal(err)
	}
	when := time.Date(2026, 12, 18, 10, 22, 33, 0, time.UTC)
	got := formatMarkupOrg(&m, "2026-12-18-102233.jpg", when, "throwaway session")
	golden := filepath.Join("testdata", "markup.org.golden")
	if *updateGolden {
		os.WriteFile(golden, []byte(got), 0o644)
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatalf("read golden (run go test -run Golden -update): %v", err)
	}
	if got != string(want) {
		t.Errorf("org mismatch\n--- got\n%s\n--- want\n%s", got, want)
	}
}

func TestFormatMarkupMarkdown(t *testing.T) {
	m := sampleMarkup()
	m.validate()
	md := formatMarkupMarkdown(&m, "/tmp/x/a.org", "/tmp/x/a.jpg")
	if !strings.HasPrefix(md, "UI markup from the phone: 2 pins on Home (dash)\n") {
		t.Errorf("headline: %q", strings.SplitN(md, "\n", 2)[0])
	}
	for _, want := range []string{"## Pin 1: Gear icon is too big", "`#dash-settings`", "## Pin 2: Title weight", "font-weight: 700", "--radius-btn", "## Ink", "over #uc, #hh-q", "attached screenshot"} {
		if !strings.Contains(md, want) {
			t.Errorf("markdown lacks %q", want)
		}
	}
}

func TestMarkupValidate(t *testing.T) {
	b64 := base64.StdEncoding.EncodeToString(tinyJPEG)
	cases := []struct {
		name    string
		mod     func(m *markupRequest)
		wantErr string
	}{
		{"ok", func(m *markupRequest) { m.Image = b64 }, ""},
		{"data url", func(m *markupRequest) { m.Image = "data:image/jpeg;base64," + b64 }, ""},
		{"no image ok", func(m *markupRequest) {}, ""},
		{"empty", func(m *markupRequest) { m.Pins = nil; m.Ink = nil; m.Note = " " }, "nothing marked"},
		{"too many pins", func(m *markupRequest) { m.Pins = make([]markupPin, maxMarkupPins+1) }, "too many pins"},
		{"pin note too long", func(m *markupRequest) { m.Pins[0].Note = strings.Repeat("é", maxPinNoteRunes+1) }, "pin 1: note too long"},
		{"overall note too long", func(m *markupRequest) { m.Note = strings.Repeat("x", maxOverallNoteRunes+1) }, "note too long"},
		{"bad base64", func(m *markupRequest) { m.Image = "!!!" }, "invalid base64"},
		{"not jpeg", func(m *markupRequest) { m.Image = base64.StdEncoding.EncodeToString([]byte("GIF89a....")) }, "JPEG or PNG"},
		{"too big", func(m *markupRequest) {
			m.Image = base64.StdEncoding.EncodeToString(append(append([]byte{}, tinyJPEG...), make([]byte, maxMarkupImageBytes)...))
		}, "too large"},
		{"too many styles", func(m *markupRequest) {
			m.Pins[0].Styles = map[string]string{}
			for i := 0; i <= maxStyleEntries; i++ {
				m.Pins[0].Styles[strings.Repeat("a", i+1)] = "1"
			}
		}, "too many styles"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			m := sampleMarkup()
			c.mod(&m)
			_, _, err := m.validate()
			if c.wantErr == "" && err != nil {
				t.Fatalf("unexpected error %v", err)
			}
			if c.wantErr != "" && (err == nil || !strings.Contains(err.Error(), c.wantErr)) {
				t.Fatalf("got %v, want %q", err, c.wantErr)
			}
		})
	}
	// Decorative fields are clipped, not rejected.
	m := sampleMarkup()
	m.Pins[0].Text = strings.Repeat("word ", 200)
	m.Pins[0].Selector = "a\nb"
	if _, _, err := m.validate(); err != nil {
		t.Fatal(err)
	}
	if runes(m.Pins[0].Text) != maxElemTextRunes || m.Pins[0].Selector != "a b" {
		t.Errorf("clip: %d runes, selector %q", runes(m.Pins[0].Text), m.Pins[0].Selector)
	}
}

func TestMarkupPathsUnique(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "new", "dir")
	when := time.Date(2026, 1, 2, 3, 4, 5, 0, time.Local)
	o1, i1, err := markupPaths(dir, when, ".jpg")
	if err != nil {
		t.Fatal(err)
	}
	o2, i2, _ := markupPaths(dir, when, ".jpg")
	if filepath.Base(o1) != "2026-01-02-030405.org" || filepath.Base(i1) != "2026-01-02-030405.jpg" {
		t.Errorf("first: %s %s", o1, i1)
	}
	if filepath.Base(o2) != "2026-01-02-030405-2.org" || filepath.Base(i2) != "2026-01-02-030405-2.jpg" {
		t.Errorf("second: %s %s", o2, i2)
	}
}

func TestMarkupDirIsReportRoot(t *testing.T) {
	old := appConfig
	defer func() { appConfig = old }()
	dir := t.TempDir()
	appConfig = config{MarkupDir: dir, ReportRoots: []reportRoot{{Path: dir}, {Path: "/srv/x"}}}
	n := 0
	for _, r := range reportRoots() {
		if r.Path == dir {
			n++
		}
	}
	if n != 1 {
		t.Errorf("markup dir listed %d times in %v", n, reportRoots())
	}
	appConfig = config{MarkupDir: "~/mk"}
	home, _ := os.UserHomeDir()
	if markupDir() != filepath.Join(home, "mk") {
		t.Errorf("markupDir ~ expansion: %s", markupDir())
	}
}

func postMarkup(t *testing.T, body []byte) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/markup", bytes.NewReader(body))
	rec := httptest.NewRecorder()
	r := req
	r.Body = http.MaxBytesReader(rec, r.Body, maxMarkupRequestBytes)
	handleMarkup(rec, r)
	return rec
}

func TestHandleMarkupSaveAndSend(t *testing.T) {
	old, oldSend := appConfig, sendMarkupPrompt
	defer func() { appConfig, sendMarkupPrompt = old, oldSend }()
	dir := t.TempDir()
	appConfig = config{MarkupDir: dir}
	var gotBlocks []map[string]interface{}
	var gotPid int
	sendMarkupPrompt = func(pid int, blocks []map[string]interface{}) (string, error) {
		gotPid, gotBlocks = pid, blocks
		return "Test session", nil
	}

	m := sampleMarkup()
	m.Image = base64.StdEncoding.EncodeToString(tinyJPEG)
	m.Pid = 4242
	body, _ := json.Marshal(m)
	rec := postMarkup(t, body)
	if rec.Code != 200 {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	var resp struct {
		Path, Image, Sent string
	}
	json.Unmarshal(rec.Body.Bytes(), &resp)
	if filepath.Dir(resp.Path) != dir || resp.Sent != "Test session" {
		t.Fatalf("resp %+v", resp)
	}
	img, _ := os.ReadFile(resp.Image)
	if !bytes.Equal(img, tinyJPEG) {
		t.Errorf("image not saved verbatim")
	}
	org, _ := os.ReadFile(resp.Path)
	if !strings.Contains(string(org), "[[file:"+filepath.Base(resp.Image)+"]]") || !strings.Contains(string(org), "- Sent to :: Test session") {
		t.Errorf("org:\n%s", org)
	}
	if gotPid != 4242 || len(gotBlocks) != 2 || gotBlocks[0]["type"] != "text" || gotBlocks[1]["type"] != "image" || gotBlocks[1]["mimeType"] != "image/jpeg" {
		t.Fatalf("blocks: pid %d %v", gotPid, gotBlocks)
	}
	if !strings.HasPrefix(gotBlocks[0]["text"].(string), "UI markup from the phone: 2 pins on Home") {
		t.Errorf("text block: %.80s", gotBlocks[0]["text"])
	}

	// Save only: no send.
	gotPid = 0
	m.Pid = 0
	body, _ = json.Marshal(m)
	rec = postMarkup(t, body)
	if rec.Code != 200 || gotPid != 0 || !strings.Contains(rec.Body.String(), `"path"`) {
		t.Fatalf("save only: %d %s (pid %d)", rec.Code, rec.Body, gotPid)
	}
	if ents, _ := os.ReadDir(dir); len(ents) != 4 {
		t.Errorf("want 2 org + 2 jpg, got %d", len(ents))
	}
}

func TestHandleMarkupRejects(t *testing.T) {
	old := appConfig
	defer func() { appConfig = old }()
	dir := t.TempDir()
	appConfig = config{MarkupDir: dir}

	if rec := postMarkup(t, []byte("{")); rec.Code != 400 {
		t.Errorf("bad json: %d", rec.Code)
	}
	m := sampleMarkup()
	m.Pins = make([]markupPin, 51)
	body, _ := json.Marshal(m)
	if rec := postMarkup(t, body); rec.Code != 400 {
		t.Errorf("51 pins: %d", rec.Code)
	}
	m = sampleMarkup()
	m.Image = strings.Repeat("A", maxMarkupRequestBytes)
	body, _ = json.Marshal(m)
	if rec := postMarkup(t, body); rec.Code != 413 {
		t.Errorf("huge body: %d %s", rec.Code, rec.Body)
	}
	m = sampleMarkup()
	m.Image = base64.StdEncoding.EncodeToString(append(append([]byte{}, tinyJPEG...), make([]byte, maxMarkupImageBytes)...))
	body, _ = json.Marshal(m)
	if rec := postMarkup(t, body); rec.Code != 413 {
		t.Errorf("3 MB+ image: %d %s", rec.Code, rec.Body)
	}
	if ents, _ := os.ReadDir(dir); len(ents) != 0 {
		t.Errorf("rejected requests left %d files", len(ents))
	}
	req := httptest.NewRequest(http.MethodGet, "/api/markup", nil)
	rec := httptest.NewRecorder()
	handleMarkup(rec, req)
	if rec.Code != 405 {
		t.Errorf("GET: %d", rec.Code)
	}
}

func TestHandleMarkupSendFailureStillSaves(t *testing.T) {
	old, oldSend := appConfig, sendMarkupPrompt
	defer func() { appConfig, sendMarkupPrompt = old, oldSend }()
	appConfig = config{MarkupDir: t.TempDir()}
	sendMarkupPrompt = func(int, []map[string]interface{}) (string, error) { return "", os.ErrNotExist }
	m := sampleMarkup()
	m.Pid = 7
	body, _ := json.Marshal(m)
	rec := postMarkup(t, body)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "sendError") {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
}
