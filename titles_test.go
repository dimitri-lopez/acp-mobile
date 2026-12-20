package main

import (
	"context"
	"strings"
	"testing"
)

func TestRenameValidation(t *testing.T) {
	var gotID, gotTitle string
	old := renameHermesSession
	renameHermesSession = func(_ context.Context, id, title string) ([]byte, error) {
		gotID, gotTitle = id, title
		return nil, nil
	}
	defer func() { renameHermesSession = old }()
	oldEmacs := runEmacs // no phone-window layer: exercise the fallback, never the live daemon
	runEmacs = func(context.Context, string) ([]byte, error) { return []byte("no-phone-api"), nil }
	defer func() { runEmacs = oldEmacs }()
	for _, c := range []struct {
		body string
		code int
	}{
		{`{"sessionId":"bad","title":"x"}`, 400},
		{`{"sessionId":"20261217_192738_4c8dd696","title":"   "}`, 400},
		{`{"sessionId":"20261217_192738_4c8dd696","title":"--evil"}`, 400},
		{`{"sessionId":"20261217_192738_4c8dd696","title":"` + strings.Repeat("a", 121) + `"}`, 400},
	} {
		if rec := postJSON(handleRename, c.body); rec.Code != c.code {
			t.Errorf("%s: %d", c.body, rec.Code)
		}
	}
	rec := postJSON(handleRename, `{"sessionId":"20261217_192738_4c8dd696","title":"  Phone  UI\nwork "}`)
	if rec.Code != 200 || gotID != "20261217_192738_4c8dd696" || gotTitle != "Phone UI work" {
		t.Fatalf("%d %q %q", rec.Code, gotID, gotTitle)
	}
}
