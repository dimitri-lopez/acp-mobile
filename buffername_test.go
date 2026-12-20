package main

import "testing"

func TestValidBufferName(t *testing.T) {
	for _, n := range []string{
		"*agent: Upgrading Claude to $100 plan locally*",
		"Claude Code Agent @ myproject<2>",
		"*agent: Résumé (v2) <3>*",
	} {
		if !validBufferName.MatchString(n) {
			t.Errorf("rejected %q", n)
		}
	}
	for _, n := range []string{"", "a\nb", "a\x00b", `a"b`, `a\b`} {
		if validBufferName.MatchString(n) {
			t.Errorf("accepted %q", n)
		}
	}
}
