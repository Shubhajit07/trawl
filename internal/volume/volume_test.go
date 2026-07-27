package volume

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"trawl/internal/store"
)

func newTestStore(t *testing.T) *store.Store {
	t.Helper()
	s, err := store.Open(filepath.Join(t.TempDir(), "index.db"))
	if err != nil {
		t.Fatalf("opening test index: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func TestToRelAndBack(t *testing.T) {
	mount := filepath.Join("/mnt", "media")

	cases := []struct {
		name    string
		abs     string
		wantRel string
	}{
		{"volume root", mount, ""},
		{"direct child", filepath.Join(mount, "movie.mkv"), "movie.mkv"},
		{"nested", filepath.Join(mount, "movies", "action", "x.mkv"), "movies/action/x.mkv"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rel, err := ToRel(mount, tc.abs)
			if err != nil {
				t.Fatalf("ToRel(%s): %v", tc.abs, err)
			}
			if rel != tc.wantRel {
				t.Fatalf("want rel %q, got %q", tc.wantRel, rel)
			}
			if back := ToAbs(mount, rel); back != tc.abs {
				t.Fatalf("round trip: want %q, got %q", tc.abs, back)
			}
		})
	}
}

// Stored paths always use forward slashes so an index is portable between
// operating systems, but the native path handed to the OS must use the local
// separator.
func TestToAbsUsesNativeSeparators(t *testing.T) {
	got := ToAbs(filepath.Join("/mnt", "media"), "movies/action/x.mkv")
	want := filepath.Join("/mnt", "media", "movies", "action", "x.mkv")
	if got != want {
		t.Errorf("want %q, got %q", want, got)
	}
	if runtime.GOOS == "windows" && filepath.Separator == '/' {
		t.Fatal("unexpected separator on windows")
	}
}

func TestToRelRejectsPathsOutsideTheVolume(t *testing.T) {
	if _, err := ToRel(filepath.Join("/mnt", "media"), filepath.Join("/mnt", "other", "x")); err == nil {
		t.Error("want an error for a path outside the volume root")
	}
}

func TestChildAndParent(t *testing.T) {
	if got := Child("", "movie.mkv"); got != "movie.mkv" {
		t.Errorf("Child at root: want %q, got %q", "movie.mkv", got)
	}
	if got := Child("movies/action", "x.mkv"); got != "movies/action/x.mkv" {
		t.Errorf("Child nested: got %q", got)
	}
	if got := Parent("movie.mkv"); got != "" {
		t.Errorf("Parent at root: want %q, got %q", "", got)
	}
	if got := Parent("movies/action/x.mkv"); got != "movies/action" {
		t.Errorf("Parent nested: got %q", got)
	}
}

func TestRegisterWritesMarkerAndMount(t *testing.T) {
	s := newTestStore(t)
	dir := t.TempDir()

	v, err := Register(s, dir, "media", "smb")
	if err != nil {
		t.Fatalf("registering: %v", err)
	}
	if v.Label != "media" || v.Kind != "smb" {
		t.Errorf("unexpected volume: %+v", v)
	}

	id, err := readMarker(dir)
	if err != nil {
		t.Fatalf("reading marker: %v", err)
	}
	if id != v.ID {
		t.Errorf("marker id %q does not match volume id %q", id, v.ID)
	}

	located, err := Locate(s, v)
	if err != nil {
		t.Fatalf("locating: %v", err)
	}
	if !located.Online {
		t.Errorf("want online, got problem %q", located.Problem)
	}
	if located.MountPath != dir {
		t.Errorf("want mount path %q, got %q", dir, located.MountPath)
	}
}

// Registering a share that already carries a marker must adopt the existing
// volume rather than create a second one. This is the second-machine flow.
func TestRegisterAdoptsExistingMarker(t *testing.T) {
	s := newTestStore(t)
	dir := t.TempDir()

	first, err := Register(s, dir, "media", "smb")
	if err != nil {
		t.Fatalf("first registration: %v", err)
	}
	second, err := Register(s, dir, "media-again", "smb")
	if err != nil {
		t.Fatalf("second registration: %v", err)
	}

	if second.ID != first.ID {
		t.Errorf("want the same volume id, got %q then %q", first.ID, second.ID)
	}
	volumes, err := s.ListVolumes()
	if err != nil {
		t.Fatalf("listing volumes: %v", err)
	}
	if len(volumes) != 1 {
		t.Errorf("want 1 volume, got %d", len(volumes))
	}
}

// A share that has moved is still recognised, because identity lives in the
// marker file rather than in the path.
func TestVolumeSurvivesRemountAtNewPath(t *testing.T) {
	s := newTestStore(t)
	original := t.TempDir()

	v, err := Register(s, original, "media", "smb")
	if err != nil {
		t.Fatalf("registering: %v", err)
	}

	// Simulate macOS reconnecting the share at /Volumes/media-1: same marker,
	// different directory.
	moved := t.TempDir()
	if err := writeMarker(moved, v.ID); err != nil {
		t.Fatalf("writing marker at new path: %v", err)
	}
	adopted, err := Register(s, moved, "ignored", "smb")
	if err != nil {
		t.Fatalf("re-registering at new path: %v", err)
	}
	if adopted.ID != v.ID {
		t.Fatalf("want the same volume, got %q vs %q", v.ID, adopted.ID)
	}

	located, err := Locate(s, adopted)
	if err != nil {
		t.Fatalf("locating: %v", err)
	}
	if located.MountPath != moved {
		t.Errorf("want mount path to follow the move to %q, got %q", moved, located.MountPath)
	}
}

// If the recorded path now holds a different share, scanning it would merge two
// filesystems into one volume. Locate must refuse.
func TestLocateRejectsPathHoldingAnotherVolume(t *testing.T) {
	s := newTestStore(t)
	dir := t.TempDir()

	v, err := Register(s, dir, "media", "smb")
	if err != nil {
		t.Fatalf("registering: %v", err)
	}
	if err := writeMarker(dir, "some-other-volume-id"); err != nil {
		t.Fatalf("overwriting marker: %v", err)
	}

	located, err := Locate(s, v)
	if err != nil {
		t.Fatalf("locating: %v", err)
	}
	if located.Online {
		t.Error("want offline when the mount point holds a different volume")
	}
}

func TestLocateReportsMissingDirectoryAsOffline(t *testing.T) {
	s := newTestStore(t)
	dir := t.TempDir()

	v, err := Register(s, dir, "media", "smb")
	if err != nil {
		t.Fatalf("registering: %v", err)
	}
	if err := os.RemoveAll(dir); err != nil {
		t.Fatalf("removing directory: %v", err)
	}

	located, err := Locate(s, v)
	if err != nil {
		t.Fatalf("locating an offline volume should not error: %v", err)
	}
	if located.Online {
		t.Error("want offline after the mount point disappeared")
	}
	if located.Problem == "" {
		t.Error("want a human-readable reason for being offline")
	}
}

func TestProbeGivesUpOnUnreachablePaths(t *testing.T) {
	if probe(filepath.Join(t.TempDir(), "definitely-not-here"), 100*time.Millisecond) {
		t.Error("want probe to fail for a missing path")
	}
	if !probe(t.TempDir(), ProbeTimeout) {
		t.Error("want probe to succeed for a real directory")
	}
}

func TestReadMarkerHandlesMissingAndEmptyFiles(t *testing.T) {
	dir := t.TempDir()

	id, err := readMarker(dir)
	if err != nil {
		t.Fatalf("missing marker should not error: %v", err)
	}
	if id != "" {
		t.Errorf("want empty id for a missing marker, got %q", id)
	}

	// Comments only, no id.
	if err := os.WriteFile(filepath.Join(dir, MarkerName), []byte("# nothing here\n"), 0o644); err != nil {
		t.Fatalf("writing marker: %v", err)
	}
	if id, err = readMarker(dir); err != nil || id != "" {
		t.Errorf("want empty id and no error, got %q and %v", id, err)
	}
}
