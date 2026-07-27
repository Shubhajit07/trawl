// Package search turns a user's query into ranked results.
//
// The work is split in two on purpose. The database narrows millions of entries
// down to a manageable set of candidates using its trigram index, which it can
// do quickly but crudely. Ranking then happens here in Go, where a real scorer
// can look at where the match falls and how long the name is. Trying to express
// the ranking in SQL would be both slower and much harder to read.
//
// One thing this package deliberately does not do is check whether volumes are
// currently reachable. Probing an offline NAS costs seconds, and a search has to
// feel instant. Paths are reported from what was recorded at scan time; use the
// volumes command when you want to know what is actually online right now.
package search

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"trawl/internal/fuzzy"
	"trawl/internal/relpath"
	"trawl/internal/store"
	"trawl/internal/volume"
)

// Defaults for how much work a search does.
const (
	// DefaultLimit is how many ranked results to return.
	DefaultLimit = 20

	// DefaultCandidateLimit is how many rows to pull from the database before
	// ranking. Generous, because ranking a few thousand names in Go takes
	// milliseconds, and a cap that bites silently would hide real matches.
	DefaultCandidateLimit = 10000
)

// Bonuses applied when a query has several terms.
const (
	extraTermInName = 200 // an additional term also appears in the entry's name
	extraTermInPath = 50  // an additional term appears somewhere in its path
)

// Request is a search as the user expressed it.
type Request struct {
	// Query is matched against entry names. Splitting it on spaces gives several
	// terms, all of which must appear somewhere in a result's path — so
	// "action heat" finds movies/action/heat.mkv.
	Query string

	// Volumes limits the search to these volume labels. Empty searches all.
	Volumes []string

	Extensions     []string
	MinSize        int64
	MaxSize        int64
	ModifiedAfter  time.Time
	ModifiedBefore time.Time
	OnlyDirs       bool
	OnlyFiles      bool

	// Limit is how many results to return. Zero means DefaultLimit.
	Limit int

	// CandidateLimit is how many rows to consider before ranking. Zero means
	// DefaultCandidateLimit.
	CandidateLimit int
}

// Hit is one ranked result.
type Hit struct {
	File   store.File
	Volume store.Volume

	// AbsPath is where this entry lives according to the mount recorded for this
	// machine. Empty when the volume has never been mounted here, which happens
	// with an index merged from another host.
	AbsPath string

	// Mounted reports whether a mount path is known for this machine. It says
	// nothing about whether that path responds right now.
	Mounted bool

	Score int
}

// Results is the outcome of a search.
type Results struct {
	Hits []Hit

	// Considered is how many candidates were ranked.
	Considered int

	// Truncated reports that the candidate limit was reached, so some entries
	// were never ranked and a better match may exist. Worth telling the user
	// about rather than quietly presenting a partial ranking as complete.
	Truncated bool

	// Approximate reports that no name contained the query intact, so these
	// results come from the looser search for the query's characters in order.
	// They are real matches, but weaker ones, and saying so avoids the impression
	// that an exact match was found.
	Approximate bool
}

// Run executes a search.
func Run(s *store.Store, req Request) (Results, error) {
	limit := req.Limit
	if limit <= 0 {
		limit = DefaultLimit
	}
	candidateLimit := req.CandidateLimit
	if candidateLimit <= 0 {
		candidateLimit = DefaultCandidateLimit
	}

	volumes, err := loadVolumes(s)
	if err != nil {
		return Results{}, err
	}
	volumeIDs, err := volumes.idsForLabels(req.Volumes)
	if err != nil {
		return Results{}, err
	}

	terms := strings.Fields(req.Query)
	nameQuery, pathTerms := splitQuery(terms)

	filter := store.NameFilter{
		Query:          nameQuery,
		PathContains:   pathTerms,
		VolumeIDs:      volumeIDs,
		Extensions:     req.Extensions,
		MinSize:        req.MinSize,
		MaxSize:        req.MaxSize,
		ModifiedAfter:  req.ModifiedAfter,
		ModifiedBefore: req.ModifiedBefore,
		OnlyDirs:       req.OnlyDirs,
		OnlyFiles:      req.OnlyFiles,
		Limit:          candidateLimit,
	}

	candidates, truncated, err := s.FindByName(filter)
	if err != nil {
		return Results{}, err
	}

	// Nothing contained the query intact. Before giving up, look for its
	// characters in order, so "hotfuzz" still finds "hot fuzz.mkv". This scans
	// rather than using the index, which is affordable precisely because it only
	// happens when the alternative is showing no results at all.
	fellBack := false
	if len(candidates) == 0 && nameQuery != "" {
		fellBack = true
		filter.Query = ""
		filter.NameSubsequence = nameQuery

		candidates, truncated, err = s.FindByName(filter)
		if err != nil {
			return Results{}, err
		}
	}

	hits := make([]Hit, 0, len(candidates))
	for _, file := range candidates {
		score, ok := scoreAgainst(file, req.Query, terms)
		if !ok {
			continue
		}
		hits = append(hits, volumes.decorate(file, score))
	}

	// Highest score first. Ties break on path so that repeating a search gives
	// the same order every time.
	sort.Slice(hits, func(i, j int) bool {
		if hits[i].Score != hits[j].Score {
			return hits[i].Score > hits[j].Score
		}
		return hits[i].File.RelPath < hits[j].File.RelPath
	})

	results := Results{
		Considered:  len(hits),
		Truncated:   truncated,
		Approximate: fellBack,
	}
	if len(hits) > limit {
		hits = hits[:limit]
	}
	results.Hits = hits
	return results, nil
}

// splitQuery decides how the database should narrow the candidates.
//
// A single term is matched against entry names, which the trigram index makes
// fast and which is what almost every search is.
//
// Several terms are instead all matched against the full path, because a term
// like "action" in "action heat" names a directory, not the file — matching it
// against names alone would find nothing. Paths are not in the trigram index, so
// this costs a scan rather than an index lookup. That is the accepted trade: the
// common case stays instant, and the rarer multi-term case is merely quick.
func splitQuery(terms []string) (nameQuery string, pathTerms []string) {
	switch len(terms) {
	case 0:
		return "", nil
	case 1:
		return terms[0], nil
	default:
		return "", terms
	}
}

// scoreAgainst rates one candidate, and reports false if it should be dropped.
func scoreAgainst(file store.File, query string, terms []string) (int, bool) {
	switch len(terms) {
	case 0:
		return 0, true
	case 1:
		// The database matched this term against the name, so the scorer agrees
		// by construction; it is only deciding the order.
		return fuzzy.Score(terms[0], file.Name)
	}

	// Multi-term: the database has already guaranteed every term appears
	// somewhere in the path, so nothing is rejected here. This only ranks.
	score := 0

	// A name containing the query verbatim, spaces and all, beats anything the
	// term-by-term scoring produces.
	if whole, ok := fuzzy.Score(query, file.Name); ok {
		score = whole
	}
	// Otherwise the best single term against the name sets the baseline.
	for _, term := range terms {
		if termScore, ok := fuzzy.Score(term, file.Name); ok && termScore > score {
			score = termScore
		}
	}

	// Then reward terms for landing in the name rather than merely in a parent
	// directory.
	lowerName := strings.ToLower(file.Name)
	for _, term := range terms {
		if strings.Contains(lowerName, strings.ToLower(term)) {
			score += extraTermInName
		} else {
			score += extraTermInPath
		}
	}
	return score, true
}

// volumeSet is the volume information a search needs, loaded once up front
// rather than queried per result.
type volumeSet struct {
	byID    map[string]store.Volume
	byLabel map[string]store.Volume

	// mountPaths holds this machine's recorded mount path per volume id.
	// Volumes never mounted here are simply absent.
	mountPaths map[string]string
}

func loadVolumes(s *store.Store) (*volumeSet, error) {
	all, err := s.ListVolumes()
	if err != nil {
		return nil, err
	}
	mountPaths, err := volume.LocalMounts(s)
	if err != nil {
		return nil, err
	}

	set := &volumeSet{
		byID:       make(map[string]store.Volume, len(all)),
		byLabel:    make(map[string]store.Volume, len(all)),
		mountPaths: mountPaths,
	}
	for _, v := range all {
		set.byID[v.ID] = v
		set.byLabel[v.Label] = v
	}
	return set, nil
}

// idsForLabels turns user-supplied labels into volume ids. No labels means no
// restriction.
func (vs *volumeSet) idsForLabels(labels []string) ([]string, error) {
	if len(labels) == 0 {
		return nil, nil
	}
	ids := make([]string, 0, len(labels))
	for _, label := range labels {
		v, ok := vs.byLabel[label]
		if !ok {
			return nil, fmt.Errorf("no volume labelled %q (see: trawl volumes)", label)
		}
		ids = append(ids, v.ID)
	}
	return ids, nil
}

// decorate attaches volume and path information to a scored candidate.
func (vs *volumeSet) decorate(file store.File, score int) Hit {
	hit := Hit{File: file, Volume: vs.byID[file.VolumeID], Score: score}
	if mountPath, ok := vs.mountPaths[file.VolumeID]; ok {
		hit.AbsPath = relpath.ToAbs(mountPath, file.RelPath)
		hit.Mounted = true
	}
	return hit
}
