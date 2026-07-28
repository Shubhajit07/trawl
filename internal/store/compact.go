package store

import (
	"fmt"
	"os"
)

// CompactStats reports what compaction reclaimed.
type CompactStats struct {
	BeforeBytes int64
	AfterBytes  int64
}

// Reclaimed returns the bytes freed, or zero if the file did not shrink.
func (c CompactStats) Reclaimed() int64 {
	if c.AfterBytes >= c.BeforeBytes {
		return 0
	}
	return c.BeforeBytes - c.AfterBytes
}

// Compact rebuilds the search index and reclaims unused space.
//
// Why this is needed at all: FTS5 keeps its index in append-only segments.
// Deleting an entry does not remove its terms, it writes a tombstone, and each
// scan that adds entries writes new segments. Neither is ever cleaned up on its
// own. A volume with heavy turnover therefore grows a search index far larger
// than its contents justify — in testing, replacing half the files in a tree
// nearly doubled the index while the row count stayed the same.
//
// Two steps, and both are needed:
//
//   - 'optimize' merges every FTS5 segment into one, discarding tombstones. This
//     is what actually removes the waste. The incremental 'merge' command does
//     not help here: it rebalances segments, and the space is being held by
//     deleted rows rather than by segment count.
//   - VACUUM then returns the freed pages to the filesystem, since SQLite
//     otherwise keeps them on its free list for reuse.
//
// This is a deliberate manual operation rather than something a scan does. VACUUM
// rewrites the whole database, so it needs temporary free disk space roughly
// equal to the current size, and on a large index it takes long enough that
// running it after every scan would be unwelcome.
func (s *Store) Compact(path string) (CompactStats, error) {
	stats := CompactStats{BeforeBytes: fileSize(path)}

	if _, err := s.db.Exec(`INSERT INTO files_fts(files_fts) VALUES('optimize')`); err != nil {
		return stats, fmt.Errorf("rebuilding the search index: %w", err)
	}
	if _, err := s.db.Exec(`VACUUM`); err != nil {
		return stats, fmt.Errorf("reclaiming space: %w", err)
	}
	// VACUUM leaves the write-ahead log holding the pages it just rewrote.
	if _, err := s.db.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
		return stats, fmt.Errorf("checkpointing: %w", err)
	}

	stats.AfterBytes = fileSize(path)
	return stats, nil
}

// EntryCount returns how many entries the index holds, across every volume.
// Together with the file size it gives bytes per entry, which is the quickest
// way to tell an index that is merely large from one that needs compacting.
func (s *Store) EntryCount() (int64, error) {
	var count int64
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM files`).Scan(&count); err != nil {
		return 0, fmt.Errorf("counting entries: %w", err)
	}
	return count, nil
}

// fileSize returns a file's size, or zero if it cannot be read. Used only for
// reporting, so a failure is not worth propagating.
func fileSize(path string) int64 {
	info, err := os.Stat(path)
	if err != nil {
		return 0
	}
	return info.Size()
}
