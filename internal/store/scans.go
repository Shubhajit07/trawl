package store

import (
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// BeginScan allocates a generation number for a scan of this volume.
//
// If a previous scan of the same volume never finished, its generation is
// reused and resumed reports true. That matters on a NAS: a full scan can take
// twenty minutes, and reusing the generation means directories already written
// are skipped instead of re-walked. Starting a fresh generation would force
// every row to be re-stamped from scratch.
func (s *Store) BeginScan(volumeID string, now time.Time) (gen int64, resumed bool, err error) {
	tx, err := s.db.Begin()
	if err != nil {
		return 0, false, fmt.Errorf("starting scan record: %w", err)
	}
	defer tx.Rollback()

	// Highest unfinished generation for this volume, if any.
	err = tx.QueryRow(`
		SELECT gen FROM scans
		WHERE volume_id = ? AND completed_at IS NULL
		ORDER BY gen DESC LIMIT 1`,
		volumeID,
	).Scan(&gen)

	switch {
	case err == nil:
		return gen, true, tx.Commit()
	case !errors.Is(err, sql.ErrNoRows):
		return 0, false, fmt.Errorf("looking for an unfinished scan: %w", err)
	}

	// No scan to resume: take the next generation and claim it.
	if err := tx.QueryRow(
		`SELECT scan_gen + 1 FROM volumes WHERE id = ?`, volumeID,
	).Scan(&gen); err != nil {
		return 0, false, fmt.Errorf("allocating a generation: %w", err)
	}
	if _, err := tx.Exec(
		`UPDATE volumes SET scan_gen = ? WHERE id = ?`, gen, volumeID,
	); err != nil {
		return 0, false, fmt.Errorf("recording generation: %w", err)
	}
	if _, err := tx.Exec(
		`INSERT INTO scans (volume_id, gen, started_at) VALUES (?, ?, ?)`,
		volumeID, gen, timestamp(now),
	); err != nil {
		return 0, false, fmt.Errorf("opening scan record: %w", err)
	}
	return gen, false, tx.Commit()
}

// CompleteScan marks a scan as finished and records the volume as cleanly
// scanned. Only after this is it safe to call DeleteStale.
func (s *Store) CompleteScan(volumeID string, gen int64, now time.Time) error {
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("starting scan completion: %w", err)
	}
	defer tx.Rollback()

	if _, err := tx.Exec(
		`UPDATE scans SET completed_at = ? WHERE volume_id = ? AND gen = ?`,
		timestamp(now), volumeID, gen,
	); err != nil {
		return fmt.Errorf("closing scan record: %w", err)
	}
	if _, err := tx.Exec(
		`UPDATE volumes SET last_clean_scan_at = ? WHERE id = ?`,
		timestamp(now), volumeID,
	); err != nil {
		return fmt.Errorf("recording clean scan: %w", err)
	}
	return tx.Commit()
}
