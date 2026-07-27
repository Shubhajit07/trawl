// Package doctor measures how a filesystem behaves before trusting it.
//
// It exists because the scanner's fast path depends on an assumption that is
// true on most filesystems and false on some NAS appliances: that a directory's
// modification time changes when a file inside it is created or deleted. Where
// that does not hold, the fast path loses one of its two signals, and the name
// comparison is carrying the whole load.
//
// Rather than guess, this measures it on the actual share, along with the
// latency figures that decide how much parallelism is worth using.
package doctor

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"time"
)

// latencySamples is how many operations to time. Enough to see past one slow
// outlier, few enough to finish quickly on a high-latency share.
const latencySamples = 20

// mtimeSettleDelay is how long to wait before modifying the directory under
// test.
//
// Many filesystems record modification times with one-second resolution. Without
// a pause, a create that happens within the same second as the initial reading
// leaves the timestamp looking unchanged, and the test would wrongly conclude
// that the filesystem does not track directory changes.
const mtimeSettleDelay = 1100 * time.Millisecond

// Report is what a check found.
type Report struct {
	Path string

	// Writable reports whether a temporary file could be created. Directory
	// timestamp behaviour cannot be tested without this.
	Writable bool

	// DirMtimeTracksCreate and DirMtimeTracksDelete report whether the
	// directory's modification time changed when a child was added and removed.
	// Both are false when Writable is false, in which case they mean "unknown".
	DirMtimeTracksCreate bool
	DirMtimeTracksDelete bool

	// StatLatency and ReadDirLatency are median times for a single operation.
	// The median rather than the mean, because one stalled request on a busy
	// share would otherwise dominate.
	StatLatency    time.Duration
	ReadDirLatency time.Duration

	// EntriesSampled is how many entries the sampled directory held.
	EntriesSampled int

	// SuggestedWorkers is a parallelism level derived from the measured latency.
	SuggestedWorkers int

	// Notes are human-readable observations and caveats.
	Notes []string
}

// FastPathReliable reports whether the scanner's directory-timestamp signal can
// be trusted on this filesystem.
func (r Report) FastPathReliable() bool {
	return r.DirMtimeTracksCreate && r.DirMtimeTracksDelete
}

// Run checks the filesystem at path, which should be the root of a share you
// intend to index.
func Run(path string) (Report, error) {
	info, err := os.Stat(path)
	if err != nil {
		return Report{}, fmt.Errorf("checking %s: %w", path, err)
	}
	if !info.IsDir() {
		return Report{}, fmt.Errorf("%s is not a directory", path)
	}

	report := Report{Path: path}

	entries, err := os.ReadDir(path)
	if err != nil {
		return Report{}, fmt.Errorf("reading %s: %w", path, err)
	}
	report.EntriesSampled = len(entries)

	report.StatLatency = measureStatLatency(path, entries)
	report.ReadDirLatency = measureReadDirLatency(path)
	report.SuggestedWorkers = suggestWorkers(report.StatLatency)

	checkDirMtime(&report)

	report.Notes = append(report.Notes, adviseOn(report)...)
	return report, nil
}

// measureStatLatency times individual stat calls, which is the operation a scan
// performs most often.
func measureStatLatency(dir string, entries []os.DirEntry) time.Duration {
	if len(entries) == 0 {
		return 0
	}

	var samples []time.Duration
	for i := 0; i < latencySamples; i++ {
		// Cycle through the available entries rather than hammering one, so a
		// server-side cache does not flatter the result.
		target := filepath.Join(dir, entries[i%len(entries)].Name())

		start := time.Now()
		_, err := os.Lstat(target)
		elapsed := time.Since(start)

		if err == nil {
			samples = append(samples, elapsed)
		}
	}
	return median(samples)
}

// measureReadDirLatency times listing the directory itself.
func measureReadDirLatency(dir string) time.Duration {
	var samples []time.Duration
	for i := 0; i < latencySamples; i++ {
		start := time.Now()
		_, err := os.ReadDir(dir)
		elapsed := time.Since(start)

		if err == nil {
			samples = append(samples, elapsed)
		}
	}
	return median(samples)
}

// checkDirMtime tests whether the directory's modification time responds to a
// child being created and then deleted.
func checkDirMtime(report *Report) {
	before, err := os.Stat(report.Path)
	if err != nil {
		return
	}

	probe := filepath.Join(report.Path, ".trawl-doctor-probe")

	// Give low-resolution timestamps room to differ, then create.
	time.Sleep(mtimeSettleDelay)

	if err := os.WriteFile(probe, []byte("trawl filesystem check"), 0o644); err != nil {
		report.Notes = append(report.Notes,
			fmt.Sprintf("could not create a temporary file (%v), so directory timestamp behaviour is unknown", err))
		return
	}
	report.Writable = true
	// Best effort: if the delete below fails, at least try again on the way out.
	defer os.Remove(probe)

	afterCreate, err := os.Stat(report.Path)
	if err != nil {
		return
	}
	report.DirMtimeTracksCreate = !afterCreate.ModTime().Equal(before.ModTime())

	time.Sleep(mtimeSettleDelay)
	if err := os.Remove(probe); err != nil {
		return
	}

	afterDelete, err := os.Stat(report.Path)
	if err != nil {
		return
	}
	report.DirMtimeTracksDelete = !afterDelete.ModTime().Equal(afterCreate.ModTime())
}

// suggestWorkers converts measured latency into a parallelism level.
//
// The reasoning is simply that if each operation spends most of its time waiting,
// more of them should be in flight. The thresholds are deliberately coarse: the
// difference between 48 and 64 workers on a NAS is noise, whereas the difference
// between 8 and 64 is not.
func suggestWorkers(statLatency time.Duration) int {
	switch {
	case statLatency == 0:
		return 16 // nothing measured; a middling default
	case statLatency < 50*time.Microsecond:
		return 8 // local disk speeds; more workers just lengthens the queue
	case statLatency < 500*time.Microsecond:
		return 32
	case statLatency < 5*time.Millisecond:
		return 64
	default:
		return 128 // a slow or distant share, where waiting dominates entirely
	}
}

// adviseOn turns measurements into advice.
func adviseOn(report Report) []string {
	var notes []string

	if !report.Writable {
		notes = append(notes,
			"share is read-only: trawl cannot write its volume marker, so this volume "+
				"will only be recognised at this exact mount path")
		return notes
	}

	switch {
	case report.FastPathReliable():
		notes = append(notes,
			"directory timestamps track changes, so incremental scans can use the fast path")
	case report.DirMtimeTracksCreate != report.DirMtimeTracksDelete:
		notes = append(notes,
			"directory timestamps track only some changes; incremental scans will rely on "+
				"comparing entry names, which still detects additions and deletions")
	default:
		notes = append(notes,
			"directory timestamps do not appear to change when contents change, which is "+
				"common on NAS appliances; incremental scans will rely on comparing entry "+
				"names instead, and will read every directory each time")
		notes = append(notes,
			"if this share is NFS, attribute caching can also hide a fresh timestamp; "+
				"re-run this check to confirm")
	}

	if report.StatLatency > time.Millisecond {
		notes = append(notes, fmt.Sprintf(
			"each file lookup takes about %v, so a scan is dominated by waiting; "+
				"use --workers %d or higher",
			report.StatLatency.Round(time.Microsecond), report.SuggestedWorkers))
	}

	if report.EntriesSampled == 0 {
		notes = append(notes,
			"the directory is empty, so file lookup latency could not be measured")
	}

	return notes
}

// median returns the middle value, or zero for no samples.
func median(samples []time.Duration) time.Duration {
	if len(samples) == 0 {
		return 0
	}
	sort.Slice(samples, func(i, j int) bool { return samples[i] < samples[j] })
	return samples[len(samples)/2]
}
