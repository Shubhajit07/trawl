package store

import (
	"database/sql"
	"fmt"
	"time"
)

// File is one indexed entry: a file or a directory.
//
// RelPath is relative to the volume root and always uses '/' separators, on
// every operating system. Building a usable absolute path is the job of
// volume.AbsPath, which joins it onto wherever the volume is mounted now.
type File struct {
	ID        int64
	VolumeID  string
	RelPath   string
	ParentRel string
	Name      string
	IsDir     bool
	Size      int64
	ModTime   time.Time

	// ScanGen is the generation of the scan that last saw this entry.
	ScanGen int64
	// DoneGen is meaningful for directories only: the generation in which this
	// directory's children were fully written. Zero means never completed.
	DoneGen int64
}

// ChildrenOf returns the entries recorded directly inside parentRel.
//
// The scanner calls this before touching the network so it can compare what is
// on disk against what was indexed last time.
func (s *Store) ChildrenOf(volumeID, parentRel string) ([]File, error) {
	rows, err := s.db.Query(`
		SELECT id, volume_id, rel_path, parent_rel, name, is_dir, size, mtime, scan_gen, done_gen
		FROM files
		WHERE volume_id = ? AND parent_rel = ?`,
		volumeID, parentRel,
	)
	if err != nil {
		return nil, fmt.Errorf("listing children of %q: %w", parentRel, err)
	}
	defer rows.Close()

	var out []File
	for rows.Next() {
		var (
			f     File
			isDir int
			mtime int64
		)
		if err := rows.Scan(&f.ID, &f.VolumeID, &f.RelPath, &f.ParentRel,
			&f.Name, &isDir, &f.Size, &mtime, &f.ScanGen, &f.DoneGen); err != nil {
			return nil, fmt.Errorf("reading child row: %w", err)
		}
		f.IsDir = isDir == 1
		f.ModTime = time.Unix(mtime, 0)
		out = append(out, f)
	}
	return out, rows.Err()
}

// SaveChildren writes the current contents of one directory, in one
// transaction, and marks the directory itself as fully enumerated for this
// generation.
//
// Note what this does NOT do: it never deletes anything. Entries that have
// disappeared from disk are left in place carrying an older generation number,
// and are removed later by DeleteStale — but only once the whole volume has
// been scanned without error. That ordering is deliberate. If a NAS goes
// offline halfway through a scan, the worst outcome is some stale rows that the
// next successful scan cleans up. The alternative, deleting as we go, would
// throw away good records for directories we simply could not reach.
func (s *Store) SaveChildren(volumeID, parentRel string, children []File, gen int64) error {
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("starting write for %q: %w", parentRel, err)
	}
	defer tx.Rollback()

	for _, child := range children {
		if err := upsertFile(tx, child, gen); err != nil {
			return err
		}
	}

	// Mark the directory done only after its children are in this transaction,
	// so a crash can never leave a directory claiming to be complete when it
	// is not. An interrupted scan resumes by skipping directories whose
	// done_gen already equals the current generation.
	if _, err := tx.Exec(
		`UPDATE files SET done_gen = ? WHERE volume_id = ? AND rel_path = ?`,
		gen, volumeID, parentRel,
	); err != nil {
		return fmt.Errorf("marking %q done: %w", parentRel, err)
	}

	return tx.Commit()
}

// upsertFile writes one entry.
//
// It updates first and inserts only if nothing was updated. Doing it in that
// order (rather than with an ON CONFLICT clause) makes it obvious when a row is
// new, which is exactly when a matching search-index row has to be created.
//
// This relies on one invariant: a given (volume_id, rel_path) always has the
// same name, because the name is the last segment of the path. So the search
// index never needs updating, only inserting and deleting.
func upsertFile(tx *sql.Tx, f File, gen int64) error {
	result, err := tx.Exec(`
		UPDATE files SET size = ?, mtime = ?, is_dir = ?, scan_gen = ?
		WHERE volume_id = ? AND rel_path = ?`,
		f.Size, f.ModTime.Unix(), boolToInt(f.IsDir), gen, f.VolumeID, f.RelPath,
	)
	if err != nil {
		return fmt.Errorf("updating %q: %w", f.RelPath, err)
	}
	updated, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("checking update of %q: %w", f.RelPath, err)
	}
	if updated > 0 {
		return nil
	}

	result, err = tx.Exec(`
		INSERT INTO files
			(volume_id, rel_path, parent_rel, name, is_dir, size, mtime, scan_gen, done_gen)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, 0)`,
		f.VolumeID, f.RelPath, f.ParentRel, f.Name,
		boolToInt(f.IsDir), f.Size, f.ModTime.Unix(), gen,
	)
	if err != nil {
		return fmt.Errorf("inserting %q: %w", f.RelPath, err)
	}
	id, err := result.LastInsertId()
	if err != nil {
		return fmt.Errorf("reading id of %q: %w", f.RelPath, err)
	}
	if _, err := tx.Exec(
		`INSERT INTO files_fts (rowid, name) VALUES (?, ?)`, id, f.Name,
	); err != nil {
		return fmt.Errorf("indexing name of %q: %w", f.RelPath, err)
	}
	return nil
}

// TouchChildren bumps the generation on a directory's children without
// rewriting them, and marks the directory done.
//
// This is the fast path: when a directory looks unchanged, we skip asking the
// server for each child's size and modification time — the expensive part over
// NFS or SMB. The rows still need the current generation stamped on them, or
// DeleteStale would mistake them for entries that had vanished.
//
// Subdirectories are still visited separately afterwards. A directory's own
// modification time says nothing about what changed deeper inside it.
func (s *Store) TouchChildren(volumeID, parentRel string, gen int64) error {
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("starting touch for %q: %w", parentRel, err)
	}
	defer tx.Rollback()

	if _, err := tx.Exec(
		`UPDATE files SET scan_gen = ? WHERE volume_id = ? AND parent_rel = ?`,
		gen, volumeID, parentRel,
	); err != nil {
		return fmt.Errorf("touching children of %q: %w", parentRel, err)
	}
	if _, err := tx.Exec(
		`UPDATE files SET done_gen = ? WHERE volume_id = ? AND rel_path = ?`,
		gen, volumeID, parentRel,
	); err != nil {
		return fmt.Errorf("marking %q done: %w", parentRel, err)
	}
	return tx.Commit()
}

// EnsureRoot makes sure the volume root has a row, so that the scanner has
// somewhere to record done_gen for the top level.
func (s *Store) EnsureRoot(volumeID string, modTime time.Time, gen int64) error {
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("starting root write: %w", err)
	}
	defer tx.Rollback()

	root := File{
		VolumeID:  volumeID,
		RelPath:   "", // the volume root is the empty relative path
		ParentRel: "",
		Name:      "",
		IsDir:     true,
		ModTime:   modTime,
	}
	if err := upsertFile(tx, root, gen); err != nil {
		return err
	}
	return tx.Commit()
}

// DeleteStale removes entries that the scan with the given generation never
// saw, along with their search-index rows.
//
// Call this only after a scan has covered the whole volume without error.
// Anything else risks deleting records for directories that were merely
// unreachable.
func (s *Store) DeleteStale(volumeID string, gen int64) (int64, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return 0, fmt.Errorf("starting cleanup: %w", err)
	}
	defer tx.Rollback()

	// The search index has no foreign keys, so it goes first, while the rows it
	// points at still exist.
	if _, err := tx.Exec(`
		DELETE FROM files_fts
		WHERE rowid IN (SELECT id FROM files WHERE volume_id = ? AND scan_gen < ?)`,
		volumeID, gen,
	); err != nil {
		return 0, fmt.Errorf("cleaning search index: %w", err)
	}

	result, err := tx.Exec(
		`DELETE FROM files WHERE volume_id = ? AND scan_gen < ?`, volumeID, gen)
	if err != nil {
		return 0, fmt.Errorf("cleaning stale entries: %w", err)
	}
	removed, err := result.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("counting removals: %w", err)
	}
	return removed, tx.Commit()
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
