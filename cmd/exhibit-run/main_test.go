package main

import "testing"

func TestRunningLineQuotesTheTitle(t *testing.T) {
	got := runningLine("My app\nforged line \"x\"", "127.0.0.1:8787")
	want := `"My app\nforged line \"x\"" is running at http://127.0.0.1:8787/`
	if got != want {
		t.Fatalf("runningLine = %q, want %q", got, want)
	}
}
