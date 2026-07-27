package store

import (
	"fmt"
	"path"
	"strings"
	"time"
)

// VolumeStats summarises what is indexed for one volume.
type VolumeStats struct {
	VolumeID string
	Files    int64
	Dirs     int64
	Bytes    int64
}

// StatsByVolume returns per-volume totals, keyed by volume id.
func (s *Store) StatsByVolume() (map[string]VolumeStats, error) {
	rows, err := s.db.Query(`
		SELECT volume_id,
		       SUM(CASE WHEN is_dir = 0 THEN 1 ELSE 0 END),
		       SUM(CASE WHEN is_dir = 1 THEN 1 ELSE 0 END),
		       SUM(CASE WHEN is_dir = 0 THEN size ELSE 0 END)
		FROM files
		GROUP BY volume_id`)
	if err != nil {
		return nil, fmt.Errorf("summarising volumes: %w", err)
	}
	defer rows.Close()

	out := make(map[string]VolumeStats)
	for rows.Next() {
		var st VolumeStats
		if err := rows.Scan(&st.VolumeID, &st.Files, &st.Dirs, &st.Bytes); err != nil {
			return nil, fmt.Errorf("reading volume summary: %w", err)
		}
		out[st.VolumeID] = st
	}
	return out, rows.Err()
}

// ExtensionTotal is a count and byte total for one file extension.
type ExtensionTotal struct {
	Extension string
	Count     int64
	Bytes     int64
}

// ExtensionTotals aggregates file counts and sizes by extension.
//
// The grouping happens in Go rather than in SQL. Extracting an extension in
// SQLite requires either a recursive expression or nested rtrim/replace tricks
// that nobody can read six months later, whereas path.Ext is self-explanatory.
// This walks every file row, so it is a "report" operation, not a hot path.
func (s *Store) ExtensionTotals(volumeIDs []string) ([]ExtensionTotal, error) {
	where := newConditions()
	where.add(`is_dir = 0`)
	if len(volumeIDs) > 0 {
		where.add(`volume_id IN (`+placeholders(len(volumeIDs))+`)`, toAnySlice(volumeIDs)...)
	}

	rows, err := s.db.Query(`SELECT name, size FROM files `+where.sql(), where.args()...)
	if err != nil {
		return nil, fmt.Errorf("reading extensions: %w", err)
	}
	defer rows.Close()

	totals := make(map[string]ExtensionTotal)
	for rows.Next() {
		var (
			name string
			size int64
		)
		if err := rows.Scan(&name, &size); err != nil {
			return nil, fmt.Errorf("reading extension row: %w", err)
		}
		ext := strings.ToLower(path.Ext(name))
		if ext == "" {
			ext = "(none)"
		}
		entry := totals[ext]
		entry.Extension = ext
		entry.Count++
		entry.Bytes += size
		totals[ext] = entry
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reading extension rows: %w", err)
	}

	out := make([]ExtensionTotal, 0, len(totals))
	for _, entry := range totals {
		out = append(out, entry)
	}
	return out, nil
}

// SameSizeFiles returns files whose size is shared by at least one other file,
// ordered by size so callers can walk them in groups.
//
// This is the cheap first pass of duplicate detection: two files cannot be
// identical if their sizes differ, and size is already in the index, so this
// costs no network I/O at all.
func (s *Store) SameSizeFiles(volumeIDs []string, minSize int64) ([]File, error) {
	where := newConditions()
	where.add(`is_dir = 0`)
	where.add(`size >= ?`, minSize)
	if len(volumeIDs) > 0 {
		where.add(`volume_id IN (`+placeholders(len(volumeIDs))+`)`, toAnySlice(volumeIDs)...)
	}

	// The subquery finds the sizes worth looking at; the outer query fetches the
	// files having those sizes. Both need the same conditions.
	inner := `SELECT size FROM files ` + where.sql() + ` GROUP BY size HAVING COUNT(*) > 1`
	query := `
		SELECT id, volume_id, rel_path, parent_rel, name, is_dir, size, mtime, scan_gen, done_gen
		FROM files ` + where.sql() + ` AND size IN (` + inner + `)
		ORDER BY size DESC, volume_id, rel_path`

	// The same conditions appear twice in the SQL, so the arguments do too.
	args := make([]any, 0, 2*len(where.args()))
	args = append(args, where.args()...)
	args = append(args, where.args()...)

	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, fmt.Errorf("finding same-size files: %w", err)
	}
	defer rows.Close()

	var out []File
	for rows.Next() {
		var (
			file  File
			isDir int
			mtime int64
		)
		if err := rows.Scan(&file.ID, &file.VolumeID, &file.RelPath, &file.ParentRel,
			&file.Name, &isDir, &file.Size, &mtime, &file.ScanGen, &file.DoneGen); err != nil {
			return nil, fmt.Errorf("reading same-size row: %w", err)
		}
		file.IsDir = isDir == 1
		file.ModTime = time.Unix(mtime, 0)
		out = append(out, file)
	}
	return out, rows.Err()
}
