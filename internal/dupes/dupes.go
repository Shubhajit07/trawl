// Package dupes finds files with identical contents.
//
// It works in three stages, each more expensive than the last, so that the cheap
// ones eliminate almost everything before the expensive one runs:
//
//  1. group by size      free — sizes are already in the index
//  2. hash the first 64KB one read per file, and short files finish here
//  3. hash the whole file only for files that survived stage 2
//
// The staging matters far more on network storage than locally. Every byte of
// stages 2 and 3 crosses the network, so a naive "hash everything" approach on a
// multi-terabyte NAS would take days. Filtering by size first usually discards
// well over 90% of candidates without a single read.
package dupes

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"sort"
	"sync"
	"sync/atomic"

	"trawl/internal/parallel"
	"trawl/internal/relpath"
	"trawl/internal/store"
	"trawl/internal/volume"
)

// HeadSize is how much of a file stage 2 reads. Large enough that unrelated
// files of the same size almost never agree on it, small enough to be one read.
const HeadSize = 64 * 1024

// DefaultMinSize skips small files by default. Duplicate 200-byte config files
// are both extremely common and not worth anyone's attention.
const DefaultMinSize = 1024 * 1024

// DefaultWorkers is how many files are read at once. Sized for network storage,
// where a read is mostly waiting; the cost of overshooting on a local disk is
// small compared with the cost of undershooting on a NAS.
const DefaultWorkers = 16

// Options configures a duplicate search.
type Options struct {
	// MinSize ignores files smaller than this. Zero means DefaultMinSize; set a
	// negative value to include everything.
	MinSize int64

	// Volumes limits the search to these volume labels. Empty searches all
	// volumes that are mounted on this machine.
	Volumes []string

	// Quick stops after comparing the first HeadSize bytes instead of hashing
	// whole files.
	//
	// Off by default. Files agreeing on size and on their first 64KB are very
	// likely identical, but "very likely" is not a good enough basis for
	// deleting somebody's data, and these results exist to inform deletions.
	Quick bool

	// Workers is how many files to read at once. Zero means DefaultWorkers.
	Workers int

	// Progress, if set, is called with a running count of files read.
	//
	// There is deliberately no total. A file large enough to need the full-hash
	// pass is read twice, so the number of reads is not known until the first
	// pass has finished — an earlier version reported a total and produced
	// "hashed 4 of 2 candidates". A count that is merely incomplete beats a
	// fraction that is wrong.
	Progress func(read int)
}

// File is one member of a duplicate group.
type File struct {
	store.File
	VolumeLabel string
	AbsPath     string
}

// Group is a set of files with identical contents.
type Group struct {
	Size  int64
	Files []File
}

// Wasted returns the bytes that could be reclaimed by keeping only one copy.
func (g Group) Wasted() int64 {
	if len(g.Files) < 2 {
		return 0
	}
	return g.Size * int64(len(g.Files)-1)
}

// Result is the outcome of a duplicate search.
type Result struct {
	Groups []Group

	// Candidates is how many files shared a size with at least one other and so
	// had to be read.
	Candidates int

	// Skipped counts files that could not be examined because their volume is
	// not mounted on this machine, or could not be read.
	Skipped int
}

// Find looks for duplicate files.
func Find(s *store.Store, opts Options) (Result, error) {
	minSize := opts.MinSize
	if minSize == 0 {
		minSize = DefaultMinSize
	}

	volumeIDs, labels, err := resolveVolumes(s, opts.Volumes)
	if err != nil {
		return Result{}, err
	}
	mountPaths, err := volume.LocalMounts(s)
	if err != nil {
		return Result{}, err
	}

	sameSize, err := s.SameSizeFiles(volumeIDs, minSize)
	if err != nil {
		return Result{}, err
	}

	// Stage 1 is already done: SameSizeFiles only returns files sharing a size.
	// Turn them into readable candidates, dropping anything unreachable.
	result := Result{}
	var candidates []File
	for _, entry := range sameSize {
		mountPath, mounted := mountPaths[entry.VolumeID]
		if !mounted {
			result.Skipped++
			continue
		}
		candidates = append(candidates, File{
			File:        entry,
			VolumeLabel: labels[entry.VolumeID],
			AbsPath:     relpath.ToAbs(mountPath, entry.RelPath),
		})
	}
	result.Candidates = len(candidates)

	workers := opts.Workers
	if workers < 1 {
		workers = DefaultWorkers
	}
	counter := &readCounter{report: opts.Progress}

	// Stage 2: read the first HeadSize bytes of every candidate and group by that
	// digest. Done across all candidates at once rather than per size group, so
	// the whole run gets the benefit of reading many files in parallel.
	headHashes := hashAll(candidates, HeadSize, workers, counter)

	// Stage 3: any group still holding more than one file, and longer than the
	// part already read, gets hashed in full to confirm.
	for _, group := range groupByDigest(candidates, headHashes) {
		if len(group) < 2 {
			continue
		}

		// A file no longer than HeadSize was read in full already, so its head
		// digest is its content digest and there is nothing more to check.
		if opts.Quick || group[0].Size <= HeadSize {
			result.Groups = append(result.Groups, Group{Size: group[0].Size, Files: group})
			continue
		}

		fullHashes := hashAll(group, 0, workers, counter)
		for _, confirmed := range groupByDigest(group, fullHashes) {
			if len(confirmed) < 2 {
				continue
			}
			result.Groups = append(result.Groups, Group{
				Size:  confirmed[0].Size,
				Files: confirmed,
			})
		}
	}
	result.Skipped += counter.unreadable()

	// Biggest waste first, since that is what anyone reading this wants to act
	// on. Paths break ties so repeated runs agree.
	sort.Slice(result.Groups, func(i, j int) bool {
		if a, b := result.Groups[i].Wasted(), result.Groups[j].Wasted(); a != b {
			return a > b
		}
		return result.Groups[i].Files[0].AbsPath < result.Groups[j].Files[0].AbsPath
	})

	return result, nil
}

// hashAll reads every file concurrently and returns their digests, positionally
// matching files. A file that could not be read gets an empty digest.
//
// Reading in parallel is the whole point: every one of these reads is a network
// round trip on a NAS, and doing them one at a time was leaving the connection
// almost entirely idle.
func hashAll(files []File, limit int64, workers int, counter *readCounter) []string {
	return parallel.Map(files, workers, func(file File) string {
		digest, err := hashFile(file.AbsPath, limit)
		counter.record(err)
		if err != nil {
			// A file vanishing between being indexed and being read is normal on a
			// live filesystem, and is not worth failing the whole search over.
			return ""
		}
		return digest
	})
}

// contentKey identifies a candidate group.
//
// Size is part of the key, not just the digest. Because only the first HeadSize
// bytes are read in the first pass, two files of different lengths that happen to
// begin with the same content — say 64KB of zeros — produce the same digest.
// Keying on the digest alone would put them in one group and then report a single
// size for all of them, which would be wrong about which files are duplicates and
// wrong about how much space they waste.
type contentKey struct {
	size   int64
	digest string
}

// groupByDigest buckets files by size and by the digest at the same position,
// dropping those whose digest is empty because they could not be read.
//
// Groups come back in the order their first member appeared, so results do not
// shuffle between runs of the same search.
func groupByDigest(files []File, digests []string) [][]File {
	var order []contentKey
	groups := make(map[contentKey][]File)

	for i, file := range files {
		if digests[i] == "" {
			continue
		}
		key := contentKey{size: file.Size, digest: digests[i]}
		if _, seen := groups[key]; !seen {
			order = append(order, key)
		}
		groups[key] = append(groups[key], file)
	}

	out := make([][]File, 0, len(order))
	for _, key := range order {
		out = append(out, groups[key])
	}
	return out
}

// readCounter tracks how many files have been read, and how many could not be,
// across every pass. Workers call record concurrently.
type readCounter struct {
	read       atomic.Int64
	failed     atomic.Int64
	report     func(int)
	reportOnce sync.Mutex
}

func (c *readCounter) record(err error) {
	if err != nil {
		c.failed.Add(1)
	}
	read := c.read.Add(1)

	if c.report == nil {
		return
	}
	// Callers write a progress line, so serialise the callback rather than let
	// several workers interleave output.
	c.reportOnce.Lock()
	defer c.reportOnce.Unlock()
	c.report(int(read))
}

func (c *readCounter) unreadable() int { return int(c.failed.Load()) }

// hashFile returns the SHA-256 of a file's first limit bytes, or of the whole
// file when limit is zero.
func hashFile(path string, limit int64) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("opening %s: %w", path, err)
	}
	defer file.Close()

	var source io.Reader = file
	if limit > 0 {
		source = io.LimitReader(file, limit)
	}

	digest := sha256.New()
	if _, err := io.Copy(digest, source); err != nil {
		return "", fmt.Errorf("reading %s: %w", path, err)
	}
	return hex.EncodeToString(digest.Sum(nil)), nil
}

// resolveVolumes turns labels into ids, and returns a label lookup for building
// results. No labels means every volume.
func resolveVolumes(s *store.Store, labels []string) (ids []string, byID map[string]string, err error) {
	all, err := s.ListVolumes()
	if err != nil {
		return nil, nil, err
	}

	byID = make(map[string]string, len(all))
	byLabel := make(map[string]string, len(all))
	for _, v := range all {
		byID[v.ID] = v.Label
		byLabel[v.Label] = v.ID
	}

	for _, label := range labels {
		id, ok := byLabel[label]
		if !ok {
			return nil, nil, fmt.Errorf("no volume labelled %q (see: trawl volumes)", label)
		}
		ids = append(ids, id)
	}
	return ids, byID, nil
}
