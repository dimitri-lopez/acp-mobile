package main

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestRemarkAddNoteDelete(t *testing.T) {
	dir := t.TempDir()
	if k := os.Getenv("REMARK_KEEP"); k != "" {
		dir = k
	}
	src := filepath.Join(dir, "paper.org")
	body := "#+title: A paper\n\n* Intro\nThe effective reproduction number Rₜ measures spread.\n"
	os.WriteFile(src, []byte(body), 0600)
	runes := []rune(body)
	want := "reproduction number Rₜ"
	beg := strings.Index(string(runes), want)
	beg = len([]rune(body[:beg]))
	end := beg + len([]rune(want))

	res, code, err := applyRemark(src, "add", remark{Beg: beg, End: end, Note: "key quantity"})
	if err != nil {
		t.Fatalf("add: %d %v", code, err)
	}
	list := res["remarks"].([]remark)
	if len(list) != 1 || list[0].Text != want || list[0].Beg != beg || list[0].End != end || list[0].Note != "key quantity" {
		t.Fatalf("got %+v", list)
	}
	notes, _ := os.ReadFile(filepath.Join(dir, "marginalia.org"))
	n := string(notes)
	for _, s := range []string{"* A paper", ":org-remark-file: paper.org", ":org-remark-beg: " + strconv.Itoa(beg+1), ":org-remark-end: " + strconv.Itoa(end+1), ":org-remark-link: [[file:paper.org::4]]", "key quantity"} {
		if !strings.Contains(n, s) {
			t.Errorf("notes file lacks %q:\n%s", s, n)
		}
	}
	id := list[0].ID
	// second highlight goes under the same H1
	if _, _, err := applyRemark(src, "add", remark{Beg: 0, End: 5}); err != nil {
		t.Fatal(err)
	}
	if c := strings.Count(readS(dir), "\n* "); c != 0 || strings.Count(readS(dir), "* A paper") != 1 {
		t.Errorf("expected one H1:\n%s", readS(dir))
	}
	if _, _, err := applyRemark(src, "note", remark{ID: id, Note: "changed note"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(readS(dir), "changed note") || strings.Contains(readS(dir), "key quantity\n") {
		t.Errorf("note not replaced:\n%s", readS(dir))
	}
	if os.Getenv("REMARK_KEEP") != "" {
		return
	}
	res, _, err = applyRemark(src, "delete", remark{ID: id})
	if err != nil || len(res["remarks"].([]remark)) != 1 {
		t.Fatalf("delete: %v %+v", err, res)
	}
	if _, code, err := applyRemark(src, "add", remark{Beg: 10, End: 5}); err == nil || code != 400 {
		t.Errorf("bad range accepted")
	}
}

func readS(dir string) string {
	b, _ := os.ReadFile(filepath.Join(dir, "marginalia.org"))
	return string(b)
}
