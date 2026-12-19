package main

import (
	"os"
	"testing"
)

func TestParseOmpUsageOpenCodeGo(t *testing.T) {
	data, err := os.ReadFile("testdata/omp-usage-opencode.json")
	if err != nil {
		t.Fatal(err)
	}
	limits, at, err := parseOmpUsageFor(data, "opencode-go")
	if err != nil {
		t.Fatal(err)
	}
	if at != 1797656934785 {
		t.Errorf("fetchedAt = %d", at)
	}
	if len(limits) != 3 {
		t.Fatalf("limits = %+v", limits)
	}
	if limits[0].Window != "5h" || limits[0].Label != "5-hour" || limits[0].Pct != 0 {
		t.Errorf("5h = %+v", limits[0])
	}
	if limits[1].Window != "7d" || limits[1].Pct != 4 || limits[1].ResetsAt == 0 {
		t.Errorf("7d = %+v", limits[1])
	}
	if limits[2].Window != "monthly" || limits[2].Label != "monthly" || limits[2].Pct != 5 {
		t.Errorf("monthly = %+v", limits[2])
	}
	// Asking for anthropic in the same output finds nothing.
	if _, _, err := parseOmpUsage(data); err == nil {
		t.Error("want error when the anthropic report is absent")
	}
}
