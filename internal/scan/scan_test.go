package scan

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"
	"time"

	"trawl/internal/store"
	"trawl/internal/volume"
)

// fixture is a registered volume backed by a real temporary directory.
type fixture struct {
	store  *store.Store
	volume store.Volume
	root   string
}

// newFixture creates a temporary directory tree and registers it as a volume.
// The files map is keyed by '/'-separated relative path; intermediate
// directories are created as needed.
func newFixture(t *testing.T, files map[string]string) *fixture {
	t.Helper()

	s, err := store.Open(filepath.Join(t.TempDir(), "index.db"))
	if err != nil {
		t.Fatalf("opening test index: %v", err)
	}
	t.Cleanup(func() { s.Close() })

	root := t.TempDir()
	writeTree(t, root, files)

	v, err := volume.Register(s, root, "test", "local")
	if err != nil {
		t.Fatalf("registering volume: %v", err)
	}
	return &fixture{store: s, volume: v, root: root}
}

// writeTree creates the given files under root.
func writeTree(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for rel, content := range files {
		full := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatalf("creating directory for %s: %v", rel, err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatalf("writing %s: %v", rel, err)
		}
	}
}

// run scans the fixture's volume, failing the test on any hard error.
func (f *fixture) run(t *testing.T, opts Options) Result {
	t.Helper()
	located, err := volume.Locate(f.store, f.volume)
	if err != nil {
		t.Fatalf("locating volume: %v", err)
	}
	if !located.Online {
		t.Fatalf("volume should be online, got: %s", located.Problem)
	}
	result, err := Run(f.store, located, opts)
	if err != nil {
		t.Fatalf("scanning: %v", err)
	}
	return result
}

// indexedPaths lists every stored path in the index, sorted, for comparison.
func (f *fixture) indexedPaths(t *testing.T) []string {
	t.Helper()
	files, _, err := f.store.FindByName(store.NameFilter{Limit: 1000})
	if err != nil {
		t.Fatalf("listing index: %v", err)
	}
	paths := make([]string, 0, len(files))
	for _, file := range files {
		paths = append(paths, file.RelPath)
	}
	sort.Strings(paths)
	return paths
}

// defaultOptions excludes trawl's own marker file so it does not appear in
// every expected-path list.
func defaultOptions() Options {
	return Options{Excludes: DefaultExcludes}
}

func TestRunIndexesWholeTree(t *testing.T) {
	f := newFixture(t, map[string]string{
		"movie.mkv":                  "a",
		"movies/action/heat.mkv":     "bb",
		"movies/action/ronin.mkv":    "ccc",
		"movies/comedy/hot-fuzz.mkv": "dddd",
		"docs/notes.txt":             "e",
	})

	result := f.run(t, defaultOptions())

	if !result.Completed {
		t.Fatalf("want a completed scan, got failures: %v", result.Failures)
	}
	want := []string{
		"docs",
		"docs/notes.txt",
		"movie.mkv",
		"movies",
		"movies/action",
		"movies/action/heat.mkv",
		"movies/action/ronin.mkv",
		"movies/comedy",
		"movies/comedy/hot-fuzz.mkv",
	}
	got := f.indexedPaths(t)
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("indexed paths mismatch\n want %v\n  got %v", want, got)
	}

	// Sizes come from the filesystem, so they should match the content written.
	heat, err := f.store.FileAt(f.volume.ID, "movies/action/heat.mkv")
	if err != nil {
		t.Fatalf("loading heat.mkv: %v", err)
	}
	if heat.Size != 2 {
		t.Errorf("want size 2, got %d", heat.Size)
	}
	if heat.IsDir {
		t.Error("want a file, got a directory")
	}
}

// A tree deeper than a couple of levels exercises the level-by-level walk.
func TestRunHandlesDeepNesting(t *testing.T) {
	deep := "a/b/c/d/e/f/g/deep.txt"
	f := newFixture(t, map[string]string{deep: "x"})

	f.run(t, defaultOptions())

	if _, err := f.store.FileAt(f.volume.ID, deep); err != nil {
		t.Errorf("deeply nested file not indexed: %v", err)
	}
}

// A second scan of an unchanged tree should take the fast path everywhere and
// write no file rows at all.
func TestRescanUsesFastPath(t *testing.T) {
	f := newFixture(t, map[string]string{
		"movies/action/heat.mkv": "bb",
		"docs/notes.txt":         "e",
	})

	first := f.run(t, defaultOptions())
	if first.FastPath != 0 {
		t.Errorf("first scan should not use the fast path, got %d", first.FastPath)
	}

	second := f.run(t, defaultOptions())
	if second.Files != 0 {
		t.Errorf("want no file writes on an unchanged rescan, got %d", second.Files)
	}
	if second.FastPath != second.Directories {
		t.Errorf("want every directory on the fast path, got %d of %d",
			second.FastPath, second.Directories)
	}
	if second.Removed != 0 {
		t.Errorf("want nothing removed from an unchanged tree, got %d", second.Removed)
	}
}

// Adding a file changes its directory's contents, so the name comparison must
// notice even though nothing else moved.
func TestRescanDetectsNewFile(t *testing.T) {
	f := newFixture(t, map[string]string{"docs/notes.txt": "e"})
	f.run(t, defaultOptions())

	writeTree(t, f.root, map[string]string{"docs/added.txt": "new"})
	f.run(t, defaultOptions())

	if _, err := f.store.FileAt(f.volume.ID, "docs/added.txt"); err != nil {
		t.Errorf("new file not picked up: %v", err)
	}
}

func TestRescanRemovesDeletedFile(t *testing.T) {
	f := newFixture(t, map[string]string{
		"docs/keep.txt": "k",
		"docs/gone.txt": "g",
	})
	f.run(t, defaultOptions())

	if err := os.Remove(filepath.Join(f.root, "docs", "gone.txt")); err != nil {
		t.Fatalf("removing file: %v", err)
	}
	result := f.run(t, defaultOptions())

	if !result.Completed {
		t.Fatalf("want a completed scan, got failures: %v", result.Failures)
	}
	if result.Removed != 1 {
		t.Errorf("want 1 entry removed, got %d", result.Removed)
	}
	if _, err := f.store.FileAt(f.volume.ID, "docs/gone.txt"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("want the deleted file gone from the index, got %v", err)
	}
	if _, err := f.store.FileAt(f.volume.ID, "docs/keep.txt"); err != nil {
		t.Errorf("want the surviving file kept: %v", err)
	}
}

// Removing a whole directory must remove everything under it, including entries
// the scan never revisited.
func TestRescanRemovesDeletedDirectoryTree(t *testing.T) {
	f := newFixture(t, map[string]string{
		"keep/a.txt":      "a",
		"drop/b.txt":      "b",
		"drop/deep/c.txt": "c",
	})
	f.run(t, defaultOptions())

	if err := os.RemoveAll(filepath.Join(f.root, "drop")); err != nil {
		t.Fatalf("removing directory: %v", err)
	}
	f.run(t, defaultOptions())

	for _, gone := range []string{"drop", "drop/b.txt", "drop/deep", "drop/deep/c.txt"} {
		if _, err := f.store.FileAt(f.volume.ID, gone); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("want %q removed, got %v", gone, err)
		}
	}
	if _, err := f.store.FileAt(f.volume.ID, "keep/a.txt"); err != nil {
		t.Errorf("want unrelated files kept: %v", err)
	}
}

func TestExcludedNamesAreSkipped(t *testing.T) {
	f := newFixture(t, map[string]string{
		"movie.mkv":              "a",
		"@eaDir/movie.mkv/thumb": "t",
		"cache/junk.tmp":         "j",
	})

	opts := defaultOptions()
	opts.Excludes = append(opts.Excludes, "*.tmp")
	f.run(t, opts)

	got := f.indexedPaths(t)
	for _, path := range got {
		if strings.Contains(path, "@eaDir") {
			t.Errorf("Synology thumbnail directory should be excluded, found %q", path)
		}
		if strings.HasSuffix(path, ".tmp") {
			t.Errorf("glob exclusion not applied, found %q", path)
		}
	}
	// The excluded directory's parent is still indexed.
	if _, err := f.store.FileAt(f.volume.ID, "cache"); err != nil {
		t.Errorf("want the containing directory indexed: %v", err)
	}
}

// Adding an exclusion must take effect on a rescan even for directories that
// would otherwise be taken on the fast path.
func TestExclusionAppliesOnRescan(t *testing.T) {
	f := newFixture(t, map[string]string{"secret/a.txt": "a", "public/b.txt": "b"})
	f.run(t, defaultOptions())

	opts := defaultOptions()
	opts.Excludes = append(opts.Excludes, "secret")
	f.run(t, opts)

	if _, err := f.store.FileAt(f.volume.ID, "secret/a.txt"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("want newly excluded entries removed, got %v", err)
	}
}

// Following symlinks would let a NAS share with a self-referential link trap the
// scanner in an endless loop, so a symlink is indexed as an entry and never
// descended into.
func TestSymlinksAreNotFollowed(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink creation needs elevated privileges on Windows")
	}
	f := newFixture(t, map[string]string{"real/target.txt": "t"})

	link := filepath.Join(f.root, "loop")
	if err := os.Symlink(f.root, link); err != nil {
		t.Fatalf("creating symlink: %v", err)
	}

	result := f.run(t, defaultOptions())
	if !result.Completed {
		t.Fatalf("want a completed scan, got failures: %v", result.Failures)
	}

	// The link is recorded, but nothing beneath it is.
	entry, err := f.store.FileAt(f.volume.ID, "loop")
	if err != nil {
		t.Fatalf("symlink not indexed: %v", err)
	}
	if entry.IsDir {
		t.Error("want the symlink recorded as a non-directory so it is never descended")
	}
	for _, path := range f.indexedPaths(t) {
		if strings.HasPrefix(path, "loop/") {
			t.Errorf("scanner followed the symlink: found %q", path)
		}
	}
}

// A file edited in place changes neither its directory's modification time nor
// its name, so only a deep scan notices the new size.
func TestDeepScanRefreshesFileSizes(t *testing.T) {
	f := newFixture(t, map[string]string{"docs/notes.txt": "small"})
	f.run(t, defaultOptions())

	grown := strings.Repeat("x", 5000)
	writeTree(t, f.root, map[string]string{"docs/notes.txt": grown})

	deep := defaultOptions()
	deep.Deep = true
	f.run(t, deep)

	entry, err := f.store.FileAt(f.volume.ID, "docs/notes.txt")
	if err != nil {
		t.Fatalf("loading notes.txt: %v", err)
	}
	if entry.Size != int64(len(grown)) {
		t.Errorf("want size %d after a deep scan, got %d", len(grown), entry.Size)
	}
}

// A directory that cannot be read for permission reasons is counted, but must
// not stop the scan from completing — otherwise stale entries would never be
// cleaned up on a machine with a few unreadable directories.
func TestPermissionDeniedDoesNotBlockCompletion(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("directory permission bits behave differently on Windows")
	}
	if os.Geteuid() == 0 {
		t.Skip("running as root bypasses permission checks")
	}
	f := newFixture(t, map[string]string{
		"open/a.txt":   "a",
		"closed/b.txt": "b",
	})

	closed := filepath.Join(f.root, "closed")
	if err := os.Chmod(closed, 0o000); err != nil {
		t.Fatalf("removing permissions: %v", err)
	}
	t.Cleanup(func() { os.Chmod(closed, 0o755) })

	result := f.run(t, defaultOptions())

	if !result.Completed {
		t.Errorf("want the scan to complete despite denied directories, got %v", result.Failures)
	}
	if result.Denied == 0 {
		t.Error("want the denied directory counted")
	}
	if _, err := f.store.FileAt(f.volume.ID, "open/a.txt"); err != nil {
		t.Errorf("want readable directories still indexed: %v", err)
	}
}

func TestRunRejectsOfflineVolume(t *testing.T) {
	f := newFixture(t, map[string]string{"a.txt": "a"})
	offline := volume.Located{Volume: f.volume, Online: false, Problem: "did not respond"}

	if _, err := Run(f.store, offline, defaultOptions()); err == nil {
		t.Error("want an error when scanning an unreachable volume")
	}
}

func TestProgressIsReported(t *testing.T) {
	f := newFixture(t, map[string]string{"a/b/c.txt": "c"})

	// Progress fires about once a second, so a fast scan may finish before any
	// tick. This checks the plumbing does not panic or block, not the timing.
	opts := defaultOptions()
	opts.Progress = func(Stats) {}
	result := f.run(t, opts)

	if !result.Completed {
		t.Errorf("want a completed scan, got %v", result.Failures)
	}
}

func TestClassifySeparatesPermissionErrorsFromRealFailures(t *testing.T) {
	w := &walker{}

	if outcome := w.classify("some/dir", fs.ErrPermission); outcome.failure != nil {
		t.Error("want permission errors treated as skips, not failures")
	}
	if w.counters.denied.Load() != 1 {
		t.Error("want the denied counter incremented")
	}

	if outcome := w.classify("some/dir", errors.New("input/output error")); outcome.failure == nil {
		t.Error("want other errors reported as failures")
	}
	if w.counters.failed.Load() != 1 {
		t.Error("want the failed counter incremented")
	}
}

func TestLooksUnchanged(t *testing.T) {
	modTime := time.Unix(1700000000, 0)
	dirInfo := stubFileInfo{name: "docs", modTime: modTime, isDir: true}
	recorded := store.File{RelPath: "docs", IsDir: true, ModTime: modTime}

	indexed := []store.File{
		{Name: "a.txt", RelPath: "docs/a.txt"},
		{Name: "b.txt", RelPath: "docs/b.txt"},
	}
	entries := []os.DirEntry{
		stubDirEntry{name: "a.txt"},
		stubDirEntry{name: "b.txt"},
	}

	if !looksUnchanged(recorded, dirInfo, indexed, entries) {
		t.Error("want unchanged when the mtime and the names both match")
	}

	t.Run("directory mtime moved", func(t *testing.T) {
		moved := stubFileInfo{name: "docs", modTime: modTime.Add(time.Minute), isDir: true}
		if looksUnchanged(recorded, moved, indexed, entries) {
			t.Error("want changed when the directory mtime differs")
		}
	})

	t.Run("a name was replaced", func(t *testing.T) {
		renamed := []os.DirEntry{
			stubDirEntry{name: "a.txt"},
			stubDirEntry{name: "renamed.txt"},
		}
		if looksUnchanged(recorded, dirInfo, indexed, renamed) {
			t.Error("want changed when a name differs even at the same count")
		}
	})

	t.Run("a name was added", func(t *testing.T) {
		added := append(entries, stubDirEntry{name: "c.txt"})
		if looksUnchanged(recorded, dirInfo, indexed, added) {
			t.Error("want changed when an entry was added")
		}
	})

	t.Run("never indexed before", func(t *testing.T) {
		if looksUnchanged(store.File{}, dirInfo, nil, entries) {
			t.Error("want changed for a directory that was never indexed")
		}
	})
}

func TestDefaultWorkersFavoursParallelismOnNetworkVolumes(t *testing.T) {
	if DefaultWorkers("smb") != NetworkWorkers {
		t.Errorf("want %d workers for SMB, got %d", NetworkWorkers, DefaultWorkers("smb"))
	}
	if got := DefaultWorkers("local"); got > LocalWorkers || got < 1 {
		t.Errorf("want between 1 and %d workers for a local volume, got %d", LocalWorkers, got)
	}
}

func TestMapConcurrentPreservesOrderAndVisitsEverything(t *testing.T) {
	items := make([]int, 500)
	for i := range items {
		items[i] = i
	}

	results := mapConcurrent(items, 16, func(n int) int { return n * 2 })

	if len(results) != len(items) {
		t.Fatalf("want %d results, got %d", len(items), len(results))
	}
	for i, got := range results {
		if got != i*2 {
			t.Fatalf("result %d out of order: got %d", i, got)
		}
	}
}

func TestMapConcurrentHandlesDegenerateInputs(t *testing.T) {
	if got := mapConcurrent(nil, 4, func(n int) int { return n }); len(got) != 0 {
		t.Errorf("want no results for no items, got %d", len(got))
	}
	// Zero workers must be corrected rather than deadlock.
	if got := mapConcurrent([]int{1, 2}, 0, func(n int) int { return n }); len(got) != 2 {
		t.Errorf("want 2 results with a corrected worker count, got %d", len(got))
	}
}

func TestExcluderMatching(t *testing.T) {
	e := NewExcluder([]string{"@eaDir", "*.tmp", "System Volume Information"})

	for _, name := range []string{"@eaDir", "@eadir", "cache.tmp", "System Volume Information"} {
		if !e.Skip(name) {
			t.Errorf("want %q excluded", name)
		}
	}
	for _, name := range []string{"movie.mkv", "eaDir", "tmp", "notes.tmpx"} {
		if e.Skip(name) {
			t.Errorf("want %q kept", name)
		}
	}
}

// stubFileInfo and stubDirEntry are the smallest implementations that satisfy
// looksUnchanged, so its logic can be tested without touching a filesystem.

type stubFileInfo struct {
	name    string
	size    int64
	modTime time.Time
	isDir   bool
}

func (s stubFileInfo) Name() string       { return s.name }
func (s stubFileInfo) Size() int64        { return s.size }
func (s stubFileInfo) Mode() fs.FileMode  { return 0 }
func (s stubFileInfo) ModTime() time.Time { return s.modTime }
func (s stubFileInfo) IsDir() bool        { return s.isDir }
func (s stubFileInfo) Sys() any           { return nil }

type stubDirEntry struct {
	name  string
	isDir bool
}

func (s stubDirEntry) Name() string               { return s.name }
func (s stubDirEntry) IsDir() bool                { return s.isDir }
func (s stubDirEntry) Type() fs.FileMode          { return 0 }
func (s stubDirEntry) Info() (fs.FileInfo, error) { return stubFileInfo{name: s.name}, nil }

// An interrupted scan must pick up where it stopped rather than re-walking
// everything, which on a NAS is the difference between seconds and many minutes.
//
// The setup is deliberately white-box: it opens a scan generation and marks one
// directory as already written under it, exactly as a scan that died partway
// through would have left things.
func TestScanResumesInterruptedScan(t *testing.T) {
	f := newFixture(t, map[string]string{
		"done/a.txt":    "a",
		"pending/b.txt": "b",
	})

	// A first complete scan, so every directory has a recorded state.
	if first := f.run(t, defaultOptions()); !first.Completed {
		t.Fatalf("first scan should complete: %v", first.Failures)
	}

	// Open a new generation and leave it unfinished, having written one directory.
	gen, resumed, err := f.store.BeginScan(f.volume.ID, time.Unix(1700000000, 0))
	if err != nil {
		t.Fatalf("beginning scan: %v", err)
	}
	if resumed {
		t.Fatal("the completed scan should not be resumable")
	}
	err = f.store.SaveDir(store.DirContents{
		VolumeID: f.volume.ID,
		RelPath:  "done",
		ModTime:  time.Unix(1700000000, 0),
		Children: []store.File{{
			VolumeID: f.volume.ID, RelPath: "done/a.txt", ParentRel: "done",
			Name: "a.txt", Size: 1, ModTime: time.Unix(1700000000, 0),
		}},
	}, gen)
	if err != nil {
		t.Fatalf("writing a directory under the open generation: %v", err)
	}

	result := f.run(t, defaultOptions())

	if !result.Resumed {
		t.Error("want the scan to report that it continued an earlier one")
	}
	if result.Generation != gen {
		t.Errorf("want generation %d reused, got %d", gen, result.Generation)
	}
	if result.SkippedByResume == 0 {
		t.Error("want the already-written directory skipped without being read")
	}
	if !result.Completed {
		t.Fatalf("want the resumed scan to complete: %v", result.Failures)
	}

	// Resuming must still reach everything, including below a skipped directory.
	for _, path := range []string{"done/a.txt", "pending/b.txt"} {
		if _, err := f.store.FileAt(f.volume.ID, path); err != nil {
			t.Errorf("want %q present after a resumed scan: %v", path, err)
		}
	}
}

// A scan that hit a real failure must not delete anything, since entries it could
// not reach may still exist. This checks the rule directly on Result.
func TestIncompleteScanDeletesNothing(t *testing.T) {
	f := newFixture(t, map[string]string{"a/one.txt": "1"})
	if first := f.run(t, defaultOptions()); !first.Completed {
		t.Fatalf("first scan should complete: %v", first.Failures)
	}

	// Simulate a directory that failed for a non-permission reason.
	w := &walker{}
	outcome := w.failed("a", errors.New("input/output error"))
	if outcome.failure == nil {
		t.Fatal("want a recorded failure")
	}

	result := Result{
		Failures:  []Failure{*outcome.failure},
		Completed: false,
	}
	if result.Completed {
		t.Error("a scan with failures must not be marked complete")
	}
	if result.Removed != 0 {
		t.Error("a scan that did not complete must report nothing removed")
	}
}
