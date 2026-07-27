package main

import (
	"flag"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/dustin/go-humanize"
)

// This file holds the conversions between what a person types or reads and what
// the rest of the program uses. Nothing here knows anything about indexing.
//
// Sizes use go-humanize, which is already linked into the binary as a dependency
// of the SQLite driver, so using it costs nothing. Both directions use its
// decimal convention (1G is 1,000,000,000 bytes, the same as macOS Finder
// reports) rather than mixing decimal parsing with binary formatting, which
// would make --bigger 1G mean something different from a displayed "1.0 GB".

// parseSize reads a human-written size such as "500", "10M", "1.5G" or "10MiB"
// into a number of bytes. A bare number is bytes.
func parseSize(text string) (int64, error) {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return 0, nil
	}
	value, err := humanize.ParseBytes(trimmed)
	if err != nil {
		return 0, fmt.Errorf("bad size %q (try 500, 10M or 1.5G)", text)
	}
	return int64(value), nil
}

// formatSize renders a byte count the way a person would read it.
func formatSize(bytes int64) string {
	if bytes < 0 {
		return "0 B"
	}
	return humanize.Bytes(uint64(bytes))
}

// formatCount renders a count with thousands separators, because "1,482,193
// files" is readable and "1482193 files" is not.
func formatCount(n int64) string {
	return humanize.Comma(n)
}

// formatWhen renders a timestamp as an age, which is easier to judge at a glance
// than a date.
//
// The reference time is a parameter rather than time.Now() so that output is
// testable; humanize.RelTime takes both, where humanize.Time does not.
func formatWhen(when time.Time, now time.Time) string {
	if when.IsZero() {
		return "never"
	}
	return humanize.RelTime(when, now, "ago", "from now")
}

// parseAge reads a duration such as "7d", "36h" or "90m".
//
// Hand-written because nothing in the standard library or in the dependencies
// already present understands days, and days are the unit people reach for when
// filtering files by age. time.ParseDuration stops at hours.
func parseAge(text string) (time.Duration, error) {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return 0, nil
	}

	if days, found := strings.CutSuffix(trimmed, "d"); found {
		value, err := strconv.ParseFloat(days, 64)
		if err != nil {
			return 0, fmt.Errorf("bad age %q: %w", text, err)
		}
		return time.Duration(value * float64(24*time.Hour)), nil
	}

	duration, err := time.ParseDuration(trimmed)
	if err != nil {
		return 0, fmt.Errorf("bad age %q (try 7d, 36h or 90m)", text)
	}
	return duration, nil
}

// stringList collects a flag that may be given more than once, so
// "--exclude a --exclude b" gathers both.
type stringList []string

func (l *stringList) String() string { return strings.Join(*l, ",") }

func (l *stringList) Set(value string) error {
	*l = append(*l, value)
	return nil
}

// sizeFlag is a flag whose value is written as a human-readable size.
type sizeFlag int64

func (s *sizeFlag) String() string { return formatSize(int64(*s)) }

func (s *sizeFlag) Set(value string) error {
	bytes, err := parseSize(value)
	if err != nil {
		return err
	}
	*s = sizeFlag(bytes)
	return nil
}

// ageFlag is a flag whose value is written as a duration like "7d".
type ageFlag time.Duration

func (a *ageFlag) String() string { return time.Duration(*a).String() }

func (a *ageFlag) Set(value string) error {
	duration, err := parseAge(value)
	if err != nil {
		return err
	}
	*a = ageFlag(duration)
	return nil
}

// Confirm the flag package accepts these types, so a typo here is a compile
// error rather than a runtime surprise.
var (
	_ flag.Value = (*stringList)(nil)
	_ flag.Value = (*sizeFlag)(nil)
	_ flag.Value = (*ageFlag)(nil)
)
