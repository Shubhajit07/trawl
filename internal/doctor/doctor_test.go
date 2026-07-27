package doctor

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A local temporary directory is a filesystem whose timestamps do update, so a
// check on one should say the fast path is reliable.
func TestRunOnLocalDirectory(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"a.txt", "b.txt", "c.txt"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o644); err != nil {
			t.Fatalf("writing %s: %v", name, err)
		}
	}

	report, err := Run(dir)
	if err != nil {
		t.Fatalf("checking directory: %v", err)
	}

	if report.Path != dir {
		t.Errorf("want path %q, got %q", dir, report.Path)
	}
	if !report.Writable {
		t.Error("want a temporary directory reported as writable")
	}
	if report.EntriesSampled != 3 {
		t.Errorf("want 3 entries sampled, got %d", report.EntriesSampled)
	}
	if !report.DirMtimeTracksCreate {
		t.Error("a local filesystem should update directory mtime on create")
	}
	if !report.DirMtimeTracksDelete {
		t.Error("a local filesystem should update directory mtime on delete")
	}
	if !report.FastPathReliable() {
		t.Error("want the fast path reported as reliable on a local filesystem")
	}
	if report.ReadDirLatency <= 0 {
		t.Error("want a measured directory listing latency")
	}
	if report.SuggestedWorkers < 1 {
		t.Errorf("want a positive worker suggestion, got %d", report.SuggestedWorkers)
	}
	if len(report.Notes) == 0 {
		t.Error("want at least one note explaining the findings")
	}
}

// The probe file must not be left behind on the share being checked.
func TestRunCleansUpItsProbeFile(t *testing.T) {
	dir := t.TempDir()

	if _, err := Run(dir); err != nil {
		t.Fatalf("checking directory: %v", err)
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("reading directory: %v", err)
	}
	for _, entry := range entries {
		t.Errorf("left behind %q", entry.Name())
	}
}

// An empty directory has nothing to stat, which must be reported rather than
// producing a misleading zero latency with no explanation.
func TestRunOnEmptyDirectory(t *testing.T) {
	report, err := Run(t.TempDir())
	if err != nil {
		t.Fatalf("checking directory: %v", err)
	}

	if report.EntriesSampled != 0 {
		t.Errorf("want 0 entries, got %d", report.EntriesSampled)
	}
	if report.StatLatency != 0 {
		t.Errorf("want no stat latency measured, got %v", report.StatLatency)
	}

	var mentionsEmpty bool
	for _, note := range report.Notes {
		if strings.Contains(note, "empty") {
			mentionsEmpty = true
		}
	}
	if !mentionsEmpty {
		t.Errorf("want a note about the directory being empty, got %v", report.Notes)
	}
}

// A read-only share cannot hold a volume marker, which changes how the volume is
// recognised later, so it must be called out.
func TestRunOnReadOnlyDirectory(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("running as root bypasses permission checks")
	}
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatalf("making directory read-only: %v", err)
	}
	t.Cleanup(func() { os.Chmod(dir, 0o755) })

	report, err := Run(dir)
	if err != nil {
		t.Fatalf("checking directory: %v", err)
	}
	if report.Writable {
		t.Error("want a read-only directory reported as not writable")
	}
	if report.FastPathReliable() {
		t.Error("timestamp behaviour is unknown on a read-only share, so it must not be claimed reliable")
	}

	var mentionsReadOnly bool
	for _, note := range report.Notes {
		if strings.Contains(note, "read-only") {
			mentionsReadOnly = true
		}
	}
	if !mentionsReadOnly {
		t.Errorf("want a note about the share being read-only, got %v", report.Notes)
	}
}

func TestRunRejectsNonDirectories(t *testing.T) {
	path := filepath.Join(t.TempDir(), "file.txt")
	if err := os.WriteFile(path, []byte("x"), 0o644); err != nil {
		t.Fatalf("writing file: %v", err)
	}

	if _, err := Run(path); err == nil {
		t.Error("want an error when checking a file rather than a directory")
	}
	if _, err := Run(filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Error("want an error for a path that does not exist")
	}
}

// Higher latency should suggest more parallelism, since the extra workers are
// spending their time waiting rather than competing for CPU.
func TestSuggestWorkersScalesWithLatency(t *testing.T) {
	cases := []struct {
		name    string
		latency time.Duration
	}{
		{"local disk", 10 * time.Microsecond},
		{"fast lan", 200 * time.Microsecond},
		{"typical nas", 2 * time.Millisecond},
		{"distant share", 20 * time.Millisecond},
	}

	previous := 0
	for _, tc := range cases {
		got := suggestWorkers(tc.latency)
		if got <= previous {
			t.Errorf("%s (%v): want more workers than the faster tier (%d), got %d",
				tc.name, tc.latency, previous, got)
		}
		previous = got
	}

	if suggestWorkers(0) < 1 {
		t.Error("want a usable default when nothing could be measured")
	}
}

func TestMedian(t *testing.T) {
	if got := median(nil); got != 0 {
		t.Errorf("want 0 for no samples, got %v", got)
	}
	if got := median([]time.Duration{5}); got != 5 {
		t.Errorf("want 5 for one sample, got %v", got)
	}

	// Deliberately out of order, with one extreme outlier that a mean would let
	// dominate.
	samples := []time.Duration{3, 1, 2, 1000, 2}
	if got := median(samples); got != 2 {
		t.Errorf("want the median to ignore the outlier and return 2, got %v", got)
	}
}
