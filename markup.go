package main

// --- Mark up: POST /api/markup ---
//
// The phone annotates the app's own UI (numbered pins on elements with notes,
// freehand ink) and posts a screenshot plus a structured report. The server
// saves it as YYYY-MM-DD-HHMMSS.org with the JPEG beside it under the markup
// root (config "markupDir", default ~/Dropbox/agent-markup; reportRoots()
// always includes it, so saved reports show in Reports), then, if a live
// session was picked, sends it to that session as one ACP session/prompt
// with a text block (the report as markdown) and an image block. The send
// goes straight to the session's acp-multiplex socket, so it does not depend
// on the page staying open.

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	maxMarkupImageBytes   = 3 << 20 // decoded JPEG/PNG
	maxMarkupRequestBytes = 5 << 20 // base64 image + JSON
	maxMarkupPins         = 50
	maxMarkupInk          = 100
	maxPinNoteRunes       = 2000
	maxOverallNoteRunes   = 8000
	maxSelectorRunes      = 600
	maxElemTextRunes      = 300
	maxStyleEntries       = 40
	maxStyleValueRunes    = 300
	maxVarsPerPin         = 40
	maxCoversPerStroke    = 12
)

type markupRect struct {
	X float64 `json:"x"`
	Y float64 `json:"y"`
	W float64 `json:"w"`
	H float64 `json:"h"`
}

func (r markupRect) String() string {
	return fmt.Sprintf("x=%d y=%d %d×%d", int(r.X+0.5), int(r.Y+0.5), int(r.W+0.5), int(r.H+0.5))
}

type markupPin struct {
	Note     string            `json:"note"`
	Selector string            `json:"selector"`
	Tag      string            `json:"tag"`
	Role     string            `json:"role"`
	Text     string            `json:"text"`
	Rect     markupRect        `json:"rect"`
	At       markupRect        `json:"at"` // the tap point (x, y)
	Styles   map[string]string `json:"styles"`
	Vars     []string          `json:"vars"`
}

type markupStroke struct {
	BBox   markupRect `json:"bbox"`
	Covers []string   `json:"covers"`
}

type markupRequest struct {
	Image    string         `json:"image"` // base64 or data: URL (JPEG or PNG)
	View     string         `json:"view"`
	ViewName string         `json:"viewName"`
	Theme    string         `json:"theme"`
	ViewW    int            `json:"viewportW"`
	ViewH    int            `json:"viewportH"`
	DPR      float64        `json:"dpr"`
	URL      string         `json:"url"`
	App      string         `json:"app"`
	Capture  string         `json:"capture"` // "native", "dom", "none"
	Note     string         `json:"note"`
	Pins     []markupPin    `json:"pins"`
	Ink      []markupStroke `json:"ink"`
	Pid      int            `json:"pid"` // 0 = save only
}

// markupDir is where reports are saved (config markupDir, else ~/Dropbox/agent-markup).
func markupDir() string {
	d := appConfig.MarkupDir
	if d == "" {
		d = "~/Dropbox/agent-markup"
	}
	return filepath.Clean(expandHome(d))
}

func runes(s string) int { return utf8.RuneCountInString(s) }

// clip trims s to n runes, collapsing it to one line when oneLine is set.
func clip(s string, n int, oneLine bool) string {
	if oneLine {
		s = strings.Join(strings.Fields(s), " ")
	} else {
		s = strings.TrimSpace(strings.ReplaceAll(s, "\r\n", "\n"))
	}
	r := []rune(s)
	if len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}

// validate rejects oversized input and normalises the rest (decorative
// fields are clipped, not rejected). It returns the decoded image.
func (m *markupRequest) validate() ([]byte, string, error) {
	if len(m.Pins) == 0 && len(m.Ink) == 0 && strings.TrimSpace(m.Note) == "" {
		return nil, "", fmt.Errorf("nothing marked: add a pin, ink or a note")
	}
	if len(m.Pins) > maxMarkupPins {
		return nil, "", fmt.Errorf("too many pins (%d > %d)", len(m.Pins), maxMarkupPins)
	}
	if len(m.Ink) > maxMarkupInk {
		return nil, "", fmt.Errorf("too many ink strokes (%d > %d)", len(m.Ink), maxMarkupInk)
	}
	if runes(m.Note) > maxOverallNoteRunes {
		return nil, "", fmt.Errorf("note too long (%d > %d characters)", runes(m.Note), maxOverallNoteRunes)
	}
	for i := range m.Pins {
		p := &m.Pins[i]
		if runes(p.Note) > maxPinNoteRunes {
			return nil, "", fmt.Errorf("pin %d: note too long (%d > %d characters)", i+1, runes(p.Note), maxPinNoteRunes)
		}
		if len(p.Styles) > maxStyleEntries {
			return nil, "", fmt.Errorf("pin %d: too many styles", i+1)
		}
		p.Note = clip(p.Note, maxPinNoteRunes, false)
		p.Selector = clip(p.Selector, maxSelectorRunes, true)
		p.Tag = clip(strings.ToLower(p.Tag), 40, true)
		p.Role = clip(p.Role, 40, true)
		p.Text = clip(p.Text, maxElemTextRunes, true)
		st := map[string]string{}
		for k, v := range p.Styles {
			k = clip(k, 60, true)
			if k == "" {
				continue
			}
			st[k] = clip(v, maxStyleValueRunes, true)
		}
		p.Styles = st
		if len(p.Vars) > maxVarsPerPin {
			p.Vars = p.Vars[:maxVarsPerPin]
		}
		for j := range p.Vars {
			p.Vars[j] = clip(p.Vars[j], 80, true)
		}
	}
	for i := range m.Ink {
		s := &m.Ink[i]
		if len(s.Covers) > maxCoversPerStroke {
			s.Covers = s.Covers[:maxCoversPerStroke]
		}
		for j := range s.Covers {
			s.Covers[j] = clip(s.Covers[j], maxSelectorRunes, true)
		}
	}
	m.Note = clip(m.Note, maxOverallNoteRunes, false)
	m.View = clip(m.View, 20, true)
	m.ViewName = clip(m.ViewName, 120, true)
	m.Theme = clip(m.Theme, 30, true)
	m.URL = clip(m.URL, 500, true)
	m.App = clip(m.App, 200, true)
	m.Capture = clip(m.Capture, 20, true)
	if m.Pid < 0 {
		return nil, "", fmt.Errorf("invalid pid")
	}

	img := strings.TrimSpace(m.Image)
	if img == "" {
		return nil, "", nil
	}
	if strings.HasPrefix(img, "data:") {
		i := strings.Index(img, ",")
		if i < 0 || !strings.Contains(img[:i], ";base64") {
			return nil, "", fmt.Errorf("image: bad data URL")
		}
		img = img[i+1:]
	}
	if base64.StdEncoding.DecodedLen(len(img)) > maxMarkupImageBytes+3 {
		return nil, "", fmt.Errorf("image too large (max %d MB)", maxMarkupImageBytes>>20)
	}
	data, err := base64.StdEncoding.DecodeString(img)
	if err != nil {
		return nil, "", fmt.Errorf("image: invalid base64")
	}
	if len(data) > maxMarkupImageBytes {
		return nil, "", fmt.Errorf("image too large (max %d MB)", maxMarkupImageBytes>>20)
	}
	switch {
	case bytes.HasPrefix(data, []byte{0xFF, 0xD8, 0xFF}):
		return data, "image/jpeg", nil
	case bytes.HasPrefix(data, []byte("\x89PNG\r\n\x1a\n")):
		return data, "image/png", nil
	}
	return nil, "", fmt.Errorf("image must be JPEG or PNG")
}

func (m *markupRequest) viewLabel() string {
	if m.ViewName != "" && m.View != "" && !strings.EqualFold(m.ViewName, m.View) {
		return m.ViewName + " (" + m.View + ")"
	}
	if m.ViewName != "" {
		return m.ViewName
	}
	if m.View != "" {
		return m.View
	}
	return "the app"
}

func plural(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return strconv.Itoa(n) + " " + many
}

// headline is the report's first line (and the org title).
func (m *markupRequest) headline() string {
	return fmt.Sprintf("%s on %s", plural(len(m.Pins), "pin", "pins"), m.viewLabel())
}

// Styles in a fixed, useful order; anything else follows alphabetically.
var styleOrder = []string{
	"font-family", "font-size", "font-weight", "line-height", "letter-spacing", "color",
	"background-color", "background-image", "border", "border-radius", "box-shadow", "opacity",
	"padding", "margin", "gap", "width", "height", "display", "position",
}

func orderedStyles(st map[string]string) [][2]string {
	var out [][2]string
	seen := map[string]bool{}
	for _, k := range styleOrder {
		if v, ok := st[k]; ok {
			out = append(out, [2]string{k, v})
			seen[k] = true
		}
	}
	var rest []string
	for k := range st {
		if !seen[k] {
			rest = append(rest, k)
		}
	}
	sort.Strings(rest)
	for _, k := range rest {
		out = append(out, [2]string{k, st[k]})
	}
	return out
}

// noteNeedsBody: the heading shows only the first line, clipped to 80
// characters, so the full note is repeated below it whenever the heading
// does not carry all of it.
func noteNeedsBody(note string) bool {
	return strings.Contains(note, "\n") || runes(note) > 80
}

func noteTitle(note string, i int) string {
	first := strings.TrimSpace(strings.SplitN(strings.TrimSpace(note), "\n", 2)[0])
	if first == "" {
		return fmt.Sprintf("Pin %d", i+1)
	}
	return fmt.Sprintf("Pin %d: %s", i+1, clip(first, 80, true))
}

func (m *markupRequest) contextLines() [][2]string {
	var kv [][2]string
	kv = append(kv, [2]string{"View", m.viewLabel()})
	if m.Theme != "" {
		kv = append(kv, [2]string{"Theme", m.Theme})
	}
	if m.ViewW > 0 {
		kv = append(kv, [2]string{"Viewport", fmt.Sprintf("%d×%d CSS px @%gx", m.ViewW, m.ViewH, m.DPR)})
	}
	if m.URL != "" {
		kv = append(kv, [2]string{"URL", m.URL})
	}
	if m.App != "" {
		kv = append(kv, [2]string{"App", m.App})
	}
	if m.Capture != "" {
		kv = append(kv, [2]string{"Screenshot", m.Capture})
	}
	return kv
}

// orgEscape keeps a value from being read as org markup: a leading '*' or
// '#' at line start would become a heading/keyword.
func orgLine(s string) string {
	s = strings.TrimRight(s, " \t")
	if strings.HasPrefix(s, "*") || strings.HasPrefix(s, "#+") || strings.HasPrefix(s, ":") {
		return " " + s
	}
	return s
}

func orgCell(s string) string { return strings.ReplaceAll(s, "|", "¦") }

func orgVerb(s string) string {
	if s == "" {
		return ""
	}
	if strings.ContainsAny(s, "=\n") {
		return s
	}
	return "=" + s + "="
}

// formatMarkupOrg renders the saved report. imageName is the JPEG beside it.
func formatMarkupOrg(m *markupRequest, imageName string, when time.Time, sentTo string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "#+TITLE: UI markup: %s\n", m.headline())
	fmt.Fprintf(&b, "#+DATE: [%s]\n", when.Format("2006-01-02 Mon 15:04"))
	b.WriteString("#+STARTUP: showall inlineimages\n\n")
	if imageName != "" {
		fmt.Fprintf(&b, "#+ATTR_ORG: :width 360\n[[file:%s]]\n\n", imageName)
	}
	if m.Note != "" {
		for _, l := range strings.Split(m.Note, "\n") {
			b.WriteString(orgLine(l) + "\n")
		}
		b.WriteString("\n")
	}
	for _, kv := range m.contextLines() {
		fmt.Fprintf(&b, "- %s :: %s\n", kv[0], kv[1])
	}
	if sentTo != "" {
		fmt.Fprintf(&b, "- Sent to :: %s\n", sentTo)
	} else {
		b.WriteString("- Sent to :: (saved only)\n")
	}
	b.WriteString("\n")

	for i, p := range m.Pins {
		fmt.Fprintf(&b, "* %s\n", noteTitle(p.Note, i))
		b.WriteString(":PROPERTIES:\n")
		fmt.Fprintf(&b, ":PIN: %d\n", i+1)
		if p.Selector != "" {
			fmt.Fprintf(&b, ":SELECTOR: %s\n", p.Selector)
		}
		if p.Tag != "" {
			fmt.Fprintf(&b, ":TAG: %s\n", p.Tag)
		}
		if p.Role != "" {
			fmt.Fprintf(&b, ":ROLE: %s\n", p.Role)
		}
		if p.Rect.W > 0 || p.Rect.H > 0 {
			fmt.Fprintf(&b, ":RECT: %s\n", p.Rect)
		}
		if len(p.Vars) > 0 {
			fmt.Fprintf(&b, ":TOKENS: %s\n", strings.Join(p.Vars, " "))
		}
		b.WriteString(":END:\n")
		if rest := strings.TrimSpace(p.Note); noteNeedsBody(rest) {
			for _, l := range strings.Split(rest, "\n") {
				b.WriteString(orgLine(l) + "\n")
			}
			b.WriteString("\n")
		}
		if p.Text != "" {
			fmt.Fprintf(&b, "Text: %s\n\n", orgVerb(p.Text))
		}
		if len(p.Styles) > 0 {
			b.WriteString("| property | value |\n|-|-|\n")
			for _, kv := range orderedStyles(p.Styles) {
				fmt.Fprintf(&b, "| %s | %s |\n", orgCell(kv[0]), orgCell(kv[1]))
			}
			b.WriteString("\n")
		}
	}
	if len(m.Ink) > 0 {
		b.WriteString("* Ink\n")
		for i, s := range m.Ink {
			fmt.Fprintf(&b, "- Stroke %d :: %s", i+1, s.BBox)
			if len(s.Covers) > 0 {
				fmt.Fprintf(&b, "; covers %s", strings.Join(s.Covers, ", "))
			}
			b.WriteString("\n")
		}
	}
	return b.String()
}

// formatMarkupMarkdown is the text block sent to the agent.
func formatMarkupMarkdown(m *markupRequest, orgPath, imagePath string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "UI markup from the phone: %s\n\n", m.headline())
	b.WriteString("I marked up the acp-mobile web UI (web/index.html, web/app.js, web/app.css; style through the theme tokens). ")
	if imagePath != "" {
		b.WriteString("The attached screenshot shows the numbered pins and my ink strokes. ")
	}
	b.WriteString("Each pin names the element I tapped with its selector and computed styles.\n\n")
	if m.Note != "" {
		fmt.Fprintf(&b, "Overall note: %s\n\n", m.Note)
	}
	var ctx []string
	for _, kv := range m.contextLines() {
		ctx = append(ctx, kv[0]+": "+kv[1])
	}
	b.WriteString("Context: " + strings.Join(ctx, " · ") + "\n")
	if orgPath != "" {
		fmt.Fprintf(&b, "Saved: %s", shortHome(orgPath))
		if imagePath != "" {
			fmt.Fprintf(&b, " (screenshot %s)", shortHome(imagePath))
		}
		b.WriteString("\n")
	}
	for i, p := range m.Pins {
		fmt.Fprintf(&b, "\n## %s\n", noteTitle(p.Note, i))
		if rest := strings.TrimSpace(p.Note); noteNeedsBody(rest) {
			b.WriteString(rest + "\n")
		}
		el := p.Tag
		if p.Role != "" && p.Role != p.Tag {
			el += ", role " + p.Role
		}
		fmt.Fprintf(&b, "- element: `%s` (%s)\n", p.Selector, el)
		if p.Text != "" {
			fmt.Fprintf(&b, "- text: %q\n", p.Text)
		}
		if p.Rect.W > 0 || p.Rect.H > 0 {
			fmt.Fprintf(&b, "- box: %s\n", p.Rect)
		}
		if len(p.Styles) > 0 {
			var st []string
			for _, kv := range orderedStyles(p.Styles) {
				st = append(st, kv[0]+": "+kv[1])
			}
			fmt.Fprintf(&b, "- styles: %s\n", strings.Join(st, "; "))
		}
		if len(p.Vars) > 0 {
			fmt.Fprintf(&b, "- theme tokens used by its rules: %s\n", strings.Join(p.Vars, ", "))
		}
	}
	if len(m.Ink) > 0 {
		b.WriteString("\n## Ink\n")
		for i, s := range m.Ink {
			fmt.Fprintf(&b, "- stroke %d: %s", i+1, s.BBox)
			if len(s.Covers) > 0 {
				fmt.Fprintf(&b, ", over %s", strings.Join(s.Covers, ", "))
			}
			b.WriteString("\n")
		}
	}
	return b.String()
}

func shortHome(p string) string {
	if home, err := os.UserHomeDir(); err == nil && home != "" && strings.HasPrefix(p, home+"/") {
		return "~" + p[len(home):]
	}
	return p
}

// markupPaths picks a fresh base name in dir: YYYY-MM-DD-HHMMSS[-N].
func markupPaths(dir string, when time.Time, ext string) (orgPath, imgPath string, err error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", "", err
	}
	base := when.Format("2006-01-02-150405")
	for i := 0; i < 100; i++ {
		name := base
		if i > 0 {
			name = fmt.Sprintf("%s-%d", base, i+1)
		}
		o := filepath.Join(dir, name+".org")
		f, err := os.OpenFile(o, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
		if err != nil {
			if os.IsExist(err) {
				continue
			}
			return "", "", err
		}
		f.Close()
		return o, filepath.Join(dir, name+ext), nil
	}
	return "", "", fmt.Errorf("no free file name in %s", dir)
}

// sendMarkupViaEmacs sends the markup prompt through the session's
// agent-shell buffer, like /api/submit (row 10: Emacs-forward). The
// screenshot goes as an @-mention, which agent-shell turns into an image
// block for agents that take images (a resource link otherwise). It queues
// behind a running turn rather than steering it. errNoPhoneAPI means there
// is no buffer for this pid (or Emacs is not answering): the caller falls
// back to the socket.
var sendMarkupViaEmacs = func(pid int, text, imgPath string) (string, error) {
	var info *sessionInfo
	for _, s := range cachedProbe() {
		if s.Pid == pid {
			s := s
			info = &s
		}
	}
	if bufs, ok := cachedEmacsSessions(); ok && info != nil {
		joined := joinEmacsSessions([]sessionInfo{*info}, bufs)
		if len(joined) == 1 {
			info = &joined[0]
		}
	}
	if info == nil || info.BufferName == "" || (info.SessionID != "" && !validAcpSessionID.MatchString(info.SessionID)) {
		log.Printf("markup: no agent-shell buffer known for pid %d; using the socket", pid)
		return "", errNoPhoneAPI
	}
	if imgPath != "" {
		text += "\n\nScreenshot: " + agentShellMention(imgPath) + "\n"
	}
	dir, err := os.MkdirTemp("", "acp-mobile-markup-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(dir)
	f := filepath.Join(dir, "prompt.txt")
	if err := os.WriteFile(f, []byte(text), 0o600); err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	out, err := runEmacs(ctx, submitElisp(info.SessionID, info.BufferName, f, "queue"))
	res := strings.TrimSpace(string(out))
	if err == nil {
		switch res {
		case "submitted", "queued", "steered":
			log.Printf("markup: %s through agent-shell buffer %q", res, info.BufferName)
			return sessionLabel(*info), nil
		}
	}
	log.Printf("markup: agent-shell path unavailable for pid %d (%v %q); using the socket", pid, err, res)
	return "", errNoPhoneAPI
}

// agentShellMention formats a path as an agent-shell @ mention (quoted when
// it holds whitespace, as agent-shell--file-mention does).
func agentShellMention(p string) string {
	if strings.ContainsAny(p, " \t\n") {
		return `@"` + p + `"`
	}
	return "@" + p
}

// sendMarkupPrompt sends prompt blocks to the live session behind pid as an
// ACP session/prompt over its acp-multiplex socket. It returns once the agent
// has visibly started (a session/update after the send) or a short grace
// period passes without an error; acp-multiplex keeps running the turn after
// we disconnect.
var sendMarkupPrompt = func(pid int, blocks []map[string]interface{}) (string, error) {
	sock := findSocket(strconv.Itoa(pid))
	if sock == "" {
		return "", fmt.Errorf("session %d is not live", pid)
	}
	info := probeSocket(sock, pid)
	if info.SessionID == "" {
		return "", fmt.Errorf("session %d has no session id yet", pid)
	}
	name := sessionLabel(info)
	conn, err := net.DialTimeout("unix", sock, time.Second)
	if err != nil {
		return name, err
	}
	defer conn.Close()

	// Drain the replay burst (acp-multiplex writes to frontends synchronously).
	rd := bufio.NewReaderSize(conn, 256*1024)
	for {
		conn.SetReadDeadline(time.Now().Add(250 * time.Millisecond))
		if _, err := rd.ReadBytes('\n'); err != nil {
			break
		}
	}
	id := fmt.Sprintf("markup-%d", time.Now().UnixNano())
	msg, _ := json.Marshal(map[string]interface{}{
		"jsonrpc": "2.0", "id": id, "method": "session/prompt",
		"params": map[string]interface{}{"sessionId": info.SessionID, "prompt": blocks},
	})
	conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
	if _, err := conn.Write(append(msg, '\n')); err != nil {
		return name, err
	}
	// Wait briefly for an immediate refusal only: a busy agent (e.g. one
	// mid-turn) sends no update for a long time, and the phone was stuck.
	deadline := time.Now().Add(800 * time.Millisecond)
	for time.Now().Before(deadline) {
		conn.SetReadDeadline(deadline)
		line, err := rd.ReadBytes('\n')
		if err != nil {
			break
		}
		var env struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Error  *struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.Unmarshal(line, &env) != nil {
			continue
		}
		if string(env.ID) == strconv.Quote(id) && env.Error != nil {
			return name, fmt.Errorf("agent refused the prompt: %s", env.Error.Message)
		}
		if env.Method == "session/update" {
			return name, nil
		}
	}
	return name, nil
}

func sessionLabel(s sessionInfo) string {
	switch {
	case s.SessionTitle != "":
		return s.SessionTitle
	case s.BufferName != "":
		return s.BufferName
	}
	return fmt.Sprintf("session %d", s.Pid)
}

func handleMarkup(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var m markupRequest
	if err := json.NewDecoder(r.Body).Decode(&m); err != nil {
		if strings.Contains(err.Error(), "request body too large") {
			writeJSONError(w, http.StatusRequestEntityTooLarge, "markup too large")
			return
		}
		writeJSONError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	img, mime, err := m.validate()
	if err != nil {
		code := http.StatusBadRequest
		if strings.Contains(err.Error(), "too large") {
			code = http.StatusRequestEntityTooLarge
		}
		writeJSONError(w, code, err.Error())
		return
	}
	now := time.Now()
	ext := ".jpg"
	if mime == "image/png" {
		ext = ".png"
	}
	orgPath, imgPath, err := markupPaths(markupDir(), now, ext)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	imgName := ""
	if img != nil {
		if err := os.WriteFile(imgPath, img, 0o644); err != nil {
			os.Remove(orgPath)
			writeJSONError(w, http.StatusInternalServerError, err.Error())
			return
		}
		imgName = filepath.Base(imgPath)
	} else {
		imgPath = ""
	}

	var sentTo, sendErr string
	if m.Pid > 0 {
		blocks := []map[string]interface{}{{"type": "text", "text": formatMarkupMarkdown(&m, orgPath, imgPath)}}
		if img != nil {
			blocks = append(blocks, map[string]interface{}{"type": "image", "mimeType": mime, "data": base64.StdEncoding.EncodeToString(img)})
		}
		name, err := sendMarkupViaEmacs(m.Pid, formatMarkupMarkdown(&m, orgPath, imgPath), imgPath)
		if errors.Is(err, errNoPhoneAPI) {
			// No agent-shell buffer for this session: straight to its socket.
			name, err = sendMarkupPrompt(m.Pid, blocks)
		}
		if err != nil {
			sendErr = err.Error()
			log.Printf("markup: send to %d: %v", m.Pid, err)
		} else {
			sentTo = name
		}
	}
	if err := os.WriteFile(orgPath, []byte(formatMarkupOrg(&m, imgName, now, sentTo)), 0o644); err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	resp := map[string]interface{}{"ok": true, "path": orgPath, "image": imgPath, "title": "UI markup: " + m.headline()}
	if sentTo != "" {
		resp["sent"] = sentTo
	}
	if sendErr != "" {
		resp["sendError"] = sendErr
	}
	writeJSON(w, resp)
}
