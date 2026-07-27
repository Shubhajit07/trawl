package store

import (
	"fmt"
	"strings"
	"time"
)

// MinTrigramQuery is the shortest query the trigram search index can serve.
// Anything shorter falls back to a LIKE scan, which is slower but rare in
// practice — nobody searches a million files for "ab".
const MinTrigramQuery = 3

// NameFilter describes which entries a search should consider.
//
// Every field is optional. A zero NameFilter matches everything, bounded by
// Limit. This struct is the whole contract between the search package and the
// database: search decides how to rank, store decides how to fetch.
type NameFilter struct {
	// Query is matched as a substring of the entry name, case-insensitively,
	// using the trigram index.
	Query string

	// NameSubsequence matches entries whose name contains these characters in
	// order, though not necessarily together: "hotfuzz" matches "hot fuzz.mkv".
	//
	// This cannot use the trigram index, so it scans. It exists as a fallback for
	// when a substring search found nothing, which is the only time paying for a
	// scan is better than the alternative of showing no results.
	NameSubsequence string

	// PathContains requires every listed string to appear somewhere in the
	// entry's full relative path, case-insensitively.
	//
	// Only names are covered by the trigram index, so these become LIKE
	// comparisons and cost a scan of the candidate rows. That is the deliberate
	// price of not indexing every full path as well: a second trigram index over
	// paths would be several times larger than the one over names, and paths are
	// only needed for multi-term queries, which are the rarer case.
	PathContains []string

	VolumeIDs  []string // empty means every volume
	Extensions []string // e.g. {"mkv", "mp4"}; without leading dots

	MinSize int64 // bytes; 0 means no lower bound
	MaxSize int64 // bytes; 0 means no upper bound

	ModifiedAfter  time.Time // zero means no lower bound
	ModifiedBefore time.Time // zero means no upper bound

	OnlyDirs  bool
	OnlyFiles bool

	// Limit caps how many rows come back from the database. Ranking happens
	// afterwards in Go, so this is a candidate cap rather than a result cap:
	// set it well above the number of results you intend to show.
	Limit int
}

// FindByName returns entries matching the filter.
//
// The second return value reports that the Limit was hit and some candidates
// were therefore never considered. Callers are expected to surface that rather
// than silently present a truncated ranking as if it were complete.
func (s *Store) FindByName(f NameFilter) (files []File, truncated bool, err error) {
	where := newConditions()

	// Name matching. The trigram index handles queries of three characters or
	// more; shorter ones need a plain scan.
	switch {
	case len(f.Query) >= MinTrigramQuery:
		where.add(`files.id IN (SELECT rowid FROM files_fts WHERE name MATCH ?)`,
			ftsPhrase(f.Query))
	case f.Query != "":
		where.add(`files.name LIKE ? ESCAPE '\'`, "%"+likeEscape(f.Query)+"%")
	}

	if f.NameSubsequence != "" {
		where.add(`files.name LIKE ? ESCAPE '\'`, subsequencePattern(f.NameSubsequence))
	}

	for _, term := range f.PathContains {
		where.add(`files.rel_path LIKE ? ESCAPE '\'`, "%"+likeEscape(term)+"%")
	}

	if len(f.VolumeIDs) > 0 {
		where.add(
			`files.volume_id IN (`+placeholders(len(f.VolumeIDs))+`)`,
			toAnySlice(f.VolumeIDs)...,
		)
	}

	if len(f.Extensions) > 0 {
		var clauses []string
		var args []any
		for _, ext := range f.Extensions {
			clauses = append(clauses, `files.name LIKE ? ESCAPE '\'`)
			args = append(args, "%."+likeEscape(strings.TrimPrefix(ext, ".")))
		}
		where.add("("+strings.Join(clauses, " OR ")+")", args...)
	}

	if f.MinSize > 0 {
		where.add(`files.size >= ?`, f.MinSize)
	}
	if f.MaxSize > 0 {
		where.add(`files.size <= ?`, f.MaxSize)
	}
	if !f.ModifiedAfter.IsZero() {
		where.add(`files.mtime >= ?`, f.ModifiedAfter.Unix())
	}
	if !f.ModifiedBefore.IsZero() {
		where.add(`files.mtime <= ?`, f.ModifiedBefore.Unix())
	}
	if f.OnlyDirs {
		where.add(`files.is_dir = 1`)
	}
	if f.OnlyFiles {
		where.add(`files.is_dir = 0`)
	}

	// The volume root has an empty name and is never a useful search result.
	where.add(`files.rel_path != ''`)

	limit := f.Limit
	if limit <= 0 {
		limit = 10000
	}

	// Ask for one more row than the cap. If it arrives, the cap was reached.
	query := `
		SELECT id, volume_id, rel_path, parent_rel, name, is_dir, size, mtime, scan_gen, done_gen
		FROM files ` + where.sql() + `
		LIMIT ?`
	args := append(where.args(), limit+1)

	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, false, fmt.Errorf("searching: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var (
			file  File
			isDir int
			mtime int64
		)
		if err := rows.Scan(&file.ID, &file.VolumeID, &file.RelPath, &file.ParentRel,
			&file.Name, &isDir, &file.Size, &mtime, &file.ScanGen, &file.DoneGen); err != nil {
			return nil, false, fmt.Errorf("reading search row: %w", err)
		}
		file.IsDir = isDir == 1
		file.ModTime = time.Unix(mtime, 0)
		files = append(files, file)
	}
	if err := rows.Err(); err != nil {
		return nil, false, fmt.Errorf("reading search rows: %w", err)
	}

	if len(files) > limit {
		return files[:limit], true, nil
	}
	return files, false, nil
}

// conditions accumulates WHERE clauses and their arguments together, so the two
// can never drift out of order.
type conditions struct {
	clauses []string
	values  []any
}

func newConditions() *conditions { return &conditions{} }

func (c *conditions) add(clause string, args ...any) {
	c.clauses = append(c.clauses, clause)
	c.values = append(c.values, args...)
}

func (c *conditions) sql() string {
	if len(c.clauses) == 0 {
		return ""
	}
	return "WHERE " + strings.Join(c.clauses, " AND ")
}

func (c *conditions) args() []any { return c.values }

// ftsPhrase turns user input into a single FTS5 phrase.
//
// FTS5 has its own query language: bare input containing characters like '*',
// ':', '^', '"', 'AND' or 'OR' would be parsed as operators instead of text.
// Wrapping the whole thing in double quotes (doubling any quotes inside)
// forces it to be treated as literal text, which combined with the trigram
// tokenizer gives plain substring matching.
func ftsPhrase(query string) string {
	return `"` + strings.ReplaceAll(query, `"`, `""`) + `"`
}

// subsequencePattern turns "hot" into "%h%o%t%", a LIKE pattern matching those
// characters in order with anything between them.
//
// Built from runes rather than bytes so that a multi-byte character is not split
// into fragments that would match unrelated text.
func subsequencePattern(query string) string {
	var pattern strings.Builder
	pattern.WriteByte('%')
	for _, r := range query {
		pattern.WriteString(likeEscape(string(r)))
		pattern.WriteByte('%')
	}
	return pattern.String()
}

// likeEscape escapes the wildcards LIKE would otherwise interpret. Pair it with
// an ESCAPE '\' clause in the SQL.
func likeEscape(s string) string {
	replacer := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return replacer.Replace(s)
}

// placeholders returns "?, ?, ?" for n = 3.
func placeholders(n int) string {
	return strings.TrimSuffix(strings.Repeat("?, ", n), ", ")
}

func toAnySlice(strs []string) []any {
	out := make([]any, len(strs))
	for i, s := range strs {
		out[i] = s
	}
	return out
}
