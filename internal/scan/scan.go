// Package scan walks a volume and brings the index up to date with it.
//
// The walk goes one depth level at a time: every directory at the current depth
// is read in parallel, the subdirectories they contain become the next level,
// and so on until a level comes back empty. That shape was chosen over a
// recursive fan-out because it is easy to follow and impossible to deadlock —
// there is no shared work queue, no condition variable, and no goroutine waiting
// on another goroutine's result. The cost is one synchronisation point per depth
// level, around twenty for a typical tree, which is nothing next to the network
// latency that dominates a NAS scan.
package scan

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"runtime"
	"sync/atomic"
	"time"

	"trawl/internal/parallel"
	"trawl/internal/relpath"
	"trawl/internal/store"
	"trawl/internal/volume"
)

// Worker defaults. Reading a directory over NFS or SMB spends nearly all of its
// time waiting for the server, not using the CPU, so the useful level of
// parallelism is far higher than the core count. Local disks are the opposite:
// past a handful of readers the queue just gets longer.
const (
	NetworkWorkers = 64
	LocalWorkers   = 8
)

// DefaultWorkers picks a parallelism level for a volume of the given kind.
func DefaultWorkers(kind string) int {
	if kind == "local" {
		if cpus := runtime.NumCPU(); cpus < LocalWorkers {
			return cpus
		}
		return LocalWorkers
	}
	return NetworkWorkers
}

// Options configures a scan. The zero value is usable: workers default to the
// volume kind and nothing is excluded.
type Options struct {
	// Workers is how many directories are read at the same time. Zero means use
	// DefaultWorkers for the volume's kind.
	Workers int

	// Excludes are names and globs to skip. Pass DefaultExcludes for the
	// standard set; nil excludes nothing at all.
	Excludes []string

	// Deep disables the unchanged-directory fast path and re-reads the size and
	// modification time of every file. Slow, but the only way to notice files
	// that were edited in place without their directory changing.
	Deep bool

	// Progress, if set, is called roughly once a second with running totals.
	Progress func(Stats)
}

// Stats are the running totals of a scan.
type Stats struct {
	// Directories is how many directories were listed from the filesystem. This
	// includes those that then turned out to be unchanged, so FastPath is a
	// subset of it, not an addition to it.
	Directories int64

	// Files counts non-directory entries written to the index.
	Files int64

	FastPath int64 // of Directories, how many were unchanged and not re-stated
	Denied   int64 // directories we were not allowed to read

	// SkippedByResume counts directories an interrupted earlier scan had already
	// written, so this scan did not need to visit them.
	//
	// Named distinctly from Result.Resumed, which is a yes/no about the scan as a
	// whole. Result embeds Stats, so two fields called Resumed would silently
	// shadow one another.
	SkippedByResume int64
}

// Failure records a directory that could not be read.
type Failure struct {
	RelPath string
	Err     error
}

func (f Failure) String() string {
	where := f.RelPath
	if where == "" {
		where = "(volume root)"
	}
	return fmt.Sprintf("%s: %v", where, f.Err)
}

// Result is the outcome of a scan.
type Result struct {
	Stats

	Generation int64 // the scan generation that was written
	Resumed    bool  // true if this continued an earlier unfinished scan

	// Completed reports that the whole volume was covered, which is what makes
	// it safe to delete entries the scan did not see.
	Completed bool

	// Removed is how many index entries were deleted as no longer existing. Zero
	// whenever Completed is false, because nothing is deleted after a partial
	// scan.
	Removed int64

	// Failures lists directories that could not be read for reasons other than
	// permissions. A non-empty list means Completed is false.
	Failures []Failure
}

// Run brings the index up to date with what is on the volume.
//
// It returns an error only for problems that stop a scan from happening at all:
// an unreachable volume, or a failure to write to the index. Individual
// directories that cannot be read are reported in Result.Failures, because on a
// real filesystem some always will be.
func Run(s *store.Store, located volume.Located, opts Options) (Result, error) {
	if !located.Online {
		return Result{}, fmt.Errorf("volume %q is not reachable: %s",
			located.Volume.Label, located.Problem)
	}

	workers := opts.Workers
	if workers < 1 {
		workers = DefaultWorkers(located.Volume.Kind)
	}

	generation, resumed, err := s.BeginScan(located.Volume.ID, time.Now())
	if err != nil {
		return Result{}, err
	}

	w := &walker{
		store:      s,
		volumeID:   located.Volume.ID,
		mountPath:  located.MountPath,
		generation: generation,
		resumed:    resumed,
		deep:       opts.Deep,
		excluder:   NewExcluder(opts.Excludes),
	}

	stopReporting := w.startReporting(opts.Progress)

	// The walk itself: read one depth level at a time, and let each level tell
	// us what the next one is.
	var failures []Failure
	level := []string{""} // the volume root
	for len(level) > 0 {
		outcomes := parallel.Map(level, workers, w.scanDir)

		var next []string
		for _, outcome := range outcomes {
			next = append(next, outcome.subdirs...)
			if outcome.failure != nil {
				failures = append(failures, *outcome.failure)
			}
		}
		level = next
	}

	stopReporting()

	result := Result{
		Stats:      w.counters.snapshot(),
		Generation: generation,
		Resumed:    resumed,
		Failures:   failures,
		Completed:  len(failures) == 0,
	}

	// Entries the scan never saw are only deleted once we are sure the scan
	// covered everything. A directory we could not read might still be full of
	// files that exist.
	if result.Completed {
		if err := s.CompleteScan(located.Volume.ID, generation, time.Now()); err != nil {
			return result, err
		}
		removed, err := s.DeleteStale(located.Volume.ID, generation)
		if err != nil {
			return result, err
		}
		result.Removed = removed
	}

	return result, nil
}

// walker holds everything the per-directory work needs. One is created per scan
// and shared by all workers, so every field is either read-only or an atomic
// counter.
type walker struct {
	store      *store.Store
	volumeID   string
	mountPath  string
	generation int64
	resumed    bool
	deep       bool
	excluder   *Excluder

	counters counters
}

// dirOutcome is what scanning one directory produces.
type dirOutcome struct {
	subdirs []string // stored paths of subdirectories to visit next
	failure *Failure // nil unless the directory could not be read
}

// scanDir brings one directory up to date and reports its subdirectories.
//
// It is called from several workers at once, always with different directories.
func (w *walker) scanDir(relPath string) dirOutcome {
	recorded, err := w.store.FileAt(w.volumeID, relPath)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return w.failed(relPath, err)
	}
	// On ErrNotFound, recorded stays zero, which no comparison below will match:
	// a directory we have never seen always gets read in full.

	indexed, err := w.store.ChildrenOf(w.volumeID, relPath)
	if err != nil {
		return w.failed(relPath, err)
	}

	// Resuming an interrupted scan: this directory was already written under the
	// current generation, so its children are up to date and stamped. Descend
	// without touching the network.
	if w.resumed && recorded.DoneGen == w.generation {
		w.counters.resumed.Add(1)
		return dirOutcome{subdirs: w.subdirsFromIndex(indexed)}
	}

	absPath := relpath.ToAbs(w.mountPath, relPath)

	info, err := os.Stat(absPath)
	if err != nil {
		return w.classify(relPath, err)
	}
	entries, err := os.ReadDir(absPath)
	if err != nil {
		return w.classify(relPath, err)
	}
	w.counters.directories.Add(1)

	entries = w.keep(entries)

	if !w.deep && looksUnchanged(recorded, info, indexed, entries) {
		if err := w.store.TouchDir(w.volumeID, relPath, w.generation); err != nil {
			return w.failed(relPath, err)
		}
		w.counters.fastPath.Add(1)
		return dirOutcome{subdirs: w.subdirsFromIndex(indexed)}
	}

	children := w.describe(relPath, entries)
	err = w.store.SaveDir(store.DirContents{
		VolumeID: w.volumeID,
		RelPath:  relPath,
		ModTime:  info.ModTime(),
		Children: children,
	}, w.generation)
	if err != nil {
		return w.failed(relPath, err)
	}
	w.counters.files.Add(countFiles(children))

	return dirOutcome{subdirs: subdirsOf(children)}
}

// describe turns directory entries into index rows, asking the filesystem for
// each one's size and modification time.
//
// This is the expensive half of a scan on Unix, where every Info call is a
// separate stat and therefore a separate network round trip. On Windows the
// metadata already arrived with the directory listing and Info is free.
//
// An entry whose Info fails is dropped rather than failing the directory: the
// usual cause is a file deleted between the listing and the stat, and the right
// response to that is to treat it as already gone.
func (w *walker) describe(parentRel string, entries []os.DirEntry) []store.File {
	children := make([]store.File, 0, len(entries))
	for _, entry := range entries {
		info, err := entry.Info()
		if err != nil {
			continue
		}
		size := info.Size()
		if entry.IsDir() {
			size = 0 // a directory's own byte size is meaningless here
		}
		children = append(children, store.File{
			VolumeID:  w.volumeID,
			RelPath:   relpath.Child(parentRel, entry.Name()),
			ParentRel: parentRel,
			Name:      entry.Name(),
			IsDir:     entry.IsDir(),
			Size:      size,
			ModTime:   info.ModTime(),
		})
	}
	return children
}

// keep drops excluded entries from a directory listing.
func (w *walker) keep(entries []os.DirEntry) []os.DirEntry {
	kept := make([]os.DirEntry, 0, len(entries))
	for _, entry := range entries {
		if !w.excluder.Skip(entry.Name()) {
			kept = append(kept, entry)
		}
	}
	return kept
}

// subdirsFromIndex lists the subdirectories recorded for a directory we chose
// not to re-read. Exclusions are applied here too, so adding an exclusion takes
// effect even on directories taken by the fast path.
func (w *walker) subdirsFromIndex(indexed []store.File) []string {
	var subdirs []string
	for _, entry := range indexed {
		if entry.IsDir && !w.excluder.Skip(entry.Name) {
			subdirs = append(subdirs, entry.RelPath)
		}
	}
	return subdirs
}

// countFiles counts the non-directory entries, so that a scan reporting "n files"
// is not silently including subdirectories in the total.
func countFiles(children []store.File) int64 {
	var files int64
	for _, child := range children {
		if !child.IsDir {
			files++
		}
	}
	return files
}

// subdirsOf lists the subdirectories among freshly read entries.
func subdirsOf(children []store.File) []string {
	var subdirs []string
	for _, child := range children {
		if child.IsDir {
			subdirs = append(subdirs, child.RelPath)
		}
	}
	return subdirs
}

// classify turns a filesystem error into an outcome.
//
// Permission errors are counted but do not stop the scan being considered
// complete. They are permanent and expected — on macOS, indexing anything under
// ~/Library needs Full Disk Access — and a scan that could never complete would
// mean stale entries are never cleaned up. The trade-off is that entries under a
// directory whose permissions were revoked will be dropped from the index, which
// is the honest outcome: trawl can no longer see them.
//
// Everything else (a disconnected share, an I/O error) blocks completion, and
// therefore blocks deletion.
func (w *walker) classify(relPath string, err error) dirOutcome {
	if errors.Is(err, fs.ErrPermission) {
		w.counters.denied.Add(1)
		return dirOutcome{}
	}
	return w.failed(relPath, err)
}

// failed records a directory failure that should block cleanup.
//
// The count is not tracked separately: Result.Failures already holds one entry
// per failure, and a second counter would only be another thing to keep in step
// with it.
func (w *walker) failed(relPath string, err error) dirOutcome {
	return dirOutcome{failure: &Failure{RelPath: relPath, Err: err}}
}

// looksUnchanged reports whether a directory's contents can be taken on trust,
// letting the scan skip a stat for every file inside it.
//
// Two signals must agree:
//
//   - the directory's own modification time matches what was recorded, and
//   - the set of child names is exactly the same.
//
// The name comparison is the half that can be relied on. Directory modification
// times are unreliable on network storage: some NAS firmwares never update them
// when a child is added or removed, and NFS attribute caching can serve a stale
// value. Comparing names catches every addition and removal regardless of what
// the server claims about timestamps.
//
// What neither signal can catch is a file edited in place, where only that file's
// own size and modification time changed. Options.Deep exists for that case.
func looksUnchanged(recorded store.File, info os.FileInfo, indexed []store.File, entries []os.DirEntry) bool {
	// Stored as unix seconds, so compare at that resolution.
	if recorded.ModTime.Unix() != info.ModTime().Unix() {
		return false
	}
	if len(indexed) != len(entries) {
		return false
	}

	indexedNames := make(map[string]bool, len(indexed))
	for _, entry := range indexed {
		indexedNames[entry.Name] = true
	}
	for _, entry := range entries {
		if !indexedNames[entry.Name()] {
			return false
		}
	}
	return true
}

// counters are the scan totals, updated from many workers at once.
type counters struct {
	directories atomic.Int64
	files       atomic.Int64
	fastPath    atomic.Int64
	resumed     atomic.Int64
	denied      atomic.Int64
}

func (c *counters) snapshot() Stats {
	return Stats{
		Directories:     c.directories.Load(),
		Files:           c.files.Load(),
		FastPath:        c.fastPath.Load(),
		SkippedByResume: c.resumed.Load(),
		Denied:          c.denied.Load(),
	}
}

// startReporting calls report about once a second until the returned function is
// called. If report is nil the returned function does nothing.
//
// The stop function waits for the reporting goroutine to actually finish. Callers
// typically write a progress line from report and then print a summary; without
// the wait, a final progress line could land in the middle of that summary.
func (w *walker) startReporting(report func(Stats)) (stop func()) {
	if report == nil {
		return func() {}
	}

	done := make(chan struct{})
	finished := make(chan struct{})

	go func() {
		defer close(finished)

		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				report(w.counters.snapshot())
			case <-done:
				return
			}
		}
	}()

	return func() {
		close(done)
		<-finished
	}
}
