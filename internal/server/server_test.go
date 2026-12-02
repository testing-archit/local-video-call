package server

import (
	"strings"
	"testing"
)

func TestCleanRoom(t *testing.T) {
	cases := map[string]string{
		"":                "lobby",
		"  Team Standup ": "team-standup",
		"a/../b?x=1":      "abx1",
		"café_42":         "café_42",
		"<script>":        "script",
	}
	for in, want := range cases {
		if got := CleanRoom(in); got != want {
			t.Errorf("CleanRoom(%q) = %q, want %q", in, got, want)
		}
	}
	if got := CleanRoom(strings.Repeat("a", 100)); len(got) > 64 {
		t.Errorf("room not truncated: %d bytes", len(got))
	}
}

func TestCleanName(t *testing.T) {
	cases := map[string]string{
		"":           "Guest",
		"   ":        "Guest",
		" Ada ":      "Ada",
		"a\x00b\nc":  "abc",
		"Ünïcödé 名前": "Ünïcödé 名前",
	}
	for in, want := range cases {
		if got := CleanName(in); got != want {
			t.Errorf("CleanName(%q) = %q, want %q", in, got, want)
		}
	}
	if got := []rune(CleanName(strings.Repeat("x", 100))); len(got) != 32 {
		t.Errorf("name not truncated: %d runes", len(got))
	}
}
