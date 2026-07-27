package store

import (
	"errors"
	"path/filepath"
	"testing"
	"time"
)

// newTestStore opens a throwaway index on disk. A real file rather than
// ":memory:" so the WAL and pragma setup is exercised the same way it is in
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

// testFile builds a File in the volume root, the shape the scanner produces.
func testFile(volumeID, name string, size int64) File {
	return File{
		VolumeID:  volumeID,
		RelPath:   name,
		ParentRel: "",
		Name:      name,
		Size:      size,
		ModTime:   time.Unix(1700000000, 0),
	}
}

func TestSaveAndListChildren(t *testing.T) {
	s := newTestStore(t)
	if err := s.CreateVolume("vol-1", "media", "smb"); err != nil {
		t.Fatalf("creating volume: %v", err)
	}

	children := []File{
		testFile("vol-1", "Report_Final_v3.pdf", 1024),
		testFile("vol-1", "holiday.jpg", 2048),
	}
	if err := s.SaveChildren("vol-1", "", children, 1); err != nil {
		t.Fatalf("saving children: %v", err)
	}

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

// Saving the same directory twice must update rows in place rather than
// duplicate them, and must not add a second search-index row for the same file.
func TestSaveChildrenIsIdempotent(t *testing.T) {
	s := newTestStore(t)
	if err := s.CreateVolume("vol-1", "media", "local"); err != nil {
		t.Fatalf("creating volume: %v", err)
	}

	children := []File{testFile("vol-1", "movie.mkv", 100)}
	if err := s.SaveChildren("vol-1", "", children, 1); err != nil {
		t.Fatalf("first save: %v", err)
	}

	children[0].Size = 200
	if err := s.SaveChildren("vol-1", "", children, 2); err != nil {
		t.Fatalf("second save: %v", err)
	}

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
	if err := s.CreateVolume("vol-1", "media", "local"); err != nil {
		t.Fatalf("creating volume: %v", err)
	}
	children := []File{
		testFile("vol-1", "Report_Final_v3.pdf", 10),
		testFile("vol-1", "holiday.jpg", 20),
	}
	if err := s.SaveChildren("vol-1", "", children, 1); err != nil {
		t.Fatalf("saving children: %v", err)
	}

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
// treated as literal text instead of blowing up or matching wildly.
func TestFindByNameHandlesQuerySyntaxCharacters(t *testing.T) {
	s := newTestStore(t)
	if err := s.CreateVolume("vol-1", "media", "local"); err != nil {
		t.Fatalf("creating volume: %v", err)
	}
	if err := s.SaveChildren("vol-1", "", []File{
		testFile("vol-1", `a"b*c OR d.txt`, 10),
		testFile("vol-1", "unrelated.txt", 10),
	}, 1); err != nil {
		t.Fatalf("saving children: %v", err)
	}

	for _, query := range []string{`a"b*c`, `b*c OR d`, `100%_x`} {
		if _, _, err := s.FindByName(NameFilter{Query: query}); err != nil {
			t.Errorf("query %q should not error: %v", query, err)
		}
	}
}

func TestFindByNameReportsTruncation(t *testing.T) {
	s := newTestStore(t)
	if err := s.CreateVolume("vol-1", "media", "local"); err != nil {
		t.Fatalf("creating volume: %v", err)
	}
	var children []File
	for _, name := range []string{"aaa1.txt", "aaa2.txt", "aaa3.txt"} {
		children = append(children, testFile("vol-1", name, 10))
	}
	if err := s.SaveChildren("vol-1", "", children, 1); err != nil {
		t.Fatalf("saving children: %v", err)
	}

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
func TestTouchChildrenProtectsRowsFromCleanup(t *testing.T) {
	s := newTestStore(t)
	if err := s.CreateVolume("vol-1", "media", "nfs"); err != nil {
		t.Fatalf("creating volume: %v", err)
	}
	if err := s.SaveChildren("vol-1", "", []File{testFile("vol-1", "keep.txt", 10)}, 1); err != nil {
		t.Fatalf("saving children: %v", err)
	}

	if err := s.TouchChildren("vol-1", "", 2); err != nil {
		t.Fatalf("touching children: %v", err)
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
}

// A file that disappears from disk stops being stamped, so cleanup removes it —
// from the search index as well as the main table.
func TestDeleteStaleRemovesVanishedFiles(t *testing.T) {
	s := newTestStore(t)
	if err := s.CreateVolume("vol-1", "media", "nfs"); err != nil {
		t.Fatalf("creating volume: %v", err)
	}
	if err := s.SaveChildren("vol-1", "", []File{
		testFile("vol-1", "gone.txt", 10),
		testFile("vol-1", "stays.txt", 10),
	}, 1); err != nil {
		t.Fatalf("saving children: %v", err)
	}

	// Second scan sees only one of the two files.
	if err := s.SaveChildren("vol-1", "", []File{testFile("vol-1", "stays.txt", 10)}, 2); err != nil {
		t.Fatalf("second save: %v", err)
	}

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
		if err := s.CreateVolume(v.id, v.label, "smb"); err != nil {
			t.Fatalf("creating volume %s: %v", v.label, err)
		}
		if err := s.SaveChildren(v.id, "", []File{testFile(v.id, "data.bin", 10)}, 1); err != nil {
			t.Fatalf("saving children for %s: %v", v.label, err)
		}
	}

	// vol-1 gets a fresh scan; vol-2 was never reachable.
	if err := s.SaveChildren("vol-1", "", []File{testFile("vol-1", "data.bin", 10)}, 2); err != nil {
		t.Fatalf("rescanning vol-1: %v", err)
	}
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
	if err := s.CreateVolume("vol-1", "media", "nfs"); err != nil {
		t.Fatalf("creating volume: %v", err)
	}
	now := time.Unix(1700000000, 0)

	first, resumed, err := s.BeginScan("vol-1", now)
	if err != nil {
		t.Fatalf("first BeginScan: %v", err)
	}
	if first != 1 || resumed {
		t.Fatalf("want generation 1 and resumed=false, got %d and %v", first, resumed)
	}

	// The scan never completed, so the next attempt picks up where it left off.
	second, resumed, err := s.BeginScan("vol-1", now)
	if err != nil {
		t.Fatalf("second BeginScan: %v", err)
	}
	if second != first || !resumed {
		t.Fatalf("want to resume generation %d, got %d and resumed=%v", first, second, resumed)
	}

	if err := s.CompleteScan("vol-1", first, now); err != nil {
		t.Fatalf("completing scan: %v", err)
	}

	third, resumed, err := s.BeginScan("vol-1", now)
	if err != nil {
		t.Fatalf("third BeginScan: %v", err)
	}
	if third != first+1 || resumed {
		t.Fatalf("want a fresh generation %d, got %d and resumed=%v", first+1, third, resumed)
	}
}

func TestDeleteVolumeRemovesEverything(t *testing.T) {
	s := newTestStore(t)
	if err := s.CreateVolume("vol-1", "media", "smb"); err != nil {
		t.Fatalf("creating volume: %v", err)
	}
	if err := s.SaveMount(Mount{
		VolumeID: "vol-1", Host: "laptop", OS: "darwin",
		Path: "/Volumes/media", SeenAt: time.Unix(1700000000, 0),
	}); err != nil {
		t.Fatalf("saving mount: %v", err)
	}
	if err := s.SaveChildren("vol-1", "", []File{testFile("vol-1", "movie.mkv", 10)}, 1); err != nil {
		t.Fatalf("saving children: %v", err)
	}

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
	if err := s.CreateVolume("vol-1", "media", "smb"); err != nil {
		t.Fatalf("creating volume: %v", err)
	}
	if _, err := s.MountFor("vol-1", "laptop", "darwin"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("want ErrNotFound before any mount is saved, got %v", err)
	}

	for _, path := range []string{"/Volumes/media", "/Volumes/media-1"} {
		if err := s.SaveMount(Mount{
			VolumeID: "vol-1", Host: "laptop", OS: "darwin",
			Path: path, SeenAt: time.Unix(1700000000, 0),
		}); err != nil {
			t.Fatalf("saving mount %s: %v", path, err)
		}
	}

	// A remount at a different path updates the existing row instead of adding
	// a second one, which is what macOS does when a share reconnects.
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
