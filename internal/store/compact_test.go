package store

import (
	"fmt"
	"path/filepath"
	"testing"
)

// Compact must leave the index fully usable: the point of it is reclaiming
// space, not trading correctness for it.
func TestCompactPreservesData(t *testing.T) {
	path := filepath.Join(t.TempDir(), "index.db")
	s := newStoreAt(t, path)
	newTestVolume(t, s, "vol-1", "media", "smb")

	// Enough entries that the search index has real content, then churn them so
	// it accumulates the deleted-row tombstones compaction exists to clear.
	var keep []File
	for i := 0; i < 500; i++ {
		keep = append(keep, testFile("vol-1", fmt.Sprintf("keep-%03d-Report_Final.mkv", i), 1000))
	}
	var churn []File
	for i := 0; i < 500; i++ {
		churn = append(churn, testFile("vol-1", fmt.Sprintf("churn-%03d-Report_Final.mkv", i), 1000))
	}

	saveRoot(t, s, "vol-1", 1, append(append([]File{}, keep...), churn...)...)
	saveRoot(t, s, "vol-1", 2, keep...) // churn entries vanish
	if _, err := s.DeleteStale("vol-1", 2); err != nil {
		t.Fatalf("cleaning up: %v", err)
	}

	stats, err := s.Compact(path)
	if err != nil {
		t.Fatalf("compacting: %v", err)
	}
	if stats.BeforeBytes == 0 || stats.AfterBytes == 0 {
		t.Errorf("want both sizes measured, got %+v", stats)
	}
	if stats.Reclaimed() < 0 {
		t.Errorf("reclaimed should never be negative, got %d", stats.Reclaimed())
	}

	// Everything that should still be there, is — and is still searchable, which
	// proves the rebuilt search index still points at the right rows.
	count, err := s.EntryCount()
	if err != nil {
		t.Fatalf("counting entries: %v", err)
	}
	if want := int64(len(keep) + 1); count != want { // + the volume root
		t.Errorf("want %d entries after compaction, got %d", want, count)
	}

	hits, _, err := s.FindByName(NameFilter{Query: "keep-250", Limit: 10})
	if err != nil {
		t.Fatalf("searching after compaction: %v", err)
	}
	if len(hits) != 1 {
		t.Fatalf("want the surviving entry searchable, got %v", names(hits))
	}

	// And the deleted ones stay gone rather than reappearing from a stale segment.
	gone, _, err := s.FindByName(NameFilter{Query: "churn-", Limit: 10})
	if err != nil {
		t.Fatalf("searching after compaction: %v", err)
	}
	if len(gone) != 0 {
		t.Errorf("want deleted entries to stay gone, got %v", names(gone))
	}
}

// Writing must still work after a VACUUM, which rewrites the whole file.
func TestCompactLeavesIndexWritable(t *testing.T) {
	path := filepath.Join(t.TempDir(), "index.db")
	s := newStoreAt(t, path)
	newTestVolume(t, s, "vol-1", "media", "smb")
	saveRoot(t, s, "vol-1", 1, testFile("vol-1", "before.mkv", 100))

	if _, err := s.Compact(path); err != nil {
		t.Fatalf("compacting: %v", err)
	}

	saveRoot(t, s, "vol-1", 2, testFile("vol-1", "after.mkv", 100))
	hits, _, err := s.FindByName(NameFilter{Query: "after"})
	if err != nil {
		t.Fatalf("searching: %v", err)
	}
	if len(hits) != 1 {
		t.Errorf("want writes to work after compaction, got %v", names(hits))
	}
}

func TestEntryCount(t *testing.T) {
	s := newTestStore(t)
	count, err := s.EntryCount()
	if err != nil {
		t.Fatalf("counting an empty index: %v", err)
	}
	if count != 0 {
		t.Errorf("want 0 for an empty index, got %d", count)
	}

	newTestVolume(t, s, "vol-1", "media", "smb")
	saveRoot(t, s, "vol-1", 1,
		testFile("vol-1", "a.mkv", 1),
		testFile("vol-1", "b.mkv", 1),
	)
	if count, err = s.EntryCount(); err != nil {
		t.Fatalf("counting: %v", err)
	}
	if want := int64(3); count != want { // two files plus the volume root
		t.Errorf("want %d, got %d", want, count)
	}
}
