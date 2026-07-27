// Package volume answers two questions that turn out to be the hard part of
// indexing network storage:
//
//   - "which volume is this?", when the same NAS share appears at
//     /Volumes/media on one machine, /mnt/media on another, and \\nas\media on
//     a third, and macOS quietly renames it to /Volumes/media-1 after a
//     reconnect;
//
//   - "is it actually reachable right now?", because a hard-mounted NFS export
//     whose server has gone away will block a plain os.Stat forever.
package volume

import (
	"bufio"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"trawl/internal/store"
)

// MarkerName is the file trawl writes at a volume root to record the volume's
// identity. Its presence is what lets a share be recognised after it moves.
const MarkerName = ".trawl-volume"

// ProbeTimeout is how long to wait for a volume root to respond before giving
// up on it. Chosen to be comfortably longer than a slow LAN round trip but far
// shorter than a user's patience.
const ProbeTimeout = 3 * time.Second

// Located is a volume plus where and whether it can be reached from this
// machine right now.
type Located struct {
	Volume store.Volume

	// MountPath is where this machine last saw the volume. Empty if this
	// machine has no record of mounting it, which happens with an index copied
	// or merged from another host.
	MountPath string

	// Online reports that MountPath responded to a probe and, if a marker file
	// is present, that the marker belongs to this volume.
	Online bool

	// Problem explains why Online is false. Empty when Online is true.
	Problem string
}

// Register makes a directory tree into an indexable volume.
//
// If the directory already carries a marker from a previous registration
// (typically because another machine registered this same NAS share), the
// existing volume is adopted and only this machine's mount path is recorded. A
// share is therefore registered once, not once per machine.
func Register(s *store.Store, mountPath, label, kind string) (store.Volume, error) {
	absPath, err := filepath.Abs(mountPath)
	if err != nil {
		return store.Volume{}, fmt.Errorf("resolving %s: %w", mountPath, err)
	}
	info, err := os.Stat(absPath)
	if err != nil {
		return store.Volume{}, fmt.Errorf("checking %s: %w", absPath, err)
	}
	if !info.IsDir() {
		return store.Volume{}, fmt.Errorf("%s is not a directory", absPath)
	}

	existingID, err := readMarker(absPath)
	if err != nil {
		return store.Volume{}, err
	}

	if existingID != "" {
		if v, err := s.VolumeByID(existingID); err == nil {
			// Already known. Just record where this machine sees it.
			return v, saveMountHere(s, v.ID, absPath)
		} else if !errors.Is(err, store.ErrNotFound) {
			return store.Volume{}, err
		}
		// Marker exists but this index has never heard of it — most likely a
		// fresh index on a machine whose NAS was registered elsewhere. Keep the
		// existing identity so both indexes can later be merged.
	}

	id := existingID
	if id == "" {
		if id, err = newID(); err != nil {
			return store.Volume{}, err
		}
	}

	if err := s.CreateVolume(id, label, kind); err != nil {
		return store.Volume{}, err
	}
	// Written after the volume row exists, so a failed write leaves a usable
	// (if less portable) registration rather than an orphaned marker.
	if err := writeMarker(absPath, id); err != nil {
		fmt.Fprintf(os.Stderr,
			"warning: could not write %s in %s (%v)\n"+
				"         the volume is registered, but will only be recognised at this exact path\n",
			MarkerName, absPath, err)
	}
	if err := saveMountHere(s, id, absPath); err != nil {
		return store.Volume{}, err
	}
	return s.VolumeByID(id)
}

// Locate works out where a volume is and whether it can be read right now.
//
// It never returns an error for an unreachable volume: being offline is a normal
// state for removable and network storage, and the whole point of the index is
// that those volumes stay searchable. Errors are reserved for problems reading
// the index itself.
func Locate(s *store.Store, v store.Volume) (Located, error) {
	located := Located{Volume: v}

	host, err := os.Hostname()
	if err != nil {
		return located, fmt.Errorf("reading hostname: %w", err)
	}

	mount, err := s.MountFor(v.ID, host, runtime.GOOS)
	if errors.Is(err, store.ErrNotFound) {
		located.Problem = "not mounted on this machine"
		return located, nil
	}
	if err != nil {
		return located, err
	}
	located.MountPath = mount.Path

	if !probe(mount.Path, ProbeTimeout) {
		located.Problem = "did not respond at " + mount.Path
		return located, nil
	}

	// The path responded, but on macOS especially it may now hold a different
	// share than the one recorded. Scanning it as this volume would mix two
	// filesystems into one index, so verify the marker when there is one.
	markerID, err := readMarker(mount.Path)
	if err != nil {
		located.Problem = fmt.Sprintf("could not read %s: %v", MarkerName, err)
		return located, nil
	}
	if markerID != "" && markerID != v.ID {
		located.Problem = fmt.Sprintf("%s now holds a different volume", mount.Path)
		return located, nil
	}

	located.Online = true
	return located, nil
}

// probe reports whether path answers a stat within the timeout.
//
// This exists because a hard-mounted NFS export whose server has died makes
// os.Stat block in an uninterruptible syscall. Go cannot cancel that, so the
// goroutine started here leaks for as long as the syscall is stuck, holding one
// OS thread. That is an acceptable cost precisely because it is bounded: one
// probe per volume per command, not one per file.
//
// Mount network shares with a soft timeout (for NFS: soft,timeo=50,retrans=2)
// if you want the kernel to give up rather than hang in the first place.
func probe(path string, timeout time.Duration) bool {
	result := make(chan bool, 1) // buffered so a late reply never blocks the sender
	go func() {
		_, err := os.Stat(path)
		result <- err == nil
	}()

	select {
	case ok := <-result:
		return ok
	case <-time.After(timeout):
		return false
	}
}

// LocalMounts returns the mount path recorded on this machine for every volume,
// keyed by volume id. Volumes this machine has never mounted are simply absent,
// which is the normal state for an index merged from another host.
//
// Nothing is probed here, so this is cheap enough to call before a search. Use
// Locate when you need to know whether a volume actually responds.
func LocalMounts(s *store.Store) (map[string]string, error) {
	volumes, err := s.ListVolumes()
	if err != nil {
		return nil, err
	}
	host, err := os.Hostname()
	if err != nil {
		return nil, fmt.Errorf("reading hostname: %w", err)
	}

	paths := make(map[string]string, len(volumes))
	for _, v := range volumes {
		mount, err := s.MountFor(v.ID, host, runtime.GOOS)
		if errors.Is(err, store.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		paths[v.ID] = mount.Path
	}
	return paths, nil
}

// saveMountHere records the volume's location on the current machine.
func saveMountHere(s *store.Store, volumeID, mountPath string) error {
	host, err := os.Hostname()
	if err != nil {
		return fmt.Errorf("reading hostname: %w", err)
	}
	return s.SaveMount(store.Mount{
		VolumeID: volumeID,
		Host:     host,
		OS:       runtime.GOOS,
		Path:     mountPath,
		SeenAt:   time.Now(),
	})
}

// newID returns a random 128-bit identifier in hex.
func newID() (string, error) {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", fmt.Errorf("generating volume id: %w", err)
	}
	return hex.EncodeToString(raw[:]), nil
}

// writeMarker records a volume's identity at its root.
func writeMarker(mountPath, id string) error {
	content := "# trawl volume marker\n" +
		"# Identifies this share so trawl recognises it wherever it is mounted.\n" +
		"# Safe to delete; trawl will then fall back to matching by mount path.\n" +
		id + "\n"
	return os.WriteFile(filepath.Join(mountPath, MarkerName), []byte(content), 0o644)
}

// readMarker returns the volume id recorded at mountPath, or "" if there is no
// marker. A missing marker is not an error: read-only shares cannot have one,
// and volumes registered before markers existed will not.
func readMarker(mountPath string) (string, error) {
	file, err := os.Open(filepath.Join(mountPath, MarkerName))
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("opening %s: %w", MarkerName, err)
	}
	defer file.Close()

	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		return line, nil
	}
	if err := scanner.Err(); err != nil {
		return "", fmt.Errorf("reading %s: %w", MarkerName, err)
	}
	return "", nil // marker present but empty
}
