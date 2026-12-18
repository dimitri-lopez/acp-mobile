package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"testing"
)

func TestSubmitValidationAndElisp(t *testing.T) {
	var got string
	var fileText string
	stubEmacs(t, func(expr string) (string, error) {
		got = expr
		if m := regexp.MustCompile(`insert-file-contents "([^"]+)"`).FindStringSubmatch(expr); m != nil {
			b, _ := os.ReadFile(m[1])
			fileText = string(b)
		}
		return "steered", nil
	})
	cases := []struct {
		body string
		code int
	}{
		{`{"bufferName":"","text":"hi"}`, 400},
		{`{"bufferName":"bad\"name","text":"hi"}`, 400},
		{`{"bufferName":"Hermes Agent @ x","text":"   "}`, 400},
		{`{"bufferName":"Hermes Agent @ x","text":"` + strings.Repeat("a", maxSubmitBytes+1) + `"}`, 413},
	}
	for i, c := range cases {
		rec := postJSON(handleSubmit, c.body)
		if rec.Code != c.code {
			t.Errorf("case %d: code %d want %d", i, rec.Code, c.code)
		}
	}
	rec := postJSON(handleSubmit, `{"bufferName":"Hermes Agent @ dimitril<2>","text":"(shell-command \"x\") \"quoted\"","mode":"queue"}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"steered"`) {
		t.Fatalf("ok case: %d %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(got, "shell-command") {
		t.Errorf("user text leaked into elisp: %s", got)
	}
	if fileText != `(shell-command "x") "quoted"` {
		t.Errorf("temp file text = %q", fileText)
	}
	if !strings.Contains(got, `(equal "queue" "queue")`) || !strings.Contains(got, `"Hermes Agent @ dimitril<2>"`) {
		t.Errorf("elisp lacks mode or buffer: %s", got)
	}
	// unknown mode falls back to steer
	postJSON(handleSubmit, `{"bufferName":"Hermes Agent @ x","text":"hi","mode":"zzz"}`)
	if !strings.Contains(got, `(equal "steer" "queue")`) {
		t.Errorf("default mode not steer: %s", got)
	}
	_ = httptest.NewRecorder
}

func TestSubmitNoBuffer(t *testing.T) {
	stubEmacs(t, func(expr string) (string, error) { return "no-buffer", nil })
	rec := postJSON(handleSubmit, `{"bufferName":"Hermes Agent @ gone","text":"hi"}`)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("code %d", rec.Code)
	}
}

func TestSubmitFindsRenamedBufferBySessionID(t *testing.T) {
	var got string
	stubEmacs(t, func(expr string) (string, error) { got = expr; return "submitted", nil })
	rec := postJSON(handleSubmit, `{"sessionId":"local-abc123","bufferName":"Hermes Agent @ x","text":"hi"}`)
	if rec.Code != 200 || !strings.Contains(got, `(equal (with-current-buffer b (ignore-errors (agent-shell-session-id))) "local-abc123")`) {
		t.Fatalf("%d %s", rec.Code, got)
	}
	if rec := postJSON(handleSubmit, `{"sessionId":"bad id\"","bufferName":"Hermes Agent @ x","text":"hi"}`); rec.Code != 400 {
		t.Fatalf("bad id accepted: %d", rec.Code)
	}
}
