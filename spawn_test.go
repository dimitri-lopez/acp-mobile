package main

import (
	"strings"
	"testing"
)

func TestSpawnElispHarness(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"hermes", "'hermes)"}, {"omp", "'omp)"}, {"omp-neu", "'omp-neu)"},
		{"", "'hermes)"}, {"rm -rf", "'hermes)"}, {"claude-code", "'hermes)"},
	} {
		e := spawnElisp("/tmp/x", c.in)
		if !strings.Contains(e, `"/tmp/x" `+c.want) {
			t.Errorf("harness %q: want ident %s in\n%s", c.in, c.want, e)
		}
	}
}
