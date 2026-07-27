package volume

import (
	"os"
	"path/filepath"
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
