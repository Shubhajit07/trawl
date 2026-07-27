package main

import (
	"flag"
	"testing"
	"time"
)

func TestParseSize(t *testing.T) {
	cases := []struct {
		text string
		want int64
	}{
		{"", 0},
		{"500", 500},
		{"1K", 1024},
		{"10M", 10 * 1024 * 1024},
		{"1.5G", 1536 * 1024 * 1024},
		{"2T", 2 * 1024 * 1024 * 1024 * 1024},
		{"10MB", 10 * 1024 * 1024}, // the trailing B is accepted
		{"10m", 10 * 1024 * 1024},  // and lower case
	}
	for _, tc := range cases {
		got, err := parseSize(tc.text)
		if err != nil {
			t.Errorf("parseSize(%q): %v", tc.text, err)
			continue
		}
		if got != tc.want {
			t.Errorf("parseSize(%q) = %d, want %d", tc.text, got, tc.want)
		}
	}

	for _, bad := range []string{"abc", "1X2", "M", "1.2.3G"} {
		if _, err := parseSize(bad); err == nil {
			t.Errorf("parseSize(%q) should fail", bad)
		}
	}
}

func TestFormatSize(t *testing.T) {
	cases := []struct {
		bytes int64
		want  string
	}{
		{0, "0B"},
		{999, "999B"},
		{1024, "1.0K"},
		{10 * 1024 * 1024, "10.0M"},
		{1536 * 1024 * 1024, "1.5G"},
	}
	for _, tc := range cases {
		if got := formatSize(tc.bytes); got != tc.want {
			t.Errorf("formatSize(%d) = %q, want %q", tc.bytes, got, tc.want)
		}
	}
}

// Sizes should survive a round trip through both functions, since users read one
// and type the other.
func TestSizeRoundTrip(t *testing.T) {
	for _, original := range []int64{1024, 10 * 1024 * 1024, 3 * 1024 * 1024 * 1024} {
		text := formatSize(original)
		back, err := parseSize(text)
		if err != nil {
			t.Fatalf("parseSize(%q): %v", text, err)
		}
		if back != original {
			t.Errorf("%d formatted as %q parsed back as %d", original, text, back)
		}
	}
}

func TestParseAge(t *testing.T) {
	cases := []struct {
		text string
		want time.Duration
	}{
		{"", 0},
		{"90m", 90 * time.Minute},
		{"36h", 36 * time.Hour},
		{"7d", 7 * 24 * time.Hour},
		{"1.5d", 36 * time.Hour},
	}
	for _, tc := range cases {
		got, err := parseAge(tc.text)
		if err != nil {
			t.Errorf("parseAge(%q): %v", tc.text, err)
			continue
		}
		if got != tc.want {
			t.Errorf("parseAge(%q) = %v, want %v", tc.text, got, tc.want)
		}
	}

	for _, bad := range []string{"tomorrow", "7dd", "d"} {
		if _, err := parseAge(bad); err == nil {
			t.Errorf("parseAge(%q) should fail", bad)
		}
	}
}

func TestFormatWhen(t *testing.T) {
	now := time.Unix(1700000000, 0)
	cases := []struct {
		name string
		when time.Time
		want string
	}{
		{"never scanned", time.Time{}, "never"},
		{"seconds ago", now.Add(-10 * time.Second), "just now"},
		{"minutes ago", now.Add(-30 * time.Minute), "30m ago"},
		{"hours ago", now.Add(-5 * time.Hour), "5h ago"},
		{"days ago", now.Add(-72 * time.Hour), "3d ago"},
	}
	for _, tc := range cases {
		if got := formatWhen(tc.when, now); got != tc.want {
			t.Errorf("%s: formatWhen = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestFormatCount(t *testing.T) {
	cases := []struct {
		n    int64
		want string
	}{
		{0, "0"},
		{7, "7"},
		{999, "999"},
		{1000, "1,000"},
		{1482193, "1,482,193"},
		{-4500, "-4,500"},
	}
	for _, tc := range cases {
		if got := formatCount(tc.n); got != tc.want {
			t.Errorf("formatCount(%d) = %q, want %q", tc.n, got, tc.want)
		}
	}
}

func TestStringListCollectsRepeats(t *testing.T) {
	var list stringList
	fs := flag.NewFlagSet("test", flag.ContinueOnError)
	fs.Var(&list, "exclude", "")

	if err := fs.Parse([]string{"-exclude", "a", "-exclude", "b"}); err != nil {
		t.Fatalf("parsing: %v", err)
	}
	if len(list) != 2 || list[0] != "a" || list[1] != "b" {
		t.Errorf("want [a b], got %v", list)
	}
}

func TestSizeAndAgeFlags(t *testing.T) {
	var size sizeFlag
	var age ageFlag
	fs := flag.NewFlagSet("test", flag.ContinueOnError)
	fs.Var(&size, "bigger", "")
	fs.Var(&age, "newer", "")

	if err := fs.Parse([]string{"-bigger", "10M", "-newer", "7d"}); err != nil {
		t.Fatalf("parsing: %v", err)
	}
	if int64(size) != 10*1024*1024 {
		t.Errorf("want 10M in bytes, got %d", int64(size))
	}
	if time.Duration(age) != 7*24*time.Hour {
		t.Errorf("want 7 days, got %v", time.Duration(age))
	}

	// A bad value must be reported, not silently ignored.
	bad := flag.NewFlagSet("bad", flag.ContinueOnError)
	bad.SetOutput(discard{})
	var other sizeFlag
	bad.Var(&other, "bigger", "")
	if err := bad.Parse([]string{"-bigger", "banana"}); err == nil {
		t.Error("want an error for an unparseable size")
	}
}

type discard struct{}

func (discard) Write(p []byte) (int, error) { return len(p), nil }
