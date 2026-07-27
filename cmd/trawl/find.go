package main

import (
	"fmt"
	"math"
	"os"
	"strings"
	"time"

	"trawl/internal/search"
)

func runFind(args []string) error {
	cmd := findCommand("find")
	fs, dbPath := newFlagSet(cmd)

	var volumes, extensions stringList
	fs.Var(&volumes, "volume", "limit to this volume label; may be repeated")
	fs.Var(&extensions, "ext", "limit to this file extension; may be repeated")

	var bigger, smaller sizeFlag
	fs.Var(&bigger, "bigger", "only files at least this large, e.g. 1G")
	fs.Var(&smaller, "smaller", "only files at most this large, e.g. 10M")

	var newer, older ageFlag
	fs.Var(&newer, "newer", "only entries modified within this period, e.g. 7d")
	fs.Var(&older, "older", "only entries not modified for this long, e.g. 90d")

	dirsOnly := fs.Bool("dirs", false, "only directories")
	filesOnly := fs.Bool("files", false, "only files")
	limit := fs.Int("limit", search.DefaultLimit, "how many results to show; 0 for all")
	pathsOnly := fs.Bool("paths", false, "print only absolute paths, one per line")
	printZero := fs.Bool("print0", false,
		"print only absolute paths separated by NUL, for xargs -0")

	terms, err := parseArgs(fs, args)
	if err != nil {
		return err
	}
	if *dirsOnly && *filesOnly {
		return fmt.Errorf("--dirs and --files contradict each other")
	}

	s, err := openIndex(*dbPath)
	if err != nil {
		return err
	}
	defer s.Close()

	now := time.Now()
	request := search.Request{
		Query:      strings.Join(terms, " "),
		Volumes:    volumes,
		Extensions: extensions,
		MinSize:    int64(bigger),
		MaxSize:    int64(smaller),
		OnlyDirs:   *dirsOnly,
		OnlyFiles:  *filesOnly,
		Limit:      *limit,
	}
	// search.Request treats a zero Limit as "use the default", so --limit 0 is
	// translated here into a limit nothing will reach. Matches dupes --limit 0.
	if *limit == 0 {
		request.Limit = math.MaxInt32
	}
	if newer > 0 {
		request.ModifiedAfter = now.Add(-time.Duration(newer))
	}
	if older > 0 {
		request.ModifiedBefore = now.Add(-time.Duration(older))
	}

	results, err := search.Run(s, request)
	if err != nil {
		return err
	}

	switch {
	case *printZero:
		printPaths(results, "\x00")
	case *pathsOnly:
		printPaths(results, "\n")
	default:
		printTable(results, now)
	}

	if len(results.Hits) == 0 {
		return errNoResults
	}
	return nil
}

// printPaths writes absolute paths for piping into other tools.
//
// Entries on volumes with no mount on this machine are skipped: there is no path
// that would work here, and emitting a broken one into an xargs pipeline is worse
// than emitting nothing. The count goes to stderr so it cannot corrupt the list.
func printPaths(results search.Results, separator string) {
	unmounted := 0
	for _, hit := range results.Hits {
		if !hit.Mounted {
			unmounted++
			continue
		}
		fmt.Print(hit.AbsPath, separator)
	}
	if unmounted > 0 {
		fmt.Fprintf(os.Stderr,
			"trawl: %d result(s) omitted: their volume is not mounted on this machine\n", unmounted)
	}
}

// printTable writes the human-readable result listing.
func printTable(results search.Results, now time.Time) {
	if len(results.Hits) == 0 {
		fmt.Println("no matches")
		return
	}

	if results.Approximate {
		fmt.Println("no exact match; showing names containing those characters in order")
	}

	w := newTabWriter(os.Stdout)
	fmt.Fprintln(w, "SIZE\tMODIFIED\tVOLUME\tPATH")

	for _, hit := range results.Hits {
		size := formatSize(hit.File.Size)
		if hit.File.IsDir {
			size = "dir"
		}

		// Prefer the absolute path, since it can be copied and used. Fall back to
		// the stored path, marked so it is not mistaken for a usable one.
		path := hit.AbsPath
		if !hit.Mounted {
			path = hit.File.RelPath + "  (volume not mounted here)"
		}

		fmt.Fprintf(w, "%s\t%s\t%s\t%s\n",
			size, formatWhen(hit.File.ModTime, now), hit.Volume.Label, path)
	}
	w.Flush()

	// Never let a capped ranking look like a complete one.
	if results.Truncated {
		fmt.Fprintf(os.Stderr,
			"\ntrawl: too many candidates to rank them all, so a better match may exist.\n"+
				"       narrow the search, or raise the cap with a more specific query.\n")
		return
	}
	if results.Considered > len(results.Hits) {
		fmt.Printf("\nshowing %d of %d matches (use --limit to see more)\n",
			len(results.Hits), results.Considered)
	}
}
