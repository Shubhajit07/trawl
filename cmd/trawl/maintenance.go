package main

import (
	"fmt"
	"os"
	"time"

	"trawl/internal/doctor"
)

func runDoctor(args []string) error {
	cmd := findCommand("doctor")
	fs, _ := newFlagSet(cmd)
	paths, err := parseArgs(fs, args)
	if err != nil {
		return err
	}
	if len(paths) != 1 {
		fs.Usage()
		return fmt.Errorf("expected one path, got %d", len(paths))
	}

	path := paths[0]
	fmt.Printf("checking %s (this takes a few seconds)\n\n", path)

	report, err := doctor.Run(path)
	if err != nil {
		return err
	}

	w := newTabWriter(os.Stdout)
	fmt.Fprintf(w, "entries in this directory\t%s\n", formatCount(int64(report.EntriesSampled)))
	fmt.Fprintf(w, "file lookup (stat)\t%s\n", formatLatency(report.StatLatency))
	fmt.Fprintf(w, "directory listing\t%s\n", formatLatency(report.ReadDirLatency))
	fmt.Fprintf(w, "writable\t%s\n", yesNo(report.Writable))
	fmt.Fprintf(w, "directory mtime tracks new files\t%s\n", tracked(report.DirMtimeTracksCreate, report.Writable))
	fmt.Fprintf(w, "directory mtime tracks deletions\t%s\n", tracked(report.DirMtimeTracksDelete, report.Writable))
	fmt.Fprintf(w, "suggested --workers\t%d\n", report.SuggestedWorkers)
	if err := w.Flush(); err != nil {
		return err
	}

	if len(report.Notes) > 0 {
		fmt.Println()
		for _, note := range report.Notes {
			fmt.Printf("- %s\n", note)
		}
	}

	fmt.Printf("\nto index this share:\n  trawl add %s --label <name> --kind %s\n  trawl index <name> --workers %d\n",
		path, guessKind(report), report.SuggestedWorkers)
	return nil
}

// guessKind suggests a --kind from the measured latency. Only a hint: latency
// cannot tell NFS from SMB, and the person who mounted the share knows which it
// is.
func guessKind(report doctor.Report) string {
	if report.StatLatency > 0 && report.StatLatency < 50*time.Microsecond {
		return "local"
	}
	return "smb|nfs"
}

func formatLatency(d time.Duration) string {
	if d == 0 {
		return "not measured"
	}
	if d < time.Millisecond {
		return d.Round(time.Microsecond).String()
	}
	return d.Round(10 * time.Microsecond).String()
}

func yesNo(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}

// tracked reports a timestamp-behaviour result, distinguishing "no" from
// "could not tell", which mean different things for scan planning.
func tracked(result, writable bool) string {
	if !writable {
		return "unknown (share is read-only)"
	}
	if result {
		return "yes"
	}
	return "no — scans will compare entry names instead"
}

func runCompact(args []string) error {
	cmd := findCommand("compact")
	fs, dbPath := newFlagSet(cmd)
	if _, err := parseArgs(fs, args); err != nil {
		return err
	}

	path := resolveIndexPath(*dbPath)
	s, err := openIndex(*dbPath)
	if err != nil {
		return err
	}
	defer s.Close()

	fmt.Printf("compacting %s\n", path)
	fmt.Println("this rewrites the whole index, so it needs about its own size in free disk space")

	started := time.Now()
	stats, err := s.Compact(path)
	if err != nil {
		return err
	}

	fmt.Printf("done in %s: %s -> %s\n",
		time.Since(started).Round(time.Millisecond),
		formatSize(stats.BeforeBytes), formatSize(stats.AfterBytes))

	if reclaimed := stats.Reclaimed(); reclaimed > 0 {
		percent := 100 * float64(reclaimed) / float64(stats.BeforeBytes)
		fmt.Printf("reclaimed %s (%.0f%%)\n", formatSize(reclaimed), percent)
	} else {
		fmt.Println("nothing to reclaim; the index was already compact")
	}
	return nil
}

func runMerge(args []string) error {
	cmd := findCommand("merge")
	fs, dbPath := newFlagSet(cmd)
	paths, err := parseArgs(fs, args)
	if err != nil {
		return err
	}
	if len(paths) != 1 {
		fs.Usage()
		return fmt.Errorf("expected one index path, got %d", len(paths))
	}

	other := paths[0]
	if _, err := os.Stat(other); err != nil {
		return fmt.Errorf("cannot read %s: %w", other, err)
	}

	s, err := openIndex(*dbPath)
	if err != nil {
		return err
	}
	defer s.Close()

	stats, err := s.Merge(other)
	if err != nil {
		return err
	}

	for _, label := range stats.VolumesAdded {
		fmt.Printf("added %s\n", label)
	}
	for _, label := range stats.VolumesUpdated {
		fmt.Printf("updated %s (the incoming scan was more recent)\n", label)
	}
	for _, note := range stats.VolumesSkipped {
		fmt.Printf("skipped %s\n", note)
	}

	total := len(stats.VolumesAdded) + len(stats.VolumesUpdated)
	if total == 0 {
		fmt.Println("nothing to merge")
		return nil
	}
	fmt.Printf("\n%d volume(s), %s entries merged\n", total, formatCount(stats.FilesCopied))
	return nil
}
