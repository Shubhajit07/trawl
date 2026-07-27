package fuzzy

import (
	"sort"
	"strings"
	"testing"
)

func TestScoreMatchesAndMisses(t *testing.T) {
	cases := []struct {
		name        string
		pattern     string
		target      string
		wantMatched bool
	}{
		{"exact name", "heat.mkv", "heat.mkv", true},
		{"substring", "heat", "the-heat-is-on.mkv", true},
		{"different case", "HEAT", "heat.mkv", true},
		{"subsequence", "hmk", "heat.mkv", true},
		{"empty pattern matches anything", "", "heat.mkv", true},
		{"missing character", "heatx", "heat.mkv", false},
		{"wrong order", "taeh", "heat.mkv", false},
		{"pattern longer than target", "heat.mkv.extra", "heat.mkv", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, matched := Score(tc.pattern, tc.target)
			if matched != tc.wantMatched {
				t.Errorf("Score(%q, %q) matched = %v, want %v",
					tc.pattern, tc.target, matched, tc.wantMatched)
			}
		})
	}
}

// The real contract of a scorer is the order it produces, so each case asserts
// that one target outranks another for the same pattern.
func TestScoreOrdering(t *testing.T) {
	cases := []struct {
		name    string
		pattern string
		better  string
		worse   string
	}{
		{
			name:    "intact match beats scattered characters",
			pattern: "heat",
			better:  "xxxxxxxxxxheat.mkv",
			worse:   "h-e-a-t.mkv",
		},
		{
			name:    "match at the start beats match in the middle",
			pattern: "heat",
			better:  "heat-2019.mkv",
			worse:   "the-heat-2019.mkv",
		},
		{
			name:    "match on a word boundary beats mid-word",
			pattern: "fuzz",
			better:  "hot-fuzz.mkv",
			worse:   "prefuzzed.mkv",
		},
		{
			name:    "shorter name wins a near-tie",
			pattern: "heat",
			better:  "heat.mkv",
			worse:   "heat - extended edition (2019) remux 2160p.mkv",
		},
		{
			name:    "matching capitalisation is preferred",
			pattern: "Heat",
			better:  "Heat.mkv",
			worse:   "heat.mkv",
		},
		{
			name:    "camelCase hump counts as a word start",
			pattern: "fuzz",
			better:  "hotFuzz.mkv",
			worse:   "prefuzzed.mkv",
		},
		{
			name:    "consecutive subsequence beats fully scattered",
			pattern: "hea",
			better:  "xxhea-nope.mkv",
			worse:   "h-e-a-nope.mkv",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			betterScore, ok := Score(tc.pattern, tc.better)
			if !ok {
				t.Fatalf("%q should match %q", tc.pattern, tc.better)
			}
			worseScore, ok := Score(tc.pattern, tc.worse)
			if !ok {
				t.Fatalf("%q should match %q", tc.pattern, tc.worse)
			}
			if betterScore <= worseScore {
				t.Errorf("want %q (%d) to outrank %q (%d)",
					tc.better, betterScore, tc.worse, worseScore)
			}
		})
	}
}

// A realistic ranking, end to end: the obvious answer should come first.
func TestScoreRanksRealisticCandidates(t *testing.T) {
	candidates := []string{
		"the-heat-is-on-1987.mkv",
		"heat.mkv",
		"heated-debate-notes.txt",
		"Heat.1995.2160p.mkv",
		"hxexaxt.txt",
	}

	type scored struct {
		name  string
		score int
	}
	var results []scored
	for _, candidate := range candidates {
		if score, ok := Score("heat", candidate); ok {
			results = append(results, scored{candidate, score})
		}
	}
	sort.Slice(results, func(i, j int) bool { return results[i].score > results[j].score })

	if len(results) != len(candidates) {
		t.Fatalf("want every candidate to match somehow, got %d of %d", len(results), len(candidates))
	}
	if results[0].name != "heat.mkv" {
		t.Errorf("want heat.mkv ranked first, got %q (full order: %v)", results[0].name, results)
	}
	// The scattered-letters match must come last.
	if last := results[len(results)-1].name; last != "hxexaxt.txt" {
		t.Errorf("want the subsequence-only match ranked last, got %q", last)
	}
}

// Filenames on a media NAS are routinely non-ASCII. Scoring must not depend on
// the pattern and target having the same byte length.
func TestScoreHandlesNonASCII(t *testing.T) {
	cases := []struct{ pattern, target string }{
		{"ছবি", "ছবি-২০২৪.jpg"},
		{"日本", "日本語.txt"},
		{"café", "café-menu.pdf"},
	}
	for _, tc := range cases {
		if _, ok := Score(tc.pattern, tc.target); !ok {
			t.Errorf("Score(%q, %q) should match", tc.pattern, tc.target)
		}
	}

	// A multi-byte pattern that is not present must still be rejected rather
	// than matching on byte coincidence.
	if _, ok := Score("日本", "中文.txt"); ok {
		t.Error("unrelated non-ASCII text should not match")
	}
}

func TestScoreIsStable(t *testing.T) {
	first, _ := Score("heat", "the-heat-is-on.mkv")
	for i := 0; i < 5; i++ {
		if again, _ := Score("heat", "the-heat-is-on.mkv"); again != first {
			t.Fatalf("scoring is not deterministic: %d then %d", first, again)
		}
	}
}

func TestStartsWord(t *testing.T) {
	cases := []struct {
		text     string
		position int
		want     bool
	}{
		{"hot-fuzz", 4, true},  // after a dash
		{"hot fuzz", 4, true},  // after a space
		{"hotFuzz", 3, true},   // camelCase hump
		{"hotfuzz", 3, false},  // mid-word
		{"hot-fuzz", 0, false}, // position 0 is handled by the atStart bonus
	}
	for _, tc := range cases {
		if got := startsWord([]rune(tc.text), tc.position); got != tc.want {
			t.Errorf("startsWord(%q, %d) = %v, want %v", tc.text, tc.position, got, tc.want)
		}
	}
}

// Word-start detection must work beyond ASCII. Media filenames routinely mix
// scripts, and an ASCII-only capital test silently withholds the word-start bonus
// from all of them.
func TestStartsWordBeyondASCII(t *testing.T) {
	cases := []struct {
		name     string
		text     string
		position int
		want     bool
	}{
		{"latin camelCase", "hotFuzz", 3, true},
		{"cyrillic camelCase", "приветМир", 6, true},
		{"accented camelCase", "caféÖffnung", 4, true},
		{"cyrillic mid-word", "привет", 3, false},
		{"after a separator, non-latin", "фильм-Хит", 6, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := startsWord([]rune(tc.text), tc.position); got != tc.want {
				t.Errorf("startsWord(%q, %d) = %v, want %v",
					tc.text, tc.position, got, tc.want)
			}
		})
	}
}

// Case folding must not change the number of runes, or every offset computed
// against the folded text would point somewhere else in the original.
// strings.ToLower("İ") is two runes; unicode.ToLower is always one.
func TestFoldCasePreservesRuneCount(t *testing.T) {
	for _, text := range []string{"İstanbul", "ÄÖÜ", "ΣΊΣΥΦΟΣ", "日本語", "hotFuzz"} {
		original := []rune(text)
		folded := foldCase(original)
		if len(folded) != len(original) {
			t.Errorf("foldCase(%q): %d runes became %d", text, len(original), len(folded))
		}
	}

	// The whole-string helper is what would have gone wrong.
	if got, want := len([]rune(strings.ToLower("İ"))), 1; got == want {
		t.Skip("this Go version folds İ to a single rune; the hazard does not apply")
	}
}

// A name whose case folding is not one-to-one must still score without panicking
// or matching at a nonsensical offset.
func TestScoreHandlesAwkwardCaseFolding(t *testing.T) {
	if _, ok := Score("istanbul", "İstanbul-2024.jpg"); !ok {
		t.Error(`want "istanbul" to match "İstanbul-2024.jpg"`)
	}
	if score, ok := Score("İ", "İstanbul.jpg"); !ok || score <= 0 {
		t.Errorf("want a positive score for a leading match, got %d ok=%v", score, ok)
	}
}
