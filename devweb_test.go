package main

import (
	"testing"
	"time"
)

func TestWebChange(t *testing.T) {
	t0 := time.Unix(100, 0)
	t1 := time.Unix(200, 0)
	base := map[string]time.Time{"a.css": t0, "b.js": t0}
	cases := []struct {
		cur  map[string]time.Time
		want string
	}{
		{map[string]time.Time{"a.css": t0, "b.js": t0}, ""},
		{map[string]time.Time{"a.css": t1, "b.js": t0}, "css"},
		{map[string]time.Time{"a.css": t0, "b.js": t1}, "reload"},
		{map[string]time.Time{"a.css": t1, "b.js": t1}, "reload"},
		{map[string]time.Time{"a.css": t0}, "reload"},
		{map[string]time.Time{"a.css": t0, "b.js": t0, "c.css": t0}, "css"},
	}
	for i, c := range cases {
		if got := webChange(base, c.cur); got != c.want {
			t.Errorf("case %d: got %q want %q", i, got, c.want)
		}
	}
}
