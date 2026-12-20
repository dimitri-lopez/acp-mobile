package main

import "testing"

func TestJoinEmacsSessions(t *testing.T) {
	rows := []sessionInfo{
		{Pid: 1, SessionID: "a", BufferName: "Hermes Agent @ x"},
		{Pid: 2, SessionID: "gone"},
		{Pid: 3}, // starting: no session id yet
		{Pid: 4, SessionID: "omp-1"},
		{Pid: 5}, // probe could not read its replay: named by pid
	}
	bufs := []emacsSession{
		{Buffer: "*agent: Renamed*", SessionID: "a", Harness: "hermes"},
		{Buffer: "*agent: EMBERS*", SessionID: "omp-1", Harness: "omp-neu"},
		{Buffer: "no socket", SessionID: "z"},
		{Buffer: "*agent: Big*", SessionID: "big", Pid: 5, Harness: "omp"},
	}
	got := joinEmacsSessions(rows, bufs)
	if len(got) != 5 || got[1].SessionID != "gone" || got[4].SessionID != "big" || got[4].BufferName != "*agent: Big*" || got[0].BufferName != "*agent: Renamed*" || got[0].Harness != "hermes" ||
		got[2].Pid != 3 || got[3].Harness != "omp-neu" {
		t.Fatalf("%+v", got)
	}
	if got[4].SessionTitle != "Big" {
		t.Errorf("title %q", got[4].SessionTitle)
	}
	if got[0].State != "" {
		t.Errorf("state %q: not-busy in Emacs must not force idle", got[0].State)
	}
	busy := joinEmacsSessions([]sessionInfo{{Pid: 9, State: "idle"}, {Pid: 8, State: "permission"}},
		[]emacsSession{{Pid: 9, Busy: true}, {Pid: 8, Busy: true}})
	if busy[0].State != "working" || busy[1].State != "permission" {
		t.Errorf("busy states %+v", busy)
	}
	if rows[0].BufferName != "Hermes Agent @ x" {
		t.Errorf("input mutated")
	}
}
