package store

import (
	"errors"
	"path/filepath"
	"testing"
	"time"
)

var testTime = time.Unix(1700000000, 0)

// newTestStore opens a throwaway index on disk. A real file rather than
// ":memory:", so the WAL and pragma setup is exercised the same way it is in
// production.
func newTestStore(t *testing.T) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "index.db"))
	if err != nil {
		t.Fatalf("opening test index: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

// newTestVolume creates a volume and fails the test if it cannot.
func newTestVolume(t *testing.T, s *Store, id, label, kind string) {
	t.Helper()
	if err := s.CreateVolume(id, label, kind); err != nil {
		t.Fatalf("creating volume %q: %v", label, err)
	}
}

// saveRoot writes children into a volume's root directory, which is the shape
// most of these tests need.
func saveRoot(t *testing.T, s *Store, volumeID string, gen int64, children ...File) {
	t.Helper()
	err := s.SaveDir(DirContents{
		VolumeID: volumeID,
		RelPath:  "",
		ModTime:  testTime,
		Children: children,
	}, gen)
	if err != nil {
		t.Fatalf("saving root of %s at generation %d: %v", volumeID, gen, err)
	}
}

// testFile builds a File in the volume root, the shape the scanner produces.
func testFile(volumeID, name string, size int64) File {
	return File{
		VolumeID:  volumeID,
		RelPath:   name,
		ParentRel: "",
		Name:      name,
		Size:      size,
		ModTime:   testTime,
	}
}

func TestSaveAndListChildren(t *testing.T) {
	s := newTestStore(t)
	newTestVolume(t, s, "vol-1", "media", "smb")

	saveRoot(t, s, "vol-1", 1,
		testFile("vol-1", "Report_Final_v3.pdf", 1024),
		testFile("vol-1", "holiday.jpg", 2048),
	)

	got, err := s.ChildrenOf("vol-1", "")
	if err != nil {
		t.Fatalf("listing children: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("want 2 children, got %d", len(got))
	}
	for _, f := range got {
		if f.ScanGen != 1 {
			t.Errorf("%s: want generation 1, got %d", f.Name, f.ScanGen)
		}
	}
}

// The volume root has no parent to record it, so SaveDir must write the
// directory's own row as well as its children.
func TestSaveDirRecordsTheDirectoryItself(t *testing.T) {
	s := newTestStore(t)
	newTestVolume(t, s, "vol-1", "media", "smb")

	saveRoot(t, s, "vol-1", 1, testFile("vol-1", "movie.mkv", 10))

	root, err := s.FileAt("vol-1", "")
	if err != nil {
		t.Fatalf("loading root row: %v", err)
	}
	if !root.IsDir {
		t.Error("want the root recorded as a directory")
	}
	if !root.ModTime.Equal(testTime) {
		t.Errorf("want root mtime %v, got %v", testTime, root.ModTime)
	}
	if root.DoneGen != 1 {
		t.Errorf("want root marked done at generation 1, got %d", root.DoneGen)
	}
}

func TestFileAtReportsMissingEntries(t *testing.T) {
	s := newTestStore(t)
	newTestVolume(t, s, "vol-1", "media", "smb")

	if _, err := s.FileAt("vol-1", "nope.txt"); !errors.Is(err, ErrNotFound) {
		t.Errorf("want ErrNotFound, got %v", err)
	}
}

// Saving the same directory twice must update rows in place rather than
// duplicate them, and must not add a second search-index row for the same file.
func TestSaveDirIsIdempotent(t *testing.T) {
	s := newTestStore(t)
	newTestVolume(t, s, "vol-1", "media", "local")

	saveRoot(t, s, "vol-1", 1, testFile("vol-1", "movie.mkv", 100))

	grown := testFile("vol-1", "movie.mkv", 200)
	saveRoot(t, s, "vol-1", 2, grown)

	got, err := s.ChildrenOf("vol-1", "")
	if err != nil {
		t.Fatalf("listing children: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("want 1 child after re-save, got %d", len(got))
	}
	if got[0].Size != 200 {
		t.Errorf("want updated size 200, got %d", got[0].Size)
	}

	hits, _, err := s.FindByName(NameFilter{Query: "movie"})
	if err != nil {
		t.Fatalf("searching: %v", err)
	}
	if len(hits) != 1 {
		t.Fatalf("want 1 search hit, got %d (duplicate search-index rows?)", len(hits))
	}
}

func TestFindByNameUsesSubstringMatching(t *testing.T) {
	s := newTestStore(t)
	newTestVolume(t, s, "vol-1", "media", "local")
	saveRoot(t, s, "vol-1", 1,
		testFile("vol-1", "Report_Final_v3.pdf", 10),
		testFile("vol-1", "holiday.jpg", 20),
	)

	cases := []struct {
		name  string
		query string
		want  string
	}{
		{"substring from the middle", "ort_fin", "Report_Final_v3.pdf"},
		{"different case", "REPORT", "Report_Final_v3.pdf"},
		{"short query falls back to LIKE", "ho", "holiday.jpg"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			hits, _, err := s.FindByName(NameFilter{Query: tc.query})
			if err != nil {
				t.Fatalf("searching %q: %v", tc.query, err)
			}
			if len(hits) != 1 || hits[0].Name != tc.want {
				t.Fatalf("query %q: want [%s], got %v", tc.query, tc.want, names(hits))
			}
		})
	}
}

// FTS5 has its own operator syntax. Input containing those characters must be
// treated as literal text instead of erroring or matching wildly.
func TestFindByNameHandlesQuerySyntaxCharacters(t *testing.T) {
	s := newTestStore(t)
	newTestVolume(t, s, "vol-1", "media", "local")
	saveRoot(t, s, "vol-1", 1,
		testFile("vol-1", `a"b*c OR d.txt`, 10),
		testFile("vol-1", "unrelated.txt", 10),
	)

	for _, query := range []string{`a"b*c`, `b*c OR d`, `100%_x`, `^caret`, `col:on`} {
		if _, _, err := s.FindByName(NameFilter{Query: query}); err != nil {
			t.Errorf("query %q should not error: %v", query, err)
		}
	}
}

func TestFindByNameFilters(t *testing.T) {
	s := newTestStore(t)
	newTestVolume(t, s, "vol-1", "media", "local")

	big := testFile("vol-1", "big.mkv", 5_000_000)
	small := testFile("vol-1", "small.mkv", 100)
	doc := testFile("vol-1", "notes.txt", 100)
	old := testFile("vol-1", "ancient.mkv", 100)
	old.ModTime = testTime.Add(-1000 * time.Hour)
	saveRoot(t, s, "vol-1", 1, big, small, doc, old)

	cases := []struct {
		name   string
		filter NameFilter
		want   []string
	}{
		{
			name:   "by extension",
			filter: NameFilter{Extensions: []string{"txt"}},
			want:   []string{"notes.txt"},
		},
		{
			name:   "by minimum size",
			filter: NameFilter{MinSize: 1_000_000},
			want:   []string{"big.mkv"},
		},
		{
			name:   "by modification time",
			filter: NameFilter{Extensions: []string{".mkv"}, ModifiedBefore: testTime.Add(-time.Hour)},
			want:   []string{"ancient.mkv"},
		},
		{
			name:   "directories only excludes every file",
			filter: NameFilter{OnlyDirs: true},
			want:   nil,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			hits, _, err := s.FindByName(tc.filter)
			if err != nil {
				t.Fatalf("searching: %v", err)
			}
			if len(hits) != len(tc.want) {
				t.Fatalf("want %v, got %v", tc.want, names(hits))
			}
			for i, want := range tc.want {
				if hits[i].Name != want {
					t.Fatalf("want %v, got %v", tc.want, names(hits))
				}
			}
		})
	}
}

func TestFindByNameReportsTruncation(t *testing.T) {
	s := newTestStore(t)
	newTestVolume(t, s, "vol-1", "media", "local")
	saveRoot(t, s, "vol-1", 1,
		testFile("vol-1", "aaa1.txt", 10),
		testFile("vol-1", "aaa2.txt", 10),
		testFile("vol-1", "aaa3.txt", 10),
	)

	hits, truncated, err := s.FindByName(NameFilter{Query: "aaa", Limit: 2})
	if err != nil {
		t.Fatalf("searching: %v", err)
	}
	if len(hits) != 2 {
		t.Errorf("want 2 hits at the cap, got %d", len(hits))
	}
	if !truncated {
		t.Error("want truncated = true when the candidate cap is reached")
	}

	if _, truncated, err = s.FindByName(NameFilter{Query: "aaa", Limit: 10}); err != nil {
		t.Fatalf("searching: %v", err)
	}
	if truncated {
		t.Error("want truncated = false when everything fits")
	}
}

// The fast path bumps generations without rewriting rows. If it failed to do so,
// DeleteStale would delete files that still exist.
func TestTouchDirProtectsRowsFromCleanup(t *testing.T) {
	s := newTestStore(t)
	newTestVolume(t, s, "vol-1", "media", "nfs")
	saveRoot(t, s, "vol-1", 1, testFile("vol-1", "keep.txt", 10))

	if err := s.TouchDir("vol-1", "", 2); err != nil {
		t.Fatalf("touching directory: %v", err)
	}

	removed, err := s.DeleteStale("vol-1", 2)
	if err != nil {
		t.Fatalf("cleaning up: %v", err)
	}
	if removed != 0 {
		t.Errorf("want 0 rows removed, got %d", removed)
	}
	got, err := s.ChildrenOf("vol-1", "")
	if err != nil {
		t.Fatalf("listing children: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("want the touched row to survive, got %d rows", len(got))
	}

	// The directory's own row must be stamped too, or the root would be
	// collected on the next cleanup.
	root, err := s.FileAt("vol-1", "")
	if err != nil {
		t.Fatalf("loading root: %v", err)
	}
	if root.ScanGen != 2 || root.DoneGen != 2 {
		t.Errorf("want root at generation 2, got scan_gen %d done_gen %d", root.ScanGen, root.DoneGen)
	}
}

// A file that disappears from disk stops being stamped, so cleanup removes it —
// from the search index as well as the main table.
func TestDeleteStaleRemovesVanishedFiles(t *testing.T) {
	s := newTestStore(t)
	newTestVolume(t, s, "vol-1", "media", "nfs")
	saveRoot(t, s, "vol-1", 1,
		testFile("vol-1", "gone.txt", 10),
		testFile("vol-1", "stays.txt", 10),
	)

	// The second scan sees only one of the two files.
	saveRoot(t, s, "vol-1", 2, testFile("vol-1", "stays.txt", 10))

	removed, err := s.DeleteStale("vol-1", 2)
	if err != nil {
		t.Fatalf("cleaning up: %v", err)
	}
	if removed != 1 {
		t.Errorf("want 1 row removed, got %d", removed)
	}

	hits, _, err := s.FindByName(NameFilter{Query: "gone"})
	if err != nil {
		t.Fatalf("searching: %v", err)
	}
	if len(hits) != 0 {
		t.Errorf("want the search index cleaned too, still found %v", names(hits))
	}
}

// Cleanup must never reach across volumes: an offline NAS keeps its rows while
// another volume is rescanned.
func TestDeleteStaleIsScopedToOneVolume(t *testing.T) {
	s := newTestStore(t)
	for _, v := range []struct{ id, label string }{{"vol-1", "media"}, {"vol-2", "backup"}} {
		newTestVolume(t, s, v.id, v.label, "smb")
		saveRoot(t, s, v.id, 1, testFile(v.id, "data.bin", 10))
	}

	// vol-1 gets a fresh scan; vol-2 was never reachable.
	saveRoot(t, s, "vol-1", 2, testFile("vol-1", "data.bin", 10))
	if _, err := s.DeleteStale("vol-1", 2); err != nil {
		t.Fatalf("cleaning up vol-1: %v", err)
	}

	offline, err := s.ChildrenOf("vol-2", "")
	if err != nil {
		t.Fatalf("listing vol-2: %v", err)
	}
	if len(offline) != 1 {
		t.Fatalf("offline volume lost its rows: want 1, got %d", len(offline))
	}
}

func TestBeginScanResumesAnUnfinishedScan(t *testing.T) {
	s := newTestStore(t)
	newTestVolume(t, s, "vol-1", "media", "nfs")

	first, resumed, err := s.BeginScan("vol-1", testTime)
	if err != nil {
		t.Fatalf("first BeginScan: %v", err)
	}
	if first != 1 || resumed {
		t.Fatalf("want generation 1 and resumed=false, got %d and %v", first, resumed)
	}

	// The scan never completed, so the next attempt picks up where it left off.
	second, resumed, err := s.BeginScan("vol-1", testTime)
	if err != nil {
		t.Fatalf("second BeginScan: %v", err)
	}
	if second != first || !resumed {
		t.Fatalf("want to resume generation %d, got %d and resumed=%v", first, second, resumed)
	}

	if err := s.CompleteScan("vol-1", first, testTime); err != nil {
		t.Fatalf("completing scan: %v", err)
	}

	third, resumed, err := s.BeginScan("vol-1", testTime)
	if err != nil {
		t.Fatalf("third BeginScan: %v", err)
	}
	if third != first+1 || resumed {
		t.Fatalf("want a fresh generation %d, got %d and resumed=%v", first+1, third, resumed)
	}
}

func TestCompleteScanRecordsCleanScanTime(t *testing.T) {
	s := newTestStore(t)
	newTestVolume(t, s, "vol-1", "media", "nfs")

	gen, _, err := s.BeginScan("vol-1", testTime)
	if err != nil {
		t.Fatalf("beginning scan: %v", err)
	}

	before, err := s.VolumeByID("vol-1")
	if err != nil {
		t.Fatalf("loading volume: %v", err)
	}
	if !before.LastCleanScan.IsZero() {
		t.Error("want no clean scan recorded before completion")
	}

	if err := s.CompleteScan("vol-1", gen, testTime); err != nil {
		t.Fatalf("completing scan: %v", err)
	}
	after, err := s.VolumeByID("vol-1")
	if err != nil {
		t.Fatalf("loading volume: %v", err)
	}
	if after.LastCleanScan.IsZero() {
		t.Error("want a clean scan time after completion")
	}
}

func TestSameSizeFilesGroupsCandidates(t *testing.T) {
	s := newTestStore(t)
	newTestVolume(t, s, "vol-1", "media", "local")
	saveRoot(t, s, "vol-1", 1,
		testFile("vol-1", "a.bin", 1000),
		testFile("vol-1", "b.bin", 1000),
		testFile("vol-1", "unique.bin", 2000),
		testFile("vol-1", "tiny-a.bin", 5),
		testFile("vol-1", "tiny-b.bin", 5),
	)

	got, err := s.SameSizeFiles(nil, 100)
	if err != nil {
		t.Fatalf("finding same-size files: %v", err)
	}
	// Only a.bin and b.bin qualify: unique.bin has no partner, and the tiny
	// pair is below the minimum size.
	if len(got) != 2 {
		t.Fatalf("want 2 candidates, got %v", names(got))
	}
	for _, f := range got {
		if f.Size != 1000 {
			t.Errorf("unexpected candidate %s of size %d", f.Name, f.Size)
		}
	}
}

func TestExtensionTotals(t *testing.T) {
	s := newTestStore(t)
	newTestVolume(t, s, "vol-1", "media", "local")
	saveRoot(t, s, "vol-1", 1,
		testFile("vol-1", "a.MKV", 100),
		testFile("vol-1", "b.mkv", 200),
		testFile("vol-1", "README", 5),
	)

	totals, err := s.ExtensionTotals(nil)
	if err != nil {
		t.Fatalf("totalling extensions: %v", err)
	}

	byExt := make(map[string]ExtensionTotal)
	for _, entry := range totals {
		byExt[entry.Extension] = entry
	}
	if got := byExt[".mkv"]; got.Count != 2 || got.Bytes != 300 {
		t.Errorf("want .mkv to fold case and total 2 files / 300 bytes, got %+v", got)
	}
	if got := byExt["(none)"]; got.Count != 1 {
		t.Errorf("want extensionless files counted, got %+v", got)
	}
}

func TestDeleteVolumeRemovesEverything(t *testing.T) {
	s := newTestStore(t)
	newTestVolume(t, s, "vol-1", "media", "smb")
	if err := s.SaveMount(Mount{
		VolumeID: "vol-1", Host: "laptop", OS: "darwin",
		Path: "/Volumes/media", SeenAt: testTime,
	}); err != nil {
		t.Fatalf("saving mount: %v", err)
	}
	saveRoot(t, s, "vol-1", 1, testFile("vol-1", "movie.mkv", 10))

	if err := s.DeleteVolume("vol-1"); err != nil {
		t.Fatalf("deleting volume: %v", err)
	}

	if _, err := s.VolumeByLabel("media"); !errors.Is(err, ErrNotFound) {
		t.Errorf("want ErrNotFound after delete, got %v", err)
	}
	got, err := s.ChildrenOf("vol-1", "")
	if err != nil {
		t.Fatalf("listing children: %v", err)
	}
	if len(got) != 0 {
		t.Errorf("want file rows cascaded away, got %d", len(got))
	}
	hits, _, err := s.FindByName(NameFilter{Query: "movie"})
	if err != nil {
		t.Fatalf("searching: %v", err)
	}
	if len(hits) != 0 {
		t.Errorf("want search index cleaned, got %v", names(hits))
	}
}

func TestMountRoundTrip(t *testing.T) {
	s := newTestStore(t)
	newTestVolume(t, s, "vol-1", "media", "smb")

	if _, err := s.MountFor("vol-1", "laptop", "darwin"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("want ErrNotFound before any mount is saved, got %v", err)
	}

	for _, path := range []string{"/Volumes/media", "/Volumes/media-1"} {
		if err := s.SaveMount(Mount{
			VolumeID: "vol-1", Host: "laptop", OS: "darwin",
			Path: path, SeenAt: testTime,
		}); err != nil {
			t.Fatalf("saving mount %s: %v", path, err)
		}
	}

	// A remount at a different path updates the existing row instead of adding a
	// second one, which is what macOS does when a share reconnects.
	got, err := s.MountFor("vol-1", "laptop", "darwin")
	if err != nil {
		t.Fatalf("loading mount: %v", err)
	}
	if got.Path != "/Volumes/media-1" {
		t.Errorf("want the latest mount path, got %s", got.Path)
	}
}

func names(files []File) []string {
	out := make([]string, len(files))
	for i, f := range files {
		out[i] = f.Name
	}
	return out
}

// The subsequence fallback matches characters in order, which is how a query
// typed without spaces still finds a name that has them.
func TestFindByNameSubsequence(t *testing.T) {
	s := newTestStore(t)
	newTestVolume(t, s, "vol-1", "media", "local")
	saveRoot(t, s, "vol-1", 1,
		testFile("vol-1", "hot fuzz.mkv", 10),
		testFile("vol-1", "unrelated.txt", 10),
	)

	cases := []struct {
		name  string
		query string
		want  int
	}{
		{"characters in order across a space", "hotfuzz", 1},
		{"already a substring", "hot", 1},
		{"wrong order", "fuzzhot", 0},
		{"missing character", "hotfuzzx", 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			hits, _, err := s.FindByName(NameFilter{NameSubsequence: tc.query})
			if err != nil {
				t.Fatalf("searching %q: %v", tc.query, err)
			}
			if len(hits) != tc.want {
				t.Errorf("query %q: want %d hits, got %v", tc.query, tc.want, names(hits))
			}
		})
	}
}

// A subsequence query is built from user input, so LIKE wildcards inside it must
// not become wildcards.
func TestFindByNameSubsequenceEscapesWildcards(t *testing.T) {
	s := newTestStore(t)
	newTestVolume(t, s, "vol-1", "media", "local")
	saveRoot(t, s, "vol-1", 1, testFile("vol-1", "abc.txt", 10))

	// "%" would match anything if it were not escaped.
	hits, _, err := s.FindByName(NameFilter{NameSubsequence: "%%%"})
	if err != nil {
		t.Fatalf("searching: %v", err)
	}
	if len(hits) != 0 {
		t.Errorf("want literal %% characters, not wildcards, got %v", names(hits))
	}
}

func TestSubsequencePattern(t *testing.T) {
	if got := subsequencePattern("hot"); got != "%h%o%t%" {
		t.Errorf("want %%h%%o%%t%%, got %q", got)
	}
	// Multi-byte characters must stay whole.
	if got := subsequencePattern("日本"); got != "%日%本%" {
		t.Errorf("want each rune kept whole, got %q", got)
	}
}
