package main

import (
	"fmt"
	"os"
	"slices"
	"time"

	"trawl/internal/scan"
	"trawl/internal/store"
	"trawl/internal/volume"
)

func runIndex(args []string) error {
	cmd := findCommand("index")
	fs, dbPath := newFlagSet(cmd)

	workers := fs.Int("workers", 0,
		"directories to read at once (default: 8 for local volumes, 64 for network)")
	deep := fs.Bool("deep", false,
		"re-read every file's size and modification time instead of trusting unchanged directories")
	quiet := fs.Bool("quiet", false, "do not print progress")
	var excludes stringList
	fs.Var(&excludes, "exclude",
		"name or glob to skip, in addition to the defaults; may be repeated")
	noDefaultExcludes := fs.Bool("no-default-excludes", false,
		"do not skip the usual filesystem clutter (@eaDir, .DS_Store, $RECYCLE.BIN, ...)")

	labels, err := parseArgs(fs, args)
	if err != nil {
		return err
	}

	s, err := openIndex(*dbPath)
	if err != nil {
		return err
	}
	defer s.Close()

	targets, err := volumesToScan(s, labels)
	if err != nil {
		return err
	}

	options := scan.Options{
		Workers:  *workers,
		Deep:     *deep,
		Excludes: excludes,
	}
	if !*noDefaultExcludes {
		// slices.Concat rather than append(scan.DefaultExcludes, ...), which would
		// write into the package-level slice's array if it ever had spare capacity.
		options.Excludes = slices.Concat(scan.DefaultExcludes, excludes)
	}

	// One volume failing should not stop the others; report at the end instead.
	failedVolumes := 0
	for _, v := range targets {
		if err := indexOne(s, v, options, *quiet); err != nil {
			fmt.Fprintf(os.Stderr, "%s: %v\n", v.Label, err)
			failedVolumes++
		}
	}

	if failedVolumes > 0 {
		return fmt.Errorf("%d of %d volumes could not be indexed", failedVolumes, len(targets))
	}
	return nil
}

// indexOne scans a single volume and reports what happened.
func indexOne(s *store.Store, v store.Volume, options scan.Options, quiet bool) error {
	located, err := volume.Locate(s, v)
	if err != nil {
		return err
	}
	if !located.Online {
		return fmt.Errorf("skipped: %s", located.Problem)
	}

	// Progress redraws one line in place, which only makes sense on a terminal.
	// Piped into a file or another program it would just emit escape codes, so it
	// is skipped there.
	showProgress := !quiet && isTerminal()

	if !quiet {
		fmt.Printf("indexing %s (%s)\n", v.Label, located.MountPath)
	}
	if showProgress {
		options.Progress = func(st scan.Stats) {
			fmt.Printf("\r  %s directories, %s files",
				formatCount(st.Directories), formatCount(st.Files))
		}
	}

	started := time.Now()
	result, err := scan.Run(s, located, options)
	if showProgress {
		fmt.Print("\r\033[K") // clear the progress line before the summary
	}
	if err != nil {
		return err
	}

	reportScan(v.Label, result, time.Since(started), quiet)
	return nil
}

// reportScan prints a scan's outcome, including the parts a user needs to act on.
func reportScan(label string, result scan.Result, elapsed time.Duration, quiet bool) {
	if !quiet {
		// FastPath directories were listed, so they are already inside
		// result.Directories; only resume-skipped ones were never visited.
		fmt.Printf("%s: %s directories, %s files in %s\n",
			label,
			formatCount(result.Directories+result.SkippedByResume),
			formatCount(result.Files),
			elapsed.Round(time.Millisecond))

		if result.FastPath > 0 {
			fmt.Printf("  %s directories unchanged and skipped\n", formatCount(result.FastPath))
		}
		if result.SkippedByResume > 0 {
			fmt.Printf("  %s directories already done by the interrupted scan being resumed\n",
				formatCount(result.SkippedByResume))
		}
		if result.Removed > 0 {
			fmt.Printf("  %s entries no longer on disk, removed\n", formatCount(result.Removed))
		}
	}

	// Denied directories are a normal, permanent condition rather than an error,
	// but they mean the index is missing things, so they are always mentioned.
	if result.Denied > 0 {
		fmt.Printf("  %s directories could not be read (permission denied)\n",
			formatCount(result.Denied))
	}

	if result.Completed {
		return
	}

	// A partial scan deletes nothing, which is the safe outcome but also means
	// stale entries persist. Say so plainly.
	fmt.Fprintf(os.Stderr,
		"  %s: scan incomplete, so nothing was removed from the index\n", label)

	const shown = 5
	for i, failure := range result.Failures {
		if i == shown {
			fmt.Fprintf(os.Stderr, "  ... and %d more\n", len(result.Failures)-shown)
			break
		}
		fmt.Fprintf(os.Stderr, "  %s\n", failure)
	}
	fmt.Fprintf(os.Stderr, "  re-run 'trawl index %s' to resume where it stopped\n", label)
}

// volumesToScan resolves the labels given on the command line, or returns every
// volume when none were given.
func volumesToScan(s *store.Store, labels []string) ([]store.Volume, error) {
	if len(labels) == 0 {
		all, err := s.ListVolumes()
		if err != nil {
			return nil, err
		}
		if len(all) == 0 {
			return nil, fmt.Errorf("no volumes registered — try: trawl add <path> --label <name>")
		}
		return all, nil
	}

	volumes := make([]store.Volume, 0, len(labels))
	for _, label := range labels {
		v, err := s.VolumeByLabel(label)
		if err != nil {
			return nil, err
		}
		volumes = append(volumes, v)
	}
	return volumes, nil
}
