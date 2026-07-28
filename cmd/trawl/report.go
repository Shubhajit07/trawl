package main

import (
	"fmt"
	"os"
	"sort"
	"time"

	"trawl/internal/dupes"
	"trawl/internal/store"
)

func runStat(args []string) error {
	cmd := findCommand("stat")
	fs, dbPath := newFlagSet(cmd)
	var volumes stringList
	fs.Var(&volumes, "volume", "limit to this volume label; may be repeated")
	topExtensions := fs.Int("extensions", 10, "how many file extensions to list; 0 for none")
	if _, err := parseArgs(fs, args); err != nil {
		return err
	}

	s, err := openIndex(*dbPath)
	if err != nil {
		return err
	}
	defer s.Close()

	all, err := s.ListVolumes()
	if err != nil {
		return err
	}
	if len(all) == 0 {
		fmt.Println("index is empty — try: trawl add <path> --label <name>")
		return nil
	}

	selected, ids, err := selectVolumes(all, volumes)
	if err != nil {
		return err
	}
	stats, err := s.StatsByVolume()
	if err != nil {
		return err
	}

	if err := printVolumeTotals(selected, stats); err != nil {
		return err
	}
	if *topExtensions > 0 {
		if err := printExtensionTotals(s, ids, *topExtensions); err != nil {
			return err
		}
	}
	return printIndexSize(s, *dbPath)
}

func printVolumeTotals(volumes []store.Volume, stats map[string]store.VolumeStats) error {
	now := time.Now()
	var totalFiles, totalDirs, totalBytes int64

	w := newTabWriter(os.Stdout)
	fmt.Fprintln(w, "VOLUME\tFILES\tDIRECTORIES\tSIZE\tLAST CLEAN SCAN")
	for _, v := range volumes {
		st := stats[v.ID]
		totalFiles += st.Files
		totalDirs += st.Dirs
		totalBytes += st.Bytes

		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n",
			v.Label, formatCount(st.Files), formatCount(st.Dirs),
			formatSize(st.Bytes), formatWhen(v.LastCleanScan, now))
	}
	if len(volumes) > 1 {
		fmt.Fprintf(w, "\t\t\t\t\n")
		fmt.Fprintf(w, "total\t%s\t%s\t%s\t\n",
			formatCount(totalFiles), formatCount(totalDirs), formatSize(totalBytes))
	}
	return w.Flush()
}

func printExtensionTotals(s *store.Store, volumeIDs []string, top int) error {
	totals, err := s.ExtensionTotals(volumeIDs)
	if err != nil {
		return err
	}
	if len(totals) == 0 {
		return nil
	}

	// Biggest consumers of space first, which is the question anyone asking for
	// this is really asking.
	sort.Slice(totals, func(i, j int) bool {
		if totals[i].Bytes != totals[j].Bytes {
			return totals[i].Bytes > totals[j].Bytes
		}
		return totals[i].Extension < totals[j].Extension
	})
	if len(totals) > top {
		totals = totals[:top]
	}

	fmt.Printf("\nlargest by extension:\n")
	w := newTabWriter(os.Stdout)
	fmt.Fprintln(w, "EXTENSION\tFILES\tSIZE")
	for _, entry := range totals {
		fmt.Fprintf(w, "%s\t%s\t%s\n",
			entry.Extension, formatCount(entry.Count), formatSize(entry.Bytes))
	}
	return w.Flush()
}

// bytesPerEntryHint is roughly what a freshly compacted index costs per entry.
// Well above it means space is being held by deleted rows in the search index.
const bytesPerEntryHint = 700

// printIndexSize reports how much disk the index itself uses, and how that
// compares with the number of entries it holds.
//
// The per-entry figure is the useful part: "1.1 GB" alone says nothing about
// whether an index is bloated, whereas bytes per entry does.
func printIndexSize(s *store.Store, dbPath string) error {
	path := resolveIndexPath(dbPath)
	info, err := os.Stat(path)
	if err != nil {
		return nil // not worth failing the whole report over
	}

	entries, err := s.EntryCount()
	if err != nil {
		return err
	}

	fmt.Printf("\nindex: %s (%s)\n", path, formatSize(info.Size()))
	if entries == 0 {
		return nil
	}

	perEntry := info.Size() / entries
	fmt.Printf("       %d bytes per entry across %s entries\n", perEntry, formatCount(entries))
	if perEntry > bytesPerEntryHint {
		fmt.Println("       larger than expected — run 'trawl compact' to reclaim space " +
			"held by deleted entries")
	}
	return nil
}

func runDupes(args []string) error {
	cmd := findCommand("dupes")
	fs, dbPath := newFlagSet(cmd)

	var volumes stringList
	fs.Var(&volumes, "volume", "limit to this volume label; may be repeated")
	minSize := sizeFlag(dupes.DefaultMinSize)
	fs.Var(&minSize, "min-size", "ignore files smaller than this")
	quick := fs.Bool("quick", false,
		"compare only the first 64KB instead of hashing whole files (faster, less certain)")
	workers := fs.Int("workers", 0,
		"files to read at once (default 16; raise it for a high-latency share)")
	limit := fs.Int("limit", 20, "how many duplicate groups to show; 0 for all")
	quiet := fs.Bool("quiet", false, "do not print progress")
	if _, err := parseArgs(fs, args); err != nil {
		return err
	}

	s, err := openIndex(*dbPath)
	if err != nil {
		return err
	}
	defer s.Close()

	options := dupes.Options{
		MinSize: int64(minSize),
		Volumes: volumes,
		Quick:   *quick,
		Workers: *workers,
	}
	// dupes.Options treats a zero MinSize as "use the default", so an explicit
	// --min-size 0 has to be passed through as "no minimum at all".
	if int64(minSize) == 0 {
		options.MinSize = -1
	}
	showProgress := !*quiet && isTerminal()
	if showProgress {
		options.Progress = func(read int) {
			// Every one of these reads crosses the network on a NAS, so showing
			// the count is what makes a long run bearable.
			if read%25 == 0 {
				fmt.Printf("\r  read %s files", formatCount(int64(read)))
			}
		}
	}

	result, err := dupes.Find(s, options)
	if showProgress {
		fmt.Print("\r\033[K")
	}
	if err != nil {
		return err
	}

	printDupes(result, *limit, *quick)
	if len(result.Groups) == 0 {
		return errNoResults
	}
	return nil
}

func printDupes(result dupes.Result, limit int, quick bool) {
	if len(result.Groups) == 0 {
		fmt.Printf("no duplicates found among %s candidates\n", formatCount(int64(result.Candidates)))
		reportDupeSkips(result)
		return
	}

	var reclaimable int64
	for _, group := range result.Groups {
		reclaimable += group.Wasted()
	}

	shown := result.Groups
	if limit > 0 && len(shown) > limit {
		shown = shown[:limit]
	}

	for _, group := range shown {
		fmt.Printf("%s each, %s reclaimable:\n",
			formatSize(group.Size), formatSize(group.Wasted()))
		for _, file := range group.Files {
			// The volume label matters when copies straddle two volumes: deleting
			// the one on the backup share is a different decision from deleting
			// the one on the main share.
			fmt.Printf("  [%s] %s\n", file.VolumeLabel, file.AbsPath)
		}
		fmt.Println()
	}

	fmt.Printf("%d duplicate group(s), %s reclaimable in total\n",
		len(result.Groups), formatSize(reclaimable))
	if len(shown) < len(result.Groups) {
		fmt.Printf("showing the %d largest; use --limit 0 for all\n", len(shown))
	}
	if quick {
		fmt.Println("note: --quick compared only the first 64KB, so these are likely " +
			"but not certainly identical")
	}
	reportDupeSkips(result)
}

func reportDupeSkips(result dupes.Result) {
	if result.Skipped > 0 {
		fmt.Fprintf(os.Stderr,
			"trawl: %s file(s) could not be read (volume not mounted, or file gone)\n",
			formatCount(int64(result.Skipped)))
	}
}

// selectVolumes narrows a volume list to the requested labels, and returns both
// the volumes and their ids.
func selectVolumes(all []store.Volume, labels []string) ([]store.Volume, []string, error) {
	if len(labels) == 0 {
		return all, nil, nil
	}

	byLabel := make(map[string]store.Volume, len(all))
	for _, v := range all {
		byLabel[v.Label] = v
	}

	selected := make([]store.Volume, 0, len(labels))
	ids := make([]string, 0, len(labels))
	for _, label := range labels {
		v, ok := byLabel[label]
		if !ok {
			return nil, nil, fmt.Errorf("no volume labelled %q (see: trawl volumes)", label)
		}
		selected = append(selected, v)
		ids = append(ids, v.ID)
	}
	return selected, ids, nil
}
