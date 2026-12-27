package main

import (
	"strings"
	"testing"
	"unicode/utf8"
)

// logos search cut a hit's excerpt by bytes, so a dash or an accented letter
// at the cut came out as half a character and broke whatever read the output.
func TestTruncatedOutputNeverEndsInHalfACharacter(t *testing.T) {
	const s = "a decision — made, then unmade — café"
	for n := 1; n < len(s); n++ {
		if got := truncate(s, n); !utf8.ValidString(got) {
			t.Fatalf("truncate(%q, %d) = %q, which is not valid UTF-8", s, n, got)
		}
	}
}

func TestTruncatePutsTextOnOneLineAndLeavesShortTextWhole(t *testing.T) {
	if got := truncate("one\ntwo", 7); got != "one two" {
		t.Fatalf("got %q", got)
	}
}

func TestAOneLineSummaryNeverEndsInHalfACharacter(t *testing.T) {
	// Each dash is three bytes, so the cut lands inside one for some offset.
	for pad := range 3 {
		if got := oneLineOf(strings.Repeat("a", pad) + strings.Repeat("—", 200)); !utf8.ValidString(got) {
			t.Fatalf("pad %d: %q is not valid UTF-8", pad, got)
		}
	}
}
