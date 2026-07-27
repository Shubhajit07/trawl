// Package fuzzy rates how well a search pattern matches a piece of text, so
// that results can be ordered by how likely they are to be what someone meant.
//
// It handles two kinds of match, and prefers the first by a wide margin:
//
//	substring    the pattern appears intact         "heat" in "heat.mkv"
//	subsequence  the characters appear in order      "hmk" in "heat.mkv"
//
// The database already narrows candidates down to substring matches for queries
// of three characters or more, so in normal use this package is deciding the
// order of substring matches rather than searching from scratch. That is why the
// scoring detail lives in where and how the match sits — at the start of the
// name, on a word boundary, in a short name — rather than in clever matching.
//
// Everything works in runes rather than bytes: filenames on a media NAS are full
// of non-ASCII text, and a byte-oriented scorer would score it incoherently.
package fuzzy

import (
	"strings"
	"unicode"
)

// Score components. These are ordinary weights rather than a tuned model; the
// only thing that matters is their order of magnitude relative to each other.
const (
	// An intact match is worth far more than a scattered one. The gap is wide
	// enough that no combination of bonuses lets a subsequence match outrank a
	// substring match.
	substringMatch   = 1000
	subsequenceMatch = 200

	atStart     = 300 // the name begins with the pattern
	atWordStart = 150 // the match begins a word: after a dash, dot, space, or a camelCase hump
	exactCase   = 40  // the pattern matched with the same capitalisation

	// Awarded per adjacent pair within a subsequence match, so "hea" scattered
	// as h-e-a scores below the same letters found together.
	consecutivePair = 30

	// A match near the start of the name is usually the more relevant one, but
	// this must not outweigh the bonuses above, so it is capped.
	maxOffsetPenalty = 100

	// Prefers "heat.mkv" over "heat - extended edition (2019) remux.mkv" when
	// both match equally well. Divided down so it only breaks near-ties.
	lengthPenaltyDivisor = 8
)

// Score rates how well pattern matches target. Higher is better.
//
// The boolean result is false when the pattern does not appear in target at all,
// in which case the score is meaningless. An empty pattern matches everything
// with a score of zero.
func Score(pattern, target string) (int, bool) {
	if pattern == "" {
		return 0, true
	}

	patternRunes := foldCase([]rune(pattern))
	original := []rune(target)
	targetRunes := foldCase(original)

	if offset := indexOf(targetRunes, patternRunes); offset >= 0 {
		return scoreSubstring(pattern, original, offset), true
	}
	return scoreSubsequence(original, targetRunes, patternRunes)
}

// scoreSubstring scores an intact match found at offset.
func scoreSubstring(pattern string, original []rune, offset int) int {
	score := substringMatch

	switch {
	case offset == 0:
		score += atStart
	case startsWord(original, offset):
		score += atWordStart
	}

	if strings.Contains(string(original), pattern) {
		score += exactCase
	}

	score -= min(offset, maxOffsetPenalty)
	score -= len(original) / lengthPenaltyDivisor

	return score
}

// scoreSubsequence scores a match whose characters appear in order but not
// together. It takes the first such match reading left to right, which is not
// always the best-looking one, but is predictable and cheap — and only applies
// to queries the database could not narrow down anyway.
func scoreSubsequence(original, target, pattern []rune) (int, bool) {
	score := subsequenceMatch

	patternIndex := 0
	previousMatch := -2 // far enough back that the first match is never "adjacent"
	firstMatch := -1

	for position := 0; position < len(target) && patternIndex < len(pattern); position++ {
		if target[position] != pattern[patternIndex] {
			continue
		}
		if firstMatch < 0 {
			firstMatch = position
		}
		if position == previousMatch+1 {
			score += consecutivePair
		}
		if position == 0 || startsWord(original, position) {
			score += atWordStart
		}
		previousMatch = position
		patternIndex++
	}

	if patternIndex < len(pattern) {
		return 0, false // ran out of target before matching the whole pattern
	}

	score -= min(firstMatch, maxOffsetPenalty)
	score -= len(target) / lengthPenaltyDivisor

	return score, true
}

// foldCase lower-cases each rune individually.
//
// Deliberately not strings.ToLower on the whole string: that can change the
// number of runes — "İ" lower-cases to two runes — which would leave offsets into
// the folded text pointing at the wrong positions in the original. Since the
// original is what startsWord inspects for capitalisation, the two must stay in
// exact one-to-one correspondence, and unicode.ToLower is rune-to-rune.
func foldCase(runes []rune) []rune {
	folded := make([]rune, len(runes))
	for i, r := range runes {
		folded[i] = unicode.ToLower(r)
	}
	return folded
}

// indexOf returns the first position where pattern appears in target, or -1.
//
// This is strings.Index in rune terms. Doing it by hand keeps every offset in
// this package a rune offset, so there is never a question of which kind of
// index a variable holds, and it stays aligned with foldCase's output.
func indexOf(target, pattern []rune) int {
	if len(pattern) > len(target) {
		return -1
	}
	for start := 0; start <= len(target)-len(pattern); start++ {
		if matchesAt(target, pattern, start) {
			return start
		}
	}
	return -1
}

func matchesAt(target, pattern []rune, start int) bool {
	for i, r := range pattern {
		if target[start+i] != r {
			return false
		}
	}
	return true
}

// startsWord reports whether the rune at position begins a new word, either
// because a separator precedes it or because it is a capital following a
// lower-case letter, as in "HotFuzz".
//
// Takes the original text, not the lower-cased copy, since the capitalisation is
// the whole point of the second test.
func startsWord(original []rune, position int) bool {
	if position <= 0 || position >= len(original) {
		return false
	}
	if isSeparator(original[position-1]) {
		return true
	}
	// unicode rather than an ASCII range check, so a capital in Cyrillic, Greek or
	// accented Latin counts as a word start too. Media filenames are full of them.
	return unicode.IsLower(original[position-1]) && unicode.IsUpper(original[position])
}

func isSeparator(r rune) bool {
	switch r {
	case '/', '\\', '-', '_', '.', ' ', '(', ')', '[', ']', '{', '}', '\'', ',', '@', '#', '+', '~':
		return true
	}
	return false
}
