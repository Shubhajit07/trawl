package store

import (
	"errors"
	"fmt"
	"time"
)

// MergeStats summarises what a merge did.
type MergeStats struct {
	VolumesAdded   []string // labels copied in for the first time
	VolumesUpdated []string // labels whose entries were replaced with newer ones
	VolumesSkipped []string // labels left alone, with the reason
	FilesCopied    int64
}

// Merge copies volumes and their entries from another trawl index into this one.
//
// This is how two machines that each index different shares end up with one
// searchable picture, without needing a server: each keeps its own index, and
// merging combines them. It is also how a laptop inherits the record of a NAS it
// has never mounted.
//
// Volumes are matched by their id, not their label, so a share registered once
// and indexed from several machines merges cleanly. When both indexes hold the
// same volume, the one with the more recent clean scan wins outright — entries
// are replaced rather than combined, because merging two views of the same
// directory tree would resurrect files that one side knows were deleted.
func (s *Store) Merge(otherPath string) (MergeStats, error) {
	var stats MergeStats

	// ATTACH applies to a connection. The pool holds exactly one, so this is
	// visible to every query below, and the deferred DETACH always applies to the
	// same connection that attached.
	if _, err := s.db.Exec(`ATTACH DATABASE ? AS incoming`, otherPath); err != nil {
		return stats, fmt.Errorf("opening %s: %w", otherPath, err)
	}
	defer s.db.Exec(`DETACH DATABASE incoming`)

	incoming, err := s.incomingVolumes()
	if err != nil {
		return stats, err
	}

	for _, other := range incoming {
		action, reason, err := s.planMerge(other)
		if err != nil {
			return stats, err
		}

		switch action {
		case skipVolume:
			stats.VolumesSkipped = append(stats.VolumesSkipped,
				fmt.Sprintf("%s (%s)", other.Label, reason))
			continue

		case addVolume:
			if err := s.CreateVolume(other.ID, other.Label, other.Kind); err != nil {
				return stats, err
			}
			stats.VolumesAdded = append(stats.VolumesAdded, other.Label)

		case replaceVolume:
			stats.VolumesUpdated = append(stats.VolumesUpdated, other.Label)
		}

		copied, err := s.copyVolumeData(other)
		if err != nil {
			return stats, err
		}
		stats.FilesCopied += copied
	}

	return stats, nil
}

// mergeAction is what to do with one incoming volume.
type mergeAction int

const (
	addVolume mergeAction = iota
	replaceVolume
	skipVolume
)

// planMerge decides how to handle one incoming volume.
func (s *Store) planMerge(other Volume) (mergeAction, string, error) {
	existing, err := s.VolumeByID(other.ID)
	if err == nil {
		// Same volume on both sides: keep whichever was scanned successfully more
		// recently.
		if other.LastCleanScan.After(existing.LastCleanScan) {
			return replaceVolume, "", nil
		}
		return skipVolume, "local copy is already as recent", nil
	}
	if !errors.Is(err, ErrNotFound) {
		return skipVolume, "", err
	}

	// A different volume already using this label would violate the label's
	// uniqueness. Renaming it automatically would be surprising, so say so and
	// let the user decide.
	if _, err := s.VolumeByLabel(other.Label); err == nil {
		return skipVolume, "a different volume already uses this label", nil
	} else if !errors.Is(err, ErrNotFound) {
		return skipVolume, "", err
	}

	return addVolume, "", nil
}

// copyVolumeData replaces this index's entries and mounts for one volume with
// the incoming ones.
func (s *Store) copyVolumeData(other Volume) (int64, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return 0, fmt.Errorf("starting merge of %q: %w", other.Label, err)
	}
	defer tx.Rollback()

	// Clear what we have. The search index goes first, while the rows it points
	// at still exist.
	if _, err := tx.Exec(`
		DELETE FROM files_fts
		WHERE rowid IN (SELECT id FROM files WHERE volume_id = ?)`, other.ID,
	); err != nil {
		return 0, fmt.Errorf("clearing search index for %q: %w", other.Label, err)
	}
	if _, err := tx.Exec(`DELETE FROM files WHERE volume_id = ?`, other.ID); err != nil {
		return 0, fmt.Errorf("clearing entries for %q: %w", other.Label, err)
	}

	// Copy entries. The id column is left out so local rowids are assigned here;
	// the incoming ones mean nothing in this database.
	result, err := tx.Exec(`
		INSERT INTO files
			(volume_id, rel_path, parent_rel, name, is_dir, size, mtime, scan_gen, done_gen)
		SELECT volume_id, rel_path, parent_rel, name, is_dir, size, mtime, scan_gen, done_gen
		FROM incoming.files WHERE volume_id = ?`, other.ID)
	if err != nil {
		return 0, fmt.Errorf("copying entries for %q: %w", other.Label, err)
	}
	copied, err := result.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("counting copied entries: %w", err)
	}

	// Now that the rows exist locally with their new ids, index their names.
	if _, err := tx.Exec(`
		INSERT INTO files_fts (rowid, name)
		SELECT id, name FROM files WHERE volume_id = ?`, other.ID,
	); err != nil {
		return 0, fmt.Errorf("indexing names for %q: %w", other.Label, err)
	}

	// Mount paths are per machine, so both sides' records are worth keeping.
	if _, err := tx.Exec(`
		INSERT INTO mounts (volume_id, host, os, mount_path, seen_at)
		SELECT volume_id, host, os, mount_path, seen_at
		FROM incoming.mounts WHERE volume_id = ?
		ON CONFLICT (volume_id, host, os) DO UPDATE SET
			mount_path = excluded.mount_path,
			seen_at    = excluded.seen_at
		WHERE excluded.seen_at > mounts.seen_at`, other.ID,
	); err != nil {
		return 0, fmt.Errorf("copying mounts for %q: %w", other.Label, err)
	}

	// Any local scan of this volume that never finished described entries that
	// have just been deleted, so its record has to go too.
	//
	// Leaving it would make the next scan resume that old generation. Since the
	// merged entries carry the incoming volume's higher generation numbers, the
	// scan would be writing at a generation *below* the data it is meant to
	// replace, and DeleteStale — which removes rows below the current generation —
	// would find nothing to remove. Cleanup would appear to work while quietly
	// doing nothing for a whole scan cycle.
	if _, err := tx.Exec(
		`DELETE FROM scans WHERE volume_id = ? AND completed_at IS NULL`, other.ID,
	); err != nil {
		return 0, fmt.Errorf("clearing unfinished scans for %q: %w", other.Label, err)
	}

	// Carry over the scan bookkeeping so a later merge can compare recency, and
	// so the next scan takes a generation above everything just copied in.
	if _, err := tx.Exec(`
		UPDATE volumes SET scan_gen = ?, last_clean_scan_at = ? WHERE id = ?`,
		other.ScanGen, nullableTimestamp(other.LastCleanScan), other.ID,
	); err != nil {
		return 0, fmt.Errorf("updating scan record for %q: %w", other.Label, err)
	}

	return copied, tx.Commit()
}

// incomingVolumes lists the volumes in the attached database.
func (s *Store) incomingVolumes() ([]Volume, error) {
	rows, err := s.db.Query(`
		SELECT id, label, kind, scan_gen, last_clean_scan_at
		FROM incoming.volumes ORDER BY label`)
	if err != nil {
		return nil, fmt.Errorf("reading volumes to merge: %w", err)
	}
	defer rows.Close()

	var out []Volume
	for rows.Next() {
		v, err := scanVolume(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// nullableTimestamp formats a time for storage, or NULL if it is the zero time.
func nullableTimestamp(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return timestamp(t)
}
