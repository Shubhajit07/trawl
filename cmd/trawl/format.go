package main

import (
	"flag"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// This file holds the small conversions between what a person types or reads and
// what the rest of the program uses. Nothing here knows anything about indexing.

// byteUnits, largest first, for both parsing and formatting.
var byteUnits = []struct {
	suffix string
	scale  int64
}{
	{"T", 1 << 40},
	{"G", 1 << 30},
	{"M", 1 << 20},
	{"K", 1 << 10},
}

// parseSize reads a human-written size such as "500", "10M" or "1.5G" into a
// number of bytes. A bare number is bytes.
func parseSize(text string) (int64, error) {
	trimmed := strings.TrimSpace(strings.ToUpper(text))
	if trimmed == "" {
		return 0, nil
	}
	// Accept "10MB" as well as "10M".
	trimmed = strings.TrimSuffix(trimmed, "B")

	for _, unit := range byteUnits {
		if !strings.HasSuffix(trimmed, unit.suffix) {
			continue
		}
		number := strings.TrimSuffix(trimmed, unit.suffix)
		value, err := strconv.ParseFloat(number, 64)
		if err != nil {
			return 0, fmt.Errorf("bad size %q: %w", text, err)
		}
		return int64(value * float64(unit.scale)), nil
	}

	value, err := strconv.ParseInt(trimmed, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("bad size %q (try 500, 10M or 1.5G)", text)
	}
	return value, nil
}

// formatSize renders a byte count the way a person would read it.
func formatSize(bytes int64) string {
	for _, unit := range byteUnits {
		if bytes >= unit.scale {
			return fmt.Sprintf("%.1f%s", float64(bytes)/float64(unit.scale), unit.suffix)
		}
	}
	return fmt.Sprintf("%dB", bytes)
}

// parseAge reads a duration such as "7d", "36h" or "90m".
//
// time.ParseDuration handles everything except days, which is the unit anyone
// actually wants when filtering files, so days are converted here first.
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

// formatWhen renders a timestamp as an age, which is easier to judge at a glance
// than a date.
func formatWhen(when time.Time, now time.Time) string {
	if when.IsZero() {
		return "never"
	}

	elapsed := now.Sub(when)
	switch {
	case elapsed < time.Minute:
		return "just now"
	case elapsed < time.Hour:
		return fmt.Sprintf("%dm ago", int(elapsed.Minutes()))
	case elapsed < 24*time.Hour:
		return fmt.Sprintf("%dh ago", int(elapsed.Hours()))
	default:
		return fmt.Sprintf("%dd ago", int(elapsed.Hours()/24))
	}
}

// formatCount renders a count with thousands separators, because "1,482,193
// files" is readable and "1482193 files" is not.
func formatCount(n int64) string {
	digits := strconv.FormatInt(n, 10)
	if n < 0 {
		return "-" + formatCount(-n)
	}

	var out strings.Builder
	for i, digit := range digits {
		if i > 0 && (len(digits)-i)%3 == 0 {
			out.WriteByte(',')
		}
		out.WriteRune(digit)
	}
	return out.String()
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
