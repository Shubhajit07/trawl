package store

import (
	"path/filepath"
	"testing"
	"time"
)

// newStoreAt opens an index at a specific path so it can be merged from later.
func newStoreAt(t *testing.T, path string) *Store {
	t.Helper()
	s, err := Open(path)
	if err != nil {
		t.Fatalf("opening index at %s: %v", path, err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

// completedScan records a volume as having been cleanly scanned at the given
// time, which is what merge uses to decide which side is newer.
func completedScan(t *testing.T, s *Store, volumeID string, at time.Time) {
	t.Helper()
	gen, _, err := s.BeginScan(volumeID, at)
	if err != nil {
		t.Fatalf("beginning scan: %v", err)
	}
	if err := s.CompleteScan(volumeID, gen, at); err != nil {
		t.Fatalf("completing scan: %v", err)
	}
}

func TestMergeAddsVolumeFromAnotherIndex(t *testing.T) {
	dir := t.TempDir()

	remotePath := filepath.Join(dir, "remote.db")
	remote := newStoreAt(t, remotePath)
	newTestVolume(t, remote, "vol-nas", "nas", "smb")
	saveRoot(t, remote, "vol-nas", 1, testFile("vol-nas", "movie.mkv", 500))
	completedScan(t, remote, "vol-nas", testTime)
	if err := remote.Close(); err != nil {
		t.Fatalf("closing remote index: %v", err)
	}

	local := newStoreAt(t, filepath.Join(dir, "local.db"))

	stats, err := local.Merge(remotePath)
	if err != nil {
		t.Fatalf("merging: %v", err)
	}
	if len(stats.VolumesAdded) != 1 || stats.VolumesAdded[0] != "nas" {
		t.Errorf("want the nas volume added, got %+v", stats)
	}
	if stats.FilesCopied != 2 {
		// The volume root plus one file.
		t.Errorf("want 2 entries copied, got %d", stats.FilesCopied)
	}

	// The merged entries must be searchable, which means the search index was
	// rebuilt with the new local row ids.
	hits, _, err := local.FindByName(NameFilter{Query: "movie"})
	if err != nil {
		t.Fatalf("searching merged index: %v", err)
	}
	if len(hits) != 1 {
		t.Fatalf("want the merged file searchable, got %v", names(hits))
	}
	if hits[0].VolumeID != "vol-nas" {
		t.Errorf("want the original volume id preserved, got %q", hits[0].VolumeID)
	}
}

// Merging must replace entries rather than combine them, or a file one side
// knows was deleted would come back.
func TestMergeReplacesEntriesWithNewerScan(t *testing.T) {
	dir := t.TempDir()

	remotePath := filepath.Join(dir, "remote.db")
	remote := newStoreAt(t, remotePath)
	newTestVolume(t, remote, "vol-nas", "nas", "smb")
	saveRoot(t, remote, "vol-nas", 1, testFile("vol-nas", "kept.mkv", 100))
	completedScan(t, remote, "vol-nas", testTime.Add(time.Hour)) // newer
	remote.Close()

	local := newStoreAt(t, filepath.Join(dir, "local.db"))
	newTestVolume(t, local, "vol-nas", "nas", "smb")
	saveRoot(t, local, "vol-nas", 1,
		testFile("vol-nas", "kept.mkv", 100),
		testFile("vol-nas", "deleted-remotely.mkv", 100),
	)
	completedScan(t, local, "vol-nas", testTime) // older

	stats, err := local.Merge(remotePath)
	if err != nil {
		t.Fatalf("merging: %v", err)
	}
	if len(stats.VolumesUpdated) != 1 {
		t.Errorf("want the volume updated, got %+v", stats)
	}

	hits, _, err := local.FindByName(NameFilter{Query: "deleted-remotely"})
	if err != nil {
		t.Fatalf("searching: %v", err)
	}
	if len(hits) != 0 {
		t.Error("want the stale entry replaced, not merged back in")
	}
	if _, err := local.FileAt("vol-nas", "kept.mkv"); err != nil {
		t.Errorf("want the surviving entry present: %v", err)
	}
}

// The older side must not overwrite the newer one.
func TestMergeSkipsOlderScan(t *testing.T) {
	dir := t.TempDir()

	remotePath := filepath.Join(dir, "remote.db")
	remote := newStoreAt(t, remotePath)
	newTestVolume(t, remote, "vol-nas", "nas", "smb")
	saveRoot(t, remote, "vol-nas", 1, testFile("vol-nas", "old.mkv", 100))
	completedScan(t, remote, "vol-nas", testTime) // older
	remote.Close()

	local := newStoreAt(t, filepath.Join(dir, "local.db"))
	newTestVolume(t, local, "vol-nas", "nas", "smb")
	saveRoot(t, local, "vol-nas", 1, testFile("vol-nas", "current.mkv", 100))
	completedScan(t, local, "vol-nas", testTime.Add(time.Hour)) // newer

	stats, err := local.Merge(remotePath)
	if err != nil {
		t.Fatalf("merging: %v", err)
	}
	if len(stats.VolumesSkipped) != 1 {
		t.Errorf("want the older volume skipped, got %+v", stats)
	}
	if _, err := local.FileAt("vol-nas", "current.mkv"); err != nil {
		t.Errorf("want the newer local entry untouched: %v", err)
	}
}

// Two genuinely different volumes sharing a label cannot both be stored, since
// labels are unique. The merge must say so rather than fail or silently rename.
func TestMergeReportsLabelConflict(t *testing.T) {
	dir := t.TempDir()

	remotePath := filepath.Join(dir, "remote.db")
	remote := newStoreAt(t, remotePath)
	newTestVolume(t, remote, "vol-a", "media", "smb")
	saveRoot(t, remote, "vol-a", 1, testFile("vol-a", "theirs.mkv", 100))
	completedScan(t, remote, "vol-a", testTime)
	remote.Close()

	local := newStoreAt(t, filepath.Join(dir, "local.db"))
	newTestVolume(t, local, "vol-b", "media", "nfs") // same label, different volume
	saveRoot(t, local, "vol-b", 1, testFile("vol-b", "mine.mkv", 100))

	stats, err := local.Merge(remotePath)
	if err != nil {
		t.Fatalf("merging should not fail on a label clash: %v", err)
	}
	if len(stats.VolumesSkipped) != 1 {
		t.Fatalf("want the clashing volume skipped, got %+v", stats)
	}
	if _, err := local.FileAt("vol-b", "mine.mkv"); err != nil {
		t.Errorf("want the local volume untouched: %v", err)
	}
}

func TestMergeCopiesMountsFromOtherHosts(t *testing.T) {
	dir := t.TempDir()

	remotePath := filepath.Join(dir, "remote.db")
	remote := newStoreAt(t, remotePath)
	newTestVolume(t, remote, "vol-nas", "nas", "smb")
	if err := remote.SaveMount(Mount{
		VolumeID: "vol-nas", Host: "desktop", OS: "linux",
		Path: "/mnt/nas", SeenAt: testTime,
	}); err != nil {
		t.Fatalf("saving mount: %v", err)
	}
	saveRoot(t, remote, "vol-nas", 1, testFile("vol-nas", "movie.mkv", 100))
	completedScan(t, remote, "vol-nas", testTime)
	remote.Close()

	local := newStoreAt(t, filepath.Join(dir, "local.db"))
	if _, err := local.Merge(remotePath); err != nil {
		t.Fatalf("merging: %v", err)
	}

	mount, err := local.MountFor("vol-nas", "desktop", "linux")
	if err != nil {
		t.Fatalf("want the other host's mount recorded: %v", err)
	}
	if mount.Path != "/mnt/nas" {
		t.Errorf("want /mnt/nas, got %q", mount.Path)
	}
}

func TestMergeRejectsMissingFile(t *testing.T) {
	local := newStoreAt(t, filepath.Join(t.TempDir(), "local.db"))

	if _, err := local.Merge(filepath.Join(t.TempDir(), "nope.db")); err == nil {
		t.Error("want an error when the index to merge does not exist")
	}
}

// The connection must be left clean, so ordinary queries still work afterwards.
func TestMergeDetachesAfterwards(t *testing.T) {
	dir := t.TempDir()

	remotePath := filepath.Join(dir, "remote.db")
	remote := newStoreAt(t, remotePath)
	newTestVolume(t, remote, "vol-nas", "nas", "smb")
	completedScan(t, remote, "vol-nas", testTime)
	remote.Close()

	local := newStoreAt(t, filepath.Join(dir, "local.db"))
	if _, err := local.Merge(remotePath); err != nil {
		t.Fatalf("merging: %v", err)
	}
	// A second merge would fail with "database incoming is already in use" if the
	// first had not detached.
	if _, err := local.Merge(remotePath); err != nil {
		t.Fatalf("second merge failed, so the first did not detach: %v", err)
	}
	if _, err := local.ListVolumes(); err != nil {
		t.Fatalf("ordinary queries broken after merge: %v", err)
	}
}
